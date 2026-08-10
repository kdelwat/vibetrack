package main

import (
	"sort"
	"time"
)

// Effective tiers, strongest to weakest.
const (
	tierHigh    = "high"
	tierBoosted = "boosted"
	tierMedium  = "medium"
	tierLow     = "low"
	tierNone    = "none"
)

var tierRank = map[string]int{tierHigh: 4, tierBoosted: 3, tierMedium: 2, tierLow: 1}

var rankTier = map[int]string{4: tierHigh, 3: tierBoosted, 2: tierMedium, 1: tierLow}

// ViewNode is the client-facing shape of one visible node. Closed nodes and
// their subtrees are excluded entirely.
type ViewNode struct {
	ID                string  `json:"id"`
	ParentID          *string `json:"parentId"`
	Title             string  `json:"title"`
	Ord               int     `json:"ord"`
	Depth             int     `json:"depth"`
	OpenChildren      int     `json:"openChildren"`
	Blocked           bool    `json:"blocked"`
	ManuallyBlocked   bool    `json:"manuallyBlocked"`
	SubtreeBlocked    bool    `json:"subtreeBlocked"`
	Actionable        bool    `json:"actionable"`
	Tier              string  `json:"tier"`
	Priority          *string `json:"priority"`
	Deadline          *string `json:"deadline"`
	EffectiveDeadline *string `json:"effectiveDeadline"`
	SubtreeTier       string  `json:"subtreeTier"`
}

// QueueItem is one actionable node shown in the do-next queue. Deadline is
// the effective deadline (used for chips); for actionable nodes this equals
// the node's own deadline because actionable nodes have no visible children.
type QueueItem struct {
	ID       string  `json:"id"`
	Title    string  `json:"title"`
	Deadline *string `json:"deadline"`
}

// TierGroup is one tier section of the queue, in display order.
type TierGroup struct {
	Tier  string      `json:"tier"`
	Items []QueueItem `json:"items"`
}

// derive computes the full derived state from the persisted tree. Pure — no
// I/O — so the acceptance criteria are unit-testable. today is the local
// calendar date used for deadline boosting.
func derive(nodes []Node, today time.Time) ([]ViewNode, []TierGroup) {
	children := map[string][]Node{} // "" = roots
	for _, n := range nodes {
		if n.ParentID == nil {
			children[""] = append(children[""], n)
		} else {
			children[*n.ParentID] = append(children[*n.ParentID], n)
		}
	}
	for _, sibs := range children {
		sort.Slice(sibs, func(i, j int) bool {
			if sibs[i].Ord != sibs[j].Ord {
				return sibs[i].Ord < sibs[j].Ord
			}
			return sibs[i].ID < sibs[j].ID
		})
	}

	cutoff := today.AddDate(0, 0, 3).Format("2006-01-02")

	type walk struct {
		n        Node
		depth    int
		prio     *string // nearest explicit priority (self or ancestor)
		ancBlock bool    // any visible ancestor manually blocked
	}

	// BFS over visible nodes (roots by ord, children by ord). Closed nodes
	// are pruned: they and their whole subtrees are hidden.
	var order []walk
	seen := make(map[string]bool, len(nodes))
	q := make([]walk, 0, len(nodes))
	for _, r := range children[""] {
		q = append(q, walk{r, 0, r.Priority, false})
	}
	for len(q) > 0 {
		w := q[0]
		q = q[1:]
		if w.n.Closed {
			continue
		}
		seen[w.n.ID] = true
		order = append(order, w)
		for _, c := range children[w.n.ID] {
			if c.Closed {
				continue
			}
			prio := c.Priority
			if prio == nil {
				prio = w.prio
			}
			q = append(q, walk{c, w.depth + 1, prio, w.ancBlock || w.n.ManuallyBlocked})
		}
	}

	view := make([]ViewNode, len(order))
	for i, w := range order {
		openChildren := 0
		for _, c := range children[w.n.ID] {
			if !c.Closed {
				openChildren++
			}
		}
		blocked := w.ancBlock || w.n.ManuallyBlocked
		view[i] = ViewNode{
			ID:              w.n.ID,
			ParentID:        w.n.ParentID,
			Title:           w.n.Title,
			Ord:             w.n.Ord,
			Depth:           w.depth,
			OpenChildren:    openChildren,
			Blocked:         blocked,
			ManuallyBlocked: w.n.ManuallyBlocked,
			Actionable:      !blocked && openChildren == 0,
			Tier:            tierOf(w.n, w.prio, cutoff),
			Priority:        w.n.Priority,
			Deadline:        w.n.Deadline,
		}
	}

	// Reverse BFS pass: children precede parents in BFS, so aggregates over
	// visible descendants are known when each node is visited.
	effDead := make(map[string]*string, len(order))
	subTier := make(map[string]int, len(order))
	subBlock := make(map[string]bool, len(order))
	for i := len(order) - 1; i >= 0; i-- {
		n := order[i].n
		ed := n.Deadline
		st := tierRank[view[i].Tier]
		sb := view[i].Blocked
		for _, c := range children[n.ID] {
			if !seen[c.ID] {
				continue // closed child: hidden, contributes nothing
			}
			ed = earlier(ed, effDead[c.ID])
			if subTier[c.ID] > st {
				st = subTier[c.ID]
			}
			sb = sb || subBlock[c.ID]
		}
		effDead[n.ID] = ed
		subTier[n.ID] = st
		subBlock[n.ID] = sb
		view[i].EffectiveDeadline = ed
		view[i].SubtreeBlocked = sb
		if name, ok := rankTier[st]; ok {
			view[i].SubtreeTier = name
		} else {
			view[i].SubtreeTier = tierNone
		}
	}

	// Queue: actionable nodes, grouped by tier, BFS order within a tier.
	byTier := map[string][]queueItem{}
	for i, w := range order {
		if !view[i].Actionable {
			continue
		}
		byTier[view[i].Tier] = append(byTier[view[i].Tier], queueItem{
			id:       w.n.ID,
			parentID: w.n.ParentID,
			deadline: effDead[w.n.ID],
			title:    w.n.Title,
		})
	}
	var queue []TierGroup
	for _, t := range []string{tierHigh, tierBoosted, tierMedium, tierLow} {
		items, ok := byTier[t]
		if !ok {
			continue
		}
		if t == tierBoosted {
			items = sortBoostedGroups(items)
		}
		g := TierGroup{Tier: t, Items: make([]QueueItem, 0, len(items))}
		for _, it := range items {
			g.Items = append(g.Items, QueueItem{ID: it.id, Title: it.title, Deadline: it.deadline})
		}
		queue = append(queue, g)
	}
	return view, queue
}

// tierOf implements the four-tier evaluation in the plan's exact order:
// explicit High beats everything; an own deadline within 3 days (inclusive,
// so overdue too) boosts to Boosted; then the nearest explicit priority from
// self upward; else Medium.
func tierOf(n Node, inherited *string, cutoff string) string {
	if n.Priority != nil && *n.Priority == "high" {
		return tierHigh
	}
	if n.Deadline != nil && *n.Deadline <= cutoff {
		return tierBoosted
	}
	if inherited != nil {
		if *inherited == "high" {
			return tierHigh
		}
		return tierLow
	}
	return tierMedium
}

type queueItem struct {
	id       string
	parentID *string
	deadline *string
	title    string
}

// sortBoostedGroups keeps sibling groups (nodes sharing a parent; roots share
// nil) together, sorts the groups by their earliest deadline ascending
// (overdue first, then soonest), and preserves BFS order inside each group.
func sortBoostedGroups(items []queueItem) []queueItem {
	const rootKey = "\x00"
	groups := map[string][]queueItem{}
	var keys []string
	for _, it := range items {
		k := rootKey
		if it.parentID != nil {
			k = *it.parentID
		}
		if _, ok := groups[k]; !ok {
			keys = append(keys, k)
		}
		groups[k] = append(groups[k], it)
	}
	sort.SliceStable(keys, func(i, j int) bool {
		return minDeadline(groups[keys[i]]) < minDeadline(groups[keys[j]])
	})
	out := make([]queueItem, 0, len(items))
	for _, k := range keys {
		out = append(out, groups[k]...)
	}
	return out
}

// minDeadline returns the earliest deadline among the items ("" if none have
// one). Boosted items always carry a deadline, so this is well-defined there.
func minDeadline(items []queueItem) string {
	m := ""
	for _, it := range items {
		if it.deadline == nil {
			continue
		}
		if m == "" || *it.deadline < m {
			m = *it.deadline
		}
	}
	return m
}

// earlier returns the earlier of two ISO dates (nil-safe).
func earlier(a, b *string) *string {
	if a == nil {
		return b
	}
	if b == nil {
		return a
	}
	if *b < *a {
		return b
	}
	return a
}
