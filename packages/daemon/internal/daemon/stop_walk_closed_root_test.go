package daemon

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// TestAStopLeavesARootClosedInDispatchBeforeTheDaemonReadsItsClose puts the running root swcRoot
// beneath gcStopped, in the records as well or in Dispatch alone, and closes it in Dispatch. The
// daemon has not read the close yet, so its record and mirror still show swcRoot at work. Then
// gcStopped takes a stop through each door that walks the issues beneath it, and the daemon reads
// that stop. A stop covers the open descendants of its issue (R36), and Dispatch's fan-out passes
// through a closed one without a notice (issue_stop_fanout.go: "A done row is passed through and
// never notified"). swcRoot was closed when the stop committed, so the stop must leave it as it
// stands: no stop mark, no stop fence, no release of its working claim, and no request that ends its
// session. The stop still reaches the running grandchild beneath the closed intermediate, which
// shows the walk ran. When the daemon then reads swcRoot's close, swcRoot closes, stopped by no one.
//
// The control is a root that Dispatch shows parked (backlog), whose park the daemon has not read.
// Dispatch counts it open and notifies it, so the stop holds it even with that notice lost: it ends
// stopped by gcStopped, with one release and one request to end its session.
//
// What counts is swcRoot's status when the stop committed, which Dispatch's fan-out read, not its
// status when the daemon walks: a root closed at the stop and reopened after it, before the daemon
// reads any of these moves, stays as it runs, while a root open at the stop and closed after it is the
// second control, which the stop holds as it holds the parked one.
func TestAStopLeavesARootClosedInDispatchBeforeTheDaemonReadsItsClose(t *testing.T) {
	t.Parallel()
	for _, door := range swcDoors {
		for _, arm := range []swcArm{
			{name: "a closed root, its place beneath recorded here", recorded: true, status: record.DoneStatus},
			{name: "a closed root, its place beneath known to Dispatch alone", status: record.DoneStatus},
			{name: "a root closed at the stop and reopened after it", recorded: true, status: record.DoneStatus, after: "todo"},
			{name: "control: a parked root, its park not read", recorded: true, status: "backlog"},
			{name: "control: a root open at the stop and closed after it", recorded: true, status: "in_progress", after: record.DoneStatus},
		} {
			t.Run(door.name+"/"+arm.name, func(t *testing.T) {
				t.Parallel()
				testAStopLeavesAClosedRoot(t, door, arm)
			})
		}
	}
}

// swcRoot is a running root of its own tree, put beneath gcStopped before its stop.
const swcRoot = "LEGION-571"

var swcController = dispatch.Actor{Kind: "session", ID: "ses-gc-controller"}

type swcArm struct {
	name     string
	recorded bool   // the daemon records swcRoot beneath gcStopped; else Dispatch alone places it there
	status   string // swcRoot's Dispatch status before the stop, which the daemon has not read
	after    string // where set, swcRoot's Dispatch status after the stop's move, which the daemon has not read either
}

// swcDoor is one door of a stop of gcStopped that walks the issues beneath it to ApplyStop: stop
// answers the stored notification of gcStopped's move through that door.
type swcDoor struct {
	name string
	stop func(r *gcRig) intake.IssueHint
}

var swcDoors = []swcDoor{
	{name: "stopLeaving, a person's backlog", stop: func(r *gcRig) intake.IssueHint {
		return r.localMove("backlog", gcPerson, "")
	}},
	{name: "stopLeaving, a person's label removal", stop: func(r *gcRig) intake.IssueHint {
		r.t.Helper()
		if _, err := r.pool.Exec(r.t.Context(), `update issues set handed_over = true where key = $1`, gcStopped); err != nil {
			r.t.Fatalf("hand over %s: %v", gcStopped, err)
		}
		return r.board.store(gcStopped, "issue.updated", gcPerson, map[string]any{"key": gcStopped, "title": gcStopped,
			"status": "in_progress", "rank": "V", "labels": []string{}, "resolved_repo": gcRepo, "parent": gcParent,
			"changed": []string{"labels"}, "legion_label_change": "removed"})
	}},
	{name: "managingParentPark, the managing parent's park", stop: func(r *gcRig) intake.IssueHint {
		return r.localMove("backlog", gcManager, "managing_parent")
	}},
	{name: "verificationPark, the controller's park of a verifying child", stop: func(r *gcRig) intake.IssueHint {
		r.t.Helper()
		if _, err := r.pool.Exec(r.t.Context(), `update issues set phase = $2 where key = $1`, gcStopped, string(phase.Verifying)); err != nil {
			r.t.Fatalf("put %s in verifying: %v", gcStopped, err)
		}
		return r.localMove("backlog", swcController, "controller")
	}},
}

func testAStopLeavesAClosedRoot(t *testing.T, door swcDoor, arm swcArm) {
	r := newGCRig(t, gcLocal, gcShapes[0], gcStopped, "")
	if arm.recorded {
		r.runningRoot(swcRoot, gcStopped, "Y4")
	} else {
		r.runningRoot(swcRoot, "", "Y4")
		r.board.reparent(swcRoot, gcStopped)
	}
	own := r.board.statusMove(swcRoot, gcStopped, arm.status)
	if got := readIssue(t, r.pool, swcRoot); got == nil || got.Status != "in_progress" || got.DispatchStatus != "in_progress" {
		t.Fatalf("premise: the record of %s is %+v, want it still at work as before its own move", swcRoot, got)
	}

	stop := door.stop(r)
	if arm.after != "" {
		r.board.statusMove(swcRoot, gcStopped, arm.after)
	}
	r.read(stop)
	stage := "after the " + door.name + " of " + gcStopped
	r.requireGrandchildStopped(stage)
	r.requireBystandersUntouched(stage)
	if arm.status != record.DoneStatus {
		r.requireRootStopped(stage, swcRoot)
		return
	}
	r.requireClosedRootRuns(stage, swcRoot)
	if arm.after != "" {
		return
	}

	// The issue worker applies the close with every lifecycle handler production runs, the record's
	// own among them, so the record takes the close's revision.
	r.readWithAdmission(own)
	stage = "after the daemon reads the close of " + swcRoot
	if got := readIssue(t, r.pool, swcRoot); got == nil || got.Phase != phase.Done || got.Status != record.DoneStatus ||
		got.StoppedBy != "" || got.LastDispatchSeq != own.Revision {
		t.Errorf("%s: %s stands as %+v, want it closed at done/done at its close's revision %d, stopped by no one", stage, swcRoot, got, own.Revision)
	}
}

// statusMove stores key's move to status beneath parent ("" for none) in Dispatch, which the daemon
// has yet to read.
func (b *gcBoard) statusMove(key, parent, status string) intake.IssueHint {
	eventType := "issue.updated"
	if status == record.DoneStatus {
		eventType = "issue.closed"
	}
	var under any
	if parent != "" {
		under = parent
	}
	b.setStatus(key, status)
	return b.store(key, eventType, gcPerson, map[string]any{"key": key, "title": key, "status": status, "rank": "Y4",
		"labels": []string{dispatch.LegionLabel}, "resolved_repo": gcRepo, "changed": []string{"status"}, "parent": under})
}

const (
	swcReopened    = "LEGION-573" // closed when the stop committed, reopened after it
	swcClosedAfter = "LEGION-574" // at work when the stop committed, closed after it
)

// TestTheStopWalkCountsEachDescendantByItsStatusWhenTheStopCommitted reads the walk of gcStopped's
// stop (workflow.StopWalk). Dispatch's fan-out read each child of gcStopped when the stop committed:
// it passed through swcReopened, closed then and reopened after, and notified swcClosedAfter, at work
// then and closed after. So the walk at the stop's move marks swcClosedAfter and answers swcReopened
// as closed, whatever Dispatch shows of them now. The control is the walk with no move event to order
// by, which counts each child by what Dispatch shows now.
func TestTheStopWalkCountsEachDescendantByItsStatusWhenTheStopCommitted(t *testing.T) {
	t.Parallel()
	board := &gcBoard{issues: map[string]*gcBoardIssue{}, events: map[gcEventKey]json.RawMessage{}, nextID: 7000}
	board.put(gcStopped, "in_progress", "", false)
	board.put(swcReopened, "in_progress", gcStopped, true)
	board.put(swcClosedAfter, "in_progress", gcStopped, true)
	board.statusMove(swcReopened, gcStopped, record.DoneStatus)
	board.statusMove(swcClosedAfter, gcStopped, "in_progress")
	move := board.statusMove(gcStopped, "", "backlog")
	board.statusMove(swcReopened, gcStopped, "todo")
	board.statusMove(swcClosedAfter, gcStopped, record.DoneStatus)
	for _, walk := range []struct {
		name            string
		move            int64
		targets, closed []string
	}{
		{name: "at the stop's move", move: move.Event, targets: []string{swcClosedAfter}, closed: []string{swcReopened}},
		{name: "control: with no move event", targets: []string{swcReopened}, closed: []string{swcClosedAfter}},
	} {
		targets, _, _, closed, err := workflow.StopWalk(t.Context(), board, "LEGION", gcStopped, false, walk.move)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(targets, walk.targets) || !slices.Equal(closed, walk.closed) {
			t.Errorf("the walk of the stop of %s %s marks %v and answers %v as closed, want %v marked and %v closed",
				gcStopped, walk.name, targets, closed, walk.targets, walk.closed)
		}
	}
}

// requireClosedRootRuns holds key, closed in Dispatch when the stop of gcStopped committed, as it ran
// before the daemon read its close: unmarked, at its work, with its working claim held, no release,
// no suspend, no request that ends its session and no stop fence for gcStopped.
func (r *gcRig) requireClosedRootRuns(stage, key string) {
	r.t.Helper()
	r.requireUntouched(stage, key, "")
	if ends := r.sessionEnds(key, 0); ends != 0 {
		r.t.Errorf("%s: %d requests end the session of %s, which Dispatch closed before the stop; want none", stage, ends, key)
	}
	if state := r.implementerState(key); state != "working" {
		r.t.Errorf("%s: the implementer claim of %s is %q, want it still working", stage, key, state)
	}
	if seen, found := r.stopsSeen(key)[gcStopped]; found {
		r.t.Errorf("%s: %s holds the stop fence of %s at %d, which Dispatch closed before the stop; want none", stage, key, gcStopped, seen.BySeq)
	}
}

// swcMember is a running member of gcParent's own tree, closed in Dispatch before gcParent's stop.
const swcMember = "LEGION-572"

// TestARootStopLeavesAMemberOfItsTreeClosedInDispatchBeforeTheDaemonReadsItsClose stops gcParent, the
// root of its own tree, by a person's backlog or by the removal of its legion label. swcMember runs in
// gcParent's tree with a working implementer and an open flow run, and Dispatch closed it before the
// stop committed; the daemon has not read that close. The stop covers the open descendants of its
// issue (R36), so neither the stop nor the root's leave, which ends the runs and sessions of the
// tree's members, may take swcMember: no stop mark, no stop fence of gcParent, its flow run and
// working claim kept, and no request that ends its session or suspends it. When the daemon then reads
// swcMember's close, swcMember closes, stopped by no one. gcSibling, a running member that Dispatch
// shows open, is the control: the stop marks it and ends its run and session.
func TestARootStopLeavesAMemberOfItsTreeClosedInDispatchBeforeTheDaemonReadsItsClose(t *testing.T) {
	t.Parallel()
	for _, stop := range []struct {
		name    string
		status  string
		labeled bool
		changed string
	}{
		{name: "person's backlog", status: "backlog", labeled: true, changed: "status"},
		{name: "label removal", status: "in_progress", labeled: false, changed: "labels"},
	} {
		t.Run(stop.name, func(t *testing.T) {
			t.Parallel()
			r := newGCRig(t, gcLocal, gcShapes[0], gcParent, "")
			r.queue.work.dispatch = sjsBoard{r.board}
			r.runningMember(swcMember, gcParent, "Y7")
			for _, key := range []string{gcSibling, swcMember} {
				if _, err := r.pool.Exec(t.Context(), `insert into flow_runs (project, issue, began_at, began_by)
					values ('LEGION', $1, now(), 'admission')`, key); err != nil {
					t.Fatalf("open the flow run of %s: %v", key, err)
				}
			}
			r.board.setStatus(swcMember, record.DoneStatus)
			own := r.board.store(swcMember, "issue.closed", gcPerson, map[string]any{"key": swcMember, "title": swcMember,
				"status": record.DoneStatus, "rank": "Y7", "labels": []string{}, "resolved_repo": gcRepo, "changed": []string{"status"},
				"parent": gcParent})
			r.board.mu.Lock()
			r.board.issues[gcParent].status, r.board.issues[gcParent].labeled = stop.status, stop.labeled
			r.board.mu.Unlock()
			labels := []string{}
			if stop.labeled {
				labels = []string{dispatch.LegionLabel}
			}
			payload := map[string]any{"key": gcParent, "title": gcParent, "status": stop.status, "rank": "T", "labels": labels,
				"resolved_repo": gcRepo, "changed": []string{stop.changed}}
			if !stop.labeled {
				payload["legion_label_change"] = "removed"
			}
			r.read(r.board.store(gcParent, "issue.updated", gcPerson, payload))

			stage := "after the root's stop"
			if got := readIssue(t, r.pool, swcMember); got == nil || got.StoppedBy != "" || got.Phase != phase.Implementing ||
				got.Status != "in_progress" {
				t.Errorf("%s: %s, which Dispatch closed before the stop, stands as %+v; want it at implementing/in_progress, stopped by no one", stage, swcMember, got)
			}
			if open := r.openFlowRuns(swcMember); open != 1 {
				t.Errorf("%s: %s has %d open flow runs, want its one run kept", stage, swcMember, open)
			}
			if state := r.implementerState(swcMember); state != "working" {
				t.Errorf("%s: the implementer claim of %s is %q, want it still working", stage, swcMember, state)
			}
			if ends := r.sessionEnds(swcMember, 0); ends != 0 {
				t.Errorf("%s: %d requests end the session of %s, which Dispatch closed before the stop; want none", stage, ends, swcMember)
			}
			if suspends := r.outbox(swcMember)[string(record.OutboxKindIssueSuspend)]; suspends != 0 {
				t.Errorf("%s: %s has %d issue_suspend rows, want none", stage, swcMember, suspends)
			}
			if seen, found := r.stopsSeen(swcMember)[gcParent]; found {
				t.Errorf("%s: %s holds the stop fence of %s at %d, which Dispatch closed before the stop; want none", stage, swcMember, gcParent, seen.BySeq)
			}
			if got := readIssue(t, r.pool, gcSibling); got == nil || got.StoppedBy != gcParent {
				t.Errorf("%s: the open member %s stands as %+v; want it stopped by %s", stage, gcSibling, got, gcParent)
			}
			if open := r.openFlowRuns(gcSibling); open != 0 {
				t.Errorf("%s: the open member %s has %d open flow runs; want its run ended", stage, gcSibling, open)
			}
			if ends := r.sessionEnds(gcSibling, 0); ends == 0 {
				t.Errorf("%s: no request ends the session of the open member %s; want its session ended", stage, gcSibling)
			}

			r.readWithAdmission(own)
			stage = "after the daemon reads the close of " + swcMember
			if got := readIssue(t, r.pool, swcMember); got == nil || got.Phase != phase.Done || got.Status != record.DoneStatus ||
				got.StoppedBy != "" || got.LastDispatchSeq != own.Revision {
				t.Errorf("%s: %s stands as %+v, want it closed at done/done at its close's revision %d, stopped by no one", stage, swcMember, got, own.Revision)
			}
		})
	}
}
