package cistore_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
)

type aheadClock struct {
	clock.Clock
	by time.Duration
}

func (c aheadClock) Now() time.Time { return c.Clock.Now().Add(c.by) }

// If this test fails because it is brittle, delete it.
func TestAMarksTimeIsItsWebhooksWriteAndNoWriteOfDispatchsMovesIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, uri := testnats.Start(t)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("bus connect: %v", err)
	}
	defer client.Close()
	store := openListener(t, client.Conn)
	writer, err := cistore.OpenWriter(client.Connection(), writerJS(t, client.Connection()), logging.New("writer"), cistore.NewVerifyWatch(logging.New("writer")),
		cistore.WithWriterClock(clocktest.TimeoutsAtGiveUp(t, aheadClock{Clock: clock.Real(), by: 2 * time.Hour})))
	if err != nil {
		t.Fatalf("open the writer: %v", err)
	}
	const owner, repo = "example-org", "example-repo"
	run := func(number, sha, status, conclusion, observedAt string) contracts.CIObservation {
		return contracts.CIObservation{Owner: owner, Repo: repo, Number: number, SHA: sha, CheckName: "build",
			CheckRunID: 7, Status: status, Conclusion: conclusion, ObservedAt: observedAt}
	}
	stored := func(number, sha string) cistore.State {
		t.Helper()
		entry, err := ciBucket(t, client.Conn).Get(testnats.Context(t), cistore.Key(owner, repo, number, sha))
		if err != nil {
			t.Fatalf("read the record of #%s: %v", number, err)
		}
		var st cistore.State
		if err := json.Unmarshal(entry.Value(), &st); err != nil {
			t.Fatalf("decode the record of #%s: %v", number, err)
		}
		return st
	}

	shaA := "5e1d000000000000000000000000000000000061"
	written := time.Now().Truncate(time.Millisecond)
	if _, err := store.Record(ctx, run("61", shaA, "in_progress", "", "2026-12-01T03:01:00Z")); err != nil {
		t.Fatalf("the webhook's record of the run: %v", err)
	}
	webhookAt := stored("61", shaA).WebhookAt
	if webhookAt < written.UnixMilli() || webhookAt > time.Now().UnixMilli() {
		t.Fatalf("the webhook's mark is at %s, want it at the write, from %s on", time.UnixMilli(webhookAt), written)
	}
	if _, err := writer.RecordRuns(ctx, []contracts.CIObservation{run("61", shaA, "completed", "success", "2026-12-01T03:30:00Z")}); err != nil {
		t.Fatalf("Dispatch's read of the run's end: %v", err)
	}
	if read := stored("61", shaA); read.WebhookAt != webhookAt || read.Checks["build"].Status != "completed" {
		t.Fatalf("after Dispatch's read the record is %+v, want the run completed and the mark at the webhook's write, %s", read, time.UnixMilli(webhookAt))
	}

	shaB := "5e1d000000000000000000000000000000000062"
	lastEvent := time.Now().Add(-30 * time.Minute).UnixMilli()
	predated, err := json.Marshal(cistore.State{Owner: owner, Repo: repo, Number: "62", SHA: shaB,
		Checks:      map[string]cistore.Check{"build": {Name: "build", CheckRunID: 8, Status: "in_progress", ObservedAt: "2026-12-01T03:01:00Z"}},
		Suites:      map[string]cistore.Suite{},
		LastEventAt: lastEvent, Generation: 1, Schema: 1, Webhook: true})
	if err != nil {
		t.Fatalf("encode the record: %v", err)
	}
	if _, err := ciBucket(t, client.Conn).Put(testnats.Context(t), cistore.Key(owner, repo, "62", shaB), predated); err != nil {
		t.Fatalf("store the record a listener that predates the mark's time writes: %v", err)
	}
	if _, err := writer.RecordRuns(ctx, []contracts.CIObservation{{Owner: owner, Repo: repo, Number: "62", SHA: shaB, CheckName: "build",
		CheckRunID: 8, Status: "completed", Conclusion: "success", ObservedAt: "2026-12-01T03:30:00Z"}}); err != nil {
		t.Fatalf("Dispatch's read of the predated record's run: %v", err)
	}
	if st := stored("62", shaB); st.WebhookAt != lastEvent || st.LastEventAt == lastEvent {
		t.Fatalf("the predated record after Dispatch's read is %+v, want webhook_at %d, its last event from before the read, and its last event moved", st, lastEvent)
	}
}
