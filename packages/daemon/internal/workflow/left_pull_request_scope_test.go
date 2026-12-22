package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// A run that began before a correction moved its issue to another repository names its pull
// request of the repository the issue left, which is none of the issue's (record.LeftBehind): its
// close or merge is written on its row alone and tells nobody. So the engine's own readings of the
// task's pull request read none, the whole record (scopePullRequest) and the row alone
// (scopePullRequestRow), as the workflow core's and the API's do. Before the correction the same
// readings read the run's #44: the control that they read the run at all.
func TestTheEngineReadsNoPullRequestARunNamesInTheRepositoryItsIssueLeft(t *testing.T) {
	t.Parallel()
	engine, root, pool := aheadOfB(t)
	seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 1},
		agentClaim(t, root.Key, "implementer-2"), record.RunEntry{}, stepClock, true)
	execSQL(t, pool, `update step_starts set pr_repo = 'sjawhar/legion', pr_number = 44 where issue = $1 and task = 'a'`, root.Key)
	read := func() (whole, row *record.PullRequest) {
		t.Helper()
		onTask(t, pool, engine, root.Key, "a", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
			var err error
			if whole, err = engine.scopePullRequest(ctx, tx, s); err != nil {
				return err
			}
			row, err = engine.scopePullRequestRow(ctx, tx, s)
			return err
		})
		return whole, row
	}
	if whole, row := read(); whole == nil || whole.Number != 44 || row == nil || row.Number != 44 {
		t.Fatalf("UNKNOWN: before the correction a's pull request reads %+v whole and %+v as its row, want #44 both: the case's premise", whole, row)
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		_, err := record.NewStore().CorrectIssueRepository(t.Context(), tx, root.Key, "sjawhar/gadgets", "main", "sjawhar/gadgets", stepClock)
		return err
	})
	if whole, row := read(); whole != nil || row != nil {
		t.Fatalf("after the correction to sjawhar/gadgets a's pull request reads %+v whole and %+v as its row, want none: the run's #44 is on the repository the issue left", whole, row)
	}
}
