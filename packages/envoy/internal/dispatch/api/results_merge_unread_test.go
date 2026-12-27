package api

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

// TestAnUnreadMergeStateReachesTheGetAsReadFailedWithItsWriter: a writer could not read the merge
// state of issue B's merged pull request, so the head row carries no merge commit and the writer
// stored the fact unread with reason read_failed under its own log id (pull_request_merge_unread).
// Each read of B, on a fresh server with the App key, answers k5's pass at M1 unknown for
// read_failed, names a merged pull request on its cause line with the writer's read as
// earlier_log_id, and asks GitHub nothing. It fails where the read answers not_recorded for a fact
// a writer tried and failed to read, or drops the writer's id: a row stored unread with
// read_failed answers read_failed with the writer's read as earlier_log_id, whatever home holds it.
func TestAnUnreadMergeStateReachesTheGetAsReadFailedWithItsWriter(t *testing.T) {
	t.Parallel()
	const writer = "a-writers-merge-state-read-that-failed"
	const number = 51
	rig := newColdRig(t)
	c := seedColdCase(t, coldFixture{rig: rig, repo: coldRepo, afterMerge: true})
	ctx, pool := t.Context(), rig.database.Pool
	if err := delivery.RecordDefaultBranch(ctx, pool, coldRepo, coldBranch, time.Now(), "pull_request"); err != nil {
		t.Fatalf("store the default branch of %s: %v", coldRepo, err)
	}
	if _, err := pool.Exec(ctx, `
		update pull_request_heads set merge_commit_sha = '' where repo = lower($1) and number = $2
	`, coldRepo, number); err != nil {
		t.Fatalf("leave %s#%d without the merge commit its writer could not read: %v", coldRepo, number, err)
	}
	unread := delivery.MissingFact{Kind: delivery.FactPullRequest, Repo: coldRepo, Number: number}
	if err := delivery.StoreUnread(ctx, pool, unread, delivery.UnreadReadFailed, writer,
		errors.New("GitHub answered 502 Bad Gateway")); err != nil {
		t.Fatalf("store %s unread: %v", unread, err)
	}
	atM1 := rig.recordKeyless(t, c.b, "k5", c.m1)
	coldReadEach(t, rig, c.b, func(read coldRead) {
		coldNoSends(t, read)
		coldStands(t, read, "k5", atM1, c.m1, "unknown", "read_failed")
		coldCause(t, read, causeWant{dependency: "a merged pull request",
			fields: map[string]any{"repo": coldRepo, "earlier_log_id": writer}})
	})
}

func TestARefusedMergeStateReachesTheGetWithItsRefusal(t *testing.T) {
	t.Parallel()
	const repair = "the-repair-that-read-the-refused-pull-request"
	const number = 51
	rig := newColdRig(t)
	c := seedColdCase(t, coldFixture{rig: rig, repo: coldRepo, afterMerge: true})
	ctx, pool := t.Context(), rig.database.Pool
	if err := delivery.RecordDefaultBranch(ctx, pool, coldRepo, coldBranch, time.Now(), "pull_request"); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		update pull_request_heads set merge_commit_sha = '' where repo = lower($1) and number = $2
	`, coldRepo, number); err != nil {
		t.Fatal(err)
	}
	atM1 := rig.recordKeyless(t, c.b, "k5", c.m1)
	rig.github.mu.Lock()
	repo := rig.github.repos[coldRepo]
	repo.pulls = slices.DeleteFunc(repo.pulls, func(pull coldPull) bool { return pull.number == number })
	rig.github.mu.Unlock()
	fact := delivery.MissingFact{Kind: delivery.FactPullRequest, Repo: coldRepo, Number: number}
	if err := delivery.StoreUnread(ctx, pool, fact, delivery.UnreadReadBound, "the-writer", nil); err != nil {
		t.Fatal(err)
	}
	writer := server{deps: rig.server(t, nil).rig.deps}
	if err := writer.factReads().Resolve(delivery.WithReadID(ctx, repair), fact); !errors.Is(err, delivery.ErrFactRefused) {
		t.Fatalf("resolve %s: %v, want a refusal", fact, err)
	}
	coldReadEach(t, rig, c.b, func(read coldRead) {
		coldNoSends(t, read)
		coldStands(t, read, "k5", atM1, c.m1, "unknown", "pull_request_or_branch_not_found")
		coldCause(t, read, causeWant{dependency: "a merged pull request", errorPart: "GitHub refused",
			fields: map[string]any{"repo": coldRepo, "number": float64(number), "earlier_log_id": repair}})
	})
}

// TestARefusedCompareNamesTheCommitGitHubDoesNotHave: issue B's only merge is #51 at M1, and the
// store holds that main holds X, a commit GitHub does not have, so k5's pass at X rests on whether X
// holds M1. A writer's read sends the compare of X with M1 once; GitHub answers 404, and the read
// places X unknown for commit_not_found. A writer's settle that GitHub refuses the same way stores
// the refusal, and each later read places X unknown for commit_not_found, names the pair with the
// settle's read as earlier_log_id, and sends nothing. It fails where a compare's 404, which GitHub
// also answers for a repository the App can read, is named repository_unreadable.
func TestARefusedCompareNamesTheCommitGitHubDoesNotHave(t *testing.T) {
	t.Parallel()
	const (
		x      = "c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8"
		settle = "the-settle-that-github-refused"
	)
	rig := newColdRig(t)
	c := seedColdCase(t, coldFixture{rig: rig, repo: coldRepo, afterMerge: true})
	ctx, pool := t.Context(), rig.database.Pool
	before := time.Now().Add(-time.Hour)
	if err := delivery.RecordDefaultBranch(ctx, pool, coldRepo, coldBranch, before, "pull_request"); err != nil {
		t.Fatal(err)
	}
	if err := delivery.RecordCommitOnBranch(ctx, pool, coldRepo, coldBranch, x, true, "", before); err != nil {
		t.Fatal(err)
	}
	atX := rig.recordKeyless(t, c.b, "k5", x)
	read := rig.read(t, rig.server(t, nil), coldRoutes[0].path(c.b), coldWriter, "the writer's read of "+c.b+" before any settle")
	if compares := coldCompares(read.sent); len(compares) != 1 || compares[0].Path != coldComparePath(coldRepo, x, c.m1) {
		t.Errorf("%s sent the compares %s, want the one compare of %s with %s", read.what, coldRequestsText(compares), x, c.m1)
	}
	coldStands(t, read, "k5", atX, x, "unknown", "commit_not_found")
	pair := delivery.MissingFact{Kind: delivery.FactHolds, Repo: coldRepo, Commit: x, Merge: c.m1}
	writer := server{deps: rig.server(t, nil).rig.deps}
	if err := writer.factReads().Resolve(delivery.WithReadID(ctx, settle), pair); !errors.Is(err, delivery.ErrFactRefused) {
		t.Fatalf("resolve %s: %v, want a refusal", pair, err)
	}
	coldReadEach(t, rig, c.b, func(read coldRead) {
		coldNoSends(t, read)
		coldStands(t, read, "k5", atX, x, "unknown", "commit_not_found")
		coldCause(t, read, causeWant{dependency: "a merge a commit holds", errorPart: "GitHub refused",
			fields: map[string]any{"repo": coldRepo, "commit": x, "merge": c.m1, "earlier_log_id": settle}})
	})
}
