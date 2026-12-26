package daemon

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/logtest"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func conflictNoticeRunner(t *testing.T, publisher outboxNotices) (*outbox, *supervisor, *store.Pool, *logtest.Buffer) {
	t.Helper()
	return pullRequestDeliveryRunnerAt(t, publisher, phase.Testing, "testing")
}

func pullRequestDeliveryRunnerAt(t *testing.T, publisher outboxNotices, at phase.Phase, status string) (*outbox, *supervisor, *store.Pool, *logtest.Buffer) {
	t.Helper()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	ctx := context.Background()
	logs := &logtest.Buffer{}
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
