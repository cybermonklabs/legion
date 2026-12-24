package main

import (
	"encoding/json"
	"maps"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAWakeOwedWhenTheListenerStopsIsPublishedByItsNextStart(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	_, uri := testnats.Start(t)
	conn, err := natsgo.Connect(uri, natsgo.Name("listener-test-owed-restart"))
	if err != nil {
		t.Fatalf("connect the test's client: %v", err)
	}
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the test's JetStream context: %v", err)
	}
	const target, machine = "ses_owed_restart", "owed-restart"
	known, err := session.OpenKnownSessions(ctx, bustest.Fixture(conn), session.WithKnownSessionReplicas(1))
	if err != nil {
		t.Fatalf("open the known-session store: %v", err)
	}
	t.Cleanup(known.StopWatch)
	testwait.Until(t, "the known-session store to open its bucket and read it whole", func() (bool, bool) {
		opened := known.Opened()
		return opened, opened
	})
	if err := known.RecordWithin(ctx, session.KnownSession{SessionID: target, Title: "a stopped session"}, nil); err != nil {
		t.Fatalf("record %s as a known session: %v", target, err)
	}

	binary := cmdtest.Build(t, "envoy-listener")
	first := startDualListener(t, binary, uri, machine)
	first.waitHealthy(t)
	first.awaitKnown(t, target)
	message := first.send(t, ctx, js, target)
	first.awaitJudged(t, message)
	first.awaitAcknowledged(t, ctx, js, message)
	first.Terminate(t)
	first.WaitExit(t, "SIGTERM")

	agents, err := legionagents.Open(ctx, conn, legionagents.WithReplicas(1))
	if err != nil {
		t.Fatalf("open the Legion agent registry: %v", err)
	}
	if _, err := agents.Put(ctx, legionagents.Entry{
		SessionID: target, LegionProject: dualProjectA, Issue: "ACME-2", Role: "implementer",
		RoleToken: legionclaim.RoleToken(dualProjectA, "ACME-2", "implementer"), Title: "Legion implementer · ACME-2", Harness: "omp",
		StartedAt: "2026-12-01T00:00:00Z",
	}); err != nil {
		t.Fatalf("record %s in the Legion agent registry: %v", target, err)
	}

	second := startDualListener(t, binary, uri, machine)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the first start's output:\n%s\nthe second start's output:\n%s", first.Output.String(), second.Output.String())
		}
	})
	second.waitHealthy(t)
	lane := contracts.LegionWakeSubject(dualProjectA)
	stored := testwait.Until(t, "the next start to store the owed wake's copy on "+lane, func() (*natsgo.RawStreamMsg, bool) {
		msg, err := js.GetLastMsg(bus.Stream, lane, natsgo.Context(ctx))
		return msg, err == nil
	})
	var item contracts.Envelope
	if err := json.Unmarshal(stored.Data, &item); err != nil {
		t.Fatalf("decode the copy on %s: %v", lane, err)
	}
	wake := dualWake{seq: stored.Sequence, msgID: stored.Header.Get(natsgo.MsgIdHdr), item: item}
	dualRequireKeyed(t, "the copy the next start stored", message, wake, lane, bus.ForwardMsgID(message.key(), lane))
	info, err := js.StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: contracts.LegionWakeSubject("*")}, natsgo.Context(ctx))
	if err != nil {
		t.Fatalf("read the stream's project wake subjects: %v", err)
	}
	if want := map[string]uint64{lane: 1}; !maps.Equal(info.State.Subjects, want) {
		t.Errorf("the stream holds %v on the projects' wake subjects, want %v: the owed wake once", info.State.Subjects, want)
	}
}
