package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/owedwakes"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

func owedRecordJSON(t *testing.T, wake map[string]any) []byte {
	t.Helper()
	record, err := json.Marshal(wake)
	if err != nil {
		t.Fatal(err)
	}
	return record
}

func agentReportJSON(t *testing.T, session string) json.RawMessage {
	t.Helper()
	report, err := json.Marshal(wakeReport{Kind: wakeKindAgent, Session: session, At: 1})
	if err != nil {
		t.Fatal(err)
	}
	return report
}

func TestARecordNoListenerBuiltStoresNoWake(t *testing.T) {
	t.Parallel()
	_, client, uri := owedGrantBus(t, natsgrant.Listener("owed-forged"))
	rig := newWakeCopiesRigOn(t, holdWakeKeyRig(t, newSenderLimitRigOn(t, client, client.Conn.ConnectedUrl())))
	writer, err := bus.Connect([]string{uri}, answeredRequests(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(writer.Close)
	rig.deps.handoff.client = writer
	openOwedWakes(t, rig.deps.handoff)
	victim, other := "ses_owed_victim_"+id.New(), "ses_owed_other_"+id.New()
	rig.agentOf(t, victim, wakeRowProject)
	rig.agentOf(t, other, wakeRowProject)
	bucket, err := client.JS().KeyValue(bus.OwedWakeBucket)
	if err != nil {
		t.Fatalf("open the owed-wake bucket: %v", err)
	}
	const forgedEvent = "f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0"
	forged := owedRecordJSON(t, map[string]any{
		"envelope": map[string]any{"event_id": forgedEvent, "source": "envoy", "source_event_id": forgedEvent,
			"topic": bus.LegionWakeTopic, "dedupe_key": "legion.wake.agent." + victim + ".forged", "issued_at": 1,
			"payload_summary": "forged", "payload": string(agentReportJSON(t, victim)), "trace_id": "forged"},
		"owed_at": 1,
	})
	forgedKey := owedWakeKey(wakeReport{Kind: wakeKindAgent, Session: victim})
	if _, err := bucket.Put(forgedKey, forged); err != nil {
		t.Fatalf("write the record that names an envelope: %v", err)
	}
	misfiled := owedRecordJSON(t, map[string]any{
		"key": agentWakeKeyOf(other, messageKeyOf("misfiled")), "report": agentReportJSON(t, other), "owed_at": 1,
	})
	misfiledKey := owedWakeKey(wakeReport{Kind: wakeKindAgent, Session: victim + "_elsewhere"})
	if _, err := bucket.Put(misfiledKey, misfiled); err != nil {
		t.Fatalf("write the record filed under another session's key: %v", err)
	}

	sweepOwedWakes(t, rig.deps.handoff)
	for _, key := range []string{forgedKey, misfiledKey} {
		if _, err := bucket.Get(key); !errors.Is(err, natsgo.ErrKeyNotFound) && !errors.Is(err, natsgo.ErrKeyDeleted) {
			t.Errorf("the sweep did not remove planted record %s: %v", key, err)
		}
	}
	for _, copy := range storedWakeReports(t, client) {
		if copy.item.EventID == forgedEvent || copy.report.Session == victim || copy.report.Session == other {
			t.Errorf("the stream holds %v, a wake of a record no listener built", copy)
		}
	}
}

func TestAnEdgeListenersUserCannotWriteAnOwedWakeRecord(t *testing.T) {
	t.Parallel()
	edgeGrant, err := natsgrant.Edge("owed-edge", []string{"PRIV"})
	if err != nil {
		t.Fatal(err)
	}
	config := fmt.Sprintf(`jetstream {}
authorization {
  users = [
    { user: listener, password: listener, permissions: %s }
    { user: edge, password: edge, permissions: %s }
  ]
}
`, grantPermissions(natsgrant.Listener("owed-listener")), grantPermissions(edgeGrant))
	_, uri := testnats.StartConfig(t, config, []string{"-js"}, false)
	ctx := testwait.Context(t)
	listener := testnats.Connect(t, asListenerUser(t, uri))
	if _, err := legionagents.Open(ctx, listener, legionagents.WithReplicas(1)); err != nil {
		t.Fatalf("open the legion agent registry as the listener: %v", err)
	}
	owed, err := owedwakes.Open(ctx, listener, 1, time.Hour, slog.Default())
	if err != nil {
		t.Fatalf("open the owed-wake bucket as the listener: %v", err)
	}
	var mu sync.Mutex
	var refused []string
	edge, err := natsgo.Connect(asUser(t, uri, "edge"), natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) {
		mu.Lock()
		defer mu.Unlock()
		refused = append(refused, err.Error())
	}))
	if err != nil {
		t.Fatalf("connect as the edge: %v", err)
	}
	t.Cleanup(edge.Close)
	kv, err := listener.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	bucket, err := kv.KeyValue(bus.LegionAgentBucket)
	if err != nil {
		t.Fatalf("open the legion agent bucket as the listener: %v", err)
	}

	const control = "session.ses_owed_edge_control"
	if err := edge.Publish("$KV."+bus.LegionAgentBucket+"."+control, []byte(`{}`)); err != nil {
		t.Fatalf("control: the edge's publish of %s: %v", control, err)
	}
	testwait.Eventually(t, "control: the edge's write of "+control+" to be stored", func() bool {
		_, err := bucket.Get(control)
		return err == nil
	})

	victim := "ses_owed_edge_victim"
	key := owedWakeKey(wakeReport{Kind: wakeKindAgent, Session: victim})
	forged := owedRecordJSON(t, map[string]any{"key": agentWakeKeyOf(victim, messageKeyOf("forged-by-edge")), "report": agentReportJSON(t, victim), "owed_at": 1})
	if err := edge.Publish("$KV."+bus.OwedWakeBucket+"."+key, forged); err != nil {
		t.Fatalf("the edge's publish of %s: %v", key, err)
	}
	testwait.Eventually(t, "the server to refuse or store the edge's write of "+key, func() bool {
		mu.Lock()
		answered := len(refused) > 0
		mu.Unlock()
		_, revision, err := owed.Get(ctx, key)
		return answered || (err == nil && revision != 0)
	})
	if _, revision, err := owed.Get(ctx, key); err != nil || revision != 0 {
		t.Fatalf("the owed-wake bucket holds the record %s the edge wrote, at revision %d (%v): a shared listener would publish its wake", key, revision, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if want := `Permissions Violation for Publish to "$KV.` + bus.OwedWakeBucket + `.` + key + `"`; len(refused) != 1 || !strings.Contains(refused[0], want) {
		t.Errorf("the server answered the edge with %q, want one %s", refused, want)
	}
}
