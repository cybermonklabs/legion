package workflow

import (
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// runningChange is a rig whose child closed with its merge known (closedChild), and whose next
// change the controller's todo opened at changeGeneration with the controller's one request. The
// child then stands at at with status, in the record and in Dispatch, as a run with no plan rows
// stands once the status of its phase has reached Dispatch, held with hold where hold is not nil.
// It answers the rig, that request, and the child's gates as they stand.
func runningChange(t *testing.T, at phase.Phase, status string, hold *record.Hold) (*waitRig, requestSeen, map[record.DesignStep]record.DesignGate) {
	t.Helper()
	rig := newWaitRig(t, "")
	closedChild(t, rig, true)
	rig.fact(todoBy("controller", 2))
	rig.started(waitChild, changeGeneration, 1)
	requests := rig.requests(waitChild)
	if len(requests) != 1 || requests[0].role != claim.RoleController || requests[0].carriedBy != changeGeneration || requests[0].withdrawn != "" {
		t.Fatalf("the requests of %s once its change opened = %+v, want the controller's one request, open and carried by %d",
			waitChild, requests, changeGeneration)
	}
	child := rig.issue(waitChild)
	child.Phase, child.Hold, child.Status, child.DispatchStatus = at, hold, status, status
	seedAt(t, rig.pool, child, at)
	return rig, requests[0], gatesOf(t, rig.pool, waitChild)
}

// reassertions is how many of issue's status rows set status back (record.ReassertStatusRow).
func (r *waitRig) reassertions(issue, status string) int {
	r.t.Helper()
	var count int
	if err := r.pool.QueryRow(r.t.Context(), `select count(*) from outbox where kind = 'dispatch_status' and issue = $1
		and payload->>'kind' = $2 and payload->>'status' = $3`, issue, string(record.ReassertStatusRow), status).Scan(&count); err != nil {
		r.t.Fatalf("count the re-assertions of %s: %v", issue, err)
	}
	return count
}

// A todo on a child whose next change runs, in each phase of the change's work and whoever writes
// it, asks for the work that change is doing already, and only reasserts its status. The child
// stays on that change: at its generation, in its phase and at its status, with its change markers,
// its gates and the controller's one request carried by it, as they were. The record takes the
// observation, Dispatch at todo at its sequence, and one write sets the change's status back over
// the todo. Re-entered, the child ran a new generation that was no change, and its request moved
// there.
func TestATodoOnAChildWhoseNextChangeRunsKeepsThatChange(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		at            phase.Phase
		status, asker string
	}{
		{phase.Planning, "in_progress", "controller"},
		{phase.Implementing, "in_progress", "controller"},
		{phase.Implementing, "in_progress", "person"},
		{phase.Testing, "testing", "controller"},
		{phase.Reviewing, "needs_review", "controller"},
		{phase.Accepting, "needs_review", "controller"},
		{phase.Accepting, "needs_review", "operator"},
		{phase.Accepting, "needs_review", "person"},
		{phase.Retro, "retro", "controller"},
		{phase.Merging, "retro", "controller"},
	} {
		t.Run(fmt.Sprintf("the %s's todo in %s", tc.asker, tc.at), func(t *testing.T) {
			t.Parallel()
			rig, request, gates := runningChange(t, tc.at, tc.status, nil)
			before := rig.issue(waitChild)
			if got := rig.reassertions(waitChild, tc.status); got != 0 {
				t.Fatalf("%s holds %d re-assertions of %s before the todo, want none", waitChild, got, tc.status)
			}
			rig.fact(todoBy(tc.asker, before.LastDispatchSeq+1))
			got := rig.issue(waitChild)
			if got.Generation != changeGeneration || got.NextChange != changeGeneration || got.NextChanges != 1 || got.Phase != tc.at ||
				got.Status != tc.status || got.DispatchStatus != "todo" || got.LastDispatchSeq != before.LastDispatchSeq+1 {
				t.Fatalf("%s after the %s's todo stands at generation %d in %s with status %s, Dispatch at %s at sequence %d, change %d of %d; "+
					"want generation %d in %s with status %s, Dispatch at todo at sequence %d, on its first next change %d",
					waitChild, tc.asker, got.Generation, got.Phase, got.Status, got.DispatchStatus, got.LastDispatchSeq, got.NextChange, got.NextChanges,
					changeGeneration, tc.at, tc.status, before.LastDispatchSeq+1, changeGeneration)
			}
			if after := rig.requests(waitChild); len(after) != 1 || after[0] != request {
				t.Fatalf("the requests of %s after the %s's todo = %+v, want the controller's one request as it stood, %+v", waitChild, tc.asker, after, request)
			}
			if after := gatesOf(t, rig.pool, waitChild); !reflect.DeepEqual(after, gates) {
				t.Fatalf("the gates of %s after the %s's todo = %+v, want them as they stood, %+v", waitChild, tc.asker, after, gates)
			}
			if got := rig.reassertions(waitChild, tc.status); got != 1 {
				t.Fatalf("%s holds %d re-assertions of %s after the %s's todo, want one", waitChild, got, tc.status, tc.asker)
			}
		})
	}
}

// The controls of the test above: a todo on a child with no next change that runs still takes the
// door it took. A held child whose change was open comes back through its re-entry as a new run,
// which carries the open request; a child in implementing with no change of its own reruns as
// today; and a child whose work merged and waits in verifying starts its next change.
func TestATodoOnAChildWithNoRunningChangeTakesItsOwnDoor(t *testing.T) {
	t.Parallel()
	t.Run("a held child of an open change re-enters as a new run", func(t *testing.T) {
		t.Parallel()
		rig, request, _ := runningChange(t, phase.Held, "in_progress", &record.Hold{From: phase.Implementing, Reason: record.HoldEscalated})
		rig.fact(todoBy("controller", rig.issue(waitChild).LastDispatchSeq+1))
		if got := rig.issue(waitChild); got.Generation != changeGeneration+1 || got.Phase != phase.Admitted || got.NextChange != 0 {
			t.Fatalf("the held %s after the todo stands at generation %d in %s with change %d, want its re-entry at generation %d at admitted, no change",
				waitChild, got.Generation, got.Phase, got.NextChange, changeGeneration+1)
		}
		if after := rig.requests(waitChild); len(after) != 1 || after[0].id != request.id || after[0].carriedBy != changeGeneration+1 || after[0].withdrawn != "" {
			t.Fatalf("the requests of %s after its re-entry = %+v, want the controller's request %d, open and carried by %d",
				waitChild, after, request.id, changeGeneration+1)
		}
	})
	t.Run("a child in implementing with no change reruns as today", func(t *testing.T) {
		t.Parallel()
		rig := newWaitRig(t, "")
		rig.seedRoot(phase.Implementing, "in_progress")
		rig.seedChild(waitChild, phase.Implementing, "in_progress")
		rig.fact(todoBy("controller", 2))
		if got := rig.issue(waitChild); got.Generation != waitGeneration+1 || got.Phase != phase.Admitted || got.NextChange != 0 {
			t.Fatalf("%s after the todo stands at generation %d in %s with change %d, want today's rerun at generation %d at admitted, no change",
				waitChild, got.Generation, got.Phase, got.NextChange, waitGeneration+1)
		}
		if got := rig.reassertions(waitChild, "in_progress"); got != 0 {
			t.Fatalf("%s holds %d re-assertions of in_progress after its rerun, want none", waitChild, got)
		}
	})
	t.Run("a merged child in verifying starts its next change", func(t *testing.T) {
		t.Parallel()
		rig := newWaitRig(t, "")
		mergedChild(t, rig)
		rig.stands(waitChild, phase.Verifying, "testing")
		rig.fact(todoBy("controller", rig.issue(waitChild).LastDispatchSeq+1))
		rig.started(waitChild, changeGeneration, 1)
		if got := rig.requests(waitChild); len(got) != 1 || got[0].role != claim.RoleController || got[0].carriedBy != changeGeneration {
			t.Fatalf("the requests of %s after the todo = %+v, want the controller's one request, carried by %d", waitChild, got, changeGeneration)
		}
	})
}

func TestAnAuthorizedControllerTodoReassertsTheStatusOfARunningChildsNextChange(t *testing.T) {
	t.Parallel()
	rig, _, _ := runningChange(t, phase.Planning, "in_progress", nil)
	before := rig.issue(waitChild)
	todo := todoBy("", before.LastDispatchSeq+1)
	todo.ActorSession, todo.Requester = "ses-controller", claim.RoleController
	todo.StatusRights, todo.StatusChanged = true, true
	mustSpend(t, "the controller's todo", rig.fact(todo))

	if got := rig.issue(waitChild); got.Generation != before.Generation || got.NextChange != before.NextChange ||
		got.Phase != phase.Planning || got.Status != "in_progress" || got.DispatchStatus != "todo" || got.LastDispatchSeq != todo.Seq {
		t.Fatalf("after the controller's todo the child is in %s at %s (Dispatch %s at %d), generation %d, change %d; want the same run with the todo observed",
			got.Phase, got.Status, got.DispatchStatus, got.LastDispatchSeq, got.Generation, got.NextChange)
	}
	if got := rig.reassertions(waitChild, "in_progress"); got != 1 {
		t.Fatalf("the controller's todo queued %d reassertions of in_progress, want one to put the running status back in Dispatch", got)
	}
}

func TestAnAuthorizedPersonTodoReentersARunningChildButAnArchitectTodoDoesNot(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, person, session string
		wantPhase             phase.Phase
		wantStatus            string
		wantGeneration        uint64
	}{
		{name: "a person's todo", person: "a-person", wantPhase: phase.Admitted, wantStatus: "todo", wantGeneration: waitGeneration + 1},
		{name: "an architect's earlier todo", session: "ses-architect", wantPhase: phase.Implementing, wantStatus: "in_progress", wantGeneration: waitGeneration},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, "")
			rig.seedRoot(phase.Implementing, "in_progress")
			rig.seedChild(waitChild, phase.Implementing, "in_progress")
			todo := todoBy("", rig.issue(waitChild).LastDispatchSeq+1)
			todo.PersonActor, todo.ActorSession = tc.person, tc.session
			todo.StatusRights, todo.StatusChanged = true, true
			mustSpend(t, tc.name, rig.fact(todo))

			if got := rig.issue(waitChild); got.Generation != tc.wantGeneration || got.Phase != tc.wantPhase || got.Status != tc.wantStatus ||
				got.DispatchStatus != "todo" || got.LastDispatchSeq != todo.Seq {
				t.Fatalf("the child is at generation %d in %s at %s (Dispatch %s at %d), want generation %d in %s at %s with the todo observed",
					got.Generation, got.Phase, got.Status, got.DispatchStatus, got.LastDispatchSeq, tc.wantGeneration, tc.wantPhase, tc.wantStatus)
			}
		})
	}
}

// A todo on a child whose next change runs while the child's tree is not live leaves the record to
// admission, as before: under a root a close or a park lingers, and under a root the record does
// not hold, the child is an orphan that admission's orphan door takes (admit's orphan). The
// workflow writes nothing for it: no observation, whose sequence would stop admission at its fence,
// no re-assertion and no re-entry, so its generation, its change and its request stand as they
// were. The live tree's keep is TestATodoOnAChildWhoseNextChangeRunsKeepsThatChange.
func TestATodoOnARunningNextChangeOfATreeThatIsNotLiveIsLeftToAdmission(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		apart func(t *testing.T, rig *waitRig)
	}{
		{name: "its root closed and lingers", apart: func(t *testing.T, rig *waitRig) {
			root, until := rig.issue(waitRoot), rig.now.Add(time.Hour)
			root.Phase, root.Status, root.DispatchStatus, root.LingerUntil = phase.Done, "done", "done", &until
			seedAt(t, rig.pool, root, phase.Done)
		}},
		{name: "its root parked and lingers", apart: func(t *testing.T, rig *waitRig) {
			root, until := rig.issue(waitRoot), rig.now.Add(time.Hour)
			root.Phase, root.Status, root.DispatchStatus, root.LingerUntil = phase.Done, "icebox", "icebox", &until
			seedAt(t, rig.pool, root, phase.Done)
		}},
		{name: "the record holds no root of its tree", apart: func(t *testing.T, rig *waitRig) {
			child := rig.issue(waitChild)
			child.Tree = "LEGION-700"
			seedIssue(t, rig.pool, child)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, request, gates := runningChange(t, phase.Implementing, "in_progress", nil)
			tc.apart(t, rig)
			before := rig.issue(waitChild)
			rig.fact(todoBy("controller", before.LastDispatchSeq+1))
			got := rig.issue(waitChild)
			if got.Generation != changeGeneration || got.NextChange != changeGeneration || got.NextChanges != 1 || got.Phase != phase.Implementing ||
				got.Status != "in_progress" || got.DispatchStatus != "in_progress" || got.LastDispatchSeq != before.LastDispatchSeq {
				t.Fatalf("%s after the todo stands at generation %d in %s with status %s, Dispatch at %s at sequence %d, change %d of %d; "+
					"want it as it stood, at generation %d in implementing, in_progress at sequence %d, on its first next change %d, for admission",
					waitChild, got.Generation, got.Phase, got.Status, got.DispatchStatus, got.LastDispatchSeq, got.NextChange, got.NextChanges,
					changeGeneration, before.LastDispatchSeq, changeGeneration)
			}
			if after := rig.requests(waitChild); len(after) != 1 || after[0] != request {
				t.Fatalf("the requests of %s after the todo = %+v, want the controller's one request as it stood, %+v", waitChild, after, request)
			}
			if after := gatesOf(t, rig.pool, waitChild); !reflect.DeepEqual(after, gates) {
				t.Fatalf("the gates of %s after the todo = %+v, want them as they stood, %+v", waitChild, after, gates)
			}
			if got := rig.reassertions(waitChild, "in_progress"); got != 0 {
				t.Fatalf("%s holds %d re-assertions of in_progress after the todo, want none: its tree is not live", waitChild, got)
			}
		})
	}
}
