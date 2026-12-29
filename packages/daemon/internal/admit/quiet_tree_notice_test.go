package admit

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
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
