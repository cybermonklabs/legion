package admit

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store/migrations"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

// TestAQuietTreeTellsItsRootsArchitectAndNotTheController holds the one notice of a stopped tree on its root's
// architect: the registered controller gets no notice of it, since its only automatic messages are its feeds.
func TestAQuietTreeTellsItsRootsArchitectAndNotTheController(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 1)
	registerController(t, pool)
	const root = "LEGION-401"
	seedSlottedInPhase(t, pool, testProject, root, "A", phase.Implementing, nil)

	var moved time.Time
	if err := pool.QueryRow(t.Context(), "select moved_at from issues where key = $1", root).Scan(&moved); err != nil {
		t.Fatalf("read the root's last movement: %v", err)
	}
	token := awaitingArchitect(t, root)
	seedStoredClaim(t, pool, root, root, token, claim.RoleArchitect, string(supervise.StateReady))
	if _, err := pool.Exec(t.Context(), `update claims set turn_started_at = $2, last_turn_start = $2
		where token = $1`, string(token), moved.Add(-time.Minute)); err != nil {
		t.Fatalf("record the open turn: %v", err)
	}
	notices := func() (int, string) {
		t.Helper()
		var count int
		var reason string
		if err := pool.QueryRow(t.Context(), `select count(*), coalesce(max(payload->>'reason'), '')
			from outbox where kind = 'notice' and payload->>'kind' = 'tree-stalled'
			and payload->>'role' = 'architect' and issue = $1`, root).Scan(&count, &reason); err != nil {
			t.Fatalf("read the architect's notices: %v", err)
		}
		return count, reason
	}
	controllerNotices := func() []string {
		t.Helper()
		rows, err := pool.Query(t.Context(), `select payload::text from outbox where kind = 'controller_notice' order by id`)
		if err != nil {
			t.Fatalf("read the controller notices: %v", err)
		}
		payloads, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read the controller notices: %v", err)
		}
		return payloads
	}

	admission.now = func() time.Time { return moved.Add(time.Hour) }
	tick(t, pool, admission, "quiet-tree-recent")
	if count, _ := notices(); count != 0 {
		t.Fatalf("recently active tree queued %d quiet-tree notices, want zero", count)
	}

	admission.now = func() time.Time { return moved.Add(7 * time.Hour) }
	tick(t, pool, admission, "quiet-tree-open-turn")
	if count, _ := notices(); count != 0 {
		t.Fatalf("a ready claim with an open turn queued %d quiet-tree notices, want zero", count)
	}
	if _, err := pool.Exec(t.Context(), "update claims set last_turn_end = $2 where token = $1",
		string(token), moved); err != nil {
		t.Fatalf("record that the historical turn ended: %v", err)
	}
	tick(t, pool, admission, "quiet-tree-past-bound")
	if told := controllerNotices(); len(told) != 0 {
		t.Fatalf("the stopped tree queued the registered controller the notices %v, want none: a controller's only automatic messages are its feeds", told)
	}
	count, reason := notices()
	if count != 1 || !strings.Contains(reason, root) {
		t.Fatalf("quiet-tree notice to %s's architect count=%d reason=%q, want one notice naming %s", root, count, reason, root)
	}
	if _, err := pool.Exec(t.Context(), `delete from outbox where kind = 'notice'
		and payload->>'kind' = 'tree-stalled' and issue = $1`, root); err != nil {
		t.Fatalf("settle the notice in the fixture: %v", err)
	}
	tick(t, pool, admission, "quiet-tree-same-stall")
	if count, _ := notices(); count != 0 {
		t.Fatalf("the same stall queued %d more notices, want zero", count)
	}

	ctx := t.Context()
	tag, err := pool.Exec(ctx, `delete from schema_version where version in (20261228153529, 20261229215009)`)
	if err != nil || tag.RowsAffected() != 2 {
		t.Fatalf("prepare an upgrade from before retirement: removed %d recorded versions, error %v", tag.RowsAffected(), err)
	}
	db, err := store.Open(ctx, pool.Config().ConnConfig.ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if _, err := db.Migrate(ctx); err != nil {
		t.Fatalf("upgrade the store with an already-delivered notice: %v", err)
	}
	tick(t, pool, admission, "quiet-tree-same-stall-after-direct-upgrade")
	if count, _ := notices(); count != 0 {
		t.Fatalf("a direct upgrade queued %d more notices for the same stall, want zero", count)
	}
	if told := controllerNotices(); len(told) != 0 {
		t.Fatalf("the controller has the notices %v after the upgrade, want none", told)
	}
}

func TestQuietTreeNoticeReasonStaysWithinItsBudget(t *testing.T) {
	t.Parallel()
	const root = "LEGION-401"
	const reasonBudget = 8 << 10
	ctx := t.Context()
	pool := migratedPool(t)
	admission := quiet(t, 1)
	seedSlottedInPhase(t, pool, testProject, root, "A", phase.Implementing, nil)
	member := issue(t, pool, root)
	repo := "acme/" + strings.Repeat("w", 95)
	var notice record.Notice
	inTx(t, pool, func(tx pgx.Tx) {
		_, err := tx.Exec(ctx, `with seeded as (
			insert into pull_requests (issue, repo, number, branch, head_sha, head_updated_at,
				failing, fix_attempts, blocked_attempts, check_runs, generation, snapshot, head_counted, state)
			select $1, $2, n, 'review/' || n, 'head', now(), '[]', 0, 0, '[]', 1, '', '', 'closed'
			from generate_series(1000, 1143) as pr(n)
			returning issue, repo, number
		)
		insert into pull_request_links (issue, repo, number) select issue, repo, number from seeded`, root, repo)
		if err != nil {
			t.Fatalf("seed linked pull requests: %v", err)
		}
		notice, err = admission.stalledTreeNoticeFor(ctx, tx, root, record.TreeQuiet{Quiet: 7 * time.Hour}, []record.Issue{member})
		if err != nil {
			t.Fatalf("format the quiet-tree notice: %v", err)
		}
	})
	if got := len(notice.Reason); got > reasonBudget {
		t.Fatalf("quiet-tree reason is %d bytes, want at most %d", got, reasonBudget)
	}
	if !strings.HasPrefix(notice.Reason, root+" has stopped.") ||
		!strings.HasSuffix(notice.Reason, "Read the tree and decide what it needs. You can ask a role what it waits on.") {
		t.Fatal("quiet-tree notice lost the root or the instructions for the architect")
	}
	if notice.Kind != record.TreeStalledNotice || notice.Role != claim.RoleArchitect {
		t.Fatalf("the quiet-tree notice is a %s notice for %q, want a %s notice for the architect", notice.Kind, notice.Role, record.TreeStalledNotice)
	}
	omission := regexp.MustCompile(`\b([1-9][0-9]*) details? omitted\b`).FindStringSubmatch(notice.Reason)
	if omission == nil {
		t.Fatal("quiet-tree notice has no positive count of omitted details")
	}
	shown := strings.Count(notice.Reason, "Pull request "+repo+"#")
	if shown == 0 || omission[1] != strconv.Itoa(144-shown) {
		t.Fatalf("quiet-tree notice shows %d pull requests and omits %s, want 144 total", shown, omission[1])
	}
	t.Logf("the quiet-tree reason contains %d bytes within its %d-byte budget", len(notice.Reason), reasonBudget)
}

func TestQuietTreeNoticeRecoversAfterTheTimerMigration(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := migratedPool(t)
	admission := quiet(t, 2)
	registerController(t, pool)
	const root, pending = "LEGION-401", "LEGION-402"
	seedSlottedInPhase(t, pool, testProject, root, "A", phase.Implementing, nil)
	seedSlottedInPhase(t, pool, testProject, pending, "B", phase.Implementing, nil)
	seedStoredClaim(t, pool, root, root, awaitingArchitect(t, root), claim.RoleArchitect, string(supervise.StateReady))
	seedStoredClaim(t, pool, pending, pending, awaitingArchitect(t, pending), claim.RoleArchitect, string(supervise.StateReady))

	var removedAt time.Time
	if err := pool.QueryRow(ctx, `select applied_at from schema_version where version = 20261228153529`).Scan(&removedAt); err != nil {
		t.Fatalf("read the timer removal: %v", err)
	}
	moved := removedAt.Add(-7 * time.Hour)
	if tag, err := pool.Exec(ctx, `update issues set moved_at = $1, tree_stalled_told_at = $1 where key in ($2, $3)`,
		moved, root, pending); err != nil || tag.RowsAffected() != 2 {
		t.Fatalf("seed two marked quiet trees: %v (%d rows)", err, tag.RowsAffected())
	}
	if _, err := pool.Exec(ctx, `insert into outbox (issue, kind, payload, attempts, next_at, last_error)
		values ($1, 'controller_notice', '{"kind":"tree-stalled","reason":"lost at retirement"}', 0, now(), '')`,
		root); err != nil {
		t.Fatalf("seed the notice that retirement removes: %v", err)
	}
	admission.now = func() time.Time { return removedAt }
	notices := func(issue string) int {
		t.Helper()
		var count int
		if err := pool.QueryRow(ctx, `select count(*) from outbox where project = $1 and issue = $2 and
			kind in ('notice', 'controller_notice') and payload->>'kind' = 'tree-stalled'`, testProject, issue).Scan(&count); err != nil {
			t.Fatalf("read the notices for %s: %v", issue, err)
		}
		return count
	}
	if got := notices(root); got != 1 {
		t.Fatalf("before retirement the quiet tree has %d queued notices, want one", got)
	}
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	old := slices.IndexFunc(all, func(m migrations.Migration) bool { return m.Version == 20261228153529 })
	if old < 0 {
		t.Fatal("the original retirement migration is missing")
	}
	if _, err := pool.Exec(ctx, all[old].SQL); err != nil {
		t.Fatalf("run the original retirement SQL: %v", err)
	}
	if got := notices(root); got != 0 {
		t.Fatalf("historical retirement left %d notices, want zero", got)
	}
	if _, err := pool.Exec(ctx, `insert into outbox (issue, kind, payload, attempts, next_at, last_error)
		values ($1, 'controller_notice', '{"kind":"tree-stalled","reason":"already pending"}', 0, now(), '')`,
		pending); err != nil {
		t.Fatalf("seed the second tree's pending notice after retirement: %v", err)
	}
	tick(t, pool, admission, "quiet-tree-after-retirement")
	if got := notices(root); got != 0 {
		t.Fatalf("the stale marker left by removal queued %d notices before recovery, want zero", got)
	}

	if _, err := pool.Exec(ctx, `delete from schema_version where version = 20261229215009`); err != nil {
		t.Fatalf("prepare to apply the recovery migration in this fixture: %v", err)
	}
	db, err := store.Open(ctx, pool.Config().ConnConfig.ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	applied, err := db.Migrate(ctx)
	if err != nil {
		t.Fatalf("run the daemon's upgrade: %v", err)
	}
	tick(t, pool, admission, "quiet-tree-after-recovery")
	if got := notices(root); got != 1 {
		t.Fatalf("the quiet tree with a removed notice queued %d notices after recovery, want one", got)
	}
	if got := notices(pending); got != 1 {
		t.Fatalf("the quiet tree with a pending notice has %d notices after recovery, want one", got)
	}
	if applied != 1 {
		t.Fatalf("the upgrade applied %d migrations, want only notice recovery", applied)
	}
	var marker time.Time
	if err := pool.QueryRow(ctx, "select tree_stalled_told_at from issues where key = $1", pending).Scan(&marker); err != nil || !marker.Equal(moved) {
		t.Fatalf("the still-pending notice's marker is %v, want %v: %v", marker, moved, err)
	}
}
