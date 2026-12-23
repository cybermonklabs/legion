package main

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
)

// An event committed before the process's stamp listener first listened sent its stamp before the
// process could hear it. The listener reads the newest committed event once its LISTEN is answered,
// so the process's delivery of that event, 2 s after the event's created_at, is observed at 2 s in
// its path's histogram, and counted in the before-start series, rather than in +Inf as unstamped.
func TestTheStampListenerTimesADeliveryOfAnEarlierEventFromItsCreatedAt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	event, err := events.NewBroker().Append(ctx, tx, model.Event{
		Type: "priority.updated", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.PriorityEventPayload{ID: "committed-before-the-listener", Change: model.PriorityChanged},
	})
	if err != nil {
		t.Fatalf("append: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	var created time.Time
	if err := database.Pool.QueryRow(ctx, `select created_at from public.events where id = $1`, event.ID).Scan(&created); err != nil {
		t.Fatalf("read the event's created_at: %v", err)
	}

	deliveries := clocktest.New(created.Add(2 * time.Second))
	registry := metrics.New()
	framing := events.NewLiveDelivery(registry, deliveries)
	stamps, stopStamps := context.WithCancel(ctx)
	t.Cleanup(stopStamps)
	go commitStampListener(framing, database.Pool).Run(stamps)
	heardOn(t, framing, database.Pool)

	// On the socket path: heardOn's probe is a bus delivery, timed from its own stamp.
	framing.Delivered(events.DeliveredSocket, event.ID, created, framing.Now())
	deliveries.Advance(events.StampWait)
	text := string(registry.Text(events.LiveDeliveryMetric, events.LiveDeliveryBeforeStartMetric))
	bucket := events.LiveDeliveryMetric + `_bucket{path="socket",le="%s"}`
	if seriesCount(t, text, fmt.Sprintf(bucket, "1.5")) != 0 || seriesCount(t, text, fmt.Sprintf(bucket, "2")) != 1 ||
		seriesCount(t, text, fmt.Sprintf(bucket, "+Inf")) != 1 || seriesCount(t, text, events.LiveDeliveryBeforeStartMetric+`{path="socket"}`) != 1 ||
		framing.Unstamped() != 0 {
		t.Fatalf("the process holds\n%s\nand %d unstamped; want the frame at 2 s from its event's created_at, counted before the start, none unstamped", text, framing.Unstamped())
	}
}
