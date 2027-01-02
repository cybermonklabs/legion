package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/id"
	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/listenertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	natsgo "github.com/nats-io/nats.go"
)

type outcomesProof struct {
	t             *testing.T
	uri           string
	binary        string
	recordAge     time.Duration
	publisher     *bus.Client
	a, b, c, d, e *listenertest.Listener
	beat          *pacedBeat
}

const (
	outcomesMachineA  = "outcomes-a"
	outcomesMachineB  = "outcomes-b"
	outcomesRecordAge = 2 * time.Minute

	outcomesKeptWindow = 20 * time.Second
)

func outcomesListenerBinary(t *testing.T) string {
	t.Helper()
	return listenertest.Binary(t, listenertest.Build{Tags: []string{listenertest.ObservationTag}, X: []string{
		"main.storeRequestWaitBuild=150s", "main.roleKeepWindowBuild=" + outcomesKeptWindow.String(),
	}})
}

func newOutcomesProof(t *testing.T, binary string, recordAge time.Duration) *outcomesProof {
	t.Helper()
	_, uri := testnats.StartConfig(t, "max_payload: 65536\n", []string{"-js"}, true)
	provisionRecordAge(t, uri, recordAge)
	p := &outcomesProof{t: t, uri: uri, binary: binary, recordAge: recordAge}
	p.a = p.listener(t, outcomesMachineA, false, readyLine, relayLogOn)
	p.b = p.listener(t, outcomesMachineB, false, readyLine,
		"ENVOY_SESSION_REAP_INTERVAL="+testwait.Remaining(t, 0).String())
	p.publisher = connectPublisher(t, uri)
	p.beat = startPacedBeat(t, recordAge/5)
	return p
}

func (p *outcomesProof) listener(t *testing.T, machine string, held bool, wait string, env ...string) *listenertest.Listener {
	t.Helper()
	settings := append([]string{bus.SessionMaxAgeEnvVar + "=" + p.recordAge.String(),
		"ENVOY_SESSION_CONSUMER_SWEEP_INTERVAL=" + reapWiringSweepInterval(p.t).String(),
		"ENVOY_SESSION_REAP_INTERVAL=1s"}, env...)
	options := listenertest.Options{Binary: p.binary, NATSURL: p.uri, MachineID: machine, Token: listenerTestToken, Observe: true, Env: settings}
	if held {
		options.Holds = []string{barrierListenerBeforeBind}
	}
	l := listenertest.Start(p.t, options)
	l.WaitForOutput(t, wait)
	if held {
		requireStandbyBeforeBind(t, l)
	}
	p.t.Cleanup(func() {
		if p.t.Failed() {
			p.t.Logf("listener %s on port %d:\n%s", machine, l.Port, l.Output.String())
		}
	})
	return l
}

func (p *outcomesProof) registerAt(t *testing.T, l *listenertest.Listener, id, epoch string) {
	t.Helper()
	body := consumerRegistration(id, epoch)
	p.beat.register(t, id, l.Port, body)
}

func (p *outcomesProof) session(t *testing.T, id string, rule listenertest.Rule, topics ...string) (*listenertest.StandIn, uint64) {
	t.Helper()
	stand := listenertest.StartStandIn(p.t, testnats.Connect(p.t, p.uri), id, func(f listenertest.Frame) []string {
		if strings.Contains(string(f.Msg.Data), answeredFirst) {
			return listenertest.Done(f)
		}
		return rule(f)
	})
	hold := p.a.Control.Arm(t, barrierRelayAfterRestartBeforePull, listenertest.Selector{SessionID: id})
	body := consumerRegistration(id, "epoch-1", topics...)
	p.beat.register(t, id, p.a.Port, body)
	p.a.Control.AwaitReached(t, 0, hold)
	start := awaitLogRecords(t, p.a, relayEventStart, map[string]any{"session_id": id}, 1)[0]
	boundary := recordNumber(t, start, "last_seq")
	p.a.Control.Release(t, hold.ID)
	p.a.Control.Await(t, 0, "the session's first request", func(e listenertest.Event) bool {
		return e.Kind == listenertest.EventPullRequest && e.SessionID == id
	})
	return stand, boundary
}

const answeredFirst = "answered before the session goes silent"

func (p *outcomesProof) answerFirst(t *testing.T, stand *listenertest.StandIn, id string) {
	t.Helper()
	seq := storeFor(t, p.publisher, contracts.LegacyAgentSubject(id), answeredFirst)
	nextOf(t, stand, answeredFirst)
	p.settled(t, id, seq)
}

func outcomeSnapshot(t *testing.T, l *listenertest.Listener) outcomeCounts {
	t.Helper()
	ctx, cancel := liveRequestContext(t)
	defer cancel()
	counts, err := readOutcomes(ctx, l)
	if err != nil {
		t.Fatal(err)
	}
	return counts
}

func readOutcomes(ctx context.Context, l *listenertest.Listener) (outcomeCounts, error) {
	series := []string{handoverReceiptsMetric, openReceiptsTotalMetric, openReceiptsMetric, awaitingReceiptMetric,
		moveSeries(moveMachine), moveSeries(moveBinding), moveSeries("other"), refusalSeries("other"), expirySeries("other")}
	for _, value := range deliveryOutcomeValues {
		series = append(series, outcomeSeries(value))
	}
	for _, value := range deliveryRefusalReasons {
		series = append(series, refusalSeries(value))
	}
	for _, value := range deliveryExpiryReasons {
		series = append(series, expirySeries(value))
	}
	text, err := readMetrics(ctx, l.Port)
	if err != nil {
		return nil, err
	}
	got := outcomeCounts{}
	for _, key := range series {
		value, exists := bodySeriesValue(text, key)
		if !exists {
			return nil, fmt.Errorf("the listener serves no %s", key)
		}
		got[key] = value
	}
	return got, nil
}

func (p *outcomesProof) delta(t *testing.T, l *listenertest.Listener, before, want outcomeCounts) {
	t.Helper()
	published := []string{outcomeSeries(outcomeSent), outcomeSeries(outcomeRedelivered)}
	ctx := testwait.ReadingContext(t)
	testwait.Until(t, fmt.Sprintf("listener port %d's sent and redelivered to grow by %g and %g", l.Port, want[published[0]], want[published[1]]), func() (string, bool) {
		now, err := readOutcomes(ctx, l)
		if err != nil {
			return err.Error(), false
		}
		var short []string
		for _, key := range published {
			if grown := now[key] - before[key]; grown < want[key] {
				short = append(short, fmt.Sprintf("%s grew by %g", key, grown))
			}
		}
		return strings.Join(short, "; "), len(short) == 0
	})
	after := outcomeSnapshot(t, l)
	for key, previous := range before {
		if got := after[key] - previous; got != want[key] {
			t.Errorf("listener port %d: %s grew by %g, want %g", l.Port, key, got, want[key])
		}
	}
	requireALineForEachCount(t, l)
}

func deliveryLineCounts(l *listenertest.Listener) outcomeCounts {
	counts := outcomeCounts{}
	for line := range strings.Lines(l.Output.String()) {
		var entry struct {
			Event, Outcome, Reason string
			Messages               float64
		}
		if !strings.Contains(line, `"envoy.delivery"`) || json.Unmarshal([]byte(line), &entry) != nil || entry.Event != "envoy.delivery" {
			continue
		}
		n := max(entry.Messages, 1)
		counts[outcomeSeries(entry.Outcome)] += n
		if entry.Reason != "" {
			counts[expirySeries(entry.Reason)] += n
		}
	}
	return counts
}

func requireALineForEachCount(t *testing.T, l *listenertest.Listener) {
	t.Helper()
	var series []string
	for _, value := range deliveryOutcomeValues {
		series = append(series, outcomeSeries(value))
	}
	for _, value := range deliveryExpiryReasons {
		series = append(series, expirySeries(value))
	}
	ctx := testwait.ReadingContext(t)
	testwait.Until(t, fmt.Sprintf("listener port %d's envoy.delivery lines to name each outcome it counted since its start, once", l.Port), func() (string, bool) {
		counted, err := readOutcomes(ctx, l)
		if err != nil {
			return err.Error(), false
		}
		lines := deliveryLineCounts(l)
		var differ []string
		for _, key := range series {
			if counted[key] != lines[key] {
				differ = append(differ, fmt.Sprintf("%s is %g and its lines name %g", key, counted[key], lines[key]))
			}
		}
		return strings.Join(differ, "; "), len(differ) == 0
	})
}

func (p *outcomesProof) deltaWithKeptEnd(t *testing.T, beforeA, beforeB, wantA, end outcomeCounts) {
	t.Helper()
	testwait.Until(t, "listener A or B to count the kept copy that it ended: both sweep at one time of the wall clock", func() (string, bool) {
		a, b := outcomeSnapshot(t, p.a), outcomeSnapshot(t, p.b)
		var short []string
		for key, count := range end {
			if grown := a[key] - beforeA[key] + b[key] - beforeB[key]; grown < count {
				short = append(short, fmt.Sprintf("%s grew by %g on both listeners together", key, grown))
			}
		}
		return strings.Join(short, "; "), len(short) == 0
	})
	letter, wantB := outcomeSeries(outcomeDeadLetter), outcomeCounts{}
	if outcomeSnapshot(t, p.b)[letter] != beforeB[letter] {
		wantB = end
	} else {
		wantA = maps.Clone(wantA)
		maps.Copy(wantA, end)
	}
	p.delta(t, p.a, beforeA, wantA)
	p.delta(t, p.b, beforeB, wantB)
}

func (p *outcomesProof) received(t *testing.T, l *listenertest.Listener, before outcomeCounts, stand *listenertest.StandIn) int {
	t.Helper()
	sent := outcomeSeries(outcomeSent)
	type counts struct {
		Frames int
		Sent   float64
		Err    error
	}
	ctx := testwait.ReadingContext(t)
	return testwait.Until(t, fmt.Sprintf("the stand-in to receive every frame listener port %d counted sent", l.Port), func() (counts, bool) {
		frames := stand.Frames()
		total, err := readSeries(ctx, l, sent)
		now := counts{Frames: frames, Sent: total - before[sent], Err: err}
		return now, err == nil && now.Sent == float64(now.Frames)
	}).Frames
}

func (p *outcomesProof) settled(t *testing.T, id string, through uint64) {
	t.Helper()
	testwait.Until(t, id+"'s consumer to acknowledge its completed frames", func() (string, bool) {
		info := sessionConsumerInfo(t, p.publisher, id)
		return fmt.Sprintf("floor %d, pending acks %d", info.AckFloor.Stream, info.NumAckPending), info.AckFloor.Stream >= through && info.NumAckPending == 0
	})
}

func (p *outcomesProof) frameGap(t *testing.T) {
	const id = "ses_outcomes_o6"
	var answer atomic.Bool
	stand, boundary := p.session(t, id, func(f listenertest.Frame) []string {
		if answer.Load() {
			return listenertest.Done(f)
		}
		return nil
	})
	before := outcomeSnapshot(t, p.a)
	hold := p.a.Control.Arm(t, barrierRelayBeforeRestart, listenertest.Selector{SessionID: id})
	m0 := storeFor(t, p.publisher, contracts.LegacyAgentSubject(id), "O6 m0")
	nextOf(t, stand, "O6 m0")
	nextOf(t, stand, "O6 m0")
	m1 := storeFor(t, p.publisher, contracts.LegacyAgentSubject(id), "O6 m1")
	m2 := storeFor(t, p.publisher, contracts.LegacyAgentSubject(id), "O6 m2")
	if m0 <= boundary || m1-boundary >= 50 {
		t.Fatalf("UNKNOWN: O6's boundary %d and messages %d, %d do not make the required small fresh-stream prefix", boundary, m0, m1)
	}
	for seq := uint64(1); seq <= m1; seq++ {
		if err := p.publisher.JS().DeleteMsg(bus.Stream, seq, natsgo.Context(testwait.Context(t))); err != nil {
			t.Fatalf("delete sequence %d: %v", seq, err)
		}
	}
	p.a.Control.AwaitReached(t, 0, hold)
	answer.Store(true)
	p.a.Control.Release(t, hold.ID)
	frame := nextOf(t, stand, "O6 m2")
	if frame.Msg.Header.Get(bus.RelayHeaderGap) != "true" {
		t.Errorf("m2 carries Envoy-Gap %q, want true", frame.Msg.Header.Get(bus.RelayHeaderGap))
	}
	p.settled(t, id, m2)
	stepPresence(t, p.a.Control)
	requireLiveRewinds(t, p.a, id, relayRewindMismatch.String())
	p.delta(t, p.a, before, outcomeCounts{
		outcomeSeries(outcomeSent): float64(stand.Frames()), outcomeSeries(outcomeDone): 1,
		outcomeSeries(outcomeReceived): 1, outcomeSeries(outcomeGap): 1,
		outcomeSeries(outcomeExpired): 1, expirySeries(expiryStreamRemoved): 1,
		outcomeSeries(outcomeRedelivered): float64(stand.Frames() - 2),
	})
}

func requireLiveRewinds(t *testing.T, l *listenertest.Listener, sessionID string, causes ...string) {
	t.Helper()
	var got []string
	for _, line := range edgeSessionLogLines(l.Output.String(), "INFO", relayRewindPrefix, sessionID) {
		cause, _ := line["cause"].(string)
		got = append(got, cause)
	}
	if !slices.Equal(got, causes) {
		t.Errorf("listener port %d's relay of %s logged rewinds caused by %q, want %q", l.Port, sessionID, got, causes)
	}
}

func (p *outcomesProof) pauseResend(t *testing.T) {
	const id = "ses_outcomes_o1"
	var complete, answerProbe atomic.Bool
	stand, boundary := p.session(t, id, func(f listenertest.Frame) []string {
		if complete.Load() {
			return listenertest.Done(f)
		}
		data := string(f.Msg.Data)
		if strings.Contains(data, "O1 g") || answerProbe.Load() && strings.Contains(data, "O1 f") {
			return listenertest.Received(f)
		}
		return nil
	})
	p.beat.drop(id)
	p.answerFirst(t, stand, id)
	before := outcomeSnapshot(t, p.a)
	hold := p.a.Control.Arm(t, barrierRelayBeforeRestart, listenertest.Selector{SessionID: id})
	f := storeFor(t, p.publisher, contracts.LegacyAgentSubject(id), "O1 f")
	g := storeFor(t, p.publisher, contracts.LegacyAgentSubject(id), "O1 g")
	first := nextOf(t, stand, "O1 f")
	nextOf(t, stand, "O1 g")
	if f <= boundary || g <= boundary {
		t.Fatalf("the two stores %d, %d must be above A's recorded H %d", f, g, boundary)
	}
	awaitAtLeast(t, p.a, outcomeSeries(outcomeReceived), before[outcomeSeries(outcomeReceived)]+1)
	answerProbe.Store(true)
	if probe := nextOf(t, stand, "O1 f"); probe.Msg.Reply != first.Msg.Reply {
		t.Errorf("the copy of f after the pause came on reply subject %s, want the probe's resend on f's own %s", probe.Msg.Reply, first.Msg.Reply)
	}
	p.a.Control.AwaitReached(t, 0, hold)
	complete.Store(true)
	p.a.Control.Release(t, hold.ID)
	for _, text := range []string{"O1 f", "O1 g"} {
		if frame := nextOf(t, stand, text); frame.Msg.Header.Get(bus.RelayHeaderDelivered) != "1" {
			t.Errorf("the copy of %s after the restart has Envoy-Delivered %q, want 1", text, frame.Msg.Header.Get(bus.RelayHeaderDelivered))
		}
	}
	p.settled(t, id, g)
	if recreated := listenerRecords(p.a, relayEventConsumerRecreated, map[string]any{"session_id": id}); len(recreated) != 0 {
		t.Errorf("A's restart after the pause made the consumer again: %v", recreated)
	}
	raised := awaitLogRecords(t, p.a, relayEventBoundaryRaised, map[string]any{"session_id": id}, 1)[0]
	if h := recordNumber(t, raised, "boundary"); h < g {
		t.Errorf("A's restart after the pause reports H %d below g at %d", h, g)
	}
	requireLiveRewinds(t, p.a, id, relayRewindReply.String())
	p.delta(t, p.a, before, outcomeCounts{
		outcomeSeries(outcomeSent): float64(stand.Frames() - 1), outcomeSeries(outcomeReceived): 2,
		outcomeSeries(outcomeDone): 2, outcomeSeries(outcomeRedelivered): float64(stand.Frames() - 3),
	})
	p.beat.set(id, p.a.Port, consumerRegistration(id, "epoch-1"))
}

func (p *outcomesProof) replacement(t *testing.T) {
	const id = "ses_outcomes_o1b"
	var complete atomic.Bool
	stand, boundary := p.session(t, id, func(f listenertest.Frame) []string {
		if complete.Load() {
			return listenertest.Done(f)
		}
		if strings.Contains(string(f.Msg.Data), "O1b f") {
			return listenertest.Received(f)
		}
		return nil
	})
	p.beat.drop(id)
	before := outcomeSnapshot(t, p.a)
	start := awaitLogRecords(t, p.a, relayEventStart, map[string]any{"session_id": id}, 1)[0]
	hold := p.a.Control.Arm(t, barrierRelayBeforeRestart, listenertest.Selector{SessionID: id})
	f := storeFor(t, p.publisher, contracts.LegacyAgentSubject(id), "O1b f")
	g := storeFor(t, p.publisher, contracts.LegacyAgentSubject(id), "O1b g")
	nextOf(t, stand, "O1b f")
	nextOf(t, stand, "O1b g")
	if f <= boundary || g <= boundary {
		t.Fatal("the initial O1b frames must be above A's recorded H")
	}
	awaitAtLeast(t, p.a, openReceiptsMetric, before[openReceiptsMetric]+1)
	newStart := p.a.Control.Arm(t, barrierRelayAfterRestartBeforePull, listenertest.Selector{SessionID: id})
	mark := p.a.Control.Seq(t)
	body := consumerRegistration(id, "epoch-2")
	registerAnswer(t, p.a.Port, body)
	replacement := p.a.Control.AwaitReached(t, mark, hold)
	if replacement.RunID == start["run_id"] {
		t.Fatalf("the run held before its restart is the first run %s, want its replacement", replacement.RunID)
	}
	records := listenerRecords(p.a, relayEventRunReplaced, map[string]any{"session_id": id})
	if len(records) != 1 || records[0]["relay_id"] != start["relay_id"] || records[0]["run_id"] != replacement.RunID || records[0]["cause"] != "new_epoch" {
		t.Errorf("the epoch change wrote run_replaced records %v, want one, new_epoch, in relay %v for the new run %s", records, start["relay_id"], replacement.RunID)
	}
	p.a.Control.Release(t, hold.ID)
	started := p.a.Control.AwaitReached(t, mark, newStart)
	if started.RunID != replacement.RunID || started.Boundary == nil || started.Boundary.Created {
		t.Fatalf("the new run did not keep the consumer: %+v", started)
	}
	reconnect := p.a.Control.Arm(t, barrierRelayBeforeRestart, listenertest.Selector{SessionID: id, RunID: replacement.RunID})
	p.a.Control.Release(t, newStart.ID)
	nextOf(t, stand, "O1b f")
	nextOf(t, stand, "O1b g")
	reconnected := consumerRegistration(id, "epoch-2", pauseFollowedTopic)
	registerAnswer(t, p.a.Port, reconnected)
	p.a.Control.AwaitReached(t, mark, reconnect)
	if records := listenerRecords(p.a, relayEventRunReplaced, map[string]any{"session_id": id}); len(records) != 1 {
		t.Errorf("after the reconnect A wrote run_replaced records %v, want the epoch change's one: the reconnect's pass replaces no run", records)
	}
	complete.Store(true)
	p.a.Control.Release(t, reconnect.ID)
	for _, text := range []string{"O1b f", "O1b g"} {
		if frame := nextOf(t, stand, text); frame.Msg.Header.Get(bus.RelayHeaderDelivered) != "1" {
			t.Errorf("the reconnect's copy of %s is delivery %q, want 1", text, frame.Msg.Header.Get(bus.RelayHeaderDelivered))
		}
	}
	p.settled(t, id, g)
	requireLiveRewinds(t, p.a, id, relayRewindWakeFilterChanged.String())
	p.delta(t, p.a, before, outcomeCounts{
		outcomeSeries(outcomeSent): float64(stand.Frames()), outcomeSeries(outcomeReceived): 1,
		handoverReceiptsMetric: 1, outcomeSeries(outcomeDone): 2,
		outcomeSeries(outcomeRedelivered): float64(stand.Frames() - 2),
	})
	if ends := listenerRecords(p.a, relayEventEnd, map[string]any{"session_id": id}); len(ends) != 0 {
		t.Errorf("replacement and reconnect ended the relay: %v", ends)
	}
	p.beat.set(id, p.a.Port, reconnected)
}

func (p *outcomesProof) roleAndTopic(t *testing.T) {
	const id, role, topic = "ses_outcomes_routes", "outcomes-routes", "notifications.github.acme.outcomes.push.main"
	stand, _ := p.session(t, id, listenertest.Done, topic)
	p.post(t, "/v1/roles/set", map[string]string{"session_id": id, "role": role}, http.StatusOK)
	for _, message := range []struct {
		text  string
		store func(text string)
	}{
		{"one message on a topic the session follows", func(text string) { storeFor(t, p.publisher, topic, text) }},
		{"one message to a role the session holds", func(text string) {
			p.post(t, "/v1/messages/publish", map[string]string{"topic": contracts.RoleTopicPrefix + role, "source": "agent",
				"source_session": "ses_outcomes_routes_sender", "message": text}, http.StatusOK)
		}},
	} {
		before := outcomeSnapshot(t, p.a)
		message.store(message.text)
		p.settled(t, id, proofFrameSeq(t, nextOf(t, stand, message.text)))
		p.delta(t, p.a, before, outcomeCounts{outcomeSeries(outcomeSent): 1, outcomeSeries(outcomeReceived): 1, outcomeSeries(outcomeDone): 1})
	}
}

func (p *outcomesProof) nak(t *testing.T) {
	const id = "ses_outcomes_o2"
	stand, boundary := p.session(t, id, func(f listenertest.Frame) []string {
		if f.Number == 1 {
			return []string{bus.RelayReplyReceived, bus.RelayReplyReceived, bus.RelayReplyNak}
		}
		return listenertest.Done(f)
	})
	before := outcomeSnapshot(t, p.a)
	seq := storeFor(t, p.publisher, contracts.LegacyAgentSubject(id), "O2 duplicate receipts then nak")
	if seq <= boundary {
		t.Fatal("O2 must be stored above A's recorded H")
	}
	stand.Next(t)
	stand.Next(t)
	p.settled(t, id, seq)
	p.delta(t, p.a, before, outcomeCounts{
		outcomeSeries(outcomeSent): float64(stand.Frames()), outcomeSeries(outcomeReceived): 1,
		outcomeSeries(outcomeDone): 1, outcomeSeries(outcomeNak): float64(stand.Sent(bus.RelayReplyNak)),
	})
}

func (p *outcomesProof) doneOnly(t *testing.T) {
	const id = "ses_outcomes_o3"
	stand, boundary := p.session(t, id, listenertest.Reply(bus.RelayReplyDone))
	before := outcomeSnapshot(t, p.a)
	seq := storeFor(t, p.publisher, contracts.LegacyAgentSubject(id), "O3 done only")
	if seq <= boundary {
		t.Fatal("O3 must be stored above A's recorded H")
	}
	stand.Next(t)
	p.settled(t, id, seq)
	if receipts := stand.Sent(bus.RelayReplyReceived); receipts != 0 {
		t.Fatalf("the done-only stand-in sent %d received replies", receipts)
	}
	p.delta(t, p.a, before, outcomeCounts{
		outcomeSeries(outcomeSent): float64(stand.Frames()), outcomeSeries(outcomeReceived): 1,
		outcomeSeries(outcomeDone): 1,
	})
}

func (p *outcomesProof) refusal(t *testing.T) {
	const id = "ses_outcomes_refusal"
	stand, _ := p.session(t, id, listenertest.Done)
	before := outcomeSnapshot(t, p.a)
	subject := contracts.LegacyAgentSubject(id)
	item := newEnvelope("agent", subject, "too large to relay")
	item.Payload = "p"
	size := int(p.publisher.Conn.MaxPayload()) - 64
	item.Payload += strings.Repeat("p", size-len(marshalListenerEnvelope(t, item)))
	data := marshalListenerEnvelope(t, item)
	if len(data) != size {
		t.Fatalf("the stored frame is %d bytes, want %d", len(data), size)
	}
	ack, err := p.publisher.JS().Publish(subject, data, natsgo.Context(testwait.Context(t)))
	if err != nil {
		t.Fatalf("store the envelope below max_payload: %v", err)
	}
	marker := storeFor(t, p.publisher, subject, "the marker after the refused frame")
	notice := stand.Next(t)
	var envelope contracts.Envelope
	var payload relayTooLargePayload
	if json.Unmarshal(notice.Msg.Data, &envelope) != nil || json.Unmarshal([]byte(envelope.Payload), &payload) != nil ||
		payload.Reason != relayTooLargeReason || payload.EventID != item.EventID || proofFrameSeq(t, notice) != ack.Sequence {
		t.Errorf("the session's first frame is %.300s, want the notice of the message stored at %d", notice.Msg.Data, ack.Sequence)
	}
	if frame := stand.Next(t); !strings.Contains(string(frame.Msg.Data), "the marker after the refused frame") {
		t.Errorf("the session's frame after the notice is %.300s, want the marker", frame.Msg.Data)
	}
	p.settled(t, id, marker)
	p.delta(t, p.a, before, outcomeCounts{
		outcomeSeries(outcomeSent): float64(stand.Frames()), outcomeSeries(outcomeReceived): 1,
		outcomeSeries(outcomeDone): 1, outcomeSeries(outcomeRefused): 1, refusalSeries(refusalTooLarge): 1,
	})
}

func proofFrameSeq(t *testing.T, f listenertest.Frame) uint64 {
	t.Helper()
	seq, err := strconv.ParseUint(f.Msg.Header.Get(bus.RelayHeaderStreamSeq), 10, 64)
	if err != nil {
		t.Fatalf("the frame has no stream sequence: %v", err)
	}
	return seq
}

func (p *outcomesProof) post(t *testing.T, path string, body any, want int) string {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	status, answer := callListener(t, p.a.Port, http.MethodPost, path, string(data))
	if status != want {
		t.Fatalf("POST %s %s answered %d: %s; want %d", path, data, status, answer, want)
	}
	return answer
}

func (p *outcomesProof) keep(t *testing.T, role string, message map[string]string) time.Time {
	t.Helper()
	data, err := json.Marshal(message)
	if err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	status, answer := callListener(t, p.a.Port, http.MethodPost, "/v1/messages/publish", string(data))
	took := time.Since(began)
	if status == http.StatusNotFound && took >= roleKeepPublishWindow {
		return p.keptUnacknowledged(t, role, message["message"], answer).Add(outcomesKeptWindow)
	}
	var kept keptPublishAnswer
	if status != http.StatusAccepted || json.Unmarshal([]byte(answer), &kept) != nil || !kept.Kept {
		t.Fatalf("the publish %s to the unclaimed role %s answered %d after %s: %s; want 202 kept", data, role, status, took, answer)
	}
	return time.UnixMilli(kept.KeptUntil)
}

func (p *outcomesProof) keptUnacknowledged(t *testing.T, role, text, answer string) time.Time {
	t.Helper()
	testwait.Until(t, "the listener to log that it answered 404 "+answer+" for a keep whose acknowledgement came late", func() ([]map[string]any, bool) {
		failed := linesIn(p.a.Output.String(), roleKeepFailedLine, map[string]any{"role": role})
		return failed, len(failed) == 1 && strings.Contains(fmt.Sprint(failed[0]["error"]), bus.ErrUnacknowledged.Error())
	})
	held := testwait.Until(t, "role "+role+"'s kept lane to hold that copy", func() ([]contracts.Envelope, bool) {
		copies := keptRoleCopies(t, p.publisher, role)
		return copies, len(copies) > 0
	})
	if len(held) != 1 || held[0].PayloadSummary != text {
		t.Fatalf("role %s's kept lane holds %+v, want the one copy %q", role, held, text)
	}
	_, stored, _ := readKeptRoleCopy(t, p.publisher, role)
	return stored
}

func keptRoleCopies(t *testing.T, client *bus.Client, role string) []contracts.Envelope {
	t.Helper()
	ctx := testwait.Context(t)
	var copies []contracts.Envelope
	for seq := uint64(1); ; {
		stored, err := client.NextStoredMessage(ctx, bus.KeptRoleSubject(role), seq)
		if errors.Is(err, natsgo.ErrMsgNotFound) {
			return copies
		}
		if err != nil {
			t.Fatalf("read role %s's kept lane after %d: %v", role, seq, err)
		}
		var item contracts.Envelope
		if err := json.Unmarshal(stored.Data, &item); err != nil {
			t.Fatalf("decode role %s's kept copy at %d: %v", role, stored.Sequence, err)
		}
		copies = append(copies, item)
		seq = stored.Sequence + 1
	}
}

func (p *outcomesProof) stopSession(t *testing.T, id string, owed float64) {
	t.Helper()
	p.beat.drop(id)
	before := processSeries(t, p.a, expirySeries(expirySessionGone))
	ends := len(listenerRecords(p.a, relayEventEnd, map[string]any{"session_id": id}))
	status, body := callListener(t, p.a.Port, http.MethodDelete, "/v1/sessions/"+id, "")
	if status/100 != 2 {
		t.Fatalf("stop %s: %d %s", id, status, body)
	}
	awaitLogRecords(t, p.a, relayEventEnd, map[string]any{"session_id": id}, ends+1)
	if got := awaitAtLeast(t, p.a, expirySeries(expirySessionGone), before+owed); got != before+owed {
		t.Errorf("stopping %s grew %s by %g, want the %g messages its consumer owed", id, expirySeries(expirySessionGone), got-before, owed)
	}
}

func awaitAtLeast(t *testing.T, l *listenertest.Listener, series string, want float64) float64 {
	t.Helper()
	return awaitSeries(t, l, series, fmt.Sprintf("%s on port %d to reach %g", series, l.Port, want), func(got float64) bool { return got >= want })
}

func (p *outcomesProof) neverAnswers(t *testing.T) {
	const id, sender, role = "ses_outcomes_never", "ses_outcomes_expiry_sender", "outcomes-never"
	senderStand, _ := p.session(t, sender, listenertest.Done)
	stand, _ := p.session(t, id, listenertest.Nothing)
	p.beat.drop(id)
	beforeA, beforeB := outcomeSnapshot(t, p.a), outcomeSnapshot(t, p.b)
	hold := p.a.Control.Arm(t, barrierRelayBeforeRestart, listenertest.Selector{SessionID: id})
	for i := range 2 {
		storeFor(t, p.publisher, contracts.LegacyAgentSubject(id), fmt.Sprintf("never answered %d", i))
	}
	stand.Next(t)
	mark := p.a.Control.Seq(t)
	p.registerAt(t, p.a, id, "epoch-2")
	p.a.Control.AwaitReached(t, mark, hold)
	deadline := p.keep(t, role, map[string]string{
		"topic": contracts.RoleTopicPrefix + role, "source": "agent", "source_session": sender,
		"message": "a kept role copy whose 20-second window ends",
	})
	if left := time.Until(deadline); left <= 0 || left > outcomesKeptWindow {
		t.Fatalf("the test build's kept_until is %s, %s away; want the %s window", deadline, left, outcomesKeptWindow)
	}
	timer := time.NewTimer(time.Until(deadline.Add(time.Second)))
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-testwait.Context(t).Done():
		t.Fatal("the kept-copy window outlasted the test")
	}
	if time.Now().After(deadline.Add(20 * time.Second)) {
		t.Fatal("the role claim must happen between 20 and 40 seconds after the keep")
	}
	p.post(t, "/v1/roles/set", map[string]string{"session_id": id, "role": role}, http.StatusOK)
	dead := senderStand.Next(t)
	p.settled(t, sender, proofFrameSeq(t, dead))
	p.deltaWithKeptEnd(t, beforeA, beforeB, outcomeCounts{
		outcomeSeries(outcomeSent):        float64(stand.Frames() + senderStand.Frames()),
		outcomeSeries(outcomeRedelivered): float64(stand.Frames() - 1),
		outcomeSeries(outcomeReceived):    1, outcomeSeries(outcomeDone): 1,
		awaitingReceiptMetric: 1,
	}, outcomeCounts{
		outcomeSeries(outcomeExpired): 1, expirySeries(expiryKeptHour): 1, outcomeSeries(outcomeDeadLetter): 1,
	})
	if replies := stand.Receipts(); replies != 0 {
		t.Errorf("the silent stand-in answered %d receipts, want none", replies)
	}
	p.stopSession(t, id, 2)
}

func (p *outcomesProof) deadLetter(t *testing.T) {
	const sender, holder, role = "ses_outcomes_mode_sender", "ses_outcomes_mode_holder", "outcomes-mode"
	senderStand, _ := p.session(t, sender, listenertest.Done)
	holderStand, _ := p.session(t, holder, listenertest.Done)
	beforeA, beforeB := outcomeSnapshot(t, p.a), outcomeSnapshot(t, p.b)
	p.keep(t, role, map[string]string{
		"topic": contracts.RoleTopicPrefix + role, "source": "agent", "source_session": sender,
		"message": "a kept copy requiring an unadvertised delivery mode",
		"payload": `{"delivery":{"mode":"aside"}}`,
	})
	p.post(t, "/v1/roles/set", map[string]string{"session_id": holder, "role": role}, http.StatusOK)
	dead := senderStand.Next(t)
	if !strings.Contains(string(dead.Msg.Data), "does not take its delivery mode") {
		t.Errorf("the sender's dead letter does not explain the holder's missing delivery mode: %s", dead.Msg.Data)
	}
	p.settled(t, sender, proofFrameSeq(t, dead))
	p.deltaWithKeptEnd(t, beforeA, beforeB, outcomeCounts{
		outcomeSeries(outcomeSent): float64(senderStand.Frames()), outcomeSeries(outcomeReceived): 1,
		outcomeSeries(outcomeDone): 1,
	}, outcomeCounts{outcomeSeries(outcomeDeadLetter): 1})
	if got := holderStand.Frames(); got != 0 {
		t.Errorf("the holder that lacks the copy's delivery mode received %d frames, want none", got)
	}
}

func answerWhen(answer *atomic.Bool) listenertest.Rule {
	return func(f listenertest.Frame) []string {
		if answer.Load() {
			return listenertest.Done(f)
		}
		return nil
	}
}

func (p *outcomesProof) owedFrames(t *testing.T, stand *listenertest.StandIn, id string, texts ...string) []uint64 {
	t.Helper()
	var seqs []uint64
	for _, text := range texts {
		seqs = append(seqs, storeFor(t, p.publisher, contracts.LegacyAgentSubject(id), text))
	}
	for _, text := range texts {
		nextOf(t, stand, text)
	}
	return seqs
}

func (p *outcomesProof) lapsedRecord(t *testing.T) {
	const id = "ses_outcomes_o4"
	var answer atomic.Bool
	stand, boundary := p.session(t, id, answerWhen(&answer))
	before := outcomeSnapshot(t, p.a)
	p.answerFirst(t, stand, id)
	mark := p.a.Control.Seq(t)
	owed := p.owedFrames(t, stand, id, "O4 owed 1", "O4 owed 2")
	if owed[0] <= boundary {
		t.Fatalf("UNKNOWN: O4's messages from %d are not above A's recorded H %d", owed[0], boundary)
	}
	p.beat.drop(id)
	p.a.Control.Await(t, mark, id+"'s relay to end as its record lapses", func(e listenertest.Event) bool {
		return e.Kind == listenertest.EventRunExit && e.SessionID == id && e.Reason == relayCancelSessionGone.String()
	})
	for range p.received(t, p.a, before, stand) - 1 - len(owed) {
		stand.Next(t)
	}
	if info := sessionConsumerInfo(t, p.publisher, id); uint64(info.NumAckPending)+info.NumPending != uint64(len(owed)) {
		t.Fatalf("UNKNOWN: after the lapse %s's consumer owes %d pending and %d unacknowledged, want the %d framed messages", id, info.NumPending, info.NumAckPending, len(owed))
	}
	if got := processSeries(t, p.a, outcomeSeries(outcomeExpired)) - before[outcomeSeries(outcomeExpired)]; got != 0 {
		t.Errorf("the record's lapse counted %g expiries, want none", got)
	}
	answer.Store(true)
	p.registerAt(t, p.a, id, "epoch-1")
	nextOf(t, stand, "O4 owed 1")
	nextOf(t, stand, "O4 owed 2")
	p.settled(t, id, owed[1])
	frames := p.received(t, p.a, before, stand)
	p.delta(t, p.a, before, outcomeCounts{
		outcomeSeries(outcomeSent): float64(frames), outcomeSeries(outcomeRedelivered): float64(frames - 1 - len(owed)),
		outcomeSeries(outcomeReceived): 1, handoverReceiptsMetric: 2, outcomeSeries(outcomeDone): 3,
	})
}

func (p *outcomesProof) cleanStop(t *testing.T) {
	const id = "ses_outcomes_clean_stop"
	var answer atomic.Bool
	stand, _ := p.session(t, id, answerWhen(&answer))
	p.beat.drop(id)
	before := outcomeSnapshot(t, p.a)
	p.answerFirst(t, stand, id)
	owed := p.owedFrames(t, stand, id, "clean stop owed 1", "clean stop owed 2")
	p.stopSession(t, id, float64(len(owed)))
	probes := p.received(t, p.a, before, stand) - 1 - len(owed)
	for range probes {
		stand.Next(t)
	}
	answer.Store(true)
	p.registerAt(t, p.a, id, "epoch-2")
	nextOf(t, stand, "clean stop owed 1")
	nextOf(t, stand, "clean stop owed 2")
	p.settled(t, id, owed[1])
	frames := p.received(t, p.a, before, stand)
	p.delta(t, p.a, before, outcomeCounts{
		outcomeSeries(outcomeSent): float64(frames), outcomeSeries(outcomeReceived): 1, handoverReceiptsMetric: 2, outcomeSeries(outcomeDone): 3,
		outcomeSeries(outcomeExpired): 2, expirySeries(expirySessionGone): 2, outcomeSeries(outcomeRedelivered): float64(probes),
	})
}

const (
	sendsUnresponsiveSeries = "envoy_sends_unresponsive_total"
	fanoutSkippedSeries     = "envoy_fanout_unresponsive_skipped_total"
	sessionsReapedSeries    = "envoy_sessions_reaped_total"
)

func lifecycleValue(t *testing.T, l *listenertest.Listener, series string) float64 {
	t.Helper()
	value, _ := bodySeriesValue(processMetrics(l.Port)(t), series)
	return value
}

func awaitLifecycle(t *testing.T, l *listenertest.Listener, series, what string, want float64) float64 {
	t.Helper()
	ctx := testwait.ReadingContext(t)
	return testwait.Until(t, what, func() (seriesReading, bool) {
		text, err := readMetrics(ctx, l.Port)
		value, _ := bodySeriesValue(text, series)
		return seriesReading{Value: value, Err: err}, err == nil && value >= want
	}).Value
}

func (p *outcomesProof) putRecord(t *testing.T, bucket, key string, record map[string]any) {
	t.Helper()
	kv, err := p.publisher.JS().KeyValue(bucket)
	if err != nil {
		t.Fatalf("open the %s bucket: %v", bucket, err)
	}
	data, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := kv.Put(key, data); err != nil {
		t.Fatalf("write %s on %s: %v", key, bucket, err)
	}
}

func (p *outcomesProof) reap(t *testing.T) {
	before := outcomeSnapshot(t, p.a)
	reaped := lifecycleValue(t, p.a, sessionsReapedSeries)
	gone := time.Now().Add(-2 * session.GoneHorizon).UnixMilli()
	ids := []string{"ses_outcomes_reaped_one", "ses_outcomes_reaped_two"}
	for _, id := range ids {
		p.putRecord(t, bus.SessionBucket, id, map[string]any{
			"session_id": id, "port": 0, "machine_id": outcomesMachineA, "dir": "/outcomes",
			"updated_at": gone, "projects": nil, "self_subscribed": true,
		})
	}
	want := reaped + float64(len(ids))
	got := awaitLifecycle(t, p.a, sessionsReapedSeries, fmt.Sprintf("%s to count the %d records reaped", sessionsReapedSeries, len(ids)), want)
	if got != want {
		t.Errorf("%s grew by %g, want the %d records reaped", sessionsReapedSeries, got-reaped, len(ids))
	}
	kv, err := p.publisher.JS().KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		if _, err := kv.Get(id); !errors.Is(err, natsgo.ErrKeyNotFound) {
			t.Errorf("the reaped record %s reads %v, want it deleted", id, err)
		}
	}
	p.delta(t, p.a, before, outcomeCounts{})
}

func seriesSchema(body string, names ...string) []string {
	var lines []string
	for line := range strings.Lines(body) {
		line = strings.TrimSpace(line)
		for _, name := range names {
			if strings.HasPrefix(line, "# TYPE "+name+" ") {
				lines = append(lines, line)
			}
		}
	}
	slices.Sort(lines)
	return lines
}

func hexKey(t *testing.T) string {
	t.Helper()
	key := strings.ToLower(id.New())
	if len(key) != 32 {
		t.Fatalf("UNKNOWN: the minted id %q is not 32 hex digits", key)
	}
	return key
}

func (p *outcomesProof) lifecycle(t *testing.T) {
	const stalled, legacy, sender = "ses_outcomes_stalled", "ses_outcomes_legacy", "ses_outcomes_lifecycle_sender"
	const topic = "notifications.team.outcomes-lifecycle"
	stand, _ := p.session(t, stalled, listenertest.Nothing)
	before := outcomeSnapshot(t, p.a)
	p.answerFirst(t, stand, stalled)
	p.beat.drop(stalled)
	stale := time.Now().Add(-2 * session.LiveWindow).UnixMilli()
	kv, err := p.publisher.JS().KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatal(err)
	}
	entry, err := kv.Get(stalled)
	if err != nil {
		t.Fatalf("read %s's record: %v", stalled, err)
	}
	var record map[string]any
	if err := json.Unmarshal(entry.Value(), &record); err != nil {
		t.Fatal(err)
	}
	record["updated_at"], record["capabilities"] = stale, []string{"btw"}
	p.putRecord(t, bus.SessionBucket, stalled, record)
	p.putRecord(t, bus.InterestBucket, legacy, map[string]any{
		"session_id": legacy, "machine_id": outcomesMachineA, "dir": "/outcomes", "topics": []string{topic}, "updated_at": stale,
	})
	p.putRecord(t, bus.SessionBucket, legacy, map[string]any{
		"session_id": legacy, "port": 0, "machine_id": outcomesMachineA, "dir": "/outcomes",
		"updated_at": stale, "projects": nil, "self_subscribed": true,
	})
	for _, sessionID := range []string{stalled, legacy} {
		testwait.Until(t, sessionID+" to read unresponsive", func() (string, bool) {
			status, body := callListener(t, p.a.Port, http.MethodGet, "/v1/registry/"+sessionID+"?include=unresponsive", "")
			return body, status == http.StatusOK && strings.Contains(body, `"state":"unresponsive"`)
		})
	}
	lifecycle := map[string]float64{}
	for _, series := range []string{sendsUnresponsiveSeries, fanoutSkippedSeries, sessionsReapedSeries} {
		lifecycle[series] = lifecycleValue(t, p.a, series)
	}
	keys := []string{hexKey(t), hexKey(t)}
	for i, key := range []string{keys[0], keys[1], keys[0]} {
		answer := p.post(t, "/v1/messages/send", map[string]any{
			"target_session": stalled, "source": "agent", "source_session": sender,
			"message": fmt.Sprintf("lifecycle send %d", i+1), "idempotency_key": key,
		}, http.StatusOK)
		var sent struct {
			RecipientState string `json:"recipient_state"`
			Duplicate      bool   `json:"duplicate"`
		}
		if err := json.Unmarshal([]byte(answer), &sent); err != nil || sent.RecipientState != string(session.Unresponsive) || sent.Duplicate != (i == 2) {
			t.Fatalf("send %d to %s answered %s (%v), want an unresponsive recipient and duplicate %t", i+1, stalled, answer, err, i == 2)
		}
	}
	first := nextOf(t, stand, "lifecycle send 1")
	nextOf(t, stand, "lifecycle send 2")
	for i := range 2 {
		p.post(t, "/v1/messages/publish", map[string]any{
			"topic": topic, "source": "agent", "source_session": sender,
			"message": fmt.Sprintf("lifecycle topic delivery %d", i+1),
		}, http.StatusOK)
	}
	awaitLifecycle(t, p.a, fanoutSkippedSeries, "the fan-out to skip the past-window follower twice", lifecycle[fanoutSkippedSeries]+2)
	for series, want := range map[string]float64{sendsUnresponsiveSeries: 2, fanoutSkippedSeries: 2, sessionsReapedSeries: 0} {
		if got := lifecycleValue(t, p.a, series) - lifecycle[series]; got != want {
			t.Errorf("%s grew by %g, want %g", series, got, want)
		}
	}
	stored, err := time.Parse(time.RFC3339Nano, first.Msg.Header.Get(bus.RelayHeaderStoredAt))
	if err != nil {
		t.Fatalf("the first send's frame names no store time: %v", err)
	}
	age := time.Since(stored).Seconds()
	body := processMetrics(p.a.Port)(t)
	if got, served := bodySeriesValue(body, owedSeries(recipientUnresponsive)); !served || got < age {
		t.Errorf("%s = %g (served %t), want at least %g, the age of the oldest message owed to %s", owedSeries(recipientUnresponsive), got, served, age, stalled)
	}
	if _, served := bodySeriesValue(body, owedSeries(recipientLive)); !served {
		t.Errorf("the listener serves no %s", owedSeries(recipientLive))
	}
	fixture, err := os.ReadFile(filepath.Join("testdata", "lifecycle-series-843acbaa.txt"))
	if err != nil {
		t.Fatal(err)
	}
	names := []string{sendsUnresponsiveSeries, fanoutSkippedSeries, sessionsReapedSeries}
	if want, got := seriesSchema(string(fixture), names...), seriesSchema(body, names...); len(want) != 3 || !slices.Equal(got, want) {
		t.Errorf("the lifecycle counts' # TYPE lines are %q, want the base commit's %q", got, want)
	}
	for line := range strings.Lines(body) {
		for _, name := range names {
			if strings.HasPrefix(line, name+"{") {
				t.Errorf("the lifecycle count %s carries a label the base commit's has not: %s", name, line)
			}
		}
	}
	p.stopSession(t, stalled, 2)
	if status, answer := callListener(t, p.a.Port, http.MethodDelete, "/v1/sessions/"+legacy, ""); status/100 != 2 {
		t.Fatalf("stop %s: %d %s", legacy, status, answer)
	}
	frames := p.received(t, p.a, before, stand)
	p.delta(t, p.a, before, outcomeCounts{
		outcomeSeries(outcomeSent): float64(frames), outcomeSeries(outcomeRedelivered): float64(frames - 3),
		outcomeSeries(outcomeReceived): 1, outcomeSeries(outcomeDone): 1,
		outcomeSeries(outcomeExpired): 2, expirySeries(expirySessionGone): 2,
	})
}

func (p *outcomesProof) interiorRemoval(t *testing.T) {
	const id = "ses_outcomes_o5"
	var answer atomic.Bool
	stand, _ := p.session(t, id, answerWhen(&answer))
	p.beat.drop(id)
	sentinel := storeFor(t, p.publisher, contracts.LegacyAgentSubject(gapBystander), "O5 sentinel")
	before := outcomeSnapshot(t, p.a)
	liveBefore := processSeries(t, p.a, owedSeries(recipientLive))
	removed := p.owedFrames(t, stand, id, "O5 framed then removed")[0]
	if owed := processSeries(t, p.a, owedSeries(recipientLive)); owed <= liveBefore {
		t.Fatalf("UNKNOWN: %s reads %g with O5's message owed, not above %g", owedSeries(recipientLive), owed, liveBefore)
	}
	if err := p.publisher.JS().DeleteMsg(bus.Stream, removed, natsgo.Context(testwait.Context(t))); err != nil {
		t.Fatalf("delete the framed message at %d: %v", removed, err)
	}
	stepPresence(t, p.a.Control)
	removedSeries := expirySeries(expiryStreamRemoved)
	if got := processSeries(t, p.a, removedSeries) - before[removedSeries]; got != 1 {
		t.Errorf("one presence cycle counted %g stream_removed, want 1 for the message deleted inside the stream", got)
	}
	if _, err := p.publisher.JS().GetMsg(bus.Stream, sentinel, natsgo.Context(testwait.Context(t))); err != nil {
		t.Errorf("the sentinel at %d is gone: %v", sentinel, err)
	}
	if first := streamFirstSeq(t, p.publisher); first > sentinel {
		t.Errorf("the stream's first sequence %d is past the sentinel %d", first, sentinel)
	}
	if owed := processSeries(t, p.a, owedSeries(recipientLive)); owed != liveBefore {
		t.Errorf("%s reads %g after the removal, want %g: the removed message is still owed", owedSeries(recipientLive), owed, liveBefore)
	}
	stepPresence(t, p.a.Control)
	frames := p.received(t, p.a, before, stand)
	p.delta(t, p.a, before, outcomeCounts{
		outcomeSeries(outcomeSent): float64(frames), outcomeSeries(outcomeRedelivered): float64(frames - 1),
		outcomeSeries(outcomeExpired): 1, removedSeries: 1,
	})
	answer.Store(true)
	p.beat.set(id, p.a.Port, consumerRegistration(id, "epoch-1"))
}

func relayInbox(frame listenertest.Frame) string {
	reply := frame.Msg.Reply
	sessionPart := reply[:strings.LastIndex(reply, ".")]
	return sessionPart[:strings.LastIndex(sessionPart, ".")]
}

func movedFrame(t *testing.T, stand *listenertest.StandIn, text, from, delivered string) listenertest.Frame {
	t.Helper()
	frame := nextOf(t, stand, text)
	if relayInbox(frame) == from {
		t.Errorf("%q came from the listener the session moved away from (%s)", text, from)
	}
	if got := frame.Msg.Header.Get(bus.RelayHeaderDelivered); got != delivered {
		t.Errorf("%q came as delivery %q, want %s", text, got, delivered)
	}
	return frame
}

func awaitRelayLeft(t *testing.T, l *listenertest.Listener, mark uint64, id string) {
	t.Helper()
	l.Control.Await(t, mark, id+"'s run to end as the cache hears the move", func(e listenertest.Event) bool {
		return e.Kind == listenertest.EventRunExit && e.SessionID == id && e.Reason == relayCancelNotOurs.String()
	})
}

func (p *outcomesProof) handOver(t *testing.T) {
	const first, second = "ses_outcomes_o7", "ses_outcomes_o7_s"
	var atB atomic.Bool
	stand, boundary := p.session(t, first, func(f listenertest.Frame) []string {
		if atB.Load() || strings.Contains(string(f.Msg.Data), "O7 f1") {
			return listenertest.Received(f)
		}
		return nil
	})
	p.beat.drop(first)
	beforeA, beforeB := outcomeSnapshot(t, p.a), outcomeSnapshot(t, p.b)
	hold := p.a.Control.Arm(t, barrierRelayBeforeRestart, listenertest.Selector{SessionID: first})
	f1 := storeFor(t, p.publisher, contracts.LegacyAgentSubject(first), "O7 f1")
	f2 := storeFor(t, p.publisher, contracts.LegacyAgentSubject(first), "O7 f2")
	aInbox := relayInbox(nextOf(t, stand, "O7 f1"))
	nextOf(t, stand, "O7 f2")
	if f1 <= boundary {
		t.Fatalf("UNKNOWN: f1 at %d is not above A's recorded H %d", f1, boundary)
	}
	awaitAtLeast(t, p.a, openReceiptsMetric, beforeA[openReceiptsMetric]+1)
	mark := p.a.Control.Seq(t)
	registerAnswer(t, p.a.Port, consumerRegistration(first, "epoch-2"))
	p.a.Control.AwaitReached(t, mark, hold)
	aFirst := stand.Frames()
	bStart := p.b.Control.Arm(t, barrierRelayAfterRestartBeforePull, listenertest.Selector{SessionID: first})
	atB.Store(true)
	mark = p.a.Control.Seq(t)
	p.registerAt(t, p.b, first, "epoch-2")
	started := p.b.Control.AwaitReached(t, 0, bStart)
	if started.Boundary == nil || started.Boundary.Created || started.Boundary.LastSeq < f2 {
		t.Fatalf("UNKNOWN: B's start reported %+v, want the consumer kept and H read at or above f2 at %d", started.Boundary, f2)
	}
	p.b.Control.Release(t, bStart.ID)
	completeFirst := []listenertest.Frame{
		movedFrame(t, stand, "O7 f1", aInbox, "1"),
		movedFrame(t, stand, "O7 f2", aInbox, "1"),
	}
	awaitAtLeast(t, p.b, handoverReceiptsMetric, beforeB[handoverReceiptsMetric]+2)
	f3 := storeFor(t, p.publisher, contracts.LegacyAgentSubject(first), "O7 f3")
	completeFirst = append(completeFirst, movedFrame(t, stand, "O7 f3", aInbox, "1"))
	awaitAtLeast(t, p.b, outcomeSeries(outcomeReceived), beforeB[outcomeSeries(outcomeReceived)]+1)
	awaitRelayLeft(t, p.a, mark, first)
	p.a.Control.Release(t, hold.ID)

	standS, _ := p.session(t, second, listenertest.Received)
	p.beat.drop(second)
	s := storeFor(t, p.publisher, contracts.LegacyAgentSubject(second), "O7 S")
	nextOf(t, standS, "O7 S")
	awaitAtLeast(t, p.a, outcomeSeries(outcomeReceived), beforeA[outcomeSeries(outcomeReceived)]+2)
	aSecond := standS.Frames()
	newRun := p.a.Control.Arm(t, barrierRelayAfterRestartBeforePull, listenertest.Selector{SessionID: second})
	mark = p.a.Control.Seq(t)
	leavePullWaiting(t, p.publisher.Connection(), second)
	registerAnswer(t, p.a.Port, consumerRegistration(second, "epoch-2"))
	replaced := p.a.Control.AwaitReached(t, mark, newRun)
	if replaced.Boundary == nil || !replaced.Boundary.Created {
		t.Fatalf("UNKNOWN: A's new run of %s reported %+v, want the consumer made again", second, replaced.Boundary)
	}
	if records := listenerRecords(p.a, relayEventRunReplaced, map[string]any{"session_id": second}); len(records) != 1 {
		t.Fatalf("UNKNOWN: A's records of %s's new epoch: %v, want one run_replaced", second, records)
	}
	p.registerAt(t, p.b, second, "epoch-2")
	completeSecond := movedFrame(t, standS, "O7 S", aInbox, "1")
	awaitAtLeast(t, p.b, handoverReceiptsMetric, beforeB[handoverReceiptsMetric]+3)
	awaitRelayLeft(t, p.a, mark, second)
	p.a.Control.Release(t, newRun.ID)

	p.delta(t, p.a, beforeA, outcomeCounts{
		outcomeSeries(outcomeSent): float64(aFirst + aSecond), outcomeSeries(outcomeRedelivered): float64(aFirst - 2),
		outcomeSeries(outcomeReceived): 2, openReceiptsTotalMetric: 2,
	})
	p.delta(t, p.b, beforeB, outcomeCounts{
		outcomeSeries(outcomeSent): float64(stand.Frames() - aFirst + standS.Frames() - aSecond), outcomeSeries(outcomeRedelivered): 2,
		handoverReceiptsMetric: 3, outcomeSeries(outcomeReceived): 1, moveSeries(moveMachine): 2, openReceiptsMetric: 4,
	})

	beforeDone := outcomeSnapshot(t, p.b)
	for _, frame := range completeFirst {
		stand.Reply(frame, bus.RelayReplyDone)
	}
	standS.Reply(completeSecond, bus.RelayReplyDone)
	p.settled(t, first, f3)
	p.settled(t, second, s)
	p.delta(t, p.b, beforeDone, outcomeCounts{outcomeSeries(outcomeDone): 4, openReceiptsMetric: -4})
}

func (p *outcomesProof) overlapRestart(t *testing.T, step string, recreates bool) {
	id := "ses_outcomes_" + strings.ToLower(step)
	var atB atomic.Bool
	var uCopies, tCopies atomic.Int32
	stand, _ := p.session(t, id, func(f listenertest.Frame) []string {
		data := string(f.Msg.Data)
		if strings.Contains(data, step+" T") {
			tCopies.Add(1)
		}
		switch {
		case !atB.Load():
			if strings.Contains(data, step+" T") {
				return listenertest.Received(f)
			}
			return listenertest.Done(f)
		case strings.Contains(data, step+" U") && uCopies.Add(1) == 1:
			return nil
		}
		return listenertest.Received(f)
	})
	beforeA, beforeB := outcomeSnapshot(t, p.a), outcomeSnapshot(t, p.b)
	heard := p.a.Control.Arm(t, barrierRelayBeforeMoveHeard, listenertest.Selector{SessionID: id})
	bStart := p.b.Control.Arm(t, barrierRelayAfterRestartBeforePull, listenertest.Selector{SessionID: id})
	mark := p.a.Control.Seq(t)
	p.registerAt(t, p.b, id, "epoch-1")
	p.a.Control.AwaitReached(t, mark, heard)
	started := p.b.Control.AwaitReached(t, 0, bStart)
	if started.Boundary == nil || started.Boundary.Created {
		t.Fatalf("UNKNOWN: B's start reported %+v, want the consumer kept", started.Boundary)
	}
	tSeq := storeFor(t, p.publisher, contracts.LegacyAgentSubject(id), step+" T")
	if tSeq <= started.Boundary.LastSeq {
		t.Fatalf("UNKNOWN: T at %d is not above B's boundary %d", tSeq, started.Boundary.LastSeq)
	}
	aInbox := relayInbox(nextOf(t, stand, step+" T"))
	awaitAtLeast(t, p.a, outcomeSeries(outcomeReceived), beforeA[outcomeSeries(outcomeReceived)]+1)
	if got := processSeries(t, p.a, openReceiptsMetric); got != beforeA[openReceiptsMetric]+1 {
		t.Errorf("A's gauge of open receipts reads %g while T is open, want %g", got, beforeA[openReceiptsMetric]+1)
	}
	aPull := p.a.Control.Arm(t, barrierRelayBeforePull, listenertest.Selector{SessionID: id})
	p.a.Control.AwaitReached(t, mark, aPull)
	atB.Store(true)
	found := sessionConsumerInfo(t, p.publisher, id)
	p.b.Control.Release(t, bStart.ID)
	uSeq := storeFor(t, p.publisher, contracts.LegacyAgentSubject(id), step+" U")
	movedFrame(t, stand, step+" U", aInbox, "1")
	if recreates {
		leavePullWaiting(t, p.publisher.Connection(), id)
	}
	complete := []listenertest.Frame{
		movedFrame(t, stand, step+" T", aInbox, "1"),
		movedFrame(t, stand, step+" U", aInbox, "1"),
	}
	if left := sessionConsumerInfo(t, p.publisher, id); !left.Created.Equal(found.Created) != recreates {
		t.Errorf("B's restart found the consumer created at %s and left the one created at %s, want it made again %t", found.Created, left.Created, recreates)
	}
	awaitAtLeast(t, p.b, handoverReceiptsMetric, beforeB[handoverReceiptsMetric]+1)
	awaitAtLeast(t, p.b, outcomeSeries(outcomeReceived), beforeB[outcomeSeries(outcomeReceived)]+1)
	p.a.Control.Release(t, heard.ID)
	awaitRelayLeft(t, p.a, mark, id)
	handOver := awaitLogRecords(t, p.a, relayEventForget, map[string]any{"session_id": id, "cause": string(relayForgetHandOver)}, 1)[0]
	if got := recordSeqs(t, handOver); !slices.Equal(got, []uint64{tSeq}) {
		t.Fatalf("A's hand-over forgot %v, want T at %d", got, tSeq)
	}
	p.a.Control.Release(t, aPull.ID)
	whole, _ := relayHandOverLines(relayCancelNotOurs)
	stopped := testwait.Until(t, "A's hand-over line of "+id, func() ([]map[string]any, bool) {
		found := linesIn(p.a.Output.String(), whole, map[string]any{"session_id": id, "reason": relayCancelNotOurs.String()})
		return found, len(found) > 0
	})
	if stopped[0]["returned"] != float64(0) {
		t.Fatalf("A's hand-over line of %s is %v, want nothing returned: the consumer B's restart left takes no nak from A, so the session takes T only from B", id, stopped[0])
	}
	p.delta(t, p.a, beforeA, outcomeCounts{
		outcomeSeries(outcomeSent): 1, outcomeSeries(outcomeReceived): 1, openReceiptsTotalMetric: 1,
	})
	p.delta(t, p.b, beforeB, outcomeCounts{
		outcomeSeries(outcomeSent): float64(stand.Frames() - 1), outcomeSeries(outcomeRedelivered): float64(stand.Frames() - 2),
		handoverReceiptsMetric: 1, outcomeSeries(outcomeReceived): 1, moveSeries(moveMachine): 1, openReceiptsMetric: 2,
	})
	requireLiveRewinds(t, p.b, id, relayRewindReply.String())
	beforeDone := outcomeSnapshot(t, p.b)
	for _, frame := range complete {
		stand.Reply(frame, bus.RelayReplyDone)
	}
	p.settled(t, id, uSeq)
	p.delta(t, p.b, beforeDone, outcomeCounts{outcomeSeries(outcomeDone): 2, openReceiptsMetric: -2})
	if got := tCopies.Load(); got != 2 {
		t.Fatalf("the session took T %d times, want twice: once from A, which it answered with a receipt, and once from B's restart, since A gave nothing back", got)
	}
}

func (p *outcomesProof) overlapKept(t *testing.T) {
	const id = "ses_outcomes_o7d"
	stand, _ := p.session(t, id, listenertest.Received)
	beforeA, beforeB := outcomeSnapshot(t, p.a), outcomeSnapshot(t, p.b)
	heard := p.a.Control.Arm(t, barrierRelayBeforeMoveHeard, listenertest.Selector{SessionID: id})
	bPull := p.b.Control.Arm(t, barrierRelayBeforePull, listenertest.Selector{SessionID: id})
	mark := p.a.Control.Seq(t)
	p.registerAt(t, p.b, id, "epoch-1")
	p.a.Control.AwaitReached(t, mark, heard)
	p.b.Control.AwaitReached(t, 0, bPull)
	aBefore := p.a.Control.Arm(t, barrierRelayBeforePull, listenertest.Selector{SessionID: id})
	p.a.Control.AwaitReached(t, mark, aBefore)
	uSeq := storeFor(t, p.publisher, contracts.LegacyAgentSubject(id), "O7d U")
	aPull := p.a.Control.Arm(t, barrierRelayBeforePull, listenertest.Selector{SessionID: id})
	p.a.Control.Release(t, aBefore.ID)
	atA := nextOf(t, stand, "O7d U")
	awaitAtLeast(t, p.a, outcomeSeries(outcomeReceived), beforeA[outcomeSeries(outcomeReceived)]+1)
	p.a.Control.AwaitReached(t, mark, aPull)
	p.b.Control.Release(t, bPull.ID)
	atB := movedFrame(t, stand, "O7d U", relayInbox(atA), "2")
	awaitAtLeast(t, p.b, outcomeSeries(outcomeReceived), beforeB[outcomeSeries(outcomeReceived)]+1)
	stand.Reply(atA, bus.RelayReplyDone)
	stand.Reply(atB, bus.RelayReplyDone)
	awaitAtLeast(t, p.a, outcomeSeries(outcomeDone), beforeA[outcomeSeries(outcomeDone)]+1)
	awaitAtLeast(t, p.b, outcomeSeries(outcomeDone), beforeB[outcomeSeries(outcomeDone)]+1)
	p.settled(t, id, uSeq)
	p.a.Control.Release(t, heard.ID)
	awaitRelayLeft(t, p.a, mark, id)
	p.a.Control.Release(t, aPull.ID)
	p.delta(t, p.a, beforeA, outcomeCounts{
		outcomeSeries(outcomeSent): 1, outcomeSeries(outcomeReceived): 1, outcomeSeries(outcomeDone): 1,
	})
	p.delta(t, p.b, beforeB, outcomeCounts{
		outcomeSeries(outcomeSent): float64(stand.Frames() - 1), outcomeSeries(outcomeRedelivered): float64(stand.Frames() - 1),
		outcomeSeries(outcomeReceived): 1, outcomeSeries(outcomeDone): 1, moveSeries(moveMachine): 1,
	})
}

func (p *outcomesProof) machineSessions(t *testing.T, machine string) []string {
	t.Helper()
	kv, err := p.publisher.JS().KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := kv.Keys()
	if err != nil {
		t.Fatalf("list the session records: %v", err)
	}
	var ids []string
	for _, key := range keys {
		entry, err := kv.Get(key)
		if err != nil {
			t.Fatalf("read the record of %s: %v", key, err)
		}
		var record session.SessionEntry
		if err := json.Unmarshal(entry.Value(), &record); err != nil {
			t.Fatalf("decode the record of %s: %v", key, err)
		}
		if record.MachineID == machine && record.Delivery == session.DeliveryConsumer {
			ids = append(ids, key)
		}
	}
	slices.Sort(ids)
	return ids
}

func loggedRelayIDs(l *listenertest.Listener, event string) []string {
	var ids []string
	for _, record := range listenerRecords(l, event, nil) {
		ids = append(ids, record["relay_id"].(string))
	}
	return ids
}

func awaitGainRelays(t *testing.T, l *listenertest.Listener, mark uint64, sessions []string) {
	t.Helper()
	for _, sessionID := range sessions {
		l.Control.Await(t, mark, sessionID+"'s relay to pull after the gain", func(e listenertest.Event) bool {
			return e.Kind == listenertest.EventPullRequest && e.SessionID == sessionID
		})
	}
}

func (p *outcomesProof) rollingDeploy(t *testing.T) {
	const fresh = "ses_outcomes_binding_new"
	bMachine := processSeries(t, p.b, moveSeries(moveMachine))
	if bMachine == 0 {
		t.Fatal("UNKNOWN: B counted no machine move before the deploy, so it relays no session moved to it")
	}
	if got := processSeries(t, p.a, moveSeries(moveMachine)); got != 0 {
		t.Errorf("A counted %g machine moves, want none: no session moved to it", got)
	}
	p.c = p.listener(t, outcomesMachineA, false, readyLine)
	stand := listenertest.StartStandIn(p.t, testnats.Connect(p.t, p.uri), fresh, listenertest.Done)
	p.registerAt(t, p.c, fresh, "epoch-1")
	beforeC := storeFor(t, p.publisher, contracts.LegacyAgentSubject(fresh), "binding before C binds")
	aInbox := relayInbox(nextOf(t, stand, "binding before C binds"))
	p.settled(t, fresh, beforeC)
	if got := processSeries(t, p.a, outcomeSeries(outcomeSent)); got == 0 {
		t.Fatal("UNKNOWN: A has sent nothing")
	}
	p.beat.move(p.a.Port, p.c.Port)
	open := processSeries(t, p.a, openReceiptsMetric)
	ended := loggedRelayIDs(p.a, relayEventEnd)
	var live []string
	for _, relayID := range loggedRelayIDs(p.a, relayEventStart) {
		if !slices.Contains(ended, relayID) {
			live = append(live, relayID)
		}
	}
	listed := p.machineSessions(t, outcomesMachineA)
	if !slices.Contains(listed, fresh) {
		t.Fatalf("UNKNOWN: the bucket lists %v for %s, without the new session %s", listed, outcomesMachineA, fresh)
	}
	mark := p.c.Control.Seq(t)
	p.a.Terminate(t)
	p.a.WaitExit(t, "SIGTERM")
	p.c.WaitForOutput(t, readyLine)
	p.c.Control.Await(t, mark, "C's gain", func(e listenertest.Event) bool { return e.Kind == listenertest.EventGainStart })
	awaitGainRelays(t, p.c, mark, listed)
	requireProcessMoves(t, p.c, 0, float64(len(listed)))
	if got := processSeries(t, p.b, moveSeries(moveMachine)); got != bMachine {
		t.Errorf("B's machine moves read %g after the deploy, want %g", got, bMachine)
	}
	atC := outcomeSnapshot(t, p.c)
	afterC := storeFor(t, p.publisher, contracts.LegacyAgentSubject(fresh), "binding after C binds")
	if inbox := relayInbox(nextOf(t, stand, "binding after C binds")); inbox == aInbox {
		t.Errorf("the new session's frame after the deploy came from A's inbox %s", inbox)
	}
	p.settled(t, fresh, afterC)
	p.delta(t, p.c, atC, outcomeCounts{outcomeSeries(outcomeSent): 1, outcomeSeries(outcomeReceived): 1, outcomeSeries(outcomeDone): 1})

	ends := map[string]int{}
	var stopOpen float64
	for _, record := range listenerRecords(p.a, relayEventEnd, nil) {
		relayID := record["relay_id"].(string)
		ends[relayID]++
		if slices.Contains(live, relayID) {
			stopOpen += float64(recordNumber(t, record, "open_receipts"))
			if cause := record["cause"]; cause != "listener_stopping" && cause != "binding_lost" {
				t.Errorf("A's relay %s ended %v at the stop, want listener_stopping or binding_lost", relayID, record)
			}
		}
	}
	for _, relayID := range live {
		if ends[relayID] != 1 {
			t.Errorf("A's relay %s, live at the stop, ended %d times, want once", relayID, ends[relayID])
		}
	}
	for relayID, n := range ends {
		if n != 1 {
			t.Errorf("A's relay %s ended %d times, want once", relayID, n)
		}
	}
	if stopOpen != open {
		t.Errorf("A's relay ends at the stop count %g open receipts, and its gauge read %g before it", stopOpen, open)
	}
}

func (p *outcomesProof) firstBind(t *testing.T) {
	const recreated, fresh, older = "ses_outcomes_first_bind_recreated", "ses_outcomes_first_bind_new", "ses_outcomes_o3"
	var copies atomic.Int32
	recreatedStand := listenertest.StartStandIn(p.t, testnats.Connect(p.t, p.uri), recreated, func(f listenertest.Frame) []string {
		if strings.Contains(string(f.Msg.Data), "recreated by C") {
			switch copies.Add(1) {
			case 1:
				return nil
			case 2:
				return listenertest.Received(f)
			}
		}
		return listenertest.Done(f)
	})
	mark := p.c.Control.Seq(t)
	p.registerAt(t, p.c, recreated, "epoch-1")
	awaitGainRelays(t, p.c, mark, []string{recreated})
	atC := outcomeSnapshot(t, p.c)
	relayed := storeFor(t, p.publisher, contracts.LegacyAgentSubject(recreated), "relayed by C before D starts")
	nextOf(t, recreatedStand, "relayed by C before D starts")
	p.settled(t, recreated, relayed)
	p.delta(t, p.c, atC, outcomeCounts{outcomeSeries(outcomeSent): 1, outcomeSeries(outcomeReceived): 1, outcomeSeries(outcomeDone): 1})
	atC, relayedFrames, relayedReceipts := outcomeSnapshot(t, p.c), recreatedStand.Frames(), recreatedStand.Sent(bus.RelayReplyReceived)
	startedFrom := serverNow(t, p.publisher)
	p.d = p.listener(t, outcomesMachineA, true, readyLine)
	startedTo := serverNow(t, p.publisher)
	p.registerAt(t, p.d, older, "epoch-1")
	seq := storeFor(t, p.publisher, contracts.LegacyAgentSubject(recreated), "recreated by C")
	nextOf(t, recreatedStand, "recreated by C")
	leavePullWaiting(t, p.publisher.Connection(), recreated)
	nextOf(t, recreatedStand, "recreated by C")
	nextOf(t, recreatedStand, "recreated by C")
	p.settled(t, recreated, seq)
	sent := float64(recreatedStand.Frames() - relayedFrames)
	if receipts := recreatedStand.Sent(bus.RelayReplyReceived) - relayedReceipts; receipts < 2 {
		t.Fatalf("UNKNOWN: %s answered received %d times, want it at two copies, of which C counts one", recreated, receipts)
	}
	p.delta(t, p.c, atC, outcomeCounts{
		outcomeSeries(outcomeSent): sent, outcomeSeries(outcomeRedelivered): sent - 1, outcomeSeries(outcomeReceived): 1, outcomeSeries(outcomeDone): 1,
	})
	if info := sessionConsumerInfo(t, p.publisher, recreated); !info.Created.After(startedTo) || info.Delivered.Consumer == 0 {
		t.Fatalf("UNKNOWN: %s's consumer reads created %s, delivered %d; want it recreated after D's start (%s) and delivered from", recreated, info.Created, info.Delivered.Consumer, startedTo)
	}
	if info := sessionConsumerInfo(t, p.publisher, older); !info.Created.Before(startedFrom) {
		t.Fatalf("UNKNOWN: %s's consumer reads created %s, not before D's start (%s)", older, info.Created, startedFrom)
	}
	p.beat.move(p.c.Port, p.d.Port)
	p.c.Terminate(t)
	p.c.WaitExit(t, "SIGTERM")
	awaitDurableInfo(t, p.publisher, bus.ListenerDurable(outcomesMachineA), false)
	mark = p.d.Control.Seq(t)
	p.d.Control.AwaitReached(t, 0, initialBindHold(t, p.d))
	p.e = p.listener(t, outcomesMachineA, true, readyLine)
	freshStand := listenertest.StartStandIn(p.t, testnats.Connect(p.t, p.uri), fresh, listenertest.Done)
	p.registerAt(t, p.e, fresh, "epoch-1")
	if info := sessionConsumerInfo(t, p.publisher, fresh); !info.Created.After(startedTo) || info.Delivered.Consumer != 0 {
		t.Fatalf("UNKNOWN: %s's consumer reads created %s, delivered %d; want it created after D's start with nothing delivered", fresh, info.Created, info.Delivered.Consumer)
	}
	listed := p.machineSessions(t, outcomesMachineA)
	var counted float64
	for _, sessionID := range listed {
		info := sessionConsumerInfo(t, p.publisher, sessionID)
		if !info.Created.Before(startedFrom) && !info.Created.After(startedTo) {
			t.Fatalf("UNKNOWN: %s's consumer was created at %s, between the reads around D's start", sessionID, info.Created)
		}
		if info.Created.Before(startedFrom) || info.Delivered.Consumer > 0 {
			counted++
		}
	}
	for _, sessionID := range []string{older, recreated, fresh} {
		if !slices.Contains(listed, sessionID) {
			t.Fatalf("UNKNOWN: the bucket lists %v, without %s", listed, sessionID)
		}
	}
	releaseFirstBind(t, p.d)
	p.d.Control.Await(t, mark, "D's first gain", func(e listenertest.Event) bool { return e.Kind == listenertest.EventGainStart })
	awaitGainRelays(t, p.d, mark, listed)
	atD := outcomeSnapshot(t, p.d)
	throughD := storeFor(t, p.publisher, contracts.LegacyAgentSubject(fresh), "E's new session through D")
	nextOf(t, freshStand, "E's new session through D")
	p.settled(t, fresh, throughD)
	p.delta(t, p.d, atD, outcomeCounts{outcomeSeries(outcomeSent): 1, outcomeSeries(outcomeReceived): 1, outcomeSeries(outcomeDone): 1})
	requireProcessMoves(t, p.d, 0, counted)
	requireStandbyBeforeBind(t, p.e)
	for series, value := range outcomeSnapshot(t, p.e) {
		if value != 0 {
			t.Errorf("E, which never bound, counts %g in %s, want none", value, series)
		}
	}
	requireProcessMoves(t, p.e, 0, 0)
}

// The named step is the D12 case of a frame gap with a framed copy, driven through the processes'
// own routes and barriers.
func TestTheDeliveryOutcomesOfAListenerProcessEqualTheSessionsReceiptsOfAFrameGap(t *testing.T) {
	t.Parallel()
	p := newOutcomesProof(t, outcomesListenerBinary(t), outcomesRecordAge)
	t.Run("O6 frame gap with a framed copy", p.frameGap)
}

// Each named step is one D12 case of a relayed frame's delivery on a role or a topic, resend,
// replacement, duplicate receipt or refusal, driven through the processes' own routes and barriers.
func TestTheDeliveryOutcomesOfAListenerProcessEqualTheSessionsReceiptsOfResentAndRefusedFrames(t *testing.T) {
	t.Parallel()
	p := newOutcomesProof(t, outcomesListenerBinary(t), outcomesRecordAge)
	if !t.Run("O0 one message on a topic and one to a role", p.roleAndTopic) {
		return
	}
	if !t.Run("O1 delivery one resend after a pause", p.pauseResend) {
		return
	}
	if !t.Run("O1b replacement and reconnect retain one receipt", p.replacement) {
		return
	}
	if !t.Run("O2 duplicate received and nak", p.nak) {
		return
	}
	if !t.Run("O-refusal oversized frame leaves the next deliverable", p.refusal) {
		return
	}
}

// Each named step is one D12 case of a kept role copy, which ends unanswered or as a dead letter,
// driven through the processes' own routes and barriers.
func TestTheDeliveryOutcomesOfAListenerProcessEqualTheSessionsReceiptsOfKeptCopies(t *testing.T) {
	t.Parallel()
	p := newOutcomesProof(t, outcomesListenerBinary(t), outcomesRecordAge)
	if !t.Run("O-never unanswered frames and kept window", p.neverAnswers) {
		return
	}
	if !t.Run("O-dead-letter holder lacks the kept copy mode", p.deadLetter) {
		return
	}
}

// The named step is the D12 case of a session record that lapses out of the short-lived bucket
// while its consumer stays, driven through the processes' own routes and barriers.
func TestTheDeliveryOutcomesOfAListenerProcessEqualTheSessionsReceiptsOfALapsedRecord(t *testing.T) {
	t.Parallel()
	p := newOutcomesProof(t, outcomesListenerBinary(t), gapRecordAge)
	t.Run("O4 a lapsed record whose consumer stays", p.lapsedRecord)
}

// Each named step is one D12 case of a session that stops, is reaped or reads unresponsive, or
// of a framed message removed from the stream, driven through the processes' own routes and
// barriers.
func TestTheDeliveryOutcomesOfAListenerProcessEqualTheSessionsReceiptsOfStopsReapsAndRemovals(t *testing.T) {
	t.Parallel()
	p := newOutcomesProof(t, outcomesListenerBinary(t), outcomesRecordAge)
	if !t.Run("O-clean-stop owed messages expire as session_gone", p.cleanStop) {
		return
	}
	if !t.Run("O-reap records past the gone horizon", p.reap) {
		return
	}
	if !t.Run("O-lifecycle sends and fan-out skips of unresponsive sessions", p.lifecycle) {
		return
	}
	if !t.Run("O5 an interior removal of a framed message", p.interiorRemoval) {
		return
	}
}

// Each named step is the D12 case of an overlap of two listeners in which the new one's relay
// restarts, once on a consumer it makes again and once on the one it keeps, on the build whose
// session consumers' pull expiry is short and whose ack wait ends in no test, since the steps wait
// for no redelivery of the server's own, driven through the processes' own routes and barriers.
func TestTheDeliveryOutcomesOfAListenerProcessEqualTheSessionsReceiptsAcrossAnOverlapWithARestart(t *testing.T) {
	t.Parallel()
	p := newOutcomesProof(t, pacedPullListenerBinary(t), outcomesRecordAge)
	t.Run("O7c an overlap with a recreation", func(t *testing.T) { p.overlapRestart(t, "O7c", true) })
	t.Run("O7e an overlap whose restart keeps the consumer", func(t *testing.T) { p.overlapRestart(t, "O7e", false) })
}

// The named step is the D12 case of an overlap of two listeners with no restart, on the build
// whose session consumers' ack wait and pull expiry are short, driven through the processes' own
// routes and barriers.
func TestTheDeliveryOutcomesOfAListenerProcessEqualTheSessionsReceiptsAcrossAnOverlapWithNoRestart(t *testing.T) {
	t.Parallel()
	p := newOutcomesProof(t, pacedMoveListenerBinary(t), outcomesRecordAge)
	t.Run("O7d an overlap with no restart", p.overlapKept)
}

// Each named step is one D12 case: a done that is itself a receipt, a two-listener hand-over that
// moves two sessions to B, then a rolling deploy while B relays them, which counts no move at B, and
// a first bind with no holder, whose gain counts that session's consumer, driven through the
// processes' own routes and barriers.
func TestTheDeliveryOutcomesOfAListenerProcessEqualTheSessionsReceiptsAcrossADeploy(t *testing.T) {
	t.Parallel()
	p := newOutcomesProof(t, outcomesListenerBinary(t), outcomesRecordAge)
	if !t.Run("O3 done is itself a receipt", p.doneOnly) {
		return
	}
	if !t.Run("O7 a two-listener hand-over", p.handOver) {
		return
	}
	if !t.Run("O-binding a rolling deploy", p.rollingDeploy) {
		return
	}
	if !t.Run("O-first-bind a first bind with no holder", p.firstBind) {
		return
	}
}
