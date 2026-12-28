package main

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
)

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
	listened := make(chan struct{})
	go func() {
		defer close(listened)
		commitStampListener(framing, database.Pool).Run(stamps)
	}()
	t.Cleanup(func() {
		stopStamps()
		<-listened
	})
	heardOn(t, framing, database.Pool)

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
