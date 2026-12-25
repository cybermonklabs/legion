package api

import (
	"errors"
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
