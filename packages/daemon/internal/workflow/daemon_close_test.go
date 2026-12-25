package workflow

import (
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestDispatchsCloseOfTheDaemonsOwnRequestIsNoPersonsClose(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		seed func(rig *waitRig)
	}{
		{name: "an issue in verifying", seed: func(rig *waitRig) {
			rig.seedRoot(phase.Merging, "retro")
			rig.mergeRoot()
			rig.stands(waitRoot, phase.Verifying, "testing")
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
			closeAskedThenClosed(t, rig.pool, func(_ string, fact intake.Fact) intake.Result { return rig.fact(fact) }, waitRoot)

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

func TestDispatchsCloseOfALingeringMemberThatClosedOnItsChecksTellsAndStopsNothingMore(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	until := rig.now.Add(time.Hour)
	seedAt(t, rig.pool, record.Issue{Key: waitRoot, Repo: waitRepo, DefaultBranch: "main", GitHubRepo: waitRepo, Tree: waitRoot, Project: "LEGION",
		Title: "root", Phase: phase.Done, Generation: waitGeneration, Status: "done", DispatchStatus: "done", Rank: "U", LingerUntil: &until, LastDispatchSeq: 1}, phase.Done)
	rig.seedChild(waitChild, phase.Merging, "retro")
	rig.mergeChild()
	rig.stands(waitChild, phase.Verifying, "testing")
	rig.read(waitChild, answerOf(waitChild, nil, passing("c-after", waitChildMerge)))
	closedOnChecks(t, rig, waitChild)
	notices := len(noticesOfKind(t, rig.pool, waitChild, "child-closed"))
	if notices != 1 {
		t.Fatalf("child-closed notices at the close on its checks = %d, want one", notices)
	}
	suspensions := len(issueSuspensions(t, rig.pool, waitChild))
	closes := superviseRequests(t, rig.pool, "issue_close")
	stops := superviseRequests(t, rig.pool, "suspend")

	rig.dispatchCloses(waitChild)

	if got := len(noticesOfKind(t, rig.pool, waitChild, "child-closed")); got != notices {
		t.Fatalf("child-closed notices after Dispatch's close = %d, want still the one its close on its checks sent", got)
	}
	if got := len(issueSuspensions(t, rig.pool, waitChild)); got != suspensions {
		t.Fatalf("pod suspensions of %s after Dispatch's close = %d, want still the %d it had: the lingering tree keeps its pod", waitChild, got, suspensions)
	}
	for op, before := range map[string]map[string]int{"issue_close": closes, "suspend": stops} {
		if after := superviseRequests(t, rig.pool, op); !maps.Equal(after, before) {
			t.Fatalf("%s rows after Dispatch's close = %v, want still %v", op, after, before)
		}
	}
	rig.stands(waitChild, phase.Done, record.DoneStatus)
	if got := rig.issue(waitChild).DispatchStatus; got != record.DoneStatus {
		t.Fatalf("%s records Dispatch's status %q after Dispatch's close, want done", waitChild, got)
	}
}
