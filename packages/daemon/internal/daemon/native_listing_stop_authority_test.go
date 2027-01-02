package daemon

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

var nativeReadmitController = dispatch.Actor{Kind: "session", ID: "ses-controller"}

func nativeReadmitControllerFields() map[string]any {
	return map[string]any{"status_role": string(claim.RoleController)}
}

// nativeStopNotice is the issue.stopped notice of the stop of nativeReadmitSource that reached key at seq.
func nativeStopNotice(key string, seq, bySeq int64) json.RawMessage {
	return issueEvent(key, seq, intake.StopReachedEventType, nativeReadmitPerson,
		map[string]any{"by": nativeReadmitSource, "by_seq": bySeq, "cause": "backlog"})
}

// TestANativeListingReadmitsARootOnlyOnATodoThatMayOutdateTheStopBeforeIt: G is a done root at 1;
// a stop of OTHER-1 reached G at 2, its notice not yet delivered, and G moved back to todo at 3. The
// native listing at 5 comes first. A re-admission there records 3 (TodoMoveSeq, ReadmittedSeq), and
// settleStopReached then refuses the notice at 2 on the sequence alone. The controller cannot resume
// a stopped root (workflow authorizedStoppedTodo), so on its todo the listing must not re-admit G:
// the late stop holds, and a later listing does not re-admit G either. A person's todo resumes G past
// the stop, and the controller's todo with no stop before it re-admits G as before.
func TestANativeListingReadmitsARootOnlyOnATodoThatMayOutdateTheStopBeforeIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		mover    dispatch.Actor
		fields   map[string]any
		stopped  bool
		readmits bool
	}{
		{name: "the controller's todo after the stop", mover: nativeReadmitController, fields: nativeReadmitControllerFields(), stopped: true},
		{name: "control: a person's todo after the stop", mover: nativeReadmitPerson, stopped: true, readmits: true},
		{name: "control: the controller's todo with no stop before it", mover: nativeReadmitController, fields: nativeReadmitControllerFields(),
			readmits: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			second := nativeReadmitNote(nativeReadmitEarlySeq)
			if tc.stopped {
				second = nativeReadmitStop(nativeReadmitEarlySeq, 14)
			}
			log := []json.RawMessage{second, nativeStatusMove(nativeReadmitKey, nativeReadmitMoveSeq, tc.mover, "todo", tc.fields),
				nativeReadmitNote(nativeReadmitLateSeq), nativeReadmitNote(nativeReadmitListedSeq)}
			r := newNativeReadmitRig(t, log, nil)
			r.list()
			if tc.readmits {
				r.requireReadmitted(r.issue())
			}
			if tc.stopped {
				r.notice(nativeReadmitEarlySeq)
			}
			got := r.issue()
			if tc.readmits {
				if got.StoppedBy != "" || !record.InWorkflow(got) || got.Generation != 2 {
					t.Fatalf("%s re-admitted on its todo at %d stands at generation %d, stopped by %q, in the workflow %t; want its run of generation 2 to go on",
						nativeReadmitKey, nativeReadmitMoveSeq, got.Generation, got.StoppedBy, record.InWorkflow(got))
				}
				return
			}
			for pass, what := range []string{"after the late stop", "after a second listing"} {
				if pass == 1 {
					r.list()
					got = r.issue()
				}
				if record.InWorkflow(got) || got.Generation != 1 || got.ReadmittedSeq == nativeReadmitMoveSeq {
					t.Fatalf("%s %s, whose stop at %d came before the controller's todo at %d, stands at generation %d, re-admitted at %d, "+
						"stopped by %q, in the workflow %t; want the stop to hold: generation 1, out of the workflow, not re-admitted on the controller's todo",
						nativeReadmitKey, what, nativeReadmitEarlySeq, nativeReadmitMoveSeq, got.Generation, got.ReadmittedSeq, got.StoppedBy,
						record.InWorkflow(got))
				}
			}
		})
	}
}

func TestANativeListingDoesNotReadmitARootOnAnUnauthorizedTodoAfterItsOwnPark(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		mover    dispatch.Actor
		readmits bool
		unlabels bool
	}{
		{name: "daemon Todo", mover: dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(nativeReadmitKey)}},
		{name: "direct person Todo", mover: nativeReadmitPerson, readmits: true},
		{name: "controller Todo after removing the legion label", mover: nativeReadmitController, unlabels: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stop := nativeStatusMove(nativeReadmitKey, nativeReadmitEarlySeq, nativeReadmitPerson, "backlog", nil)
			var moveFields map[string]any
			if tc.unlabels {
				stop = nativeStatusMove(nativeReadmitKey, nativeReadmitEarlySeq, nativeReadmitPerson, record.DoneStatus,
					map[string]any{"labels": []string{}, "changed": []string{"labels"}, "legion_label_change": "removed"})
				moveFields = nativeReadmitControllerFields()
				moveFields["changed"] = []string{"status", "labels"}
				moveFields["legion_label_change"] = "added"
			}
			r := newNativeReadmitRig(t, []json.RawMessage{
				stop,
				nativeStatusMove(nativeReadmitKey, nativeReadmitMoveSeq, tc.mover, "todo", moveFields),
				nativeReadmitNote(nativeReadmitListedSeq),
			}, nil)
			r.list()
			got := r.issue()
			if tc.readmits {
				r.requireReadmitted(got)
				return
			}
			if got.Generation != 1 || got.ReadmittedSeq != 0 || record.InWorkflow(got) {
				t.Fatalf("listing resumed the root at revision %d, generation %d past its own unread stop; want generation 1 held out of the workflow",
					got.ReadmittedSeq, got.Generation)
			}
			if owed := r.readOwed(); owed != nativeReadmitListedSeq {
				t.Fatalf("the issue worker owes revision %d after the listing, want %d", owed, nativeReadmitListedSeq)
			}
		})
	}
}

func TestAListingTodoProofIgnoresEventFieldsAfterItsRevision(t *testing.T) {
	t.Parallel()
	recorded := record.Issue{Key: nativeReadmitKey, Tree: nativeReadmitKey, Project: "LEGION",
		Phase: phase.Done, Status: record.DoneStatus, HandedOver: true, LastDispatchSeq: 1}
	events := []json.RawMessage{
		nativeReadmitStop(2, 14),
		nativeStatusMove(nativeReadmitKey, 3, nativeReadmitPerson, "todo", nil),
		json.RawMessage(`{"seq":4,"type":17}`),
	}
	w := &workflowRuntime{dispatchProject: "LEGION"}
	if resumes, err := w.todoOutdatesStops(recorded, events, 3); err != nil || !resumes {
		t.Errorf("the person's Todo at 3 must outdate the known stop: resumes = %t, err = %v", resumes, err)
	}
	if replay, err := stopsAfterTodo(recorded, events, 3, 3); err != nil || len(replay) != 0 {
		t.Errorf("the listing at 3 must ignore event 4: replay = %+v, err = %v", replay, err)
	}
	if _, err := stopsAfterTodo(recorded, events, 3, 4); err == nil {
		t.Error("the listing at 4 accepted the malformed event at its own revision")
	}
}

// TestAListingTodoOutdatesAStopBeforeItOnlyWithTheAuthorityToResumeIt is todoOutdatesStops on its
// own: a stop notice after the record and below the move back to todo is outdated only by a todo
// that resumes a stopped issue (workflow.StoppedTodoEvent): a person's move, or the controller's
// move of a child, read from the stored event.
func TestAListingTodoOutdatesAStopBeforeItOnlyWithTheAuthorityToResumeIt(t *testing.T) {
	t.Parallel()
	const root, child = nativeReadmitKey, "LEGION-209"
	under := root
	for _, tc := range []struct {
		name     string
		child    bool
		recorded int64
		log      func(key string) []json.RawMessage
		want     bool
	}{
		{name: "the controller's todo of a root after a stop", want: false, log: func(key string) []json.RawMessage {
			return []json.RawMessage{nativeStopNotice(key, 2, 14), nativeStatusMove(key, 3, nativeReadmitController, "todo", nativeReadmitControllerFields())}
		}},
		{name: "the controller's todo of a root after a stop with no source", want: false, log: func(key string) []json.RawMessage {
			return []json.RawMessage{issueEvent(key, 2, intake.StopReachedEventType, nativeReadmitPerson, map[string]any{"cause": "backlog"}),
				nativeStatusMove(key, 3, nativeReadmitController, "todo", nativeReadmitControllerFields())}
		}},
		{name: "a person's todo of a root after a stop", want: true, log: func(key string) []json.RawMessage {
			return []json.RawMessage{nativeStopNotice(key, 2, 14), nativeStatusMove(key, 3, nativeReadmitPerson, "todo", nil)}
		}},
		{name: "the controller's todo of a child after a stop", child: true, want: true, log: func(key string) []json.RawMessage {
			return []json.RawMessage{nativeStopNotice(key, 2, 14), nativeStatusMove(key, 3, nativeReadmitController, "todo", nativeReadmitControllerFields())}
		}},
		{name: "the controller's todo of a root with no stop before it", want: true, log: func(key string) []json.RawMessage {
			return []json.RawMessage{nativeStatusMove(key, 3, nativeReadmitController, "todo", nativeReadmitControllerFields()), nativeStopNotice(key, 4, 15)}
		}},
		{name: "the controller's todo of a root after a stop the record has passed", recorded: 2, want: true, log: func(key string) []json.RawMessage {
			return []json.RawMessage{nativeStopNotice(key, 2, 14), nativeStatusMove(key, 3, nativeReadmitController, "todo", nativeReadmitControllerFields())}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			recorded := record.Issue{Key: root, Tree: root, Project: "LEGION", Phase: phase.Done, Status: record.DoneStatus, HandedOver: true, LastDispatchSeq: 1}
			if tc.child {
				recorded = record.Issue{Key: child, Tree: root, Parent: &under, Project: "LEGION", Phase: phase.Done, Status: "backlog", LastDispatchSeq: 1}
			}
			if tc.recorded != 0 {
				recorded.LastDispatchSeq = tc.recorded
			}
			w := &workflowRuntime{dispatchProject: "LEGION"}
			got, err := w.todoOutdatesStops(recorded, tc.log(recorded.Key), 3)
			if err != nil || got != tc.want {
				t.Fatalf("todoOutdatesStops(%s at %d, todo at 3) = %t, %v; want %t", recorded.Key, recorded.LastDispatchSeq, got, err, tc.want)
			}
		})
	}
}

func TestAListingTreatsReopeningAClosedRootIntoBacklogAsAnotherStop(t *testing.T) {
	t.Parallel()
	const root = nativeReadmitKey
	recorded := record.Issue{Key: root, Tree: root, Project: "LEGION", Phase: phase.Done,
		Status: "backlog", DispatchStatus: "backlog", LastDispatchSeq: 1, HandedOver: true}
	log := []json.RawMessage{
		issueEvent(root, 2, "issue.closed", nativeReadmitPerson,
			map[string]any{"key": root, "status": record.DoneStatus, "labels": []string{dispatch.LegionLabel}}),
		nativeStatusMove(root, 3, nativeReadmitPerson, "backlog", map[string]any{"changed": []string{"status", "closed_at"}}),
		nativeStatusMove(root, 4, nativeReadmitController, "todo", nativeReadmitControllerFields()),
	}
	w := &workflowRuntime{dispatchProject: "LEGION"}
	if allowed, err := w.todoOutdatesStops(recorded, log, 4); err != nil || allowed {
		t.Fatalf("the controller's Todo after a close and a new park outruns the stop = %t, error = %v", allowed, err)
	}
	log[2] = nativeStatusMove(root, 4, nativeReadmitPerson, "todo", nil)
	if allowed, err := w.todoOutdatesStops(recorded, log, 4); err != nil || !allowed {
		t.Fatalf("the person's Todo after a close and a new park resumes the root = %t, error = %v", allowed, err)
	}
}

// TestAListingWithholdsNoRunningRootOutsideVerificationForAMoveProof: listingReadmits decides
// whether the native listing (reconcileTaskAdmission) holds a root's todo until its event log
// proves the move back to todo, and withholds the listing otherwise. The task admission attaches a
// history read (TaskRootHistory) to any root that began work, running or not. A root admission
// re-admits on its listing only where admission's eligibility holds (admit.NativeOrdinaryRootAdmission:
// a verifying root whose history read covers exactly the record up to the todo), so an implementing
// root's level todo listing must not be held for a move proof it does not need.
func TestAListingWithholdsNoRunningRootOutsideVerificationForAMoveProof(t *testing.T) {
	t.Parallel()
	const root = nativeReadmitKey
	listed := func(after int64) intake.DispatchIssue {
		return intake.DispatchIssue{Key: root, Seq: 3, Status: "todo", HandedOver: true,
			TaskRootHistory: &intake.TaskRootHistoryRead{After: after, Through: 3}}
	}
	running := func(at phase.Phase) record.Issue {
		return record.Issue{Key: root, Tree: root, Project: "LEGION", Phase: at, Status: "in_progress", DispatchStatus: "todo",
			HandedOver: true, LastDispatchSeq: 1, Generation: 1}
	}
	for _, tc := range []struct {
		name     string
		recorded record.Issue
		listed   intake.DispatchIssue
		want     bool
	}{
		{name: "an implementing root's level todo listing", recorded: running(phase.Implementing), listed: listed(1), want: false},
		{name: "control: a verifying root whose history covers the record", recorded: running(phase.Verifying), listed: listed(1), want: true},
		{name: "a verifying root whose history starts elsewhere", recorded: running(phase.Verifying), listed: listed(0), want: false},
		{name: "control: a done root with no history read", recorded: record.Issue{Key: root, Tree: root, Project: "LEGION", Phase: phase.Done,
			Status: record.DoneStatus, HandedOver: true, LastDispatchSeq: 1, Generation: 1},
			listed: intake.DispatchIssue{Key: root, Seq: 3, Status: "todo", HandedOver: true}, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := listingReadmits(tc.recorded, tc.listed); got != tc.want {
				t.Fatalf("listingReadmits(%s at %s/%s, recorded %d; listed todo at %d, history %+v) = %t, want %t", tc.recorded.Key,
					tc.recorded.Phase, tc.recorded.Status, tc.recorded.LastDispatchSeq, tc.listed.Seq, tc.listed.TaskRootHistory, got, tc.want)
			}
		})
	}
}

// TestANativeListingNamesTheMoveIntoAParkNotALaterMoveBetweenParkedStatuses reads the listing's proof
// of a park (listedChange) for a running issue whose event log shows more than one parked status since
// its record. Dispatch stops work only at a move into a parked status from a status outside them
// (api/core issue_stop_fanout.go stopCauseOf), so the proof is that move and its mover, not a later
// move between two parked statuses: a stop at the later move would name a later editor and fence a
// later sequence than the one Dispatch's notices of the park carry. A move to todo between them ends
// the park, and the next park is the proof. Where the record's copy of Dispatch's status is parked
// already, the park came at or before the record's own sequence, and the proof reads it from the
// whole event log (R53: a missed park is taken at its own event, with its own actor).
func TestANativeListingNamesTheMoveIntoAParkNotALaterMoveBetweenParkedStatuses(t *testing.T) {
	t.Parallel()
	const key = "CAPTURE-972"
	first := dispatch.Actor{Kind: "user", ID: "first-person"}
	later := dispatch.Actor{Kind: "user", ID: "later-person"}
	session := dispatch.Actor{Kind: "session", ID: "ses_worker"}
	move := func(seq int64, by dispatch.Actor, status string) json.RawMessage {
		return nativeStatusMove(key, seq, by, status, nil)
	}
	for _, tc := range []struct {
		name       string
		copied     string
		since      int64
		log        []json.RawMessage
		listed     string
		seq        int64
		by         dispatch.Actor
		readsWhole bool
	}{
		{name: "a person's backlog, then another person's icebox", copied: "in_progress", since: 1,
			log: []json.RawMessage{move(2, first, "backlog"), move(3, later, "icebox")}, listed: "icebox", seq: 2, by: first},
		{name: "a session's icebox, then a person's triage and backlog", copied: "in_progress", since: 1,
			log: []json.RawMessage{move(2, session, "icebox"), move(3, later, "triage"), move(4, later, "backlog")}, listed: "backlog", seq: 2, by: session},
		{name: "control: a backlog, a todo, then an icebox", copied: "in_progress", since: 1,
			log: []json.RawMessage{move(2, first, "backlog"), move(3, later, "todo"), move(4, later, "icebox")}, listed: "icebox", seq: 4, by: later},
		{name: "the record's copy of Dispatch's status shows the park already", copied: "backlog", since: 2,
			log: []json.RawMessage{move(2, first, "backlog"), move(3, later, "icebox")}, listed: "icebox", seq: 2, by: first, readsWhole: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			client := &eventLogDispatch{logs: map[string][]json.RawMessage{key: tc.log}}
			w := &workflowRuntime{dispatch: client}
			recorded := record.Issue{Key: key, Tree: key, Project: "CAPTURE", Title: key, Phase: phase.Implementing, Generation: 1,
				Status: "in_progress", DispatchStatus: tc.copied, LastDispatchSeq: tc.since, HandedOver: true}
			events := tc.log[tc.since-1:]
			listed := intake.DispatchIssue{Key: key, Seq: int64(len(tc.log)) + 1, Status: tc.listed, Title: key, HandedOver: true, Listed: true}
			change, _, _, err := w.listedChange(t.Context(), recorded, listed, events, true)
			if err != nil {
				t.Fatalf("the listing's proof of the park of %s: %v", key, err)
			}
			if change == nil || change.Seq != tc.seq || change.Actor.Kind != tc.by.Kind || change.Actor.ID != tc.by.ID {
				t.Fatalf("the listing's proof of the park of %s = %+v, want the move at %d by %s %s", key, change, tc.seq, tc.by.Kind, tc.by.ID)
			}
			if got := client.logReads[key]; (got != 0) != tc.readsWhole {
				t.Fatalf("the listing read the event log of %s %d times, want a read only where the record's copy shows the park already (%t)",
					key, got, tc.readsWhole)
			}
		})
	}
}
