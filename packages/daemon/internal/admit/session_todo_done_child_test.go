package admit

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
)

const neverRunChild = "LEGION-6"

func childTodoBy(key, by string, seq int64) intake.DispatchIssue {
	fact := intake.DispatchIssue{Key: key, ResolvedRepo: "acme/widgets", Seq: seq, Type: "issue.updated", Status: "todo",
		Title: key, Rank: "F", Parent: ownerRoot, StatusChanged: true}
	if by == "person" {
		fact.PersonActor = "a-person"
	} else {
		fact.ActorSession = by
	}
	return fact
}

func TestTheRootArchitectSessionsTodoOfAChildItBackloggedReentersItAsAPersonsTodoDoes(t *testing.T) {
	t.Parallel()
	for _, by := range []string{"person", rootArchitect, "ses-outside"} {
		t.Run(by, func(t *testing.T) {
			t.Parallel()
			rig := seedOwnerTree(t, nil)
			rig.write(ownerChild, "backlog", rootArchitect)
			before := issue(t, rig.pool, ownerChild)
			if before.Phase != phase.Done || before.Status != "backlog" {
				t.Fatalf("%s after the owning architect's backlog stands at %s with status %s, want done with backlog", ownerChild, before.Phase, before.Status)
			}
			fact := childTodoBy(ownerChild, by, before.LastDispatchSeq+1)
			fact.Rank = before.Rank
			rig.applyEvent("todo-by-"+by, fact)
			got := issue(t, rig.pool, ownerChild)
			if got.Generation != before.Generation+1 || got.Phase != phase.Admitted || got.Status != "todo" {
				t.Fatalf("%s's todo of the backlogged %s left it at generation %d, phase %s, status %s; want its re-entry at generation %d, admitted, todo",
					by, ownerChild, got.Generation, got.Phase, got.Status, before.Generation+1)
			}
		})
	}
}

func TestTheRootArchitectSessionsTodoOfANeverRunBackloggedChildAdmitsIt(t *testing.T) {
	t.Parallel()
	for _, by := range []string{"person", rootArchitect, "ses-outside"} {
		t.Run(by, func(t *testing.T) {
			t.Parallel()
			rig := seedOwnerTree(t, nil)
			rig.applyEvent("created", intake.DispatchIssue{Key: neverRunChild, ResolvedRepo: "acme/widgets", Seq: 1, Type: "issue.created",
				Status: "backlog", Title: neverRunChild, Rank: "F", Parent: ownerRoot, PersonActor: "a-person", StatusChanged: true})
			if got := maybeIssue(t, rig.pool, neverRunChild); got != nil {
				t.Fatalf("the never-run %s has a record before its todo: generation %d, phase %s, status %s; want none", neverRunChild, got.Generation, got.Phase, got.Status)
			}
			rig.applyEvent("todo-by-"+by, childTodoBy(neverRunChild, by, 2))
			got := maybeIssue(t, rig.pool, neverRunChild)
			if got == nil || got.Phase != phase.Admitted || got.Status != "todo" {
				t.Fatalf("%s's todo of the never-run %s left %+v; want it recorded, admitted and todo", by, neverRunChild, got)
			}
		})
	}
}
