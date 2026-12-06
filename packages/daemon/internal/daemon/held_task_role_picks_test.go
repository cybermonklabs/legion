package daemon

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// A cancel of a release while the project is paused arms the backstop of the claim of each step
// that takes work by that step's own phases row (outbox.pausedCancel, record.StepRowOf), never the
// role's latest row: with task a held or stopped at its reviewer's step beside task b's, a's reviewer
// row standing above b's at a later entry and naming another claim, the claim is b's row's; beside
// a held at its implementer's step it is b's reviewer row's too; and a plan of one task arms the
// claim of its one step's row.
//
// The fault it catches is the claim of the role's latest row (its control: pausedCancel arming, for
// each role workflow.OpenWorkers names, the claim of that role's latest phases row over every row
// of the issue, whatever task it names, under which a's row's claim is armed for b's step).
func TestAPausedCancelArmsTheClaimOfEachOpenStepByItsOwnRow(t *testing.T) {
	t.Parallel()
	steps := []string{"implementer", "reviewer"}
	atStep := func(position int) record.TaskPlace {
		return record.TaskPlace{Kind: record.PlaceStep, Position: position}
	}
	for _, tc := range []struct {
		name  string
		tasks []planTaskSeed
		// aPlace is the place of task a's phases row.
		aPlace int
	}{
		{"a held at its reviewer's step beside b's", []planTaskSeed{
			{id: "a", state: record.TaskHeld, place: atStep(2), steps: steps},
			{id: "b", state: record.TaskRunning, place: atStep(2), steps: steps}}, 2},
		{"a stopped at its reviewer's step beside b's", []planTaskSeed{
			{id: "a", state: record.TaskStopped, place: atStep(2), steps: steps},
			{id: "b", state: record.TaskRunning, place: atStep(2), steps: steps}}, 2},
		{"a held at its implementer's step beside b's reviewer's", []planTaskSeed{
			{id: "a", state: record.TaskHeld, place: atStep(1), steps: steps},
			{id: "b", state: record.TaskRunning, place: atStep(2), steps: steps}}, 1},
		{"a plan of one task", []planTaskSeed{{id: "b", state: record.TaskRunning, place: atStep(2), steps: steps}}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Reviewing, Generation: 1, Status: "in_progress"}
			putOutboxIssue(t, pool, records, issue)
			seedPlanTasks(t, pool, records, issue, tc.tasks...)
			reviewer, other := mustClaimToken(t, issue.Key, claim.RoleReviewer), mustClaimToken(t, issue.Key, claim.RoleImplementer)
			rows := []record.PhaseRow{{Issue: issue.Key, Role: claim.RoleReviewer, Claim: reviewer, StepTask: "b", StepPlace: 2, Entry: 3,
				EntryRaisedAt: time.Now().UTC()}}
			if tc.aPlace > 0 {
				role := claim.Role(steps[tc.aPlace-1])
				rows = append(rows, record.PhaseRow{Issue: issue.Key, Role: role, Claim: other, StepTask: "a", StepPlace: tc.aPlace, Entry: 5,
					EntryRaisedAt: time.Now().UTC()})
			}
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				for _, row := range rows {
					if err := records.PutPhase(ctx, tx, row); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				t.Fatalf("write the phases rows of %s: %v", issue.Key, err)
			}
			runner := &outbox{records: records, project: "legion", now: time.Now}
			var workers []claim.Token
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				workers, err = runner.pausedCancel().OpenWorkers(ctx, tx, issue.Key)
				return err
			}); err != nil {
				t.Fatalf("read the workers of %s's open steps: %v", issue.Key, err)
			}
			if want := []claim.Token{reviewer}; !slices.Equal(workers, want) {
				t.Fatalf("the paused cancel arms the claims %v, want %v: the claim b's own reviewer row names", workers, want)
			}
		})
	}
}
