//go:build testhooks

package cistore_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cistore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

func TestAWriterRecordSettlesThroughTheListenersSummaryLoop(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, uri := testnats.Start(t)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("bus connect: %v", err)
	}
	defer client.Close()
	c := newLoopClock()
	store := openListener(t, client.Conn, c.options()...)
	writer, err := cistore.OpenWriter(client.Connection(), writerJS(t, client.Connection()), logging.New("writer"), cistore.NewVerifyWatch(logging.New("writer")), cistore.WithWriterClock(c.fake))
	if err != nil {
		t.Fatalf("open the writer: %v", err)
	}

	const (
		owner  = "example-org"
		repo   = "example-repo"
		number = "42"
		sha    = "abcdef1234567890abcdef1234567890abcdef12"
	)
	sub, err := client.Conn.SubscribeSync("notifications.github." + owner + "." + repo + ".pr." + number + ".checks")
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	defer sub.Unsubscribe()
	loopCtx, loopCancel := context.WithCancel(ctx)
	defer loopCancel()
	cistore.StartSummaryLoop(loopCtx, store, client, loopDebounce, loopTick,
		metrics.New().NewGauge("held", ""), logging.New("loop"))

	if _, err := writer.RecordRuns(ctx, []contracts.CIObservation{{
		Owner:      owner,
		Repo:       repo,
		Number:     number,
		SHA:        sha,
		CheckName:  "build",
		CheckRunID: 7,
		URL:        "https://github.com/example-org/example-repo/runs/7",
		Status:     "completed",
		Conclusion: "success",
		ObservedAt: "2026-09-07T03:01:00Z",
	}}); err != nil {
		t.Fatalf("the writer's check run: %v", err)
	}
	head := contracts.CIHead{Owner: owner, Repo: repo, Number: number, SHA: sha}
	if _, err := writer.RecordHeadEvidence(ctx, head, []contracts.CIObservation{{
		Owner:      owner,
		Repo:       repo,
		Number:     number,
		SHA:        sha,
		SuiteID:    "9001",
		AppID:      "15368",
		Status:     "completed",
		Conclusion: "success",
		ObservedAt: "2026-09-07T03:01:05Z",

		SuiteNoRuns: true,
	}}, nil); err != nil {
		t.Fatalf("the writer's check suite: %v", err)
	}

	c.settle(t, store, client.Conn, cistore.Key(owner, repo, number, sha))
	msg := nextMsg(t, sub, "the settlement of the writer's head")
	var env contracts.Envelope
	if err := json.Unmarshal(msg.Data, &env); err != nil {
		t.Fatalf("the settlement is not JSON: %v", err)
	}
	var sum cistore.Summary
	if err := json.Unmarshal([]byte(env.Payload), &sum); err != nil {
		t.Fatalf("the settlement's payload is not JSON: %v\n%s", err, env.Payload)
	}
	if sum.Kind != "checks" || sum.SHA != sha || sum.Passed.Count != 1 || sum.Failed.Count != 0 {
		t.Fatalf("settlement = %+v, want one passing check of %s", sum, sha)
	}

	raw, err := ciBucket(t, client.Conn).Get(testnats.Context(t), cistore.Key(owner, repo, number, sha))
	if err != nil {
		t.Fatalf("get the head's record under cistore.Key: %v", err)
	}
	var state cistore.State
	if err := json.Unmarshal(raw.Value(), &state); err != nil {
		t.Fatalf("the record is not JSON: %v", err)
	}
	if _, ok := state.Checks["build"]; !ok {
		t.Fatalf("the record holds no build check: %+v", state)
	}
	if _, ok := state.Suites["9001"]; !ok {
		t.Fatalf("the record holds no check suite: %+v", state)
	}
}
