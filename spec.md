# Task Tracker — Requirements Specification (v0.1)

## 1. Overview

A single-user task tracker built around an infinite tree. Any node is a task; any task can have subtasks, recursively. The tree is the source of truth and is never automatically reordered. A "smart prioritisation" layer surfaces what is actionable: a do-next queue plus visual highlighting on the tree itself.

## 2. Goals

- Infinite tree of tasks; create subtasks at any depth.
- Dependencies encoded by structure: a parent is complete only when its children are complete.
- Manual prioritisation (High / Medium / Low) plus deadline-based boosting.
- Blocked tasks and their subtrees are excluded from "do next" and dimmed in the tree.
- A global "do next" queue of actionable items, grouped by priority, chores at the tail.
- Chores need no special treatment: Low priority naturally sinks them to the end.

## 3. Non-goals (v1)

- Multi-user / collaboration / sharing.
- Calendar sync, notifications, reminders, recurring tasks, import/export.
- Effort estimates, time-boxed batching ("give me 15 minutes of work"), tags, search, filtered views.
- Any "recently closed" view — closed nodes simply disappear.
- Platform specifics (deferred; the spec is platform-agnostic).

## 4. Core model

**Node** — every item in the tree is a node. There are no special node types (no projects vs tasks). Fields:

| Field | Notes |
|---|---|
| id | Unique. |
| parentId | null for roots. A tree may have multiple roots. |
| title | Free text. |
| order | Explicit order among siblings (user-controlled). |
| closed | Boolean, with a closed-at timestamp. |
| manuallyBlocked | Boolean. |
| manualPriority | One of high / low / unset. Unset is the default (Medium) and is never shown. |
| deadline | Date only, no time. Optional. |

**Derived state** (computed, never stored):
- effectivePriority (High / Boosted / Medium / Low)
- effectiveDeadline (earliest in subtree)
- blocked (self or any descendant manually blocked)
- actionable (open, not blocked, all children closed)

**Dependency rule.** A parent is complete only when all its children are closed. Sibling nodes never depend on each other.

## 5. Core interactions

- **Add child** to any node; **add sibling** beside any node.
- **Rename** inline.
- **Expand / collapse** any subtree. Collapsed parents show an aggregate heat chip (see §7).
- **Close** a node:
  - Allowed if the node has no open children.
  - If open children exist, closing requires confirmation and cascades: the node and its entire subtree close together.
- **Move / reparent** any node to any other position in the tree. The subtree moves intact. Derived priority re-evaluates against the new parent.
- **Delete** a node (cascade with confirmation on subtrees).
- **Block / unblock** any node via a toggle.
- **Set priority** High / Medium / Low. Medium is the default and is not displayed in the UI — the control only surfaces when a non-medium value is set.
- **Set / clear deadline** via a date picker. No time component.

## 6. Priority system

There are exactly four effective tiers, in order:

| Tier | Source |
|---|---|
| 1. High | Manual pin. |
| 2. Boosted | Deadline overdue, or within the next 3 days (inclusive of today). Overdue sorts first, then soonest deadline. |
| 3. Medium | Default. No deadline, or deadline more than 3 days out. |
| 4. Low | Manual chore setting. |

**Inheritance.**
- A node with no explicit priority inherits the nearest ancestor's explicit priority (High or Low). If none, it is Medium.
- An explicit setting always overrides inheritance.
- A High parent pulls its entire subtree to High. A Low parent pulls its subtree to Low (a chore bin). This means a P1 buried deep in a subtree raises the whole branch.

**Deadline boost.**
- A deadline within 3 days (or overdue) raises the node to Boosted — regardless of inherited tier — unless it is explicitly High.
- Edge case: a Low (chore) item with a deadline within 3 days is boosted above Medium. A dated chore stops being a chore.
- Deadlines more than 3 days out have no effect on priority.
- A parent's effective deadline is the earliest deadline anywhere in its subtree; this drives the chip on collapsed parents.

**Blocked.**
- A manually blocked node blocks its entire subtree.
- Blocked nodes are excluded from the do-next queue, and the subtree is dimmed in the tree.
- Nothing overrides a block — not even High.

## 7. Do-next queue

- One global queue, shown in a side panel.
- **Actionable** = open, not blocked, and all children closed (a node with no children is trivially actionable).
- Queue is grouped by tier: High → Boosted → Medium → Low.
- **Within a tier, subtrees are kept together.** Ordering within a tier is by tree position (breadth-first through the tier's actionable nodes), except within Boosted, where sibling groups sort by earliest deadline, overdue first.
- High beats Boosted beats Medium beats Low. A pinned High outranks anything overdue.
- Default shows the top 5 items. If the cut lands mid-group, it extends to include the whole group.
- The Low section is the tail of the queue: this is the automatic chore batch / "spare capacity" section. Nothing more is needed.

## 8. In-tree presentation

- The tree is never re-sorted by the system. User arrangement is stable.
- Urgency is shown as chips on each node:
  - High (P1)
  - Overdue
  - Due soon (within 3 days)
  - Low (chore)
  - Blocked (dimmed, greyed)
- Collapsed parents show a heat chip summarising their subtree (highest tier present, earliest deadline, or blocked indicator).
- Closed nodes vanish from the tree entirely — no strike-through pile.

## 9. Layout

- Primary view: Workflowy-style indented tree, inline editing, expand/collapse.
- Secondary view: the do-next queue panel, alongside or docked.
- No filtered views, no summary panel.

## 10. Edge cases

- Parent with some children closed, some open → parent is not actionable; it appears in the queue only once its last child closes.
- Blocked leaf blocks its ancestors only visually (their subtrees are dimmed); they were never actionable while a child was open anyway.
- Moving a subtree under a Low parent re-classifies the whole subtree as Low via inheritance (unless nodes carry explicit priorities).
- Deleting or closing a node removes it from the queue immediately.
- A deadline on a closed node is ignored.
- Reopening a closed node restores its previous children, priorities, and deadlines.
- Unblocking restores the subtree's normal queue eligibility and styling.

## 11. Decisions log (confirmed with stakeholder)

1. High beats overdue. (Alternative rejected: overdue always outranks High.)
2. A chore with a deadline within 3 days is boosted above Medium.
3. Low propagates down via inheritance, same as High.
4. Closing a parent with open children cascades with confirmation.
5. Deletion cascades with confirmation.
6. Closed nodes vanish entirely.
7. Chore batching = tail of the queue. No effort estimates.
8. No summary panel; no filtered views.

## 12. Open questions (deferred, not blocking v1)

- Undo/redo of destructive actions (close cascade, delete, move).
- Search as the tree grows large.
- Mobile behaviour and offline requirements.

## 13. Acceptance criteria (examples)

1. Given a High parent with open children, its open grandchildren appear in the queue under High.
2. Given a node overdue by 2 days and a node pinned High, the High node sorts first.
3. Given a chore (Low) with a deadline tomorrow, it appears in Boosted, not Low.
4. Given a blocked node, neither it nor any descendant appears in the queue, regardless of priority.
5. Given a Low parent, its children without explicit priorities appear in the queue under Low.
6. Given siblings in the same tier, queue order matches tree order; Boosted siblings sort by earliest deadline, overdue first.
7. Given 7 actionable items split across tiers, the queue shows the first group(s) up to 5, extending to complete a group.
8. Given a deadline more than 3 days out, the node's priority is unchanged.
9. Moving a subtree under a High parent immediately pulls its unset-priority members to High.
10. Closing a node with open children prompts for confirmation and then closes the entire subtree; the nodes vanish from the tree.
