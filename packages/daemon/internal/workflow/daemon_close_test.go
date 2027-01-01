package workflow

import (
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestDispatchsCloseOfTheDaemonsOwnRequestIsNoPersonsClose(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		seed func(rig *waitRig)
	}{
		{name: "an issue in verifying", seed: func(rig *waitRig) {
			rig.seedRoot(phase.Merging, "retro")
			// The merge read the daemon took from GitHub is gone, so the merge reaches the record
			// through Engine.TakeMerge, the path takeMergeAndOpenCheck uses.
			takeMergeIssue(t, rig.pool, rig.engine, waitRoot, waitRepo, waitRootNumber, waitRootMerge, headOne)
			rig.stands(waitRoot, phase.Verifying, "in_progress") // R47: only the architect uses testing/needs_review
		}},
		{name: "an issue on its next change", seed: func(rig *waitRig) {
			seedAt(t, rig.pool, record.Issue{Key: waitRoot, Repo: waitRepo, DefaultBranch: "main", GitHubRepo: waitRepo, Tree: waitRoot, Project: "LEGION",
				Title: "root", Phase: phase.Implementing, Generation: waitGeneration, NextChange: waitGeneration, Status: "in_progress",
				DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1}, phase.Implementing)
			seedTreeLifecycle(t, rig.pool, waitRoot)
			if issue := rig.issue(waitRoot); !record.OnNextChange(issue) {
				t.Fatalf("%s at generation %d with next change %d is not on its next change, so this case decides nothing", waitRoot, issue.Generation, issue.NextChange)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, "")
			tc.seed(rig)
			defect := rig.seedDefect(waitRoot, "The widget breaks on an empty input.")
			if result := rig.fact(intake.CloseRoot{Issue: waitRoot, Reason: "the human decided the issue needs no more work"}); result.Refusal != nil {
				t.Fatalf("close_root refused: %+v; want the close request queued", result.Refusal)
			}
			if result := rig.fact(queuedCloseEvent(t, rig.pool, waitRoot)); result.Refusal != nil {
				t.Fatalf("Dispatch's close of the daemon's own request refused: %+v", result.Refusal)
			}

			if issue := rig.issue(waitRoot); record.InWorkflow(issue) || issue.Status != record.DoneStatus {
				t.Fatalf("after Dispatch's close %s stands at %s with status %s in the workflow %t, want it out of the workflow at done",
					waitRoot, issue.Phase, issue.Status, record.InWorkflow(issue))
			}
			for _, body := range messageBodies(t, rig.pool) {
				if strings.Contains(body, "A person closed") {
					t.Fatalf("the daemon queued the comment %q on its own close, want no person's close told", body)
				}
			}
			var open []int64
			seedRecord(t, rig.pool, func(tx pgx.Tx) error {
				defects, err := record.NewStore().OpenDefects(t.Context(), tx, waitRoot)
				for _, d := range defects {
					open = append(open, d.ID)
				}
				return err
			})
			if !slices.Contains(open, defect) {
				t.Fatalf("open defects of %s after the daemon's own close = %v, want defect %d still open: no person withdrew it", waitRoot, open, defect)
			}
		})
	}
}

func TestAStatusWriteDropsOnlyTheQueuedRowsItSupersedes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, seeded string
		at           phase.Phase
		want         []record.StatusRowKind
	}{
		{name: "a close request", seeded: "retro", at: phase.Done,
			want: []record.StatusRowKind{record.PersonHandoverStatusRow, record.HandOverStatusRow, record.CloseStatusRow}},
		{name: "a start", seeded: "todo", at: phase.Implementing,
			want: []record.StatusRowKind{record.PersonHandoverStatusRow, record.HandOverStatusRow, record.OrdinaryStatusRow}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, "")
			rig.seedRoot(phase.Merging, tc.seeded)
			issue := rig.issue(waitRoot)
			seedRecord(t, rig.pool, func(tx pgx.Tx) error {
				for _, queued := range []record.StatusWrite{
					record.OrdinaryStatusWrite("testing", tc.seeded, ""),
					record.PersonHandoverStatusWrite("todo", tc.seeded),
					record.HandOverStatusWrite("todo", tc.seeded, waitRoot, waitGeneration),
				} {
					if err := rig.engine.enqueue(t.Context(), tx, waitRoot, queued); err != nil {
						return err
					}
				}
				return rig.engine.status(t.Context(), tx, issue, tc.at, "the work ended")
			})
			var kinds []record.StatusRowKind
			for _, write := range statusWrites(t, rig.pool, waitRoot) {
				kinds = append(kinds, write.Kind)
			}
			if !slices.Equal(kinds, tc.want) {
				t.Fatalf("the status rows of %s after %s = %v, want %v: a write drops only the rows of the kinds it supersedes",
					waitRoot, tc.name, kinds, tc.want)
			}
		})
	}
}
