package daemon

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

// TestALeftoverControllerTreeStallNoticeIsSettledAndItsRootsArchitectIsToldNext upgrades past a release that told
// the controller a tree had stopped. That release's notice is still queued, and its root's marker holds back a
// second notice of the same stall. The controller lane settles the leftover row unsent and clears the marker in
// the transaction that deletes the row, so a failed finish keeps both. Then the next admission pass tells the
// root's architect, and the controller's topic takes nothing.
func TestALeftoverControllerTreeStallNoticeIsSettledAndItsRootsArchitectIsToldNext(t *testing.T) {
	t.Parallel()
	rig := newGoalTimerRig(t, "", false)
	registerProjectControllerAs(t, rig.pool.Config().ConnString(), "legion", "ses_controller")
	rig.seedStarted(goalRootA)
	moved := rig.clock.Now().Add(-7 * time.Hour)
	rig.tx(func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "update issues set moved_at = $2, tree_stalled_told_at = $2 where key = $1", goalRootA, moved); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into outbox (issue, kind, payload, attempts, next_at, last_error)
			values ($1, 'controller_notice', $2::jsonb, 0, $3, '')`,
			goalRootA, `{"kind":"tree-stalled","reason":"`+goalRootA+` has stopped. The tree has been quiet for 7.0 hours."}`, rig.clock.Now())
		return err
	})
	leftovers := func() int {
		t.Helper()
		var count int
		if err := rig.pool.QueryRow(rig.ctx, `select count(*) from outbox where issue = $1 and kind = 'controller_notice'
			and payload->>'kind' = 'tree-stalled'`, goalRootA).Scan(&count); err != nil {
			t.Fatalf("count the leftover controller notices of %s: %v", goalRootA, err)
		}
		return count
	}
	marked := func() bool {
		t.Helper()
		var marker *time.Time
		if err := rig.pool.QueryRow(rig.ctx, `select tree_stalled_told_at from issues where key = $1`, goalRootA).Scan(&marker); err != nil {
			t.Fatalf("read the quiet-tree marker of %s: %v", goalRootA, err)
		}
		return marker != nil
	}

	rig.apply(intake.ControllerTick{})
	rig.drain()
	if stalled := rig.publisher.stalled(); len(stalled) != 0 {
		t.Fatalf("while the leftover notice and its marker stand, the architect was told %+v, want nothing", stalled)
	}

	listener := newControllerRoleListener()
	listener.answer("ses_controller", notify.StateLive)
	server := httptest.NewServer(listener)
	t.Cleanup(server.Close)
	publisher, records := rig.runner.notices, rig.runner.records
	flaky := &flakyOutboxStore{Store: records, finishFailures: 1}
	rig.runner.notices, rig.runner.records = notify.New(server.URL, ""), flaky
	drainControllerNotices := func() {
		t.Helper()
		if drained, _ := rig.runner.drain(rig.ctx, "", []record.OutboxKind{record.OutboxKindControllerNotice}); !drained {
			t.Fatal("the controller notice queue did not drain")
		}
	}
	drainControllerNotices()
	if flaky.failedFinishes() != 1 {
		t.Fatalf("failed finishes = %d, want the first finish of the leftover row to fail", flaky.failedFinishes())
	}
	if got := leftovers(); got != 1 || !marked() {
		t.Fatalf("after a failed finish %d leftover notices remain and the marker is set = %v, want the row and its marker both kept",
			got, marked())
	}
	rig.advance(outboxLease + time.Second)
	drainControllerNotices()
	if got := leftovers(); got != 0 || marked() {
		t.Fatalf("after the settle %d leftover notices remain and the marker is set = %v, want the row gone and its marker clear",
			got, marked())
	}
	if published := listener.publishes(); len(published) != 0 {
		t.Fatalf("the controller's role topic took %+v, want nothing: the leftover notice is settled unsent", published)
	}
	rig.runner.notices, rig.runner.records = publisher, records

	rig.apply(intake.ControllerTick{})
	rig.drain()
	topic := architectTopic(t, goalRootA)
	stalled := rig.publisher.stalled()
	if len(stalled) != 1 || stalled[0].topic != topic || stalled[0].notice.Role != claim.RoleArchitect ||
		!strings.HasPrefix(stalled[0].notice.Reason, goalRootA+" has stopped.") {
		t.Fatalf("after the settle the quiet-tree notices published are %+v, want one on %s naming %s", stalled, topic, goalRootA)
	}
}
