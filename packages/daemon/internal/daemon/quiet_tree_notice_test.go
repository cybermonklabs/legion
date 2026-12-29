package daemon

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestQuietTreeNoticeAndGoalCheckReachTheirOwnRoles(t *testing.T) {
	t.Parallel()
	rig := newGoalTimerRig(t, "", false)
	registerProjectControllerAs(t, rig.pool.Config().ConnString(), "legion", "ses_controller")
	rig.seedStarted(goalRootA)
	due := rig.clock.Now().Add(goalHour)
	rig.mustOpen(goalRootA, due)
	rig.tx(func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, "update issues set moved_at = $2 where key = $1", goalRootA, rig.clock.Now().Add(-7*time.Hour))
		return err
	})
	rig.apply(intake.ControllerTick{})
	rig.advance(goalHour)
	rig.drain()
	rig.wantPublications("the original goal timer", goalRootA, due)

	listener := newControllerRoleListener()
	listener.answer("ses_controller", notify.StateLive)
	server := httptest.NewServer(listener)
	t.Cleanup(server.Close)
	rig.runner.notices = notify.New(server.URL, "")
	if drained, _ := rig.runner.drain(rig.ctx, "", []record.OutboxKind{record.OutboxKindControllerNotice}); !drained {
		t.Fatal("the controller notice queue did not drain")
	}
	var stalled []controllerRolePublish
	for _, published := range listener.publishes() {
		if published.Payload == nil {
			continue
		}
		var notice record.Notice
		if err := json.Unmarshal([]byte(*published.Payload), &notice); err != nil {
			t.Fatalf("decode a controller publication: %v", err)
		}
		if notice.Kind == "tree-stalled" {
			stalled = append(stalled, published)
		}
	}
	if len(stalled) != 1 || stalled[0].Topic != controllerRoleTopic || stalled[0].DedupeKey == "" ||
		!strings.Contains(*stalled[0].Payload, goalRootA) {
		t.Fatalf("quiet-tree notice receipts=%v, want one on %s naming %s after the architect received the goal check", stalled, controllerRoleTopic, goalRootA)
	}
	t.Logf("goal timer sent one notice to %s and the listener accepted %q on %s for ses_controller", architectTopic(t, goalRootA), stalled[0].Message, stalled[0].Topic)
}
