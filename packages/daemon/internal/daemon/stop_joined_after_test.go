package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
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

const (
	sjaReadListing  = "the listing pass reads it first"
	sjaReadRevision = "a reload at the revision reads it first"
	sjaReadLatest   = "a reload with no revision reads it first"
)

// TestADelayedStopLeavesWorkThatJoinedTheTreeAfterItRunning takes the whole stop through the issue
// worker, as production feeds it. sjaBefore is put under gcStopped; then gcStopped's move commits with
// its notices (the open rows below it, sjaEarly and sjaBefore); then sjaLate, with the member
// sjaLateChild of its tree, is put under gcStopped, sjaLateBelow under the intermediate, and
// sjaCreated is created beneath gcStopped, in Dispatch alone or also in this daemon's records (the
// daemon took the reparent or the creation before the stop); only then do the move and the notices
// reach the daemon, in either order, or the move and then the notices after the daemon read the
// stop first (sjaReadListing, sjaReadRevision, sjaReadLatest). sjaLate, sjaLateChild, sjaLateBelow
// and sjaCreated must end as they ran: no stop mark, no stop fence for gcStopped, no release, no
// suspend and no request that ends a session, also after the read and after the daemon's walk. The
// controls the tree held at the move end stopped by gcStopped: the child sjaEarly, the root sjaBefore
// put under it before the move, and the grandchild beneath the closed or unrecorded intermediate.
// The issue worker reads with the lifecycle handlers production composes (readWithAdmission), and a
// stop it takes from a read spares the late work too.
func TestADelayedStopLeavesWorkThatJoinedTheTreeAfterItRunning(t *testing.T) {
	t.Parallel()
	for _, cause := range []gcLocalCause{gcLocalBacklog, gcLocalPark} {
		for _, shape := range []gcShape{gcShapes[0], gcShapes[5]} {
			for _, recorded := range []bool{false, true} {
				for _, order := range []string{gcOrder(false), gcOrder(true), sjaReadListing, sjaReadRevision, sjaReadLatest} {
					where := "Dispatch alone"
					if recorded {
						where = "Dispatch and the records"
					}
					t.Run(cause.name+"/"+shape.name+"/moved in "+where+"/"+order, func(t *testing.T) {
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
						check := func(stage string) {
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
						if order != gcOrder(false) && order != gcOrder(true) {
							r.readStopFirst(order)
							check("after the read, before the move and the notices reach the daemon")
						}
						first := slices.Concat([]intake.IssueHint{move}, notices)
						if order == gcOrder(true) {
							first = slices.Concat(notices, []intake.IssueHint{move})
						}
						for _, hint := range first {
							r.readWithAdmission(hint)
						}
						check("after the stop, which reached the daemon after work joined beneath it")
						r.walk()
						check("after the daemon's walk")
					})
				}
			}
		}
	}
	t.Run("managing parent's park recovered from the listing", func(t *testing.T) {
		testAListingKeepsAParkAndItsOriginalDescendants(t, gcLocalPark)
	})
	t.Run("person's backlog recovered from the listing", func(t *testing.T) {
		testAListingKeepsAParkAndItsOriginalDescendants(t, gcLocalBacklog)
	})
	for _, cause := range []gcLocalCause{gcLocalPark, gcLocalBacklog} {
		t.Run(cause.name+" recovered before a later label stop", func(t *testing.T) {
			testALaterLabelStopAfterARecoveredParkReachesWorkThatJoinedBeforeIt(t, cause, true)
		})
		t.Run(cause.name+" recovered before a label removal that stays", func(t *testing.T) {
			testALaterLabelStopAfterARecoveredParkReachesWorkThatJoinedBeforeIt(t, cause, false)
		})
	}
}

// testAListingKeepsAParkAndItsOriginalDescendants parks gcStopped by cause, puts sjaLate under it
// after the park, and withholds every notice. The listing, a listing after a later title edit, that
// listing while the park's own delivery applies in the middle of it, and a numbered reload must each
// end as the delivered park does: the stop reaches the grandchild, which was beneath gcStopped at the
// park, and not sjaLate, which joined after it (R36, R53). The managing parent's park leaves
// gcStopped unmarked, so its parent can resume it (R35); a person's park holds gcStopped by that
// person. A listing brings the record to the listed revision, also past the title edit that followed
// the park and whichever of the listing and the delivery applies the park first, so the next listing
// does not find the record behind (R53).
func testAListingKeepsAParkAndItsOriginalDescendants(t *testing.T, cause gcLocalCause) {
	t.Parallel()
	const racing = "listing after a title edit, while the park's delivery applies"
	for _, scenario := range []string{"original event", "listing", "listing after a title edit", racing, "numbered reload"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			r := newGCRig(t, gcLocal, gcShapes[0], gcStopped, "")
			r.queue.lifecycleHandlers = r.admitted
			r.runningRoot(sjaLate, "", "Y4")
			move, _ := r.localStop(cause)
			r.joinAfterStop(sjaLate, gcStopped, false)
			if scenario == "listing after a title edit" || scenario == racing {
				r.board.store(gcStopped, "issue.updated", gcPerson, map[string]any{
					"key": gcStopped, "title": "Renamed", "status": cause.status,
					"parent": gcParent, "changed": []string{"title"},
				})
			}

			switch scenario {
			case "original event":
				r.read(move)
			case "numbered reload":
				r.read(intake.IssueHint{Issue: gcStopped, Reload: true, Revision: move.Revision})
			default:
				if scenario == racing {
					// The park's own delivery applies after the listing has read the record at work and
					// before the listing applies anything: when the listing first reads gcStopped's
					// stored events. The hook is taken back when the listing returns, so it runs inside
					// the listing or not at all.
					r.board.mu.Lock()
					r.board.onEventsOf, r.board.onEvents = gcStopped, func() { r.read(move) }
					r.board.mu.Unlock()
				}
				r.board.mu.Lock()
				listed := r.board.summaryLocked(gcStopped)
				r.board.mu.Unlock()
				if err := r.queue.work.applyUnseenListedStatus(t.Context(), intake.ListedIssue(listed)); err != nil {
					t.Fatal(err)
				}
				r.board.mu.Lock()
				unfired := r.board.onEvents != nil
				r.board.onEvents = nil
				r.board.mu.Unlock()
				if unfired {
					t.Fatalf("%s: the listing read no stored event of %s, so the park's delivery never applied during it", scenario, gcStopped)
				}
				r.settle()
				if got := readIssue(t, r.pool, gcStopped); got == nil || got.DispatchStatus != listed.Status || got.LastDispatchSeq != listed.LastSeq {
					t.Errorf("%s: listed %s left %s as %+v, want Dispatch status %s at revision %d",
						scenario, cause.name, gcStopped, got, listed.Status, listed.LastSeq)
				}
			}
			r.requireGrandchildStopped(scenario)
			cause.requireSourceMark(r)(scenario)
			if actor := backlogStopActor(t, r.pool, gcStopped); cause.marksSelf && actor != "user:"+cause.actor.ID {
				t.Errorf("%s: the stop of %s was made by %q, want the person who parked it", scenario, gcStopped, actor)
			}
			r.requireJoinedUntouched(scenario, sjaLate)
		})
	}
}

// testALaterLabelStopAfterARecoveredParkReachesWorkThatJoinedBeforeIt parks the labeled gcStopped by
// cause, puts sjaLate under it in Dispatch and in the records, and then has a person remove the
// legion label, and add it back where restored is set. Dispatch still shows the park as the last
// status move. Each stop is its own committed fact (R53): the park reaches the grandchild, and the
// label removal reaches sjaLate, which joined before it, which then carries the mark and the stop
// fence of gcStopped at the removal's own sequence. That holds also where the person's park already
// holds gcStopped, and where the label is back before the daemon reads its removal: adding the label
// again resumes nothing (R36). The person's stop holds gcStopped, which its managing parent cannot
// clear (R35, R36). No notice is delivered: the original events, a numbered reload at the park and a
// listing of the current issue must each end the same way.
func testALaterLabelStopAfterARecoveredParkReachesWorkThatJoinedBeforeIt(t *testing.T, cause gcLocalCause, restored bool) {
	t.Parallel()
	for _, scenario := range []string{"original events", "numbered reload", "listing"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			r := newGCRig(t, gcLocal, gcShapes[0], gcStopped, "")
			r.queue.lifecycleHandlers = r.admitted
			r.runningRoot(sjaLate, "", "Y4")
			if _, err := r.pool.Exec(t.Context(), `update issues set handed_over = true where key = $1`, gcStopped); err != nil {
				t.Fatalf("hand over %s: %v", gcStopped, err)
			}
			labelMove := func(actor dispatch.Actor, labeled bool, extra map[string]any) intake.IssueHint {
				r.board.mu.Lock()
				r.board.issues[gcStopped].labeled = labeled
				r.board.mu.Unlock()
				labels := []string{}
				if labeled {
					labels = []string{dispatch.LegionLabel}
				}
				payload := map[string]any{"key": gcStopped, "title": gcStopped, "status": cause.status, "rank": "V",
					"labels": labels, "resolved_repo": gcRepo, "parent": gcParent}
				maps.Copy(payload, extra)
				return r.board.store(gcStopped, "issue.updated", actor, payload)
			}
			r.board.setStatus(gcStopped, cause.status)
			moved := map[string]any{"changed": []string{"status"}}
			if cause.statusRole != "" {
				moved["status_role"] = cause.statusRole
			}
			park := labelMove(cause.actor, true, moved)
			r.notices(cause.actor, "backlog", park.Revision, r.openBelow()...)
			r.joinAfterStop(sjaLate, gcStopped, true)
			removal := labelMove(gcPerson, false, map[string]any{"changed": []string{"labels"}, "legion_label_change": "removed"})
			r.notices(gcPerson, string(record.StopLabelRemoved), removal.Revision, append(r.openBelow(), sjaLate)...)
			if restored {
				labelMove(gcPerson, true, map[string]any{"changed": []string{"labels"}, "legion_label_change": "added"})
			}

			switch scenario {
			case "original events":
				r.read(park)
				r.read(removal)
			case "numbered reload":
				r.read(intake.IssueHint{Issue: gcStopped, Reload: true, Revision: park.Revision})
			case "listing":
				r.board.mu.Lock()
				listed := r.board.summaryLocked(gcStopped)
				r.board.mu.Unlock()
				if err := r.queue.work.applyUnseenListedStatus(t.Context(), intake.ListedIssue(listed)); err != nil {
					t.Fatal(err)
				}
				r.settle()
			}
			r.requireGrandchildStopped(scenario)
			if got := readIssue(t, r.pool, sjaLate); got == nil || got.StoppedBy != gcStopped {
				t.Errorf("%s: %s, which joined beneath %s before its label removal, is %+v, want it stopped by %s",
					scenario, sjaLate, gcStopped, got, gcStopped)
			}
			if got := readIssue(t, r.pool, gcStopped); got == nil || got.StoppedBy != gcStopped {
				t.Errorf("%s: %s after its label removal is %+v, want it stopped by itself", scenario, gcStopped, got)
			} else if actor := backlogStopActor(t, r.pool, gcStopped); actor != "user:"+gcPerson.ID {
				t.Errorf("%s: the stop of %s was made by %q, want the person who removed its label", scenario, gcStopped, actor)
			}
			if seen := r.stopsSeen(sjaLate)[gcStopped]; seen.BySeq != removal.Revision {
				t.Errorf("%s: %s holds the stop fence of %s at %d, want the label removal's sequence %d",
					scenario, sjaLate, gcStopped, seen.BySeq, removal.Revision)
			}
		})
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

func (r *gcRig) readStopFirst(read string) {
	r.t.Helper()
	engineAlone := r.queue.lifecycleHandlers
	r.queue.lifecycleHandlers = r.admitted
	defer func() { r.queue.lifecycleHandlers = engineAlone }()
	switch read {
	case sjaReadListing:
		row, err := r.board.IssueRow(r.t.Context(), gcStopped)
		if err != nil {
			r.t.Fatal(err)
		}
		fact := intake.ListedIssue(summaryOf(row))
		if local := readIssue(r.t, r.pool, gcStopped); local == nil || !local.Behind(fact.Seq) || fact.AdmissionBound() {
			r.t.Fatalf("the listing shows %s at %d with status %s, which the listing pass does not take as a status no delivered event applied (record %+v)",
				gcStopped, fact.Seq, fact.Status, local)
		}
		if err := r.queue.work.applyUnseenListedStatus(r.t.Context(), fact); err != nil {
			r.t.Fatal(err)
		}
		r.settle()
	case sjaReadRevision:
		r.read(intake.IssueHint{Issue: gcStopped, Revision: r.board.revision(gcStopped), Reload: true})
	case sjaReadLatest:
		r.read(intake.IssueHint{Issue: gcStopped, Reload: true})
	default:
		r.t.Fatalf("no read %q takes the stop first", read)
	}
}
