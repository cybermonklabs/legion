package workflow

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// CheckWakeOf is the open production check whose inter-look wait makes token messageable after
// its issue leaves the workflow. It grants nothing to another claim of the same role, to a new
// run, or to a closed check. Both listener wakes and outbox delivery wakes read this rule.
func CheckWakeOf(ctx context.Context, records record.Store, tx pgx.Tx, issue record.Issue, token claim.Token, openedAt time.Time) (*record.ProductionCheck, error) {
	if record.RunsAgain(issue) {
		return nil, nil
	}
	checks, err := records.OpenProductionChecksOfIssue(ctx, tx, issue.Key)
	if err != nil || len(checks) == 0 {
		return nil, err
	}
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return nil, err
	}
	rows, err := records.Phases(ctx, tx, issue.Key)
	if err != nil {
		return nil, err
	}
	for _, check := range checks {
		if check.LookOpen || ranAgain(issue, check) || !openedAt.IsZero() && !check.OpenedAt.Equal(openedAt) {
			continue
		}
		worker, err := record.WorkerClaim(project, issue.Key, check.Role, rows)
		if err != nil {
			return nil, err
		}
		if worker == token {
			return &check, nil
		}
	}
	return nil, nil
}
