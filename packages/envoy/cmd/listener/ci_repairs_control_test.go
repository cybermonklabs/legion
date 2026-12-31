package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cistore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// A lane control (contracts.CILaneControl) that Dispatch's operator command publishes on the reserved
// repair subject (contracts.CILaneControlSubject) reaches the listener's repairs durable too, whose
// filter covers every repository's repair subject. It is Dispatch's message to its CI intake and no
// answer the listener folds: the listener acknowledges it once, writes nothing and logs no unread
// line for it. A message on that subject that is no valid control, and a valid control from another
// source or on another subject, keep the path of any message the fold cannot read: each is
// acknowledged with its unread line.
func TestALaneControlIsAcknowledgedWithNothingWrittenOrLoggedUnread(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	client := connectWebhookBus(t, uri)
	store, err := cistore.Open(testwait.Context(t), client.Conn, logging.New("test"), cistore.WithReplicas(1))
	if err != nil {
		t.Fatalf("open the CI store: %v", err)
	}
	if err := store.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("the CI store's cache: %v", err)
	}
	logs := &logtest.Buffer{}
	ctx, cancel := context.WithCancel(context.Background())
	done := startCIRepairs(ctx, client, store, "77", slog.New(slog.NewJSONHandler(logs, nil)))
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the repairs fold to stop", done)
	})
	testwait.Until(t, "the listener to create "+bus.ListenerCIRepairsDurable, func() (bus.CIConsumerState, bool) {
		state, err := client.CIConsumerInfo(testwait.Context(t), bus.ListenerCIRepairsDurable)
		return state, err == nil && state.Exists
	})

	publish := func(subject string, envelope contracts.Envelope) uint64 {
		t.Helper()
		data, err := json.Marshal(envelope)
		if err != nil {
			t.Fatal(err)
		}
		ack, err := client.JS().Publish(subject, data)
		if err != nil {
			t.Fatalf("publish on %s: %v", subject, err)
		}
		return ack.Sequence
	}
	acknowledged := func(what string, seq uint64) {
		t.Helper()
		testwait.Until(t, what+" to be acknowledged", func() (bus.CIConsumerState, bool) {
			state, err := client.CIConsumerInfo(testwait.Context(t), bus.ListenerCIRepairsDurable)
			return state, err == nil && state.NumPending == 0 && state.NumAckPending == 0 && state.AckFloorStreamSeq >= seq
		})
	}
	const unreadLine = "acknowledged an answer unread"
	kv, err := client.JS().KeyValue(bus.CIStateBucket)
	if err != nil {
		t.Fatalf("bind the CI bucket: %v", err)
	}
	values := func() uint64 {
		t.Helper()
		status, err := kv.Status()
		if err != nil {
			t.Fatalf("read the CI bucket's status: %v", err)
		}
		return status.Values()
	}
	before := values()

	control := contracts.CILaneControl{Kind: contracts.GithubLaneControlKind, Op: contracts.LaneActivate, Generation: 1, ID: "activation-1",
		Evidence: &contracts.LaneEvidence{ObservedAt: time.Date(2026, 12, 21, 11, 0, 0, 0, time.UTC), Receivers: []contracts.LaneReceiver{{
			Name: "envoy-listener", Platform: "gke", Endpoints: []string{"envoy-listener-0"},
			Replicas: []contracts.LaneReplica{{ID: "envoy-listener-0", Copies: true}},
		}}}}
	envelope, err := contracts.GithubLaneControlEnvelope(control)
	if err != nil {
		t.Fatalf("the control's envelope: %v", err)
	}
	acknowledged("the lane control", publish(contracts.CILaneControlSubject(), envelope))
	if got := strings.Count(logs.String(), unreadLine); got != 0 {
		t.Fatalf("the lane control was acknowledged with %d lines %q, want none: it is Dispatch's message, no answer of the listener's:\n%s",
			got, unreadLine, logs.String())
	}
	if after := values(); after != before {
		t.Fatalf("the CI bucket held %d values before the lane control and %d after, want none written", before, after)
	}

	invalid := envelope
	invalid.Payload = `{"kind":"lane_control","op":"activate","generation":0,"id":""}`
	foreign := envelope
	foreign.Source = "another-source"
	elsewhere := envelope
	elsewhere.Topic = contracts.GithubCIRepairSubject("example-org", "example-repo")
	publish(contracts.CILaneControlSubject(), invalid)
	publish(contracts.CILaneControlSubject(), foreign)
	acknowledged("the three messages that are no lane control", publish(elsewhere.Topic, elsewhere))
	if got := strings.Count(logs.String(), "the envelope carries no repair message"); got != 3 {
		t.Fatalf("%d lines acknowledged a message unread as no repair message, want 3: an invalid control, one from another source "+
			"and one on another subject each keep that path:\n%s", got, logs.String())
	}
}
