package main

import (
	"reflect"
	"testing"
	"time"
)

// Fixed "today" so deadline math is deterministic.
func today() time.Time { return time.Date(2026, 8, 11, 12, 0, 0, 0, time.UTC) }

func n(id string, parent *string, ord int, opts ...func(*Node)) Node {
	nn := Node{ID: id, ParentID: parent, Ord: ord}
	for _, o := range opts {
		o(&nn)
	}
	return nn
}

func sp(s string) *string { return &s }

func prio(p string) func(*Node) { return func(x *Node) { x.Priority = &p } }
func dl(d string) func(*Node)   { return func(x *Node) { x.Deadline = &d } }
func block(x *Node)             { x.ManuallyBlocked = true }
func closed(x *Node)            { x.Closed = true }

func deriveView(t *testing.T, nodes []Node) ([]ViewNode, []TierGroup) {
	t.Helper()
	view, queue := derive(nodes, today())
	return view, queue
}

func viewByID(view []ViewNode) map[string]ViewNode {
	m := make(map[string]ViewNode, len(view))
	for _, v := range view {
		m[v.ID] = v
	}
	return m
}

func queueIDs(q []TierGroup) map[string][]string {
	m := make(map[string][]string)
	for _, g := range q {
		for _, it := range g.Items {
			m[g.Tier] = append(m[g.Tier], it.ID)
		}
	}
	return m
}

func queueTierOrder(q []TierGroup) []string {
	var out []string
	for _, g := range q {
		out = append(out, g.Tier)
	}
	return out
}

func ids(view []ViewNode) []string {
	out := make([]string, 0, len(view))
	for _, v := range view {
		out = append(out, v.ID)
	}
	return out
}

// topShown mirrors the client's top-5 walk: sum group sizes in order, stop at
// the first sum >= limit (the group that crosses the cut is fully included).
func topShown(q []TierGroup, limit int) int {
	total := 0
	for _, g := range q {
		total += len(g.Items)
		if total >= limit {
			break
		}
	}
	return total
}

// Acceptance criterion 1: a High parent with open children pushes its open
// grandchildren into the queue under High.
func TestCriterion1HighParentPullsSubtree(t *testing.T) {
	view, queue := deriveView(t, []Node{
		n("P", nil, 0, prio("high")),
		n("C", sp("P"), 0),
		n("G", sp("C"), 0),
	})
	m := viewByID(view)
	if m["G"].Tier != tierHigh {
		t.Fatalf("grandchild tier = %q, want high", m["G"].Tier)
	}
	if m["C"].Tier != tierHigh {
		t.Fatalf("child tier = %q, want high (inherited)", m["C"].Tier)
	}
	if m["P"].Actionable || m["C"].Actionable {
		t.Fatalf("parent with open children must not be actionable")
	}
	if !m["G"].Actionable {
		t.Fatalf("leaf grandchild must be actionable")
	}
	got := queueIDs(queue)
	want := map[string][]string{tierHigh: {"G"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("queue = %v, want %v", got, want)
	}
}

// Acceptance criterion 2: a pinned High sorts before an overdue Boosted node.
func TestCriterion2HighBeatsOverdue(t *testing.T) {
	_, queue := deriveView(t, []Node{
		n("ov", nil, 0, dl("2026-08-09")), // overdue by 2 days
		n("pin", nil, 1, prio("high")),
	})
	want := []string{tierHigh, tierBoosted}
	if got := queueTierOrder(queue); !reflect.DeepEqual(got, want) {
		t.Fatalf("tier order = %v, want %v", got, want)
	}
	if got := queueIDs(queue); got[tierHigh][0] != "pin" || got[tierBoosted][0] != "ov" {
		t.Fatalf("queue membership = %v", got)
	}
}

// Acceptance criterion 3: a chore (Low) with a deadline tomorrow is Boosted.
func TestCriterion3DatedChoreIsBoosted(t *testing.T) {
	view, queue := deriveView(t, []Node{
		n("L", nil, 0, prio("low"), dl("2026-08-12")),
	})
	if view[0].Tier != tierBoosted {
		t.Fatalf("tier = %q, want boosted", view[0].Tier)
	}
	got := queueIDs(queue)
	if _, ok := got[tierLow]; ok {
		t.Fatalf("chore with near deadline must not appear under low: %v", got)
	}
	if !reflect.DeepEqual(got[tierBoosted], []string{"L"}) {
		t.Fatalf("boosted membership = %v, want [L]", got[tierBoosted])
	}
	// Boosted queue items carry their deadline for the chip.
	for _, g := range queue {
		for _, it := range g.Items {
			if it.ID == "L" && (it.Deadline == nil || *it.Deadline != "2026-08-12") {
				t.Fatalf("queue item L deadline = %v, want 2026-08-12", it.Deadline)
			}
		}
	}
}

// Acceptance criterion 4: a blocked node and every descendant stay out of the
// queue regardless of priority.
func TestCriterion4BlockedSubtreeExcluded(t *testing.T) {
	view, queue := deriveView(t, []Node{
		n("B", nil, 0, block),
		n("H", sp("B"), 0, prio("high")),
		n("G", sp("H"), 0),
		n("L", sp("B"), 1, prio("low")),
	})
	if len(queue) != 0 {
		t.Fatalf("queue must be empty for a blocked subtree, got %v", queue)
	}
	m := viewByID(view)
	for _, id := range []string{"B", "H", "G", "L"} {
		if !m[id].Blocked {
			t.Fatalf("%s should be blocked", id)
		}
		if m[id].Actionable {
			t.Fatalf("%s must not be actionable while blocked", id)
		}
	}
	// Blocked nodes are visible (dimmed), not hidden. BFS order: B, then its
	// children H (ord 0) and L (ord 1), then H's child G.
	if got := ids(view); !reflect.DeepEqual(got, []string{"B", "H", "L", "G"}) {
		t.Fatalf("visible nodes = %v", got)
	}
}

// Acceptance criterion 5: a Low parent pulls its children (no explicit
// priority) into Low, in tree order.
func TestCriterion5LowParentPullsChildren(t *testing.T) {
	_, queue := deriveView(t, []Node{
		n("P", nil, 0, prio("low")),
		n("C1", sp("P"), 0),
		n("C2", sp("P"), 1),
	})
	got := queueIDs(queue)
	want := map[string][]string{tierLow: {"C1", "C2"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("queue = %v, want %v", got, want)
	}
}

// Acceptance criterion 6a: same-tier siblings appear in tree order.
func TestCriterion6aSiblingOrderMatchesTree(t *testing.T) {
	_, queue := deriveView(t, []Node{
		n("A", nil, 1),
		n("B", nil, 0),
	})
	got := queueIDs(queue)
	if !reflect.DeepEqual(got[tierMedium], []string{"B", "A"}) {
		t.Fatalf("medium order = %v, want [B A] (tree order by ord)", got[tierMedium])
	}
}

// Acceptance criterion 6b: Boosted sibling groups sort by earliest deadline,
// overdue first, with tree order kept inside each group.
func TestCriterion6bBoostedGroupsByDeadline(t *testing.T) {
	_, queue := deriveView(t, []Node{
		n("P1", nil, 0),
		n("A1", sp("P1"), 0, dl("2026-08-12")), // tomorrow
		n("A2", sp("P1"), 1, dl("2026-08-10")), // overdue 1 day
		n("P2", nil, 1),
		n("B1", sp("P2"), 0, dl("2026-08-09")), // overdue 2 days
	})
	got := queueIDs(queue)
	// Group P2 (earliest 08-09) before group P1 (earliest 08-10); inside P1
	// tree order is A1 (ord 0) then A2 (ord 1) — BFS order, deadlines ignored.
	want := []string{"B1", "A1", "A2"}
	if !reflect.DeepEqual(got[tierBoosted], want) {
		t.Fatalf("boosted order = %v, want %v", got[tierBoosted], want)
	}
}

// Acceptance criterion 7: 7 actionable items across tiers; the top-5 walk
// extends to complete the group that crosses the cut.
func TestCriterion7TopFiveWithGroupExtension(t *testing.T) {
	_, queue := deriveView(t, []Node{
		n("H1", nil, 0, prio("high")),
		n("D1", nil, 1, dl("2026-08-12")),
		n("D2", nil, 2, dl("2026-08-12")),
		n("M1", nil, 3),
		n("M2", nil, 4),
		n("M3", nil, 5),
		n("L1", nil, 6, prio("low")),
	})
	got := queueIDs(queue)
	want := map[string][]string{
		tierHigh:    {"H1"},
		tierBoosted: {"D1", "D2"},
		tierMedium:  {"M1", "M2", "M3"},
		tierLow:     {"L1"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("queue = %v, want %v", got, want)
	}
	if !reflect.DeepEqual(queueTierOrder(queue), []string{tierHigh, tierBoosted, tierMedium, tierLow}) {
		t.Fatalf("tier order = %v", queueTierOrder(queue))
	}
	// Walk: high(1) + boosted(2) + medium(3) = 6 >= 5, so 6 items shown
	// (the whole medium group rides along).
	if shown := topShown(queue, 5); shown != 6 {
		t.Fatalf("top-5 walk shows %d items, want 6", shown)
	}
}

// Acceptance criterion 8: a deadline more than 3 days out changes nothing.
func TestCriterion8DistantDeadlineInert(t *testing.T) {
	view, queue := deriveView(t, []Node{
		n("M", nil, 0, dl("2026-08-15")), // +4 days
		n("L", nil, 1, prio("low"), dl("2026-08-15")),
	})
	m := viewByID(view)
	if m["M"].Tier != tierMedium {
		t.Fatalf("M tier = %q, want medium", m["M"].Tier)
	}
	if m["L"].Tier != tierLow {
		t.Fatalf("L tier = %q, want low", m["L"].Tier)
	}
	got := queueIDs(queue)
	if !reflect.DeepEqual(got[tierMedium], []string{"M"}) || !reflect.DeepEqual(got[tierLow], []string{"L"}) {
		t.Fatalf("queue = %v", got)
	}
}

// Edge: boost does not override an explicit High pin.
func TestExplicitHighBeatsDeadlineBoost(t *testing.T) {
	view, queue := deriveView(t, []Node{
		n("P", nil, 0, prio("high"), dl("2026-08-12")), // due tomorrow but pinned
	})
	if view[0].Tier != tierHigh {
		t.Fatalf("tier = %q, want high", view[0].Tier)
	}
	got := queueIDs(queue)
	if _, ok := got[tierBoosted]; ok {
		t.Fatalf("pinned node must not appear under boosted: %v", got)
	}
}

// Edge: an inherited High is overridden by the node's own deadline boost.
func TestBoostOverridesInheritedHigh(t *testing.T) {
	view, _ := deriveView(t, []Node{
		n("P", nil, 0, prio("high")),
		n("C", sp("P"), 0, dl("2026-08-12")), // no explicit priority
	})
	m := viewByID(view)
	if m["C"].Tier != tierBoosted {
		t.Fatalf("C tier = %q, want boosted", m["C"].Tier)
	}
}

// Spec §10: a parent becomes actionable only once its last child closes.
func TestParentActionableOnlyAfterLastChildCloses(t *testing.T) {
	view, queue := deriveView(t, []Node{
		n("P", nil, 0),
		n("C1", sp("P"), 0),
		n("C2", sp("P"), 1, closed),
	})
	m := viewByID(view)
	if m["P"].Actionable {
		t.Fatalf("P must not be actionable with an open child")
	}
	got := queueIDs(queue)
	if !reflect.DeepEqual(got[tierMedium], []string{"C1"}) {
		t.Fatalf("queue = %v, want only C1", got)
	}
	// Close the last open child.
	view2, queue2 := deriveView(t, []Node{
		n("P", nil, 0),
		n("C1", sp("P"), 0, closed),
		n("C2", sp("P"), 1, closed),
	})
	m2 := viewByID(view2)
	if !m2["P"].Actionable {
		t.Fatalf("P must be actionable once all children close")
	}
	if got := queueIDs(queue2); !reflect.DeepEqual(got[tierMedium], []string{"P"}) {
		t.Fatalf("queue = %v, want only P", got)
	}
}

// Spec §10: a closed node hides its whole subtree, and a deadline on a closed
// node is ignored (it contributes nothing to ancestors).
func TestClosedNodeHidesSubtreeAndDeadline(t *testing.T) {
	view, queue := deriveView(t, []Node{
		n("P", nil, 0),
		n("C", sp("P"), 0, closed, dl("2026-08-09")), // overdue but closed
		n("G", sp("C"), 0, prio("high")),
	})
	if got := ids(view); !reflect.DeepEqual(got, []string{"P"}) {
		t.Fatalf("visible nodes = %v, want only P", got)
	}
	m := viewByID(view)
	if m["P"].EffectiveDeadline != nil {
		t.Fatalf("P effective deadline = %v, want nil (closed descendant ignored)", *m["P"].EffectiveDeadline)
	}
	if m["P"].SubtreeTier != tierMedium || m["P"].SubtreeBlocked {
		t.Fatalf("P subtree tier/blocked = %s/%v, want medium/false", m["P"].SubtreeTier, m["P"].SubtreeBlocked)
	}
	if got := queueIDs(queue); !reflect.DeepEqual(got, map[string][]string{tierMedium: {"P"}}) {
		t.Fatalf("queue = %v, want only P (its children are all closed)", queue)
	}
}

// Heat chip data: effectiveDeadline and subtreeTier come from visible
// descendants; subtreeBlocked reflects a manually blocked descendant.
func TestCollapsedParentHeatChip(t *testing.T) {
	view, _ := deriveView(t, []Node{
		n("P", nil, 0),
		n("C", sp("P"), 0, dl("2026-08-13")), // due in 2 days
		n("H", sp("C"), 0, prio("high")),
		n("S", sp("P"), 1),
		n("B", sp("S"), 0, block),
	})
	m := viewByID(view)
	if m["P"].EffectiveDeadline == nil || *m["P"].EffectiveDeadline != "2026-08-13" {
		t.Fatalf("P effective deadline = %v, want 2026-08-13", m["P"].EffectiveDeadline)
	}
	if m["P"].SubtreeTier != tierHigh {
		t.Fatalf("P subtree tier = %q, want high", m["P"].SubtreeTier)
	}
	if !m["P"].SubtreeBlocked {
		t.Fatalf("P subtree must be flagged blocked (blocked descendant)")
	}
	// The blocked leaf's branch: S itself is not dimmed (only blocked nodes
	// dim), but its subtree carries the blocked indicator.
	if m["S"].Blocked {
		t.Fatalf("S should not itself be blocked")
	}
	if !m["S"].SubtreeBlocked {
		t.Fatalf("S subtree must be flagged blocked")
	}
}
