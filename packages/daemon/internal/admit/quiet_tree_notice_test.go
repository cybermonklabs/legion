package admit

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestQuietTreeStillTellsTheRegisteredController(t *testing.T) {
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
			from outbox where kind = 'controller_notice' and payload->>'kind' = 'tree-stalled' and issue = $1`, root).Scan(&count, &reason); err != nil {
			t.Fatalf("read the controller notices: %v", err)
		}
		return count, reason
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
	count, reason := notices()
	if count != 1 || !strings.Contains(reason, root) {
		t.Fatalf("quiet-tree notice count=%d reason=%q, want one notice naming %s", count, reason, root)
	}
	if _, err := pool.Exec(t.Context(), `delete from outbox where kind = 'controller_notice'
		and payload->>'kind' = 'tree-stalled' and issue = $1`, root); err != nil {
		t.Fatalf("settle the notice in the fixture: %v", err)
	}
	tick(t, pool, admission, "quiet-tree-same-stall")
	if count, _ := notices(); count != 0 {
		t.Fatalf("the same stall queued %d more controller notices, want zero", count)
	}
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
		values ($1, 'controller_notice', '{"kind":"tree-stalled","reason":"already pending"}', 0, now(), '')`,
		pending); err != nil {
		t.Fatalf("seed the notice that is still pending: %v", err)
	}
	admission.now = func() time.Time { return removedAt }
	notices := func(issue string) int {
		t.Helper()
		var count int
		if err := pool.QueryRow(ctx, `select count(*) from outbox where project = $1 and issue = $2 and
			kind = 'controller_notice' and payload->>'kind' = 'tree-stalled'`, testProject, issue).Scan(&count); err != nil {
			t.Fatalf("read the notices for %s: %v", issue, err)
		}
		return count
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
