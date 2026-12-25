package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
)

const (
	aMergedByItsPullRequest = "a's own pull request merged"
	aNotOnMain              = "control: a not on main"
)

func signOffC(t *testing.T, f *attestationFixture, pr record.PullRequest) {
	t.Helper()
	onTask(t, f.pool, f.engine, f.issue.Key, "c", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		return f.engine.transition(ctx, tx, s, TriggerSignOff, record.TaskPlace{}, record.PhaseRow{}, &pr, "")
	})
}
