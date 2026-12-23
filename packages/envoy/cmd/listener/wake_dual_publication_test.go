package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	dualSenderMachine    = "dual-sender"
	dualOtherMachine     = "dual-other"
	dualProjectA         = "acme"
	dualProjectB         = "other"
	dualProjectSession   = "ses_dual_project"
	dualUnknownSession   = "ses_dual_unknown"
	dualRetryWindow      = "ENVOY_UNPLACEABLE_RETRY_WINDOW=2s"
	dualReceivedLine     = "listener received"
	dualWakeReportedLine = "listener agent wake reported"
	dualNoEntrySeries    = `envoy_listener_wakes_without_project_total{kind="agent_message",cause="no_entry"} `
)

var dualReportStoredLines = []string{"legion wake report published", "legion wake report was already stored"}

// TestDuringTheMoveTwoListenersStoreOneWakeOnEachSubject runs two listener processes built from
// this tree on a NATS server of the test's own, with the retry wait dualRetryWindow, and three
// daemons' consumers: one on project A's wake subject, one on project B's and one on the shared
// subject alone. Before either listener starts it writes a known-session record of each target
// and the first target's registry entry (dualRecordTargets), so each send through the sender's
// POST /v1/messages/send stores its message, and each listener's durable then judges it too.
//
// It reads the wakes once each listener has written that it stored the wake of each message at a
// delivery after the one it sent back for the retry wait (awaitJudged), and each durable's
// acknowledgement floor has passed each message. The first message must have one wake on A's
// subject and one on the shared subject, each keyed on the stored message's dedupe key, and
// the second one wake, on the shared subject alone; B's consumer and every other project's
// subject hold none. A listener that keys each wake anew and stores no project copy stores one
// wake on the shared subject for each judgement of the message, the send route's and each
// durable's, and none on A's, and fails there. The test then waits for the send route's own
// reports, reads the wakes again, and requires each listener to count each decision it made for
// the second message (dualNoEntrySeries).
func TestDuringTheMoveTwoListenersStoreOneWakeOnEachSubject(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	_, uri := testnats.Start(t)
	conn, err := natsgo.Connect(uri, natsgo.Name("listener-test-dual-publication"))
	if err != nil {
		t.Fatalf("connect the test's client: %v", err)
	}
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the test's JetStream context: %v", err)
	}
	dualRecordTargets(t, ctx, conn)

	binary := cmdtest.Build(t, "envoy-listener")
	sender := startDualListener(t, binary, uri, dualSenderMachine)
	other := startDualListener(t, binary, uri, dualOtherMachine)
	listeners := []dualListener{sender, other}
	t.Cleanup(func() {
		if t.Failed() {
			for _, listener := range listeners {
				t.Logf("listener %s's output:\n%s", listener.machineID, listener.Output.String())
			}
		}
	})
	for _, listener := range listeners {
		listener.waitHealthy(t)
		listener.awaitRegistryRead(t)
	}
	sender.awaitKnown(t, dualProjectSession)
	sender.awaitKnown(t, dualUnknownSession)

	shared := dualReadWakes(t, js, bus.LegionWakeTopic)
	projectA := dualReadWakes(t, js, contracts.LegionWakeSubject(dualProjectA))
	projectB := dualReadWakes(t, js, contracts.LegionWakeSubject(dualProjectB))
	readers := dualReaders{shared: shared, projectA: projectA, projectB: projectB}

	first := sender.send(t, ctx, js, dualProjectSession)
	second := sender.send(t, ctx, js, dualUnknownSession)
	messages := []dualMessage{first, second}
	for _, message := range messages {
		for _, listener := range listeners {
			listener.awaitJudged(t, message)
		}
	}
	for _, message := range messages {
		for _, listener := range listeners {
			listener.awaitAcknowledged(t, ctx, js, message)
		}
	}

	readers.requireOneWakeEach(t, ctx, js, "once both durables judged both messages", first, second)
	if t.Failed() {
		t.FailNow()
	}

	for _, message := range messages {
		sender.awaitRouteReport(t, message)
	}
	readers.requireOneWakeEach(t, ctx, js, "once the send route's reports were stored too", first, second)

	for _, listener := range listeners {
		decided := listener.wakesStored(second)
		if listener.machineID == sender.machineID {
			decided++
		}
		counted, shown := listener.noEntryCount(t)
		if !shown || counted < int64(decided) {
			t.Errorf("listener %s's /metrics shows %q as %d (shown: %t), want at least %d: one for each decision it made for the message %s to %s, which no project is known for",
				listener.machineID, dualNoEntrySeries, counted, shown, decided, second.item.EventID, second.session)
		}
	}
}

func dualRecordTargets(t *testing.T, ctx context.Context, conn *natsgo.Conn) {
	t.Helper()
	known, err := session.OpenKnownSessions(ctx, bustest.Fixture(conn), session.WithKnownSessionReplicas(1))
	if err != nil {
		t.Fatalf("open the known-session store: %v", err)
	}
	t.Cleanup(known.StopWatch)
	testwait.Until(t, "the known-session store to open its bucket and read it whole", func() (bool, bool) {
		opened := known.Opened()
		return opened, opened
	})
	for _, sessionID := range []string{dualProjectSession, dualUnknownSession} {
		if err := known.RecordWithin(ctx, session.KnownSession{SessionID: sessionID, Title: "a stopped session"}, nil); err != nil {
			t.Fatalf("record %s as a known session: %v", sessionID, err)
		}
		testwait.Until(t, "the known-session store to hold the record of "+sessionID, func() (bool, bool) {
			_, recorded := known.Get(sessionID)
			return recorded, recorded
		})
	}
	agents, err := legionagents.Open(ctx, conn, legionagents.WithReplicas(1))
	if err != nil {
		t.Fatalf("open the Legion agent registry: %v", err)
	}
	if _, err := agents.Put(ctx, legionagents.Entry{
		SessionID: dualProjectSession, LegionProject: dualProjectA, Issue: "ACME-1", Role: "implementer",
		RoleToken: "legion-acme-acme-1-implementer", Title: "Legion implementer · ACME-1", Harness: "omp",
		StartedAt: "2026-12-01T00:00:00Z",
	}); err != nil {
		t.Fatalf("record %s in the Legion agent registry: %v", dualProjectSession, err)
	}
}

type dualListener struct {
	*listenerProcess
	machineID string
	durable   string
}

func startDualListener(t *testing.T, binary, uri, machineID string) dualListener {
	t.Helper()
	return dualListener{
		listenerProcess: startListenerProcess(t, binary, uri, machineID, dualRetryWindow),
		machineID:       machineID,
		durable:         bus.ListenerDurable(machineID),
	}
}

func (l dualListener) awaitRegistryRead(t *testing.T) {
	t.Helper()
	path := "/v1/legion/agents/sessions/" + dualProjectSession
	type registryAnswer struct {
		status int
		body   string
	}
	read := testwait.Until(t, "listener "+l.machineID+"'s Legion agent registry to answer "+path, func() (registryAnswer, bool) {
		status, body := callListener(t, l.port, http.MethodGet, path, "")
		return registryAnswer{status: status, body: body}, status == http.StatusOK
	})
	var entry struct {
		LegionProject string `json:"legion_project"`
		Answering     bool   `json:"answering"`
	}
	if json.Unmarshal([]byte(read.body), &entry) != nil || entry.LegionProject != dualProjectA || entry.Answering {
		t.Fatalf("listener %s answered %s 200 %s, want the entry naming %s, whose project does not answer", l.machineID, path, read.body, dualProjectA)
	}
	if status, answer := callListener(t, l.port, http.MethodGet, "/v1/legion/agents/sessions/"+dualUnknownSession, ""); status != http.StatusNotFound {
		t.Fatalf("listener %s answered the registry entry of %s %d %s, want 404: the test wrote none", l.machineID, dualUnknownSession, status, answer)
	}
}

func (l dualListener) awaitKnown(t *testing.T, sessionID string) {
	t.Helper()
	testwait.Until(t, "listener "+l.machineID+" to answer "+sessionID+" as a stopped session it holds a record of", func() (string, bool) {
		status, body := callListener(t, l.port, http.MethodGet, "/v1/registry/"+sessionID+"?include=stopped", "")
		var answer struct {
			State string `json:"state"`
		}
		return fmt.Sprintf("%d %s", status, body), status == http.StatusOK && json.Unmarshal([]byte(body), &answer) == nil && answer.State == "stopped"
	})
}

type dualMessage struct {
	session string
	item    contracts.Envelope
	seq     uint64
}

func (m dualMessage) key() string {
	return "legion.wake.agent." + m.session + "." + m.item.DedupeKey
}

func (l dualListener) send(t *testing.T, ctx context.Context, js natsgo.JetStreamContext, sessionID string) dualMessage {
	t.Helper()
	status, body := callListener(t, l.port, http.MethodPost, "/v1/messages/send",
		`{"target_session":"`+sessionID+`","message":"a message while `+sessionID+` is stopped"}`)
	var answer struct {
		EventID string `json:"event_id"`
		State   string `json:"state"`
	}
	if status != http.StatusOK || json.Unmarshal([]byte(body), &answer) != nil || answer.State != "stopped" {
		t.Fatalf("the send to the stopped %s through listener %s answered %d %s, want 200 with state stopped", sessionID, l.machineID, status, body)
	}
	subject := contracts.LegacyAgentSubject(sessionID)
	stored, err := js.GetLastMsg(bus.Stream, subject, natsgo.Context(ctx))
	if err != nil {
		t.Fatalf("read the message the send stored on %s: %v", subject, err)
	}
	var item contracts.Envelope
	if err := json.Unmarshal(stored.Data, &item); err != nil || item.EventID != answer.EventID {
		t.Fatalf("the stream holds %s on %s, want the sent event %s", stored.Data, subject, answer.EventID)
	}
	return dualMessage{session: sessionID, item: item, seq: stored.Sequence}
}

func dualEventLines(output, eventID string) []string {
	var names []string
	for line := range strings.SplitSeq(output, "\n") {
		var record map[string]any
		if json.Unmarshal([]byte(line), &record) != nil || record["event_id"] != eventID {
			continue
		}
		if name, ok := record["msg"].(string); ok {
			names = append(names, name)
		}
	}
	return names
}

func (l dualListener) awaitJudged(t *testing.T, m dualMessage) {
	t.Helper()
	lines := testwait.Until(t, fmt.Sprintf("listener %s's line that it stored the wake of the message %s to %s", l.machineID, m.item.EventID, m.session), func() ([]string, bool) {
		lines := dualEventLines(l.Output.String(), m.item.EventID)
		return lines, slices.Contains(lines, dualWakeReportedLine)
	})
	received := 0
	for _, name := range lines[:slices.Index(lines, dualWakeReportedLine)] {
		if name == dualReceivedLine {
			received++
		}
	}
	if received < 2 {
		t.Errorf("listener %s stored the wake of the message %s to %s at its delivery %d, want after the first delivery, which it sends back for the retry wait: its lines for the event are %q",
			l.machineID, m.item.EventID, m.session, received, lines)
	}
}

func (l dualListener) awaitAcknowledged(t *testing.T, ctx context.Context, js natsgo.JetStreamContext, m dualMessage) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the durable %s's acknowledgement floor to pass stream sequence %d, the message to %s", l.durable, m.seq, m.session), func() (string, bool) {
		info, err := js.ConsumerInfo(bus.Stream, l.durable, natsgo.Context(ctx))
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("acknowledgement floor %d", info.AckFloor.Stream), info.AckFloor.Stream >= m.seq
	})
}

func (l dualListener) wakesStored(m dualMessage) int {
	return countRecords(l.listenerProcess, dualWakeReportedLine, func(record map[string]any) bool {
		return record["event_id"] == m.item.EventID && record["session_id"] == m.session
	})
}

func (l dualListener) awaitRouteReport(t *testing.T, m dualMessage) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("listener %s's line that the report its send route raised for %s is stored", l.machineID, m.session), func() (string, bool) {
		reports := 0
		for _, name := range dualReportStoredLines {
			reports += countRecords(l.listenerProcess, name, func(record map[string]any) bool {
				return record["kind"] == wakeKindAgent && record["session"] == m.session
			})
		}
		judged := l.wakesStored(m)
		return fmt.Sprintf("%d stored reports of the wake of %s, %d of them its durable's", reports, m.session, judged), reports > judged
	})
}

func (l dualListener) noEntryCount(t *testing.T) (int64, bool) {
	t.Helper()
	status, body := callListener(t, l.port, http.MethodGet, "/metrics", "")
	if status != http.StatusOK {
		t.Fatalf("listener %s answered /metrics %d %s", l.machineID, status, body)
	}
	for line := range strings.SplitSeq(body, "\n") {
		if value, ok := strings.CutPrefix(line, dualNoEntrySeries); ok {
			counted, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				t.Fatalf("listener %s's /metrics shows %q: %v", l.machineID, line, err)
			}
			return counted, true
		}
	}
	return 0, false
}

type dualWake struct {
	seq     uint64
	msgID   string
	item    contracts.Envelope
	kind    string
	session string
}

type dualWakeReader struct {
	subject string

	mu      sync.Mutex
	through uint64
	wakes   []dualWake
}

func dualReadWakes(t *testing.T, js natsgo.JetStreamContext, subject string) *dualWakeReader {
	t.Helper()
	reader := &dualWakeReader{subject: subject}
	subscription, err := js.Subscribe(subject, func(msg *natsgo.Msg) {
		meta, err := msg.Metadata()
		if err != nil {
			return
		}
		wake := dualWake{seq: meta.Sequence.Stream, msgID: msg.Header.Get(natsgo.MsgIdHdr)}
		var report struct {
			Kind    string `json:"kind"`
			Session string `json:"session"`
		}
		if json.Unmarshal(msg.Data, &wake.item) == nil && json.Unmarshal([]byte(wake.item.Payload), &report) == nil {
			wake.kind, wake.session = report.Kind, report.Session
		}
		reader.mu.Lock()
		defer reader.mu.Unlock()
		reader.through = meta.Sequence.Stream
		reader.wakes = append(reader.wakes, wake)
	}, natsgo.OrderedConsumer(), natsgo.DeliverAll())
	if err != nil {
		t.Fatalf("read the wakes the stream stores on %s: %v", subject, err)
	}
	t.Cleanup(func() { _ = subscription.Unsubscribe() })
	return reader
}

func (r *dualWakeReader) stored(t *testing.T, ctx context.Context, js natsgo.JetStreamContext) []dualWake {
	t.Helper()
	var last uint64
	switch msg, err := js.GetLastMsg(bus.Stream, r.subject, natsgo.Context(ctx)); {
	case err == nil:
		last = msg.Sequence
	case !errors.Is(err, natsgo.ErrMsgNotFound):
		t.Fatalf("read the stream's last message on %s: %v", r.subject, err)
	}
	testwait.Until(t, fmt.Sprintf("the reader of %s to read the stream through sequence %d", r.subject, last), func() (uint64, bool) {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.through, r.through >= last
	})
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.wakes)
}

func dualAgentWakes(wakes []dualWake, sessionID string) []dualWake {
	var found []dualWake
	for _, wake := range wakes {
		if wake.kind == wakeKindAgent && wake.session == sessionID {
			found = append(found, wake)
		}
	}
	return found
}

type dualReaders struct {
	shared, projectA, projectB *dualWakeReader
}

func (r dualReaders) requireOneWakeEach(t *testing.T, ctx context.Context, js natsgo.JetStreamContext, when string, first, second dualMessage) {
	t.Helper()
	shared, projectA, projectB := r.shared.stored(t, ctx, js), r.projectA.stored(t, ctx, js), r.projectB.stored(t, ctx, js)
	firstShared, firstA := dualAgentWakes(shared, first.session), dualAgentWakes(projectA, first.session)
	if len(firstShared) != 1 || len(firstA) != 1 {
		t.Errorf("%s, the shared subject %s holds %d wakes of the message %s to %s and project %s's subject %s holds %d, want one on each",
			when, r.shared.subject, len(firstShared), first.item.EventID, first.session, dualProjectA, r.projectA.subject, len(firstA))
	} else {
		dualRequireKeyed(t, when, first, firstShared[0], r.shared.subject, first.key())
		dualRequireKeyed(t, when, first, firstA[0], r.projectA.subject, bus.ForwardMsgID(first.key(), r.projectA.subject))
		if firstA[0].item.EventID != firstShared[0].item.EventID {
			t.Errorf("%s, the wake of the message %s to %s has event id %s on %s and %s on %s, want one wake in both copies",
				when, first.item.EventID, first.session, firstShared[0].item.EventID, r.shared.subject, firstA[0].item.EventID, r.projectA.subject)
		}
	}
	if secondShared := dualAgentWakes(shared, second.session); len(secondShared) != 1 {
		t.Errorf("%s, the shared subject %s holds %d wakes of the message %s to %s, which no project is known for, want one",
			when, r.shared.subject, len(secondShared), second.item.EventID, second.session)
	} else {
		dualRequireKeyed(t, when, second, secondShared[0], r.shared.subject, second.key())
	}
	if len(projectB) != 0 {
		t.Errorf("%s, project %s's consumer read %d messages on %s, want none: %+v", when, dualProjectB, len(projectB), r.projectB.subject, projectB)
	}
	everyProject := contracts.LegionWakeSubject("*")
	info, err := js.StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: everyProject}, natsgo.Context(ctx))
	if err != nil {
		t.Fatalf("read the stream's messages on %s: %v", everyProject, err)
	}
	if want := map[string]uint64{r.projectA.subject: 1}; !maps.Equal(info.State.Subjects, want) {
		t.Errorf("%s, the stream holds %v on the projects' wake subjects (%s), want %v: the first message's copy on %s's alone",
			when, info.State.Subjects, everyProject, want, dualProjectA)
	}
}

func dualRequireKeyed(t *testing.T, when string, m dualMessage, wake dualWake, subject, msgID string) {
	t.Helper()
	if wake.msgID != msgID || wake.item.DedupeKey != m.key() || wake.item.Topic != subject {
		t.Errorf("%s, the wake of the message %s to %s on %s has message id %q, dedupe key %q and topic %q, want %q, %q and %q",
			when, m.item.EventID, m.session, subject, wake.msgID, wake.item.DedupeKey, wake.item.Topic, msgID, m.key(), subject)
	}
}
