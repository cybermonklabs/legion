package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A todo on a held child of a live tree re-enters it at its next generation, whoever wrote it, and
// marks that generation's re-admission (record.Issue.ReadmittedGeneration, ReadmittedSeq), which
// gives each claim of the new run one fresh window of failed launches, only where a person or the
// controller wrote it: the managing architect's todo (intake.DispatchIssue.ArchitectStatus) marks
// none.
//
// The fault it catches: a mark read from the fact's Requester, which a Dispatch fact sets to the
// controller alone, so the architect's todo marked a re-admission too.
func TestOnlyAPersonsOrTheControllersTodoMarksAReenteredChildReadmitted(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		who        string
		readmitted bool
	}{
		{who: "person", readmitted: true},
		{who: "person through a bearer", readmitted: true},
		{who: "controller", readmitted: true},
		{who: "architect", readmitted: false},
	} {
		t.Run(tc.who, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, "")
			rig.seedRoot(phase.Implementing, "in_progress")
			parent := waitRoot
			seedIssue(t, rig.pool, record.Issue{Key: waitChild, Repo: waitRepo, DefaultBranch: "main", GitHubRepo: waitRepo, Tree: waitRoot, Project: "LEGION",
				Title: waitChild, Parent: &parent, Phase: phase.Held, Hold: &record.Hold{From: phase.Admitted, Reason: record.HoldTaskStopped},
				Generation: waitGeneration, Status: "in_progress", DispatchStatus: "in_progress", Rank: "V", LastDispatchSeq: 1})
			todo := todoBy(tc.who, 2)
			mustSpend(t, "the "+tc.who+"'s todo", rig.fact(todo))

			got := rig.issue(waitChild)
			if got.Generation != waitGeneration+1 || got.Phase != phase.Admitted {
				t.Fatalf("premise: %s after the %s's todo stands at generation %d in %s, want it re-entered at generation %d at admitted",
					waitChild, tc.who, got.Generation, got.Phase, waitGeneration+1)
			}
			want := record.Issue{}
			if tc.readmitted {
				want.ReadmittedGeneration, want.ReadmittedSeq = waitGeneration+1, todo.Seq
			}
			if got.ReadmittedGeneration != want.ReadmittedGeneration || got.ReadmittedSeq != want.ReadmittedSeq {
				t.Fatalf("%s after the %s's todo is marked re-admitted at generation %d, sequence %d; want generation %d, sequence %d",
					waitChild, tc.who, got.ReadmittedGeneration, got.ReadmittedSeq, want.ReadmittedGeneration, want.ReadmittedSeq)
			}
		})
	}
}
