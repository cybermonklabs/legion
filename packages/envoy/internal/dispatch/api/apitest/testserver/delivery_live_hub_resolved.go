//go:build testhooks

package testserver

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/poolguard"
)

func (c *FakeLiveConn) DeltasQueued(t *testing.T) map[string][]core.DeliveryLiveDelta {
	t.Helper()
	deltas := map[string][]core.DeliveryLiveDelta{}
	for {
		select {
		case sent := <-c.Frames:
			switch frame := sent.Frame.(type) {
			case core.DeliveryLiveDelta:
				deltas[frame.Sub] = append(deltas[frame.Sub], frame)
			case core.DeliveryLiveFreshness:
			default:
				t.Fatalf("frame %+v, want a delta or a freshness verdict", sent.Frame)
			}
		default:
			return deltas
		}
	}
}

func (r *HubRig) HeardEvent(t *testing.T, event model.Event) {
	t.Helper()
	since := r.Mark()
	r.awaitApplied(t, since, AppendHubEvent(t, r, event))
}

func (r *HubRig) HeardEventWithout(t *testing.T, event model.Event, member string) {
	t.Helper()
	since := r.Mark()
	ctx := poolguard.WithTransactionTracking(context.Background())
	var appended model.Event
	if err := pgx.BeginFunc(ctx, r.Database.Pool, func(tx pgx.Tx) error {
		var err error
		if appended, err = r.Deps.Events.Append(ctx, tx, event); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `update events set payload = payload - $2::text where id = $1`, appended.ID, member)
		return err
	}); err != nil {
		t.Fatalf("append %s without %s: %v", event.Type, member, err)
	}
	r.awaitApplied(t, since, appended)
}

func (r *HubRig) awaitApplied(t *testing.T, since int, event model.Event) {
	t.Helper()
	r.WaitForEvent(t, since, fmt.Sprintf("the hub applying %s on %s (event %d)", event.Type, documentkit.DerefForTest(event.IssueKey), event.ID), func(note core.DeliveryHubNoteForTest) bool {
		return core.DeliveryHubNoteWhatForTest(&note) == "event" && core.DeliveryHubNoteEventIDForTest(&note) == event.ID
	})
}
