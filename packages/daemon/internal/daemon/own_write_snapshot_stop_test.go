package daemon

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAnIndependentRootsOlderTodoIsJudgedThroughTheWorkflowsRevision(t *testing.T) {
	t.Parallel()
	daemonWrite := dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(writeChild)}
	park := parentRootOrderMove(5, nativePerson, "backlog", "", "status")
	beforeTheUnlink := func(t *testing.T, r *parentRootOrderRig) {
		t.Helper()
		unlink, _, err := intake.DecodeDispatchEvent("CAPTURE", writeChild, r.board.logs[writeChild][3])
		if err != nil {
			t.Fatal(err)
		}
		if err := r.w.catchUpPendingOwnWrite(t.Context(), unlink.(intake.DispatchIssue)); err != nil {
			t.Fatalf("catch up the own write before the unlink at 4: %v", err)
		}
	}
	for _, tc := range []struct {
		name  string
		mover dispatch.Actor
		later json.RawMessage
		read  func(*testing.T, *parentRootOrderRig)
		want  func(*parentRootOrderRig)
	}{
		{name: "an own write before a delivered event", mover: daemonWrite, later: park, read: beforeTheUnlink, want: keptByTheLaterPark},
		{name: "an own write before a repository recovery's listing", mover: daemonWrite, later: park, want: keptByTheLaterPark,
			read: func(t *testing.T, r *parentRootOrderRig) {
				t.Helper()
				r.w.recovering = map[string]bool{"acme/widgets": true}
				r.w.recoverRepositories(t.Context())
				if r.w.recovering["acme/widgets"] {
					t.Fatal("acme/widgets is still to recover after the pass, want its listing applied")
				}
			}},
		{name: "a person's todo in the whole listing", mover: nativePerson, later: park, want: keptByTheLaterPark,
			read: func(t *testing.T, r *parentRootOrderRig) {
				t.Helper()
				if err := r.w.reconcile(t.Context()); err != nil {
					t.Fatalf("reconcile the listing at 4: %v", err)
				}
			}},
		{name: "an own write before a delivered event with only an edit after it", mover: daemonWrite,
			later: parentRootOrderMove(5, nativePerson, "todo", "", "title"), read: beforeTheUnlink,
			want: func(r *parentRootOrderRig) { r.resumed(3, 5, "") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newListingBehindWorkflowRig(t, tc.mover, tc.later)
			tc.read(t, r)
			tc.want(r)
		})
	}
}

func TestABootOnAListingOlderThanAParkResumesTheRootOnlyOnALaterTodo(t *testing.T) {
	t.Parallel()
	r := newListingBehindWorkflowRig(t, dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(writeChild)},
		parentRootOrderMove(5, nativePerson, "backlog", "", "status"))
	for pass := range 2 {
		if err := r.w.reconcileTaskAdmissionAtBoot(t.Context()); err != nil {
			t.Fatalf("boot pass %d on the listing at 4: %v", pass, err)
		}
		keptByTheLaterPark(r)
	}
	r.reconstruct()
	for _, seq := range []int64{4, 3} {
		if err := r.deliver(seq); err != nil {
			t.Fatalf("deliver the event at %d again: %v", seq, err)
		}
	}
	keptByTheLaterPark(r)

	r.board.logs[writeChild] = append(r.board.logs[writeChild], parentRootOrderMove(6, nativePerson, "todo", "", "status"))
	r.show(6)
	if err := r.deliver(6); err != nil {
		t.Fatalf("deliver the todo at 6: %v", err)
	}
	r.resumed(6, 6, "")
}

func newListingBehindWorkflowRig(t *testing.T, mover dispatch.Actor, later json.RawMessage) *parentRootOrderRig {
	t.Helper()
	r := newParentRootOrderRig(t, []json.RawMessage{
		parentRootOrderMove(3, mover, "todo", writeRoot, "status"),
		parentRootOrderMove(4, nativePerson, "todo", "", "parent"),
		later,
	})
	if mover.Kind == "session" {
		recordOwnWriteIn(t, r.w.pool, record.OwnWriteAsker{Issue: writeChild, ReadingSeq: 2, Status: "todo",
			Requester: record.RequesterPerson, Person: nativePerson.ID, Operation: "interrupted-todo-before-the-listing"})
	}
	r.show(4)
	listed := slices.DeleteFunc(slices.Clone(r.board.listed), func(summary dispatch.IssueSummary) bool { return summary.Key == writeTodo })
	r.show(5)
	r.board.listed = listed
	return r
}

func keptByTheLaterPark(r *parentRootOrderRig) {
	r.t.Helper()
	r.held(5, 5, "")
	if got := readIssue(r.t, r.w.pool, writeChild); got.Status != "backlog" || got.DispatchStatus != "backlog" {
		r.t.Fatalf("%s stands at %s, Dispatch's %s, after the park at 5, want backlog for both", writeChild, got.Status, got.DispatchStatus)
	}
	if !r.marks(3) || !r.marks(4) || !r.marks(5) {
		r.t.Fatalf("the original events are processed %t, %t and %t, want the todo at 3, the unlink at 4 and the park at 5 each taken once",
			r.marks(3), r.marks(4), r.marks(5))
	}
	if askers := ownWriteRowsIn(r.t, r.w.pool, writeChild); len(askers) != 0 {
		r.t.Fatalf("the superseded todo leaves the askers %q, want none for a later todo to take", askers)
	}
	id := ownWriteCatchUpID(writeChild, 3)
	applied, err := intake.Applied(r.t.Context(), r.w.pool, catchUpSource, []string{id})
	if err != nil {
		r.t.Fatal(err)
	}
	if applied[id] {
		r.t.Fatal("the superseded todo also consumed a synthetic own-write event")
	}
}
