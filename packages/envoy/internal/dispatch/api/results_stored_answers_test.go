package api

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

// A read past the installation's budget of commit-pulls reads asks GitHub nothing and stores no
// answer: the commit reads as one whose answer another process holds, from the stored facts. The
// first read once the budget has room asks (INFRA-3663).
func TestAPacedReadAsksNothingUntilTheBudgetHasRoom(t *testing.T) {
	t.Parallel()
	rig := newHeldRig(t, "PACE", true)
	if _, err := rig.database.Pool.Exec(t.Context(), `
		insert into commit_pull_read_minutes (account, minute, used) values ('acme', date_trunc('minute', $1::timestamptz), $2)
	`, rig.stamps.Now(), delivery.CommitPullReadsPerHour); err != nil {
		t.Fatal(err)
	}
	rig.requireAsks(t, rig.handler, "a read with the budget spent", 0)
	if until, held := heldUntil(t, rig.database, headCommit); held {
		t.Fatalf("a paced read stored an answer held until %s, want none", until)
	}
	rig.stamps.Advance(time.Hour + time.Minute)
	rig.requireAsks(t, rig.handler, "the first read once the budget has room", 1)
	requireHeldUntil(t, rig.database, headCommit, "after the read that asked", delivery.CommitPullHeldForGood)
}

// A result recorded at a commit a day or more after its stored answer makes the next read ask
// GitHub once: a pull request opened at the commit while its event was lost is found then. A result
// recorded within the day asks nothing (INFRA-3663).
func TestAResultRecordedADayAfterTheAnswerReadsTheCommitOnce(t *testing.T) {
	t.Parallel()
	rig := newHeldRig(t, "RERD", true)
	rig.requireAsks(t, rig.handler, "the first read", 1)
	requireHeldUntil(t, rig.database, headCommit, "after the first read", delivery.CommitPullHeldForGood)
	answeredBefore := func(gap string) {
		t.Helper()
		if _, err := rig.database.Pool.Exec(t.Context(), `
			update commit_pull_reads set answered_at = (select max(created_at) from check_results where commit_sha = $1) - $2::interval
			where sha = $1
		`, headCommit, gap); err != nil {
			t.Fatal(err)
		}
	}
	answeredBefore("23 hours")
	rig.stamps.Advance(delivery.CommitPullReadStaleAfter)
	rig.requireAsks(t, rig.handler, "a read of a result recorded 23 h after the answer", 0)
	answeredBefore("25 hours")
	rig.requireAsks(t, rig.handler, "a read of a result recorded 25 h after the answer", 1)
	rig.stamps.Advance(delivery.CommitPullReadStaleAfter)
	rig.requireAsks(t, rig.handler, "the read after that", 0)
}

// The backstop releases the oldest stored answers first, only of commits with a result recorded in
// the last 30 days, at most the number it is given per account and once an hour; the next read asks
// about a released commit (INFRA-3663).
func TestTheBackstopRereadsTheOldestAnswerFirstOnceAnHour(t *testing.T) {
	t.Parallel()
	rig := newHeldRig(t, "BKST", true)
	rig.requireAsks(t, rig.handler, "the first read", 1)
	pool, ctx := rig.database.Pool, t.Context()
	const younger = "6666666666666666666666666666666666666666"
	const noResult = "7777777777777777777777777777777777777777"
	for _, sha := range []string{younger, noResult} {
		if err := delivery.RecordCommitPullAnswered(ctx, pool, "acme/widgets", sha, delivery.CommitPullHeldForGood, rig.stamps.Now(), false); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, `
		insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, commit_sha, verdict, actor, created_at)
		select issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, $2, verdict, actor, now() - interval '29 hours'
		from check_results where commit_sha = $1 limit 1
	`, headCommit, younger); err != nil {
		t.Fatal(err)
	}
	for sha, age := range map[string]string{headCommit: "48 hours", younger: "30 hours", noResult: "72 hours"} {
		if _, err := pool.Exec(ctx, `update commit_pull_reads set answered_at = now() - $2::interval where sha = $1`, sha, age); err != nil {
			t.Fatal(err)
		}
	}
	due := rig.stamps.Now().Add(time.Hour)
	released, err := delivery.RereadOldestCommitPullAnswers(ctx, pool, due, 1)
	if err != nil {
		t.Fatal(err)
	}
	if released != 1 {
		t.Fatalf("the backstop released %d answers, want 1", released)
	}
	requireHeldUntil(t, rig.database, headCommit, "the oldest answer with a result, after the backstop", due)
	requireHeldUntil(t, rig.database, younger, "a younger answer, after the backstop", delivery.CommitPullHeldForGood)
	requireHeldUntil(t, rig.database, noResult, "an older answer with no result, after the backstop", delivery.CommitPullHeldForGood)
	if again, err := delivery.RereadOldestCommitPullAnswers(ctx, pool, due.Add(30*time.Minute), 1); err != nil || again != 0 {
		t.Fatalf("the backstop half an hour later released %d answers (%v), want 0", again, err)
	}
	rig.stamps.Set(due.Add(delivery.CommitPullReadStaleAfter))
	rig.requireAsks(t, rig.handler, "the read after the backstop released the answer", 1)
}
