package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestANewlyNamedRepositoryLeavesItsPullRequestOwedAStartupRead(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	seedCapture(t, pool, phase.Testing, "testing")
	start := readRuntime(pool, "", quietLogger())
	if _, err := pool.Exec(ctx, `update issues set github_repo = '' where key = 'CAPTURE-1'`); err != nil {
		t.Fatal(err)
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return start.records.NameIssueRepository(ctx, tx, "CAPTURE-1", "acme/widgets", "Acme/Widgets")
	}); err != nil {
		t.Fatal(err)
	}
	assertStartupOwes86(t, start)
}

func TestABasePushReadSettlesTheDebtWithGitHubsOlderBaseSnapshot(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	seedCapture(t, pool, phase.Testing, "testing")
	w := readRuntime(pool, "", quietLogger())
	if _, err := pool.Exec(ctx, `update pull_requests set base = 'main' where number = 86`); err != nil {
		t.Fatal(err)
	}
	applyStartupFact(t, ctx, w, "base-moved", intake.BasePush{Repo: "acme/widgets", Branch: "main", Before: "main-1", After: "main-2"})
	// GitHub's base SHA is the pull request's snapshot, not the current branch tip.
	// A fresh answer can therefore name main-1 even though it was computed after the push.
	read := intake.PullRequestMergeability{Repo: "acme/widgets", Number: 86, HeadSHA: "code", Base: "main", BaseSHA: "main-1",
		Mergeable: record.MergeabilityConflicting, MergeState: record.MergeStateDirty, ReadAt: time.Now().UTC()}
	applyStartupFact(t, ctx, w, "fresh-answer-with-old-snapshot", read)
	if pr := row86(t, pool); pr.MergeState != record.MergeStateDirty || pr.BaseMoved != "" {
		t.Fatalf("after a fresh GitHub answer with an older base snapshot, merge state=%q, base debt=%q; want dirty and no debt",
			pr.MergeState, pr.BaseMoved)
	}
}

func TestAReleasedConflictConfirmationLeavesItsPullRequestOwedAStartupRead(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	seedCapture(t, pool, phase.Testing, "testing")
	w := readRuntime(pool, "", quietLogger())
	readAt := time.Now().UTC().Truncate(time.Microsecond)
	applyStartupFact(t, ctx, w, "first-conflict", intake.PullRequestMergeability{Repo: "acme/widgets", Number: 86, HeadSHA: "code", Base: "main",
		Mergeable: record.MergeabilityConflicting, MergeState: record.MergeStateDirty, ReadAt: readAt})
	applyStartupFact(t, ctx, w, "release-conflict", intake.ConflictConfirmDone{Issue: "CAPTURE-1", Repo: "acme/widgets", Number: 86,
		Head: "code", FirstReadAt: readAt, Unread: true})
	if row := row86(t, pool); row.ConflictRead != nil || row.ConflictingHead != "" {
		t.Fatalf("the failed confirmation did not release the first answer: %+v", row)
	}
	assertStartupOwes86(t, w)
}

func applyStartupFact(t *testing.T, ctx context.Context, w *workflowRuntime, id string, fact intake.Fact) {
	t.Helper()
	if _, err := intake.ApplyFact(ctx, w.pool, "github", id, fact, w.handlers...); err != nil {
		t.Fatalf("apply %s: %v", id, err)
	}
}

func assertStartupOwes86(t *testing.T, w *workflowRuntime) {
	t.Helper()
	reads, skipped, err := w.issuesInWorkflow(t.Context())
	if err != nil || len(reads) != 1 || reads[0].pull.number != 86 {
		t.Fatalf("startup reads = %v (skipped %d), %v; want #86", reads, skipped, err)
	}
}
