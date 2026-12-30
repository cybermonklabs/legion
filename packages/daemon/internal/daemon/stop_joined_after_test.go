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
	sjaCreated   = "LEGION-535"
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
// at the stop (workflow.StopWalk).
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
// worker, as production feeds it. sjaBefore is put under gcStopped; then gcStopped's move commits with
// its notices (the open rows below it, sjaEarly and sjaBefore); then sjaLate, with the member
// sjaLateChild of its tree, is put under gcStopped, sjaLateBelow under the intermediate, and
// sjaCreated is created beneath gcStopped, in Dispatch alone or also in this daemon's records (the
// daemon took the reparent or the creation before the stop); only then do the move and the notices
// reach the daemon, in either order. sjaLate, sjaLateChild, sjaLateBelow and sjaCreated must end as
// they ran: no stop mark, no stop fence for gcStopped, no release, no
// suspend and no request that ends a session, also after the daemon's walk. The controls the tree
// held at the move end stopped by gcStopped: the child sjaEarly, the root sjaBefore put under it
// before the move, and the grandchild beneath the closed or unrecorded intermediate. The issue worker
// reads the move and the notices with the lifecycle handlers production composes (readWithAdmission):
// admission records the move on gcStopped, its status and sequence, as on production's issue worker.
// The managing parent's park leaves no stop mark on gcStopped itself.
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
						r.runningRoot(sjaBefore, "", "Y6")
						r.runningRoot(sjaLate, "", "Y4")
						r.runningMember(sjaLateChild, sjaLate, "Y7")
						r.runningRoot(sjaLateBelow, "", "Y5")
						r.runningRoot(sjaCreated, "", "Y8")
						r.board.reparent(sjaBefore, gcStopped)
						if recorded {
							r.recordUnder(sjaBefore, gcStopped)
						}
						move, notices := r.localStop(cause)
						notices = append(notices, r.notices(cause.actor, "backlog", move.Revision, sjaEarly, sjaBefore)...)
						r.joinAfterStop(sjaLate, gcStopped, recorded)
						r.joinAfterStop(sjaLateBelow, gcMiddle, recorded)
						r.createAfterStop(sjaCreated, gcStopped, recorded)
						first := slices.Concat([]intake.IssueHint{move}, notices)
						if noticesFirst {
							first = slices.Concat(notices, []intake.IssueHint{move})
						}
						for _, hint := range first {
							r.readWithAdmission(hint)
						}
						for _, stage := range []string{"after the stop, which reached the daemon after work joined beneath it", "after the daemon's walk"} {
							if stage == "after the daemon's walk" {
								r.walk()
							}
							cause.requireSourceMark(r)(stage)
							r.requireGrandchildStopped(stage)
							r.requireRootStopped(stage, sjaEarly)
							r.requireRootStopped(stage, sjaBefore)
							for _, key := range []string{sjaLate, sjaLateChild, sjaLateBelow, sjaCreated} {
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

func (r *gcRig) runningMember(key, tree, rank string) {
	r.t.Helper()
	putOutboxIssue(r.t, r.pool, r.records, r.running(key, tree, tree, rank))
	gcClaim(r.t, r.pool, key, tree)
	r.board.put(key, "in_progress", tree, false)
}

// joinAfterStop puts key under parent after the stop committed: Dispatch stores the reparent's
// event, which follows the move's, and where recorded is set the daemon has taken it as well.
func (r *gcRig) joinAfterStop(key, parent string, recorded bool) {
	r.t.Helper()
	r.board.reparent(key, parent)
	if recorded {
		r.recordUnder(key, parent)
	}
}

func (r *gcRig) createAfterStop(key, parent string, recorded bool) {
	r.t.Helper()
	r.board.mu.Lock()
	r.board.issues[key].parent = parent
	r.board.mu.Unlock()
	r.board.store(key, "issue.created", gcPerson, map[string]any{"key": key, "title": key, "status": "in_progress", "rank": "Y",
		"labels": []string{dispatch.LegionLabel}, "resolved_repo": gcRepo, "parent": parent})
	if recorded {
		r.recordUnder(key, parent)
	}
}

func (r *gcRig) recordUnder(key, parent string) {
	r.t.Helper()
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

// TestADelayedStopReadBeforeItIsDeliveredLeavesWorkThatJoinedAfterItRunning is the read-first order of
// the test above: the daemon reads gcStopped at its stop before the move and the notices are delivered,
// through the listing pass, a reload at the revision or a reload with no revision. The read takes the
// stop from Dispatch's event log up to the revision it shows (recoverTaskStop, recoverMissedTaskStop), so
// the stop's own event scopes it, and the work that joined beneath gcStopped after the move keeps running
// after the read and after the delivery. The control delivers first.
func TestADelayedStopReadBeforeItIsDeliveredLeavesWorkThatJoinedAfterItRunning(t *testing.T) {
	t.Parallel()
	const (
		listing   = "the listing pass reads it first"
		revision  = "a reload at the revision reads it first"
		noRev     = "a reload with no revision reads it first"
		delivered = "control, delivered first"
	)
	for _, cause := range []gcLocalCause{gcLocalBacklog, gcLocalPark} {
		for _, recorded := range []bool{false, true} {
			for _, door := range []string{listing, revision, noRev, delivered} {
				t.Run(fmt.Sprintf("%s/recorded=%t/%s", cause.name, recorded, door), func(t *testing.T) {
					t.Parallel()
					r := newGCRig(t, gcLocal, gcShapes[0], gcStopped, "")
					r.queue.lifecycleHandlers = r.admitted
					r.runningRoot(sjaEarly, gcStopped, "Y3")
					r.runningRoot(sjaBefore, "", "Y6")
					r.runningRoot(sjaLate, "", "Y4")
					r.runningMember(sjaLateChild, sjaLate, "Y7")
					r.runningRoot(sjaLateBelow, "", "Y5")
					r.runningRoot(sjaCreated, "", "Y8")
					r.board.reparent(sjaBefore, gcStopped)
					if recorded {
						r.recordUnder(sjaBefore, gcStopped)
					}
					move, notices := r.localStop(cause)
					notices = append(notices, r.notices(cause.actor, "backlog", move.Revision, sjaEarly, sjaBefore)...)
					r.joinAfterStop(sjaLate, gcStopped, recorded)
					r.joinAfterStop(sjaLateBelow, gcMiddle, recorded)
					r.createAfterStop(sjaCreated, gcStopped, recorded)
					deliver := func() {
						for _, hint := range slices.Concat([]intake.IssueHint{move}, notices) {
							r.read(hint)
						}
					}
					check := func(stage string) {
						cause.requireSourceMark(r)(stage)
						for _, key := range []string{sjaLate, sjaLateChild, sjaLateBelow, sjaCreated} {
							r.requireJoinedUntouched(stage, key)
						}
					}
					if door == delivered {
						deliver()
					}
					switch door {
					case listing, delivered:
						row, err := r.board.IssueRow(t.Context(), gcStopped)
						if err != nil {
							t.Fatal(err)
						}
						fact := intake.ListedIssue(summaryOf(row))
						behind := readIssue(t, r.pool, gcStopped).Behind(fact.Seq)
						if behind && !fact.AdmissionBound() {
							if err := r.queue.work.applyUnseenListedStatus(t.Context(), fact); err != nil {
								t.Fatal(err)
							}
						}
						r.settle()
					case revision:
						r.read(intake.IssueHint{Issue: gcStopped, Revision: r.board.revision(gcStopped), Reload: true})
					case noRev:
						r.read(intake.IssueHint{Issue: gcStopped, Reload: true})
					}
					check("after the read")
					if door != delivered {
						deliver()
					}
					check("after the delivery")
					r.requireRootStopped("after the delivery", sjaEarly)
					r.requireRootStopped("after the delivery", sjaBefore)
					r.requireGrandchildStopped("after the delivery")
				})
			}
		}
	}
}

