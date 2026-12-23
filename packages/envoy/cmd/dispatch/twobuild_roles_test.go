//go:build twobuild

package main

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// During a release the previous build settles the owed attempts nothing can send inside its
// maintenance pass, under suggestion-outcomes, and this build's worker settles them under
// delivery-resume, so the two passes can run at once. Each settle takes the attempt's owner lock
// and judges the attempt again under it, so each attempt is settled once, with one receipt,
// whichever build reaches it. Neither sweep sends: the outbox's relay sends every owed delivery,
// which the two-build delivery rows prove (twobuild_deliveries_test.go).
func TestTwoBuildsSettleEachOwedAttemptOnce(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	builds := newTwoBuilds(t)
	const previousTag, currentTag = "settle-previous", "settle-current"
	// More attempts than one pass settles within its interval, so both builds' passes run while
	// attempts are still owed.
	const session, total = "twobuild-settle-session", 3000
	ctx := testwait.Context(t)

	old := builds.options(map[string]string{"DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL": "2s"})
	old.Binary, old.WebDist = builds.build.path("envoy-dispatch"), builds.build.path("web")
	old.Without = []string{"DISPATCH_ROLES"}
	builds.a = startDispatchProcessWith(t, testdb.WithApplicationName(t, builds.databaseURL(t), previousTag), old)
	builds.a.waitHealthy(t)
	builds.a.createProject(t, "SETTLE", "Settle across builds")
	issue, _ := builds.a.createIssueIn(t, "SETTLE", "A shared settle backlog", "Both builds settle the owed attempts of this issue.")
	current := builds.options(map[string]string{"DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL": "2s", "DISPATCH_ROLES": "worker"})
	current.Binary = builds.executable.path
	builds.b = startDispatchProcessWith(t, testdb.WithApplicationName(t, builds.databaseURL(t), currentTag), current)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("%s:\n%s\n%s:\n%s", builds.previousName(), builds.a.Output.String(), builds.currentName(), builds.b.Output.String())
		}
	})
	builds.b.waitHealthy(t)

	// Mention attempts a build before the delivery intents left owed - no intent, the claim
	// lapsed - whose comments no longer hold their mention: nothing can send them.
	rows, err := builds.database.Pool.Query(ctx, `
		with made as (
			insert into comments (issue_key, author, body)
			select $1, '{"kind":"user","id":"alice"}'::jsonb, 'Owed across builds ' || n
			from generate_series(1, $3) as n
			returning id
		)
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, claimed_at, created_at)
		select id, 'session:' || $2, 1, 'steer', $2, 'pending', now() - interval '10 minutes', now() - interval '10 minutes'
		from made returning comment_id::text
	`, issue, session, total)
	if err != nil {
		t.Fatalf("plant the shared owed attempts: %v", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(ids) != total {
		t.Fatalf("planted %d attempts, want %d: %v", len(ids), total, err)
	}

	testwait.WithinPolling(t, 45*time.Second, 100*time.Millisecond, "the two builds to settle every shared owed attempt", func() bool {
		var left int
		if err := builds.database.Pool.QueryRow(ctx, `
			select count(*) from comment_deliveries where comment_id = any($1::uuid[]) and state = 'pending'
		`, ids).Scan(&left); err != nil {
			t.Fatalf("read the pending attempts: %v", err)
		}
		return left == 0
	})
	testwait.Eventually(t, "the current worker's delivery-resume pass", func() bool {
		return builds.b.logged(`msg="dispatch duty: leased pass ran"`, "lease="+api.DeliveryResumeLease)
	})
	var settled, receipts, doubled int
	if err := builds.database.Pool.QueryRow(ctx, `
		with counted as (
			select d.comment_id,
			       count(*) filter (where d.state = 'failed') as failed,
			       (select count(*) from events e
			        where e.type = 'comment.delivery' and e.payload->>'comment_id' = d.comment_id::text) as receipts
			from comment_deliveries d where d.comment_id = any($1::uuid[]) group by d.comment_id
		)
		select count(*) filter (where failed = 1), coalesce(sum(receipts), 0), count(*) filter (where receipts <> 1)
		from counted
	`, ids).Scan(&settled, &receipts, &doubled); err != nil {
		t.Fatalf("read the settled attempts and their receipts: %v", err)
	}
	if settled != total || receipts != total || doubled != 0 {
		t.Errorf("settled attempts=%d, receipts=%d, attempts without exactly one receipt=%d; want %d, %d and 0",
			settled, receipts, doubled, total, total)
	}
}
