package api

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type acknowledgingOutboxPublisher struct{ *recordingOutboxPublisher }

func (p acknowledgingOutboxPublisher) WindowUntil(func() time.Time) bus.Sender { return p }

func (acknowledgingOutboxPublisher) AcknowledgedAt(<-chan error) time.Time { return time.Now() }

func TestAMessageSentThroughTheRoleServiceHasNoBusTime(t *testing.T) {
	t.Parallel()
	for _, outcome := range []rolesend.Outcome{rolesend.Delivered, rolesend.Stored} {
		t.Run("the role service answers "+string(outcome), func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			rig := newRoleSendRig(t)
			if _, err := rig.database.Pool.Exec(ctx, `update events set published_at = now() where published_at is null`); err != nil {
				t.Fatalf("record the issue's own events as published: %v", err)
			}
			rig.sender.tell(rolesend.Answer{Outcome: outcome})
			registry := metrics.New()
			rig.server.deps.Events.TimeDeliveries(events.NewLiveDelivery(registry, clock.Real()))
			publisher := acknowledgingOutboxPublisher{&recordingOutboxPublisher{}}
			var stop func()
			runRelayBesideUntil(rig.server, publisher, func(end func()) {
				stop = sync.OnceFunc(end)
				testcleanup.Add(t, stop)
			})

			response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+rig.issue+"/messages",
				map[string]any{"body": "For the role.", "target": "role:" + servedRole, "delivery": "steer"}, "alice")
			if response.Code != http.StatusCreated {
				t.Fatalf("write the message: status=%d body=%s", response.Code, response.Body.String())
			}
			message := decodeBody[struct {
				ID string `json:"id"`
			}](t, response)
			testwait.Until(t, "every event to be published", func() (int, bool) {
				var owed int
				if err := rig.database.Pool.QueryRow(ctx, `select count(*) from events where published_at is null`).Scan(&owed); err != nil {
					t.Fatalf("count the unpublished events: %v", err)
				}
				return owed, owed == 0
			})
			stop()

			if asked, topics := len(rig.sender.requests()), publisher.topicsAbout(t, message.ID); asked != 1 || len(topics) == 0 {
				t.Fatalf("the role service got %d sends of the message and the bus acknowledged %v, want one and at least one topic", asked, topics)
			}
			text := string(registry.Text(events.LiveDeliveryUntimedMetric))
			if want := events.LiveDeliveryUntimedMetric + `{path="bus",reason="no_bus_answer"} 1`; !slices.Contains(strings.Split(text, "\n"), want) {
				t.Errorf("the untimed deliveries are\n%s\nwant %s: the message's event alone", text, want)
			}
		})
	}
}
