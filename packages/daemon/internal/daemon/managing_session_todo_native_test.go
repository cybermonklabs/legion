package daemon

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

var (
	nativeManager    = dispatch.Actor{Kind: "session", ID: managingSession}
	nativePerson     = dispatch.Actor{Kind: "user", ID: "a-person"}
	nativeController = dispatch.Actor{Kind: "session", ID: "ses-controller"}
)

func nativeChildMove(seq int64, actor dispatch.Actor, status, statusRole string, changed ...string) json.RawMessage {
	fields := map[string]any{"parent": doorRoot, "rank": "V", "labels": []string{}}
	if statusRole != "" {
		fields["status_role"] = statusRole
	}
	if len(changed) != 0 {
		fields["changed"] = changed
	}
	return nativeStatusMove(doorChild, seq, actor, status, fields)
}

type nativeChildRig struct {
	*childArchitectRig
	board *nativeStopBoard
	queue *taskIssueQueue
}

func newNativeChildRig(t *testing.T) *nativeChildRig {
	t.Helper()
	rig := newChildArchitectRig(t)
	board := &nativeStopBoard{events: map[int64]json.RawMessage{}, children: map[string][]dispatch.IssueSummary{}}
	return &nativeChildRig{childArchitectRig: rig, board: board, queue: nativeStopQueue(t, rig.pool, rig.records, board, rig.handlers...)}
}

func newNativeRunningChild(t *testing.T) *nativeChildRig {
	t.Helper()
	rig := newNativeChildRig(t)
	rig.deliver(2, nativeChildMove(2, doorRootArchitect, "todo", ""), "todo", 2)
	if got := readIssue(t, rig.pool, doorChild); got == nil || !record.InWorkflow(*got) {
		t.Fatalf("premise: the released child stands %+v, want it in the workflow", got)
	}
	return rig
}

func (r *nativeChildRig) deliver(seq int64, event json.RawMessage, status string, revision int64) {
	r.t.Helper()
	if event != nil {
		r.board.events[1000+seq] = event
	}
	r.dispatch.issue = childAt(status, revision)
	snapshot := dispatch.WorkflowSnapshot{Issue: doorChild, Project: "LEGION", Open: status != record.DoneStatus, Status: status,
		Revision: revision, Parent: &dispatch.WorkflowTaskReference{Issue: doorRoot, TaskKey: "default/child"}}
	if _, err := r.queue.applyLifecycle(r.t.Context(), snapshot, nativeLifecycleHint(doorChild, seq)); err != nil {
		r.t.Fatalf("the native worker's apply of %s at %d: %v", doorChild, seq, err)
	}
	r.drain()
}

// TestANativeManagingSessionsTodoReentersTheChildItParkedOnce: on the new daemon's route the
// managing session's todo of the child it parked, which Dispatch commits with the session as its
// actor and no status_role, reaches the workflow through the native issue worker and re-enters the
// child once, at its own revision, with no backlog written back. The redelivered todo, and the same
// todo read again after the child was parked again, re-enter nothing more.
func TestANativeManagingSessionsTodoReentersTheChildItParkedOnce(t *testing.T) {
	t.Parallel()
	rig := newNativeRunningChild(t)
	rig.deliver(3, nativeChildMove(3, nativeManager, "backlog", "managing_parent"), "backlog", 3)
	parked := readIssue(t, rig.pool, doorChild)
	if parked.Phase != phase.Done || parked.Status != "backlog" || parked.StoppedBy != "" {
		t.Fatalf("premise: the managing park left the child %s/%s stopped by %q, want done/backlog with no mark", parked.Phase, parked.Status, parked.StoppedBy)
	}

	writes := len(rig.dispatch.statuses)
	rig.deliver(4, nativeChildMove(4, nativeManager, "todo", ""), "todo", 4)
	child := readIssue(t, rig.pool, doorChild)
	if !record.InWorkflow(*child) || child.Generation != parked.Generation+1 || child.LastDispatchSeq != 4 {
		t.Fatalf("the managing session's todo left the child %s/%s at generation %d, sequence %d; want it re-entered at generation %d at sequence 4",
			child.Phase, child.Status, child.Generation, child.LastDispatchSeq, parked.Generation+1)
	}
	if back := rig.dispatch.statuses[writes:]; slices.Contains(back, "backlog") {
		t.Fatalf("after the managing session's todo the daemon wrote statuses %v, want no backlog", back)
	}

	rig.deliver(4, nil, "todo", 4)
	if got := readIssue(t, rig.pool, doorChild); got.Generation != child.Generation || !record.InWorkflow(*got) {
		t.Fatalf("the redelivered todo left the child %s/%s at generation %d, want generation %d kept", got.Phase, got.Status, got.Generation, child.Generation)
	}

	rig.deliver(5, nativeChildMove(5, nativeManager, "backlog", "managing_parent"), "backlog", 5)
	again := readIssue(t, rig.pool, doorChild)
	if again.Phase != phase.Done || again.Status != "backlog" {
		t.Fatalf("premise: the second managing park left the child %s/%s, want done/backlog", again.Phase, again.Status)
	}
	rig.deliver(4, nil, "backlog", 5)
	if got := readIssue(t, rig.pool, doorChild); got.Phase != phase.Done || got.Status != "backlog" || got.Generation != again.Generation {
		t.Fatalf("the todo at 4 read again after the park at 5 moved the child to %s/%s at generation %d, want it parked at generation %d",
			got.Phase, got.Status, got.Generation, again.Generation)
	}
}

// TestANativeManagingSessionsTodoKeepsAnotherStopAndARunningChild: through the native issue worker
// the managing session's todo clears no stop that a person's or the controller's park made, so the
// child stays held, and a running child keeps its run.
func TestANativeManagingSessionsTodoKeepsAnotherStopAndARunningChild(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		park json.RawMessage
	}{
		{name: "a person's park", park: nativeChildMove(3, nativePerson, "backlog", "")},
		{name: "the controller's park", park: nativeChildMove(3, nativeController, "backlog", string(claim.RoleController))},
		{name: "a running child"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newNativeRunningChild(t)
			seq := int64(3)
			if tc.park != nil {
				rig.deliver(3, tc.park, "backlog", 3)
				if held := readIssue(t, rig.pool, doorChild); held.StoppedBy != doorChild || held.Phase != phase.Done {
					t.Fatalf("premise: %s left the child %s/%s stopped by %q, want done and held by its own stop", tc.name, held.Phase, held.Status, held.StoppedBy)
				}
				seq = 4
			}
			before := readIssue(t, rig.pool, doorChild)
			rig.deliver(seq, nativeChildMove(seq, nativeManager, "todo", ""), "todo", seq)
			got := readIssue(t, rig.pool, doorChild)
			if got.Generation != before.Generation || got.Phase != before.Phase || got.StoppedBy != before.StoppedBy || got.StopSeq != before.StopSeq {
				t.Fatalf("after %s the managing session's todo moved the child from %s at generation %d stopped by %q at %d to %s at generation %d stopped by %q at %d; want it kept",
					tc.name, before.Phase, before.Generation, before.StoppedBy, before.StopSeq, got.Phase, got.Generation, got.StoppedBy, got.StopSeq)
			}
		})
	}
}

// TestANativeManagingSessionsReopenOfAClosedChildReentersIt: the child's run ended and Dispatch
// closed it. The managing session's move of it back to todo reopens it, and the native issue worker
// gives that todo to the workflow as for a parked child: the child re-enters at its next generation.
// No person's reopen is read here, so no failure of the closed period is carried.
func TestANativeManagingSessionsReopenOfAClosedChildReentersIt(t *testing.T) {
	t.Parallel()
	rig := newNativeChildRig(t)
	closed := rig.member(doorChild, doorRoot, phase.Done, record.DoneStatus, "V")
	closed.DispatchStatus, closed.LastDispatchSeq = record.DoneStatus, 2
	rig.put(closed)
	rig.deliver(3, nativeChildMove(3, nativeManager, "todo", "", "status", "closed_at"), "todo", 3)
	got := readIssue(t, rig.pool, doorChild)
	if !record.InWorkflow(*got) || got.Generation != closed.Generation+1 || got.LastDispatchSeq != 3 || got.StoppedBy != "" {
		t.Fatalf("the managing session's reopen left the closed child %s/%s at generation %d, sequence %d, stopped by %q; want it re-entered at generation %d at sequence 3",
			got.Phase, got.Status, got.Generation, got.LastDispatchSeq, got.StoppedBy, closed.Generation+1)
	}
}

func TestANativePersonsTodoContinuesAMergedChildOnce(t *testing.T) {
	t.Parallel()
	const (
		closeSeq, failSeq, todoSeq = 2, 3, 4
		check                      = "verify-doc"
		receipt                    = "7ac44e3d-ff55-4eab-918b-336a1ab25c99"
		merge                      = "8d393bec13e211a3d9c8d00b5ea2fa543897ebea"
	)
	move := nativeLifecycleHint(doorChild, todoSeq)
	reload := intake.IssueHint{Issue: doorChild, Revision: todoSeq, Reload: true}
	for _, tc := range []struct {
		name   string
		first  intake.IssueHint
		replay intake.IssueHint
	}{
		{"event then snapshot reload", move, reload},
		{"snapshot reload then event", reload, move},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			rig := newNativeChildRig(t)
			closed := rig.member(doorChild, doorRoot, phase.Done, record.DoneStatus, "V")
			closed.DispatchStatus, closed.LastDispatchSeq = record.DoneStatus, closeSeq
			closedAt := time.Date(2026, 10, 23, 17, 0, closeSeq, 0, time.UTC)
			closed.ClosedOnChecksAt = &closedAt
			closed.Merge = record.Merge{Number: 12, Repo: closed.Repo, Base: "main", Head: "4d393bec13e211a3d9c8d00b5ea2fa543897ebea", SHA: merge,
				HeadConfirmed: true, MergedAt: closedAt.Add(-time.Minute)}
			rig.put(closed)
			root := readIssue(t, rig.pool, doorRoot)

			rig.board.events[1000+closeSeq] = issueEvent(doorChild, closeSeq, "issue.closed",
				dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession("LEGION")}, map[string]any{
					"key": doorChild, "parent": doorRoot, "status": record.DoneStatus, "closed_at": closedAt,
					"close": map[string]any{"disposition": "verified", "request_id": "ebdda92b-6eba-4bfc-b08e-890681975db9"},
				})
			rig.board.events[1000+failSeq] = issueEvent(doorChild, failSeq, "result.recorded", nativePerson, map[string]any{
				"issue": doorChild, "check_issue": doorChild, "result_id": receipt, "check_block_id": check, "verdict": "fail", "commit_sha": merge,
			})
			rig.board.events[move.Event] = nativeChildMove(todoSeq, nativePerson, "todo", "", "status", "closed_at")

			snapshot := dispatch.WorkflowSnapshot{Issue: doorChild, Project: "LEGION", Open: true, Status: "todo", Revision: todoSeq,
				Parent: &dispatch.WorkflowTaskReference{Issue: doorRoot, TaskKey: "default/child"},
				People: &dispatch.WorkflowPeople{Status: dispatch.WorkflowStatus{
					Value: "todo", IssueRevision: todoSeq,
					Changed: &dispatch.WorkflowPeopleSource{EventID: move.Event, Sequence: todoSeq, Actor: nativePerson, At: closedAt.Add(2 * time.Second)},
				}},
			}
			rig.queue.client = missedCancellationSnapshots{snapshot: snapshot}
			var authors []string
			rig.queue.lifecycleHandlers = append(rig.queue.lifecycleHandlers, taskLifecycleFactWrite(func(ctx context.Context, _ pgx.Tx, fact intake.Fact) error {
				if issue, ok := fact.(intake.DispatchIssue); ok && issue.Key == doorChild && issue.Seq == todoSeq {
					intake.OnCommitBeforeNextFact(ctx, func() { authors = append(authors, issue.DispatchUser()) })
				}
				return nil
			}))

			for _, hint := range []intake.IssueHint{tc.first, tc.replay} {
				if err := rig.queue.reconcile(ctx, hint); err != nil {
					t.Fatalf("reconcile the child's todo at sequence %d (reload=%t): %v", todoSeq, hint.Reload, err)
				}
				got := readIssue(t, rig.pool, doorChild)
				if got == nil || !record.InWorkflow(*got) || got.Parent == nil || *got.Parent != doorRoot || got.Tree != doorRoot ||
					got.Generation != closed.Generation+1 || got.ReadmittedSeq != todoSeq || got.LastDispatchSeq != todoSeq {
					t.Fatalf("child after todo at %d (reload=%t) = %+v, want one reentry under %s at generation %d", todoSeq, hint.Reload, got, doorRoot, closed.Generation+1)
				}
				if !slices.Equal(authors, []string{nativePerson.ID}) {
					t.Fatalf("applied todo at %d (reload=%t) had authors %v, want one move by %q", todoSeq, hint.Reload, authors, nativePerson.ID)
				}
				work, err := store.ReadOnly(ctx, rig.pool, "read the child's carried work", func(ctx context.Context, tx pgx.Tx) ([]record.Defect, error) {
					return rig.records.Defects(ctx, tx, doorChild)
				})
				if err != nil {
					t.Fatal(err)
				}
				work = slices.DeleteFunc(work, func(defect record.Defect) bool { return defect.Result != receipt })
				if len(work) != 1 || !work[0].Open() || work[0].Issue != doorChild || work[0].Kind != record.DefectKindCheck ||
					work[0].Generation != closed.Generation || work[0].CarriedBy != got.Generation ||
					work[0].Check != check || work[0].Head != merge {
					t.Fatalf("work carried by %s at generation %d (reload=%t) = %+v, want one open defect from result %s at merge %s",
						doorChild, got.Generation, hint.Reload, work, receipt, merge)
				}
				var notices int
				if err := rig.pool.QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = 'notice' and payload->>'kind' = 'child-status'`,
					doorChild).Scan(&notices); err != nil {
					t.Fatal(err)
				}
				if notices != 1 {
					t.Fatalf("child reentry queued %d notices (reload=%t), want one", notices, hint.Reload)
				}
			}
			if got := readIssue(t, rig.pool, doorRoot); got == nil || got.Generation != root.Generation || got.Phase != root.Phase || got.Status != root.Status {
				t.Fatalf("parent after the child's reopen = %+v, want its work kept at generation %d in %s/%s", got, root.Generation, root.Phase, root.Status)
			}
		})
	}
}
