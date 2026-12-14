package requests

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// GitHubBudgetSource names the source of an airlock profile. Raw profiles do not pass through
// the proxy and cannot be counted by this budget.
func (m *Machine) GitHubBudgetSource(name string) string {
	if m.Policy == nil {
		return ""
	}
	secret, ok := m.Policy.Get().Secrets[name]
	if !ok || secret.Profile == nil {
		return ""
	}
	return secret.Profile.Source
}

// ReserveGitHubBudget atomically reserves one call across all broker replicas.
func (m *Machine) ReserveGitHubBudget(ctx context.Context, grant string, hour time.Time, limit int) (bool, error) {
	var count int
	err := m.Store.Pool.QueryRow(ctx, `insert into github_grant_budget (grant_id, hour, calls)
		values ($1, $2, 1)
		on conflict (grant_id, hour) do update set calls = github_grant_budget.calls + 1
		where github_grant_budget.calls < $3 returning calls`, grant, hour, limit).Scan(&count)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// RefundGitHubBudget returns a reservation to the hour in which it was made.
func (m *Machine) RefundGitHubBudget(ctx context.Context, grant string, hour time.Time) error {
	_, err := m.Store.Pool.Exec(ctx, `update github_grant_budget set calls = calls - 1
		where grant_id = $1 and hour = $2 and calls > 0`, grant, hour)
	return err
}

func (m *Machine) pruneGitHubBudget(ctx context.Context, now time.Time) (int64, error) {
	tag, err := m.Store.Pool.Exec(ctx, `delete from github_grant_budget where hour < $1`, now.UTC().Truncate(time.Hour).Add(-3*time.Hour))
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}
