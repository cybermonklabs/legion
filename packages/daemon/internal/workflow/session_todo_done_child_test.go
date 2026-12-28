package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func doneChildTodoBy(by string, seq int64) intake.DispatchIssue {
	fact := intake.DispatchIssue{Key: waitChild, Seq: seq, Type: "issue.updated", Status: "todo", Title: waitChild, Parent: waitRoot,
		Rank: "V", ResolvedRepo: waitRepo, ClaimKnown: true, StatusChanged: true}
	if by == "person" {
		fact.PersonActor = "a-person"
	} else {
		fact.ActorSession = by
	}
	return fact
}

func TestATreeArchitectSessionsTodoOfAChildInPhaseDoneTakesThePathOfAPersonsTodo(t *testing.T) {
	t.Parallel()
	for _, shape := range []struct {
		name string
		seed func(*testing.T, *waitRig)
		want func(*testing.T, *waitRig, string)
	}{
		{name: "a child parked in backlog",
			seed: func(t *testing.T, rig *waitRig) {
				rig.seedRoot(phase.Implementing, "in_progress")
				rig.seedChild(waitChild, phase.Done, "backlog")
			},
			want: func(t *testing.T, rig *waitRig, by string) {
				got := rig.issue(waitChild)
				if got.Generation != waitGeneration+1 || got.Phase != phase.Admitted || got.Status != "todo" {
					t.Fatalf("RED %s's todo left %s at generation %d, phase %s, status %s; want its re-entry at generation %d, admitted, todo",
						by, waitChild, got.Generation, got.Phase, got.Status, waitGeneration+1)
				}
			}},
		{name: "a closed child whose work never merged",
			seed: func(t *testing.T, rig *waitRig) { closedChild(t, rig, false) },
			want: func(t *testing.T, rig *waitRig, by string) {
				got := rig.issue(waitChild)
				read, standing := rig.pendingRead(waitChild)
				if got.Generation != waitGeneration || got.Status != "todo" || !standing || read.Request == "" {
					t.Fatalf("RED %s's todo left %s at generation %d, status %s, merge read standing %t; want the request's wait at generation %d: status todo and one merge read",
						by, waitChild, got.Generation, got.Status, standing, waitGeneration)
				}
			}},
	} {
		for _, by := range []string{"person", "session-architect", "session-outside"} {
			t.Run(shape.name+"/"+by, func(t *testing.T) {
				t.Parallel()
				rig := newWaitRig(t, "")
				shape.seed(t, rig)
				seedArchitectClaim(t, rig.pool, waitRoot)
				before := rig.issue(waitChild)
				if record.InWorkflow(before) {
					t.Fatalf("the seeded %s stands in the workflow at %s with status %s, want a child that does not run", waitChild, before.Phase, before.Status)
				}
				rig.fact(doneChildTodoBy(by, before.LastDispatchSeq+1))
				shape.want(t, rig, by)
			})
		}
	}
}
