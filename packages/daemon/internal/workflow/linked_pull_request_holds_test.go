package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

func newestOutboxID(t *testing.T, pool *pgxpool.Pool) int64 {
	t.Helper()
	var newest int64
	if err := pool.QueryRow(t.Context(), `select coalesce(max(id), 0) from outbox`).Scan(&newest); err != nil {
		t.Fatalf("read the newest outbox id: %v", err)
	}
	return newest
}

func linkReadsQueuedSince(t *testing.T, pool *pgxpool.Pool, key, repo string, number int, after int64) int {
	t.Helper()
	var queued int
	if err := pool.QueryRow(t.Context(), `select count(*) from outbox where kind = 'pull_request_link_read' and issue = $1
		and lower(payload->>'repo') = lower($2) and (payload->>'number')::int = $3 and id > $4`, key, repo, number, after).Scan(&queued); err != nil {
		t.Fatalf("count the queued reads of %s#%d: %v", repo, number, err)
	}
	return queued
}

func noHoldTold(t *testing.T, pool *pgxpool.Pool, key, after, why string) {
	t.Helper()
	if holds := noticesOf(t, pool, key, "pr-holds-close"); len(holds) > 0 {
		t.Errorf("%s told the architect %+v, want no pull request holding the close: %s", after, holds, why)
	}
}

func TestALinkUnderTheOtherNameOfARenameHoldsNoCloseOnceItsPullRequestMerged(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := renamedEngine(renamedLegion)
	engine.cfg.ProductionCheckRole = ""
	root := stepRoot(t, pool, phase.Merging)
	seedAt(t, pool, root, phase.Merging)
	apply := applyFacts(t, pool, engine)
	mustSpend(t, "the link of cybermonklabs/legion#42", apply("linked-42", linkEvent(t, pool, root.Key, "", 2,
		intake.PullRequestLink{Repo: "cybermonklabs/legion", Number: 42})))

	mustSpend(t, "the merge of #42", apply("merged-42", intake.PullRequestMerged{Repo: "cybermonklabs/legion", Number: 42, MergeSHA: "merge-42"}))
	noHoldTold(t, pool, root.Key, "the merge of #42", "the link names #42, which merged")
	closedDone(t, pool, root.Key, "the merge of #42, linked under the repository's new name")
}
