package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func streamPublisher(t *testing.T, pool *pgxpool.Pool, engine *Engine) func(subject, source string, payload map[string]any) string {
	t.Helper()
	return streamPublisherWith(t, pool, engine, nil, intake.ConsumerSpec{
		Project: "CAPTURE",
	})
}

func streamPublisherWith(t *testing.T, pool *pgxpool.Pool, engine *Engine, linked []intake.LinkedPullRequest, spec intake.ConsumerSpec) func(subject, source string, payload map[string]any) string {
	t.Helper()
	js := testJetStream(t)
	spec.AckWait, spec.Logger = testwait.Remaining(t), slog.Default()
	spec.ReadDispatchEvent = dispatchtest.NoStoredEventsReader(t, "streamPublisher")
	spec.ReadDispatchProjectEvent = dispatchtest.NoStoredProjectEventsReader(t, "streamPublisher")
	consumers, err := intake.OpenConsumers(t.Context(), js, testpg.ForProject(pool), spec)
	if err != nil {
		t.Fatal(err)
	}
	consumers.LoadLinks(linked)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- consumers.Run(ctx, engine, admissionStub{}) }()
	t.Cleanup(func() {
		cancel()
		if err := testwait.Receive(t, "the stream consumer to stop", done); err != nil {
			t.Errorf("Run: %v", err)
		}
	})
	consumer, err := js.Consumer(t.Context(), "ENVOY_NOTIFICATIONS", "legion-go-"+spec.Project+"-github")
	if err != nil {
		t.Fatal(err)
	}
	next := 0
	return func(subject, source string, payload map[string]any) string {
		t.Helper()
		body, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		next++
		id := fmt.Sprintf("stream-facts-%d-%s", next, subject)
		envelope, err := json.Marshal(map[string]any{"event_id": id, "source": source, "source_event_id": id + "-source",
			"topic": subject, "dedupe_key": id, "issued_at": 1, "payload_summary": subject, "payload": string(body), "trace_id": id})
		if err != nil {
			t.Fatal(err)
		}
		ack, err := js.Publish(t.Context(), subject, envelope)
		if err != nil {
			t.Fatal(err)
		}
		testwait.Eventually(t, subject+" to be acknowledged", func() bool {
			info, err := consumer.Info(t.Context())
			return err == nil && info.AckFloor.Stream >= ack.Sequence && info.NumAckPending == 0
		})
		return id
	}
}
