package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Node is one row of the tree exactly as persisted. The client-facing shape
// is ViewNode (derive.go); Node carries the full state so undo/redo snapshots
// round-trip every mutation (close, block, priority, deadline, …).
type Node struct {
	ID              string  `json:"id"`
	ParentID        *string `json:"parentId"`
	Title           string  `json:"title"`
	Ord             int     `json:"ord"`
	Closed          bool    `json:"closed"`
	ClosedAt        *string `json:"closedAt"`
	ManuallyBlocked bool    `json:"manuallyBlocked"`
	Priority        *string `json:"priority"` // "high" | "low" | nil
	Deadline        *string `json:"deadline"` // "YYYY-MM-DD" | nil
}

const (
	undoCap = 100
)

var (
	ErrNotFound     = errors.New("node not found")
	ErrNeedsConfirm = errors.New("confirmation required")
	ErrCycle        = errors.New("move would create a cycle")
	ErrBadParent    = errors.New("target parent does not exist")
)

const nodeCols = `id, parent_id, title, ord, closed, closed_at, manually_blocked, priority, deadline`

// Store wraps the database with the mutation + undo/redo machinery.
type Store struct {
	db *sql.DB
}

func NewStore(db *sql.DB) *Store { return &Store{db: db} }

// --- reads -------------------------------------------------------------------

// LoadAll returns every row in the tree (closed nodes included; hiding is a
// derived concern).
func (s *Store) LoadAll() ([]Node, error) {
	rows, err := s.db.Query(`SELECT ` + nodeCols + ` FROM nodes`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var nodes []Node
	for rows.Next() {
		var n Node
		if err := rows.Scan(&n.ID, &n.ParentID, &n.Title, &n.Ord, &n.Closed, &n.ClosedAt, &n.ManuallyBlocked, &n.Priority, &n.Deadline); err != nil {
			return nil, err
		}
		nodes = append(nodes, n)
	}
	return nodes, rows.Err()
}

// --- mutations ---------------------------------------------------------------

// mutate runs fn inside a transaction, first recording the pre-mutation table
// state on the undo stack (and clearing redo) so every write is reversible.
// If fn returns an error the transaction rolls back, including the undo push.
func (s *Store) mutate(fn func(tx *sql.Tx) error) error {
	// Re-assert foreign keys: the pragma is per-connection and a no-op inside
	// a transaction, and MaxOpenConns(1) guarantees this Exec and the Begin
	// below share one connection.
	if _, err := s.db.Exec(`PRAGMA foreign_keys = ON`); err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback() // no-op after Commit

	state, err := dumpState(tx)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO undo(state) VALUES (?)`, state); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM redo`); err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		return err
	}
	// Cap the undo stack.
	if _, err := tx.Exec(`DELETE FROM undo WHERE seq NOT IN (SELECT seq FROM undo ORDER BY seq DESC LIMIT ?)`, undoCap); err != nil {
		return err
	}
	return tx.Commit()
}

// NodePatch carries the present fields of a PATCH request. The Set* flags
// distinguish "field absent" from "field explicitly null" (priority/deadline
// are cleared with JSON null).
type NodePatch struct {
	Title           *string
	SetTitle        bool
	Priority        *string // nil = clear to unset
	SetPriority     bool
	Deadline        *string // nil = clear
	SetDeadline     bool
	ManuallyBlocked *bool
	SetBlocked      bool
}

// CreateNode adds a child to parent (nil = root) at index (nil = append) and
// renumbers the sibling set. Returns the new node's id.
func (s *Store) CreateNode(parentID *string, index *int, title string) (string, error) {
	id := newID()
	err := s.mutate(func(tx *sql.Tx) error {
		if parentID != nil {
			ok, err := nodeExists(tx, *parentID)
			if err != nil {
				return err
			}
			if !ok {
				return ErrBadParent
			}
		}
		children, err := childrenOf(tx, parentID)
		if err != nil {
			return err
		}
		pos := len(children)
		if index != nil {
			pos = *index
			if pos < 0 || pos > len(children) {
				return fmt.Errorf("index %d out of range 0..%d", pos, len(children))
			}
		}
		if pos < len(children) {
			// Shift existing siblings right so the new row's ord does not
			// collide with the sibling that currently holds pos.
			if _, err := tx.Exec(`UPDATE nodes SET ord = ord + 1 WHERE parent_id IS ? AND ord >= ?`, parentID, pos); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`INSERT INTO nodes (id, parent_id, title, ord) VALUES (?, ?, ?, ?)`, id, parentID, title, pos); err != nil {
			return err
		}
		return renumber(tx, parentID)
	})
	return id, err
}

// UpdateNode applies only the present fields of patch to the node.
func (s *Store) UpdateNode(id string, patch NodePatch) error {
	return s.mutate(func(tx *sql.Tx) error {
		ok, err := nodeExists(tx, id)
		if err != nil {
			return err
		}
		if !ok {
			return ErrNotFound
		}
		var sets []string
		var args []any
		if patch.SetTitle {
			sets = append(sets, "title = ?")
			args = append(args, *patch.Title)
		}
		if patch.SetPriority {
			sets = append(sets, "priority = ?")
			args = append(args, nullableString(patch.Priority))
		}
		if patch.SetDeadline {
			sets = append(sets, "deadline = ?")
			args = append(args, nullableString(patch.Deadline))
		}
		if patch.SetBlocked {
			sets = append(sets, "manually_blocked = ?")
			args = append(args, boolInt(*patch.ManuallyBlocked))
		}
		if len(sets) == 0 {
			return nil // no-op
		}
		args = append(args, id)
		_, err = tx.Exec(`UPDATE nodes SET `+joinComma(sets)+` WHERE id = ?`, args...)
		return err
	})
}

// CloseNode closes only the node itself (subtree hiding is derived from the
// ancestor rule). When the node has visible open children and confirm is
// false, ErrNeedsConfirm is returned.
func (s *Store) CloseNode(id string, confirm bool) error {
	return s.mutate(func(tx *sql.Tx) error {
		ok, err := nodeExists(tx, id)
		if err != nil {
			return err
		}
		if !ok {
			return ErrNotFound
		}
		if !confirm {
			var openChildren int
			if err := tx.QueryRow(`SELECT COUNT(*) FROM nodes WHERE parent_id IS ? AND closed = 0`, id).Scan(&openChildren); err != nil {
				return err
			}
			if openChildren > 0 {
				return ErrNeedsConfirm
			}
		}
		now := time.Now().UTC().Format(time.RFC3339)
		_, err = tx.Exec(`UPDATE nodes SET closed = 1, closed_at = ? WHERE id = ?`, now, id)
		return err
	})
}

// DeleteNode deletes the node; foreign-key cascade removes the subtree.
// Deletion of a node with descendants requires confirm.
func (s *Store) DeleteNode(id string, confirm bool) error {
	return s.mutate(func(tx *sql.Tx) error {
		ok, err := nodeExists(tx, id)
		if err != nil {
			return err
		}
		if !ok {
			return ErrNotFound
		}
		if !confirm {
			var hasChildren bool
			if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM nodes WHERE parent_id IS ?)`, id).Scan(&hasChildren); err != nil {
				return err
			}
			if hasChildren {
				return ErrNeedsConfirm
			}
		}
		_, err = tx.Exec(`DELETE FROM nodes WHERE id = ?`, id)
		return err
	})
}

// MoveNode reparents the node (subtree intact) to index among newParent's
// children and renumbers the old and new sibling sets.
func (s *Store) MoveNode(id string, newParent *string, index int) error {
	return s.mutate(func(tx *sql.Tx) error {
		var cur Node
		if err := tx.QueryRow(`SELECT `+nodeCols+` FROM nodes WHERE id = ?`, id).Scan(&cur.ID, &cur.ParentID, &cur.Title, &cur.Ord, &cur.Closed, &cur.ClosedAt, &cur.ManuallyBlocked, &cur.Priority, &cur.Deadline); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		if err := checkCycle(tx, id, newParent); err != nil {
			return err
		}

		newSet, err := childrenOf(tx, newParent)
		if err != nil {
			return err
		}

		// Desired order of newParent's children with the moved node inserted.
		order := make([]string, 0, len(newSet)+1)
		for _, c := range newSet {
			if c.ID != id {
				order = append(order, c.ID)
			}
		}
		if index < 0 {
			index = 0
		}
		if index > len(order) {
			index = len(order)
		}
		order = append(order, "")
		copy(order[index+1:], order[index:])
		order[index] = id

		if _, err := tx.Exec(`UPDATE nodes SET parent_id = ?, ord = ? WHERE id = ?`, newParent, index, id); err != nil {
			return err
		}
		for i, oid := range order {
			if oid == id {
				continue // already written
			}
			if _, err := tx.Exec(`UPDATE nodes SET ord = ? WHERE id = ?`, i, oid); err != nil {
				return err
			}
		}
		// Renumber the old set when it differs from the new one.
		if !sameParent(cur.ParentID, newParent) {
			return renumber(tx, cur.ParentID)
		}
		return nil
	})
}

// --- undo / redo -------------------------------------------------------------

// Undo restores the table to the previous state. Returns false when the undo
// stack is empty.
func (s *Store) Undo() (bool, error) { return s.restore("redo", "undo") }

// Redo restores the table to the next state. Returns false when empty.
func (s *Store) Redo() (bool, error) { return s.restore("undo", "redo") }

// restore pops the newest snapshot from popFrom, pushes the current table
// state to pushTo, and replaces the table contents with the popped snapshot.
func (s *Store) restore(pushTo, popFrom string) (bool, error) {
	ctx := context.Background()
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return false, err
	}
	defer conn.Close()
	// FK pragma is a no-op inside a transaction, and it is per-connection
	// state, so toggle it on the reserved connection before BEGIN. Restore
	// deletes all rows and reinserts parents-first; with FK off, a snapshot
	// that happens to be internally inconsistent still restores.
	if _, err := conn.ExecContext(ctx, `PRAGMA foreign_keys = OFF`); err != nil {
		return false, err
	}
	defer conn.ExecContext(ctx, `PRAGMA foreign_keys = ON`)

	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback() // no-op after Commit

	var state string
	if err := tx.QueryRowContext(ctx, `SELECT state FROM `+popFrom+` ORDER BY seq DESC LIMIT 1`).Scan(&state); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	current, err := dumpState(tx)
	if err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO `+pushTo+`(state) VALUES (?)`, current); err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM `+popFrom+` WHERE seq = (SELECT MAX(seq) FROM `+popFrom+`)`); err != nil {
		return false, err
	}
	if err := restoreTable(tx, state); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

// --- helpers -----------------------------------------------------------------

func dumpState(tx *sql.Tx) (string, error) {
	rows, err := tx.Query(`SELECT ` + nodeCols + ` FROM nodes`)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var nodes []Node
	for rows.Next() {
		var n Node
		if err := rows.Scan(&n.ID, &n.ParentID, &n.Title, &n.Ord, &n.Closed, &n.ClosedAt, &n.ManuallyBlocked, &n.Priority, &n.Deadline); err != nil {
			return "", err
		}
		nodes = append(nodes, n)
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	b, err := json.Marshal(nodes)
	return string(b), err
}

// restoreTable replaces all node rows with the snapshot, inserting parents
// before children (repeated passes over the snapshot until it is consumed).
func restoreTable(tx *sql.Tx, state string) error {
	var nodes []Node
	if err := json.Unmarshal([]byte(state), &nodes); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM nodes`); err != nil {
		return err
	}
	inserted := make(map[string]bool, len(nodes))
	for len(nodes) > 0 {
		next := nodes[:0]
		progress := false
		for _, n := range nodes {
			if n.ParentID != nil && !inserted[*n.ParentID] {
				next = append(next, n)
				continue
			}
			if _, err := tx.Exec(`INSERT INTO nodes (id, parent_id, title, ord, closed, closed_at, manually_blocked, priority, deadline) VALUES (?,?,?,?,?,?,?,?,?)`,
				n.ID, n.ParentID, n.Title, n.Ord, n.Closed, n.ClosedAt, n.ManuallyBlocked, n.Priority, n.Deadline); err != nil {
				return err
			}
			inserted[n.ID] = true
			progress = true
		}
		if !progress {
			return fmt.Errorf("snapshot has a missing or cyclic parent")
		}
		nodes = next
	}
	return nil
}

func childrenOf(tx *sql.Tx, parent *string) ([]Node, error) {
	rows, err := tx.Query(`SELECT `+nodeCols+` FROM nodes WHERE parent_id IS ? ORDER BY ord, id`, parent)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var children []Node
	for rows.Next() {
		var n Node
		if err := rows.Scan(&n.ID, &n.ParentID, &n.Title, &n.Ord, &n.Closed, &n.ClosedAt, &n.ManuallyBlocked, &n.Priority, &n.Deadline); err != nil {
			return nil, err
		}
		children = append(children, n)
	}
	return children, rows.Err()
}

// renumber assigns ord = 0..n-1 to the parent's children in current order.
func renumber(tx *sql.Tx, parent *string) error {
	children, err := childrenOf(tx, parent)
	if err != nil {
		return err
	}
	for i, c := range children {
		if c.Ord == i {
			continue
		}
		if _, err := tx.Exec(`UPDATE nodes SET ord = ? WHERE id = ?`, i, c.ID); err != nil {
			return err
		}
	}
	return nil
}

// checkCycle returns ErrCycle when moving id under newParent would place id
// inside its own subtree (or onto itself). A nonexistent newParent yields
// ErrBadParent.
func checkCycle(tx *sql.Tx, id string, newParent *string) error {
	cur := newParent
	for cur != nil {
		if *cur == id {
			return ErrCycle
		}
		var parent *string
		err := tx.QueryRow(`SELECT parent_id FROM nodes WHERE id = ?`, *cur).Scan(&parent)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrBadParent
			}
			return err
		}
		cur = parent
	}
	return nil
}

func nodeExists(tx *sql.Tx, id string) (bool, error) {
	var ok bool
	err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM nodes WHERE id = ?)`, id).Scan(&ok)
	return ok, err
}

func sameParent(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// nullableString returns the value or nil (SQL NULL) — used to bind
// explicitly-cleared optional fields.
func nullableString(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

func joinComma(parts []string) string {
	s := ""
	for i, p := range parts {
		if i > 0 {
			s += ", "
		}
		s += p
	}
	return s
}

func newID() string {
	var b [8]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
