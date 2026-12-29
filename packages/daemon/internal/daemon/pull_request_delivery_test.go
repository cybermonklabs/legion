package daemon

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

func conflictNoticeRunner(t *testing.T, publisher notify.Roles) (*outbox, *supervisor, *store.Pool, *syncBuffer) {
	t.Helper()
	return pullRequestDeliveryRunnerAt(t, publisher, phase.Testing, "testing")
}

func pullRequestDeliveryRunnerAt(t *testing.T, publisher notify.Roles, at phase.Phase, status string) (*outbox, *supervisor, *store.Pool, *syncBuffer) {
	t.Helper()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	ctx := context.Background()
	logs := &syncBuffer{}
	runner, sup := runnerOn(t, pool, records, phase.Implementing, "in_progress", publisher, slog.New(slog.NewJSONHandler(logs, nil)))
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return runner.records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "acme/widgets",
			Number: 86, Branch: "legion/LEGION-208", HeadSHA: "sha-1", HeadUpdatedAt: time.Now(), Failing: []string{},
			CheckRuns: []record.AttemptRun{}, Base: "main"})
	}); err != nil {
		t.Fatalf("seed the pull request and LEGION-208 in %s: %v", at, err)
	}
	issue := readIssue(t, pool, "LEGION-208")
	issue.Phase, issue.Status = at, status
	putOutboxIssue(t, pool, runner.records, *issue)
	return runner, sup, pool, logs
}
