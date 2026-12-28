package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// These cases take a stop that reaches this daemon late. Dispatch committed the stop of gcStopped at
// its move, with a notice on each open descendant the tree held then (envoy
// issue_stop_lock_order_test.go: an issue put beneath the stopped one after the stop committed is no
// recipient). Work then joined the tree beneath gcStopped: a running root put under it, one put under
// the intermediate beneath it, and the child that root carries with it. Only after that does the
// move reach the daemon. The stop must leave that work as it stands: no stop mark, no stop fence, no
// release and no end of its session. The issues the tree held at the move are the controls: a
// running child of gcStopped, a running root put under it before the move, and the grandchild
// beneath the intermediate, closed or unrecorded, each end stopped.
const (
	sjaEarly     = "LEGION-530" // a running root under gcStopped when the stop committed
	sjaBefore    = "LEGION-531" // a running root put under gcStopped before the stop
	sjaLate      = "LEGION-532" // a running root put under gcStopped after the stop
	sjaLateBelow = "LEGION-533" // a running root put under gcMiddle after the stop
	sjaLateChild = "LEGION-534" // the child of sjaLate, which moved with it and has no event of its own
)

// EventsAfter answers the events stored on key with a sequence above after, in sequence order, as
// Dispatch's event log does.
func (b *gcBoard) EventsAfter(_ context.Context, key string, after int64) ([]json.RawMessage, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	type stored struct {
		seq int64
		raw json.RawMessage
	}
	var found []stored
	for at, raw := range b.events {
		if at.issue != key {
			continue
		}
		var head struct {
			Seq int64 `json:"seq"`
		}
		if err := json.Unmarshal(raw, &head); err != nil {
			return nil, err
		}
		if head.Seq > after {
			found = append(found, stored{seq: head.Seq, raw: raw})
		}
	}
	slices.SortFunc(found, func(a, b stored) int { return cmp.Compare(a.seq, b.seq) })
	events := make([]json.RawMessage, 0, len(found))
	for _, event := range found {
		events = append(events, event.raw)
	}
	return events, nil
}

// EventsAfter answers the events the native board stores on key with a sequence above after, in
// sequence order, as Dispatch's event log does. The stop walk reads each child's log for its place
// at the stop (task_reconcile.go joinedAfterStop).
func (b *nativeStopBoard) EventsAfter(_ context.Context, key string, after int64) ([]json.RawMessage, error) {
	type stored struct {
		seq int64
		raw json.RawMessage
	}
	var found []stored
	for _, raw := range b.events {
		var head struct {
			IssueKey string `json:"issue_key"`
			Seq      int64  `json:"seq"`
		}
		if err := json.Unmarshal(raw, &head); err != nil {
			return nil, err
		}
		if head.IssueKey == key && head.Seq > after {
			found = append(found, stored{seq: head.Seq, raw: raw})
		}
	}
	slices.SortFunc(found, func(a, b stored) int { return cmp.Compare(a.seq, b.seq) })
	events := make([]json.RawMessage, 0, len(found))
	for _, event := range found {
		events = append(events, event.raw)
	}
	return events, nil
}

// reparent puts key under parent on the board and stores the issue.updated event Dispatch writes for
// it, which names parent among the changed fields.
func (b *gcBoard) reparent(key, parent string) {
	b.mu.Lock()
	b.issues[key].parent = parent
	status, labeled := b.issues[key].status, b.issues[key].labeled
	b.mu.Unlock()
	labels := []string{}
	if labeled {
		labels = []string{dispatch.LegionLabel}
	}
	b.store(key, "issue.updated", gcPerson, map[string]any{"key": key, "title": key, "status": status, "rank": "Y",
		"labels": labels, "resolved_repo": gcRepo, "changed": []string{"parent"}, "parent": parent})
}

// TestADelayedStopLeavesWorkThatJoinedTheTreeAfterItRunning takes the whole stop through the issue
// worker, as production feeds it. gcStopped's move commits with its notices (the open rows below it
// and sjaEarly); then sjaLate is put under gcStopped and sjaLateBelow under the intermediate, in
// Dispatch alone or also in this daemon's records (the daemon took the reparent before the stop);
// only then do the move and the notices reach the daemon, in either order. sjaLate and sjaLateBelow
// must end as they ran: no stop mark, no stop fence for gcStopped, no release, no suspend and no
// request that ends a session, also after the daemon's walk. The controls the tree held at the move
// end stopped by gcStopped: the child sjaEarly and the grandchild beneath the closed or unrecorded
// intermediate. Two writers stop the late work today: the custody write marks what lifecycleIssues
// walks of Dispatch's children now (task_reconcile.go), and the workflow's stop walks this daemon's
// records (linger.go ApplyStop, treeStops), which place the late work beneath gcStopped where the
// records moved it. Both are E6's: every case stays red until E6 applies
// delayed-stop-scope-task-reconcile.unapplied.diff (the walk leaves out what joined after the move)
// and, where the records moved, delayed-stop-scope-linger.unapplied.diff (stopLeavesJoined).
func TestADelayedStopLeavesWorkThatJoinedTheTreeAfterItRunning(t *testing.T) {
	t.Parallel()
	for _, cause := range []gcLocalCause{gcLocalBacklog, gcLocalPark} {
		for _, shape := range []gcShape{gcShapes[0], gcShapes[5]} {
			for _, recorded := range []bool{false, true} {
				for _, noticesFirst := range []bool{false, true} {
					where := "Dispatch alone"
					if recorded {
						where = "Dispatch and the records"
					}
					t.Run(cause.name+"/"+shape.name+"/moved in "+where+"/"+gcOrder(noticesFirst), func(t *testing.T) {
						t.Parallel()
						r := newGCRig(t, gcLocal, shape, gcStopped, "")
						r.runningRoot(sjaEarly, gcStopped, "Y3")
						r.runningRoot(sjaLate, "", "Y4")
						r.runningRoot(sjaLateBelow, "", "Y5")
						move, notices := r.localStop(cause)
						notices = append(notices, r.notices(cause.actor, "backlog", move.Revision, sjaEarly)...)
						r.joinAfterStop(sjaLate, gcStopped, recorded)
						r.joinAfterStop(sjaLateBelow, gcMiddle, recorded)
						first := slices.Concat([]intake.IssueHint{move}, notices)
						if noticesFirst {
							first = slices.Concat(notices, []intake.IssueHint{move})
						}
						r.readAll(first)
						for _, stage := range []string{"after the stop, which reached the daemon after work joined beneath it", "after the daemon's walk"} {
							if stage == "after the daemon's walk" {
								r.walk()
							}
							cause.requireSourceMark(r)(stage)
							r.requireGrandchildStopped(stage)
							r.requireRootStopped(stage, sjaEarly)
							for _, key := range []string{sjaLate, sjaLateBelow} {
								r.requireJoinedUntouched(stage, key)
							}
							r.requireIntermediateUnchanged(stage)
							r.requireBystandersUntouched(stage)
						}
					})
				}
			}
		}
	}
}

// runningRoot records key as a running root of its own tree at rank, handed over, with a working
// implementer, under parent on the board and in the records ("" for none).
func (r *gcRig) runningRoot(key, parent, rank string) {
	r.t.Helper()
	putOutboxIssue(r.t, r.pool, r.records, r.running(key, key, parent, rank))
	gcClaim(r.t, r.pool, key, key)
	r.board.put(key, "in_progress", parent, true)
}

// joinAfterStop puts key under parent after the stop committed: Dispatch stores the reparent's
// event, which follows the move's, and where recorded is set the daemon has taken it as well.
func (r *gcRig) joinAfterStop(key, parent string, recorded bool) {
	r.t.Helper()
	r.board.reparent(key, parent)
	if !recorded {
		return
	}
	if _, err := r.pool.Exec(r.t.Context(), `update issues set parent = $2 where key = $1`, key, parent); err != nil {
		r.t.Fatalf("record %s under %s: %v", key, parent, err)
	}
}

// requireRootStopped holds key stopped by r.by, out of the workflow, with one release of its working
// claim and one request to end its session.
func (r *gcRig) requireRootStopped(stage, key string) {
	r.t.Helper()
	got := readIssue(r.t, r.pool, key)
	if got == nil || got.StoppedBy != r.by {
		stoppedBy := "(not recorded)"
		if got != nil {
			stoppedBy = fmt.Sprintf("%q", got.StoppedBy)
		}
		r.t.Errorf("%s: %s, which ran under %s when its stop committed, is stopped by %s, want %s", stage, key, gcStopped, stoppedBy, r.by)
		return
	}
	if record.InWorkflow(*got) {
		r.t.Errorf("%s: %s, stopped by %s, still stands in the workflow at %s/%s", stage, key, r.by, got.Phase, got.Status)
	}
	if releases := releasesOf(r.t, r.pool, key, claim.RoleImplementer); len(releases) != 1 {
		r.t.Errorf("%s: the working implementer of %s has release rows %+v, want exactly one", stage, key, releases)
	}
	if ends := r.sessionEnds(key, 0); ends != 1 {
		r.t.Errorf("%s: %d requests end the session of %s's working implementer, want exactly one", stage, ends, key)
	}
}

// requireJoinedUntouched holds key, which joined the tree beneath gcStopped after its stop, as it
// ran: unmarked, at its work, with no release, no suspend, no request that ends its session and no
// stop fence for gcStopped.
func (r *gcRig) requireJoinedUntouched(stage, key string) {
	r.t.Helper()
	r.requireUntouched(stage, key, "")
	if ends := r.sessionEnds(key, 0); ends != 0 {
		r.t.Errorf("%s: %d requests end the session of %s, which joined beneath %s after its stop; want none", stage, ends, key, gcStopped)
	}
	if seen, found := r.stopsSeen(key)[gcStopped]; found {
		r.t.Errorf("%s: %s holds the stop fence of %s at %d, which joined beneath it after the stop; want none", stage, key, gcStopped, seen.BySeq)
	}
}
