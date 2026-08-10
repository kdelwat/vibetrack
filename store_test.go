package main

import (
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func newTestServer(t *testing.T) (*httptest.Server, *sql.DB) {
	t.Helper()
	db, err := openDB(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("openDB: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	mux := http.NewServeMux()
	registerAPI(mux, db)
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return ts, db
}

func apiBytes(t *testing.T, ts *httptest.Server, method, path, body string) (int, []byte) {
	t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, ts.URL+path, rd)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return resp.StatusCode, b
}

func create(t *testing.T, ts *httptest.Server, parent, title string) string {
	t.Helper()
	parentJSON := "null"
	if parent != "" {
		b, _ := json.Marshal(parent)
		parentJSON = string(b)
	}
	tb, _ := json.Marshal(title)
	code, b := apiBytes(t, ts, "POST", "/api/nodes", `{"parentId":`+parentJSON+`,"title":`+string(tb)+`}`)
	if code != http.StatusCreated {
		t.Fatalf("create %q: %d %s", title, code, b)
	}
	var m struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("decode create: %v", err)
	}
	return m.ID
}

type apiNode struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Ord   int    `json:"ord"`
	Tier  string `json:"tier"`
}

type stateResp struct {
	Nodes []apiNode `json:"nodes"`
	Queue []struct {
		Tier  string `json:"tier"`
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	} `json:"queue"`
}

func getState(t *testing.T, ts *httptest.Server) stateResp {
	t.Helper()
	code, b := apiBytes(t, ts, "GET", "/api/state", "")
	if code != http.StatusOK {
		t.Fatalf("GET /api/state: %d %s", code, b)
	}
	var s stateResp
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatalf("decode state: %v", err)
	}
	return s
}

func nodeIDs(t *testing.T, ts *httptest.Server) []string {
	t.Helper()
	s := getState(t, ts)
	out := make([]string, 0, len(s.Nodes))
	for _, n := range s.Nodes {
		out = append(out, n.ID)
	}
	return out
}

func queueTiers(t *testing.T, ts *httptest.Server) map[string][]string {
	t.Helper()
	s := getState(t, ts)
	m := make(map[string][]string)
	for _, g := range s.Queue {
		for _, it := range g.Items {
			m[g.Tier] = append(m[g.Tier], it.ID)
		}
	}
	return m
}

func TestCloseConfirmFlow(t *testing.T) {
	ts, _ := newTestServer(t)
	a := create(t, ts, "", "A")
	a1 := create(t, ts, a, "A1") // open child

	// Without confirmation: 409 needsConfirm, node stays open.
	code, b := apiBytes(t, ts, "POST", "/api/nodes/"+a+"/close", `{"confirm":false}`)
	if code != http.StatusConflict {
		t.Fatalf("close without confirm: %d %s, want 409", code, b)
	}
	var nc struct {
		NeedsConfirm bool `json:"needsConfirm"`
	}
	if err := json.Unmarshal(b, &nc); err != nil || !nc.NeedsConfirm {
		t.Fatalf("409 body must be {\"needsConfirm\":true}, got %s", b)
	}
	if got := nodeIDs(t, ts); !reflect.DeepEqual(got, []string{a, a1}) {
		t.Fatalf("rejected close must change nothing, got %v", got)
	}

	// With confirmation: 200, node and subtree vanish.
	code, b = apiBytes(t, ts, "POST", "/api/nodes/"+a+"/close", `{"confirm":true}`)
	if code != http.StatusOK {
		t.Fatalf("close with confirm: %d %s", code, b)
	}
	if got := nodeIDs(t, ts); len(got) != 0 {
		t.Fatalf("closed subtree must vanish, got %v", got)
	}
}

func TestDeleteCascade(t *testing.T) {
	ts, _ := newTestServer(t)
	a := create(t, ts, "", "A")
	a1 := create(t, ts, a, "A1")
	create(t, ts, a1, "A1a")

	code, b := apiBytes(t, ts, "DELETE", "/api/nodes/"+a, "")
	if code != http.StatusConflict {
		t.Fatalf("delete without confirm: %d %s, want 409", code, b)
	}
	var nc struct {
		NeedsConfirm bool `json:"needsConfirm"`
	}
	if err := json.Unmarshal(b, &nc); err != nil || !nc.NeedsConfirm {
		t.Fatalf("409 body must be {\"needsConfirm\":true}, got %s", b)
	}

	code, b = apiBytes(t, ts, "DELETE", "/api/nodes/"+a+"?confirm=true", "")
	if code != http.StatusNoContent {
		t.Fatalf("delete with confirm: %d %s", code, b)
	}
	if got := nodeIDs(t, ts); len(got) != 0 {
		t.Fatalf("cascade delete must remove the whole subtree, got %v", got)
	}
}

func TestMoveCycle(t *testing.T) {
	ts, _ := newTestServer(t)
	a := create(t, ts, "", "A")
	a1 := create(t, ts, a, "A1")
	a1a := create(t, ts, a1, "A1a")

	move := func(id, parent string, index int) (int, []byte) {
		pj := "null"
		if parent != "" {
			b, _ := json.Marshal(parent)
			pj = string(b)
		}
		return apiBytes(t, ts, "POST", "/api/nodes/"+id+"/move", `{"parentId":`+pj+`,"index":`+itoa(index)+`}`)
	}

	// Onto itself.
	code, b := move(a, a, 0)
	if code != http.StatusBadRequest || !strings.Contains(string(b), "cycle") {
		t.Fatalf("move onto self: %d %s, want 400 cycle", code, b)
	}
	// Into its own child.
	code, b = move(a, a1, 0)
	if code != http.StatusBadRequest || !strings.Contains(string(b), "cycle") {
		t.Fatalf("move into own child: %d %s, want 400 cycle", code, b)
	}
	// Into its own grandchild.
	code, b = move(a, a1a, 0)
	if code != http.StatusBadRequest || !strings.Contains(string(b), "cycle") {
		t.Fatalf("move into own grandchild: %d %s, want 400 cycle", code, b)
	}
	// Sanity: moving a child out to the root succeeds.
	code, b = move(a1, "", 0)
	if code != http.StatusNoContent {
		t.Fatalf("valid move: %d %s", code, b)
	}
	got := nodeIDs(t, ts)
	if !reflect.DeepEqual(got, []string{a1, a, a1a}) {
		t.Fatalf("after move: %v, want [a1 a a1a]", got)
	}
}

func TestMoveReparentReclassifies(t *testing.T) {
	ts, _ := newTestServer(t)
	a := create(t, ts, "", "A")
	code, b := apiBytes(t, ts, "PATCH", "/api/nodes/"+a, `{"priority":"high"}`)
	if code != http.StatusNoContent {
		t.Fatalf("patch priority: %d %s", code, b)
	}
	bb := create(t, ts, "", "B")
	b1 := create(t, ts, bb, "B1")

	code, b = apiBytes(t, ts, "POST", "/api/nodes/"+bb+"/move", `{"parentId":`+jsonStr(a)+`,"index":0}`)
	if code != http.StatusNoContent {
		t.Fatalf("move B under A: %d %s", code, b)
	}

	s := getState(t, ts)
	tier := map[string]string{}
	for _, n := range s.Nodes {
		tier[n.ID] = n.Tier
	}
	if tier[bb] != "high" || tier[b1] != "high" {
		t.Fatalf("moved subtree tiers = %v/%v, want high/high (inherited)", tier[bb], tier[b1])
	}
	q := queueTiers(t, ts)
	// B has an open child so only B1 is actionable, under High.
	if !reflect.DeepEqual(q["high"], []string{b1}) {
		t.Fatalf("queue high = %v, want [b1]", q["high"])
	}
}

func TestCreateAtIndexRenumbers(t *testing.T) {
	ts, _ := newTestServer(t)
	a := create(t, ts, "", "A")
	b := create(t, ts, "", "B")
	c := createAt(t, ts, "", 0, "C")

	s := getState(t, ts)
	ord := map[string]int{}
	for _, n := range s.Nodes {
		ord[n.ID] = n.Ord
	}
	want := map[string]int{c: 0, a: 1, b: 2}
	if !reflect.DeepEqual(ord, want) {
		t.Fatalf("ords = %v, want %v", ord, want)
	}
}

func TestUndoRedoRoundTrip(t *testing.T) {
	ts, db := newTestServer(t)
	a := create(t, ts, "", "A")
	a1 := create(t, ts, a, "A1")

	// close A1 (leaf, no confirm needed), then delete it.
	code, b := apiBytes(t, ts, "POST", "/api/nodes/"+a1+"/close", `{"confirm":false}`)
	if code != http.StatusOK {
		t.Fatalf("close leaf: %d %s", code, b)
	}
	code, b = apiBytes(t, ts, "DELETE", "/api/nodes/"+a1, "")
	if code != http.StatusNoContent {
		t.Fatalf("delete leaf: %d %s", code, b)
	}

	undo := func() bool {
		t.Helper()
		code, b := apiBytes(t, ts, "POST", "/api/undo", "")
		if code != http.StatusOK {
			t.Fatalf("undo: %d %s", code, b)
		}
		var m struct {
			Changed bool `json:"changed"`
		}
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatalf("decode undo: %v", err)
		}
		return m.Changed
	}
	redo := func() bool {
		t.Helper()
		code, b := apiBytes(t, ts, "POST", "/api/redo", "")
		if code != http.StatusOK {
			t.Fatalf("redo: %d %s", code, b)
		}
		var m struct {
			Changed bool `json:"changed"`
		}
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatalf("decode redo: %v", err)
		}
		return m.Changed
	}
	closedState := func(id string) (int, bool) {
		var c int
		var at sql.NullString
		if err := db.QueryRow(`SELECT closed, closed_at FROM nodes WHERE id = ?`, id).Scan(&c, &at); err != nil {
			t.Fatalf("peek %s: %v", id, err)
		}
		return c, at.Valid
	}

	// Undo 1: A1 restored, still closed (hidden from state).
	if !undo() {
		t.Fatalf("undo 1 must change state")
	}
	if got := nodeIDs(t, ts); !reflect.DeepEqual(got, []string{a}) {
		t.Fatalf("after undo 1: %v, want [A] (A1 hidden)", got)
	}
	if c, at := closedState(a1); c != 1 || !at {
		t.Fatalf("A1 must be closed with timestamp after undo 1, closed=%d closedAt=%v", c, at)
	}
	// Undo 2: A1 open again.
	if !undo() {
		t.Fatalf("undo 2 must change state")
	}
	if got := nodeIDs(t, ts); !reflect.DeepEqual(got, []string{a, a1}) {
		t.Fatalf("after undo 2: %v, want [A A1]", got)
	}
	if c, _ := closedState(a1); c != 0 {
		t.Fatalf("A1 must be open after undo 2, closed=%d", c)
	}
	// Undo 3: create of A1 undone.
	if !undo() {
		t.Fatalf("undo 3 must change state")
	}
	if got := nodeIDs(t, ts); !reflect.DeepEqual(got, []string{a}) {
		t.Fatalf("after undo 3: %v, want [A]", got)
	}
	// Undo 4: create of A undone.
	if !undo() {
		t.Fatalf("undo 4 must change state")
	}
	if got := nodeIDs(t, ts); len(got) != 0 {
		t.Fatalf("after undo 4: %v, want []", got)
	}
	// Undo 5: stack empty.
	if undo() {
		t.Fatalf("undo 5 must report changed=false")
	}

	// Redo back through the whole chain. The redo stack is
	// [{A},{A,A1closed},{A,A1open},{A}] — the delete left A in the table, so
	// the four redo states are A, A+A1, A (A1 closed), A again.
	for i, want := range [][]string{{a}, {a, a1}, {a}, {a}} {
		if !redo() {
			t.Fatalf("redo %d must change state", i+1)
		}
		got := nodeIDs(t, ts)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("after redo %d: %v, want %v", i+1, got, want)
		}
		// After redo 3, A1 is closed again (hidden). Peek inside the loop —
		// the next redo removes it from the visible table for good.
		if i == 2 {
			if c, at := closedState(a1); c != 1 || !at {
				t.Fatalf("A1 must be closed after redo 3, closed=%d closedAt=%v", c, at)
			}
		}
	}
	// Redo 5: stack empty.
	if redo() {
		t.Fatalf("redo 5 must report changed=false")
	}
}

func TestMutationClearsRedo(t *testing.T) {
	ts, _ := newTestServer(t)
	create(t, ts, "", "A")
	code, _ := apiBytes(t, ts, "POST", "/api/undo", "")
	if code != http.StatusOK {
		t.Fatalf("undo: %d", code)
	}
	create(t, ts, "", "B") // fresh mutation must clear redo
	code, b := apiBytes(t, ts, "POST", "/api/redo", "")
	if code != http.StatusOK {
		t.Fatalf("redo: %d", code)
	}
	var m struct {
		Changed bool `json:"changed"`
	}
	if err := json.Unmarshal(b, &m); err != nil || m.Changed {
		t.Fatalf("redo after new mutation must be changed=false, got %s", b)
	}
}

func TestPatchClearsDeadlineAndPriority(t *testing.T) {
	ts, _ := newTestServer(t)
	a := create(t, ts, "", "A")
	code, b := apiBytes(t, ts, "PATCH", "/api/nodes/"+a, `{"priority":"high","deadline":"2026-08-12"}`)
	if code != http.StatusNoContent {
		t.Fatalf("patch: %d %s", code, b)
	}
	code, b = apiBytes(t, ts, "PATCH", "/api/nodes/"+a, `{"priority":null,"deadline":null}`)
	if code != http.StatusNoContent {
		t.Fatalf("clear patch: %d %s", code, b)
	}
	s := getState(t, ts)
	for _, n := range s.Nodes {
		if n.ID == a && n.Tier != "medium" {
			t.Fatalf("cleared node tier = %q, want medium", n.Tier)
		}
	}
}

func jsonStr(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func createAt(t *testing.T, ts *httptest.Server, parent string, index int, title string) string {
	t.Helper()
	parentJSON := "null"
	if parent != "" {
		parentJSON = jsonStr(parent)
	}
	tb, _ := json.Marshal(title)
	code, b := apiBytes(t, ts, "POST", "/api/nodes", `{"parentId":`+parentJSON+`,"index":`+itoa(index)+`,"title":`+string(tb)+`}`)
	if code != http.StatusCreated {
		t.Fatalf("createAt: %d %s", code, b)
	}
	var m struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("decode createAt: %v", err)
	}
	return m.ID
}

func itoa(i int) string {
	if i < 0 {
		return "-" + itoa(-i)
	}
	if i == 0 {
		return "0"
	}
	digits := ""
	for i > 0 {
		digits = string(rune('0'+i%10)) + digits
		i /= 10
	}
	return digits
}
