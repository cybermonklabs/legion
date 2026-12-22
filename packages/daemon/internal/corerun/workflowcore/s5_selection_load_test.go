package workflowcore_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// S5 (INFRA-3570): the selection a task's merge reads (DepartingPull) is, before its merge, the
// selection of the open run of the step it stands at, the one the move into merging carries to the
// merger (the engine's startPullFrom), and where that step has no open run nothing, so the core
// ranks the task's branch as the engine's startPull ranks it for the merger. A run that ended there
// selects nothing: the pass the merge's gate holds ends it (the core's passAttested), and a gated
// task's move into its merge comes at a later settle. At its merge the merge run's selection stands,
// open or ended. The default task stands at testing or at its merge, sjawhar/legion#7 merged to
// main is its branch's row, and the latest run of its place names #7 or none, open or ended.
//
// The ended runs before the merge are the cause of a gated merge task that kept its planner's
// "no pull request" when its own pull request merged to main
// (workflow's TestAMergeTaskThatPassedAtNoHeadAndWhoseOwnPullRequestMergedToMainEndsItsMerge). The
// open runs before the merge and the ended runs of the merge are the controls: a loader that
// reads open runs alone everywhere, or no run before the merge, fails them.
func TestATasksSelectionBeforeItsMergeIsItsOpenRunsAndAtItsMergeItsLatestRuns(t *testing.T) {
	t.Parallel()
	merged := workflow.MergeEntryPull{Known: true, Key: workflow.PullRequestKey{Repo: s5Repo, Number: 7}, State: workflow.PullRequestMerged}
	for _, tc := range []struct {
		name   string
		at     phase.Phase
		role   claim.Role
		names  bool
		open   bool
		want   workflow.MergeEntryPull
		reason string
	}{
		{name: "an open run of testing names #7", at: phase.Testing, role: claim.RoleTester, names: true, open: true, want: merged,
			reason: "the open run's selection"},
		{name: "an open run of testing names none", at: phase.Testing, role: claim.RoleTester, open: true, want: workflow.MergeEntryPull{Known: true},
			reason: "the open run's known absence"},
		{name: "an ended run of testing names #7", at: phase.Testing, role: claim.RoleTester, names: true,
			reason: "no selection: an ended run of the step before the merge selects nothing"},
		{name: "an ended run of testing names none", at: phase.Testing, role: claim.RoleTester,
			reason: "no selection: an ended run of the step before the merge selects nothing"},
		{name: "an ended run of the merge names #7", at: phase.Merging, role: claim.RoleMerger, names: true, want: merged,
			reason: "the merge run's selection, open or ended"},
		{name: "an ended run of the merge names none", at: phase.Merging, role: claim.RoleMerger, want: workflow.MergeEntryPull{Known: true},
			reason: "the merge run's known absence, open or ended"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, tc.at, nil)
			own := s5MergedPull()
			own.Number = 7
			r.seedPullRequest(own)
			var place record.TaskPlace
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				return tx.QueryRow(ctx, `select running_kind, position from plan_tasks where issue = $1 and generation = 7 and task = 'default'`,
					issueKey).Scan(&place.Kind, &place.Position)
			})
			var selected *record.PullRequest
			if tc.names {
				selected = &own
			}
			run := s5StartRun(r, place, tc.role, record.RunEntry{Entry: 1, Task: "Work the default task."}, selected)
			if !tc.open {
				r.write(func(ctx context.Context, tx pgx.Tx) error {
					_, _, err := record.NewStore().EndRun(ctx, tx, run.Ref, "")
					return err
				})
			}
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				latest, found, err := record.NewStore().LatestRun(ctx, tx, issueKey, place.StepPlace("default"))
				if err != nil {
					return err
				}
				if !found || latest.Ref != run.Ref || (latest.Mark == record.RunOpen) != tc.open || (latest.PullRequest != nil) != tc.names {
					return fmt.Errorf("premise: the latest run of %+v is %+v (found %t), want the seeded run, open %t, naming #7 %t", place, latest, found, tc.open, tc.names)
				}
				return nil
			})
			s := r.load(workflow.Event{})
			if len(s.Tasks) != 1 || s.Tasks[0].ID != "default" {
				t.Fatalf("loaded tasks %+v, want the default task alone", s.Tasks)
			}
			task := s.Tasks[0]
			if task.At < 1 || task.At > int64(len(task.Line)) || task.Line[task.At-1].Phase != workflow.Phase(tc.at) {
				t.Fatalf("premise: the default task stands at %d of %+v, want its %s place", task.At, task.Line, tc.at)
			}
			if task.DepartingPull != tc.want {
				t.Errorf("the default task at %s loads DepartingPull %+v, want %+v: %s", tc.at, task.DepartingPull, tc.want, tc.reason)
			}
		})
	}
}
