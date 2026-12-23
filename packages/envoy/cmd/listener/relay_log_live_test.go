package main

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// relayLogOn is the setting that turns a listener's relay log records on.
const relayLogOn = config.RelayLogEnvVar + "=1"

// startRelayLogListener starts the normal build of the listener for machine on uri, with env, and
// waits for it to serve /v1; it does not wait for its bind.
func startRelayLogListener(t *testing.T, uri, machine string, env ...string) *listenertest.Listener {
	t.Helper()
	listener := listenertest.Start(t, listenertest.Options{Binary: listenertest.Binary(t, listenertest.Build{}), NATSURL: uri, MachineID: machine, Token: listenerTestToken, Env: env})
	listener.WaitForOutput(t, `"msg":"envoy-listener /v1 open"`)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("listener %s on port %d:\n%s", machine, listener.Port, listener.Output.String())
		}
	})
	return listener
}

// listenerRecords is listener's relay log records of event matching where, in the order it wrote
// them.
func listenerRecords(listener *listenertest.Listener, event string, where map[string]any) []map[string]any {
	return relayRecordsIn(listener.Output.String(), event, where)
}

// awaitLogRecords waits until listener has written n records of event matching where.
func awaitLogRecords(t *testing.T, listener *listenertest.Listener, event string, where map[string]any, n int) []map[string]any {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("the listener on port %d to write %d %s record(s) matching %v", listener.Port, n, event, where), func() ([]map[string]any, bool) {
		found := listenerRecords(listener, event, where)
		return found, len(found) >= n
	})
}

// recordIndex is the place of the first relay log record of listener matching where among all its
// records, -1 for none.
func recordIndex(listener *listenertest.Listener, where map[string]any) int {
	all := linesIn(listener.Output.String(), relayLogRecord, nil)
	return slices.IndexFunc(all, func(record map[string]any) bool {
		for key, value := range where {
			if record[key] != value {
				return false
			}
		}
		return true
	})
}

// sessionConsumerInfo is sessionID's consumer as the test's own connection reads it.
func sessionConsumerInfo(t *testing.T, publisher *bus.Client, sessionID string) *natsgo.ConsumerInfo {
	t.Helper()
	name, _ := bus.SessionConsumerName(sessionID)
	info, err := publisher.JS().ConsumerInfo(bus.Stream, name, natsgo.Context(testwait.Context(t)))
	if err != nil {
		t.Fatalf("read %s's consumer: %v", sessionID, err)
	}
	return info
}

// stopRelayLogListener stops listener and waits for the server to report machine's durable
// unbound.
func stopRelayLogListener(t *testing.T, listener *listenertest.Listener, publisher *bus.Client, machine string) {
	t.Helper()
	listener.Terminate(t)
	listener.WaitExit(t, "SIGTERM")
	awaitDurableInfo(t, publisher, bus.ListenerDurable(machine), false)
}

// sessionBeat keeps a session's registration going every session.LiveWindow/10 through the listener
// it registered at last, with the epoch it registered last, as its plugin does. Each registration
// of the test's own goes through register, which holds the heartbeat's lock, so no heartbeat of an
// older epoch or listener lands after it. A heartbeat is itself a registration, which wakes a
// paused run, so while the test makes a pause of its own (quiet) the heartbeats wait, and the
// test's own registration ends that wait.
type sessionBeat struct {
	mu      sync.Mutex
	port    int
	body    string
	silence bool
}

func startHeartbeat(t *testing.T) *sessionBeat {
	t.Helper()
	h := &sessionBeat{}
	ctx, stop := context.WithCancel(testwait.Context(t))
	client := newListenerTestHTTPClient(t)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(session.LiveWindow / 10)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			h.mu.Lock()
			if h.port != 0 && !h.silence {
				if status, err := beatRegistration(ctx, client, h.port, h.body); (err != nil || status != http.StatusOK) && ctx.Err() == nil {
					t.Errorf("a heartbeat to port %d answered %d: %v", h.port, status, err)
				}
			}
			h.mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		stop()
		testwait.Receive(t, "the heartbeats to end", done)
	})
	return h
}

// register registers body at port as the session does, makes it the heartbeat's, and ends a
// quiet window.
func (h *sessionBeat) register(t *testing.T, port int, body string) {
	t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	registerAsTheClientDoes(t, port, body)
	h.port, h.body, h.silence = port, body, false
}

// quiet stops the heartbeats while on is set.
func (h *sessionBeat) quiet(on bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.silence = on
}

// beatRegistration posts body to port's /v1/interests/subscribe as the shared-token caller, as a
// heartbeat does from its own goroutine.
func beatRegistration(ctx context.Context, client *http.Client, port int, body string) (int, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://127.0.0.1:"+strconv.Itoa(port)+"/v1/interests/subscribe", strings.NewReader(body))
	if err != nil {
		return 0, err
	}
	request.Header.Set("Authorization", "Bearer "+listenerTestToken)
	request.Header.Set("Content-Type", "application/json")
	answer, err := client.Do(request)
	if err != nil {
		return 0, err
	}
	_ = answer.Body.Close()
	return answer.StatusCode, nil
}

// splitSession is what the relay log row holds of one of the two sessions it drives through the
// first listener.
type splitSession struct {
	id             string
	standIn        *listenertest.StandIn
	beat           *sessionBeat
	secondReply    string
	first, second  string
	firstSeq       uint64
	secondSeq      uint64
	relayID        string
	aInbox         string
	firstRun       string
	secondRun      string
	recreations    int
	recreationSeqs [][2]uint64
}

// rule answers the session's first message received and never done, so its receipt stays open. It
// leaves the second message unanswered under the reply subject of the second's first copy, the
// subject a pause's probe sends that copy again under, so the session answers no probe, and it
// answers each copy of the second under another subject, a new pass's, done. It answers any other
// frame done. The stand-in calls it on one goroutine, which alone reads and writes secondReply.
func (s *splitSession) rule(frame listenertest.Frame) []string {
	data := string(frame.Msg.Data)
	switch {
	case strings.Contains(data, s.first):
		return []string{bus.RelayReplyReceived}
	case strings.Contains(data, s.second):
		if s.secondReply == "" {
			s.secondReply = frame.Msg.Reply
		}
		if frame.Msg.Reply == s.secondReply {
			return nil
		}
		return []string{bus.RelayReplyReceived, bus.RelayReplyDone}
	}
	return listenertest.Done(frame)
}

// nextOf waits for the stand-in's next frame that carries text, and returns it.
func (s *splitSession) nextOf(t *testing.T, text string) listenertest.Frame {
	t.Helper()
	for {
		if frame := s.standIn.Next(t); strings.Contains(string(frame.Msg.Data), text) {
			return frame
		}
	}
}

// The relay log records of listeners at this head split by listener, process, relay and run. The
// first listener, A, with the setting on, relays two sessions whose events interleave: a relay
// start, a run replaced by a new epoch, a pause that forgets frames and keeps its probe, a
// reconnect within the new run, a registration of the same epoch that adds a topic, whose probe
// finds the filter changed and starts the run's new pass at once, which recreates the consumer,
// and a relay end by a move to the second listener, B, with the setting off, while a receipt is
// open. A marker stored for the first session then reaches it through B, and a registration
// through A takes the session back from B: A's new relay start names a machine move, which A's
// /metrics counts, and the session moves on to B again. A third process, C, of A's machine id
// takes the binding from A, its bind record naming holder
// with the evidence of the test's own read of the durable while A held it, and relays a third
// session. A fourth, tagged D, of that machine id makes a first bind that finds no holder and, once
// its durable is deleted, binds again; the relay start its first gain makes for a fifth session is
// held after its judgment until D's second bind and that bind's start of the session are
// written, and its record still names the first bind. Every relay start names its move kind:
// none for a start a gain did not make of a session no other machine relayed before it, machine
// for A's start of the session back from B, and binding or none for a gain start as the
// binding-move rule counts it or not. Every gain start joined to its bind by bind id gives, by
// that rule, each process's binding series, and the starts that name a machine move its machine
// series; B writes none of these records.
func TestTheRelayLogRecordsSplitByListenerRelayAndRun(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	const machineA, machineB = "relay-log-a", "relay-log-b"
	const third, fourth, fifth = "ses_relay_log_third", "ses_relay_log_fourth", "ses_relay_log_fifth"
	publisher := connectPublisher(t, uri)
	durable := bus.ListenerDurable(machineA)

	// Step 1: A with records on and B with them off.
	a := startRelayLogListener(t, uri, machineA, relayLogOn)
	a.WaitForOutput(t, readyLine)
	b := startRelayLogListener(t, uri, machineB)
	b.WaitForOutput(t, readyLine)
	aBind := awaitLogRecords(t, a, relayEventBind, nil, 1)[0]
	aProcess := aBind["process_id"]
	sessions := []*splitSession{{id: "ses_relay_log_one"}, {id: "ses_relay_log_two"}}
	for _, s := range sessions {
		s.first, s.second = "first of "+s.id, "second of "+s.id
		s.standIn = listenertest.StartStandIn(t, testnats.Connect(t, uri), s.id, s.rule)
		s.beat = startHeartbeat(t)
	}

	// A relay start each, made by its registration, naming a last sequence between the test's
	// reads around it.
	before := streamLastSeq(t, publisher)
	for _, s := range sessions {
		s.beat.register(t, a.Port, consumerRegistration(s.id, "epoch-1"))
	}
	for _, s := range sessions {
		start := awaitLogRecords(t, a, relayEventStart, map[string]any{"session_id": s.id}, 1)[0]
		s.relayID, s.firstRun = start["relay_id"].(string), start["run_id"].(string)
		if start["cause"] != string(relayStartRegistration) {
			t.Errorf("%s's relay start %v, want cause registration", s.id, start)
		}
		if start["move_kind"] != relayMoveNone {
			t.Errorf("%s's first relay start %v, want move_kind none: no listener relayed the session before", s.id, start)
		}
		requireSeqBetween(t, start, "last_seq", before, streamLastSeq(t, publisher))
	}

	// An open receipt each: its first message, answered received and never done.
	for _, s := range sessions {
		s.firstSeq = publishSeq(t, publisher, s.id, s.first)
	}
	for _, s := range sessions {
		s.aInbox = relayInbox(s.nextOf(t, s.first))
	}
	waitProcessSeries(t, a, openReceiptsMetric, 2)

	// A run replaced by a registration of a new epoch heard after its last restart: the old run
	// hands its frame over, and the new run starts the consumer again, recreating it or not, as
	// the test's reads of the consumer's creation before and after say.
	for _, s := range sessions {
		created, before := sessionConsumerInfo(t, publisher, s.id).Created, streamLastSeq(t, publisher)
		s.beat.register(t, a.Port, consumerRegistration(s.id, "epoch-2"))
		replaced := awaitLogRecords(t, a, relayEventRunReplaced, map[string]any{"session_id": s.id}, 1)[0]
		s.secondRun = replaced["run_id"].(string)
		s.nextOf(t, s.first)
		if !sessionConsumerInfo(t, publisher, s.id).Created.Equal(created) {
			s.recreations++
			s.recreationSeqs = append(s.recreationSeqs, [2]uint64{before, streamLastSeq(t, publisher)})
		}
	}

	// A pause that forgets frames: the second message's first copy is left unanswered past the
	// receipt wait, so the pause keeps it as its probe and forgets the first message's copy. Between
	// the read of the consumer's creation made once that copy arrived and the one made once both
	// messages come again, one start runs alone: the reconnect's new pass, which no other start
	// precedes.
	created := map[string]time.Time{}
	lastBefore := map[string]uint64{}
	for _, s := range sessions {
		s.beat.quiet(true)
		s.secondSeq = publishSeq(t, publisher, s.id, s.second)
	}
	for _, s := range sessions {
		s.nextOf(t, s.second)
		created[s.id], lastBefore[s.id] = sessionConsumerInfo(t, publisher, s.id).Created, streamLastSeq(t, publisher)
	}
	for _, s := range sessions {
		awaitLogRecords(t, a, relayEventForget, map[string]any{"session_id": s.id, "cause": string(relayForgetPause)}, 1)
	}
	// A reconnect within the run: a registration of the same epoch that adds a topic wakes the
	// paused run at once, and its probe finds the stored filter changed and takes the run into a
	// new pass (cause wake_filter_changed). The pass retires the never-answered probe, forgetting
	// it, starts the consumer again at its floor and sends both messages again; the second is
	// answered done, which leaves the first message's receipt the one open receipt of each session.
	doneBefore := processSeries(t, a, outcomeSeries(outcomeDone))
	for _, s := range sessions {
		s.beat.register(t, a.Port, consumerRegistration(s.id, "epoch-2", pauseFollowedTopic))
	}
	for _, s := range sessions {
		s.nextOf(t, s.first)
		s.nextOf(t, s.second)
		if !sessionConsumerInfo(t, publisher, s.id).Created.Equal(created[s.id]) {
			s.recreations++
			s.recreationSeqs = append(s.recreationSeqs, [2]uint64{lastBefore[s.id], streamLastSeq(t, publisher)})
		}
	}
	waitProcessSeries(t, a, outcomeSeries(outcomeDone), doneBefore+float64(len(sessions)))
	for _, s := range sessions {
		requireLiveRewinds(t, a, s.id, relayRewindWakeFilterChanged.String())
	}

	// A relay end by a move to B while the first message's receipt is open: the end counts it,
	// as /metrics does at that end.
	for _, s := range sessions {
		openBefore := processSeries(t, a, openReceiptsTotalMetric)
		s.beat.register(t, b.Port, consumerRegistration(s.id, "epoch-2"))
		end := awaitLogRecords(t, a, relayEventEnd, map[string]any{"session_id": s.id}, 1)[0]
		waitProcessSeries(t, a, openReceiptsTotalMetric, openBefore+1)
		if end["cause"] != "not_ours" || end["relay_id"] != s.relayID || end["run_id"] != s.secondRun || end["open_receipts"] != float64(1) {
			t.Errorf("%s's relay end %v, want not_ours of relay %s and run %s with the one open receipt /metrics added", s.id, end, s.relayID, s.secondRun)
		}
	}
	for _, s := range sessions {
		requireSessionSplit(t, a, s, aProcess, machineA)
	}

	// The first session's return to A. A marker stored for it once both old relays' records are
	// checked reaches it through B: its frame comes from a relay inbox other than A's, and B counts
	// its completion. A registration through A then takes the session back from B's machine: A's
	// new relay start, of a relay other than the one A ended, made by that registration, names a
	// machine move, which A's /metrics counts by then. The heartbeat follows the session to A and
	// then back to B, where it moves on again, so A's new relay ends before C takes the binding and
	// the steps below find both sessions at B.
	returned := sessions[0]
	marker := "marker of " + returned.id
	doneAtB := processSeries(t, b, outcomeSeries(outcomeDone))
	publishSeq(t, publisher, returned.id, marker)
	if inbox := relayInbox(returned.nextOf(t, marker)); inbox == returned.aInbox {
		t.Errorf("%s's marker came from A's relay inbox %s after A ended its relay", returned.id, inbox)
	}
	awaitAtLeast(t, b, outcomeSeries(outcomeDone), doneAtB+1)
	machineBefore := processSeries(t, a, moveSeries(moveMachine))
	if machineBefore != 0 {
		t.Errorf("A counted %g machine moves before the return, want none: no session reached it from another machine", machineBefore)
	}
	returned.beat.register(t, a.Port, consumerRegistration(returned.id, "epoch-2"))
	back := awaitLogRecords(t, a, relayEventStart, map[string]any{"session_id": returned.id}, 2)[1]
	if back["relay_id"] == returned.relayID || back["cause"] != string(relayStartRegistration) || back["move_kind"] != moveMachine {
		t.Errorf("A's relay start of %s back from B %v, want a relay other than %s, made by its registration, with move_kind machine", returned.id, back, returned.relayID)
	}
	if _, gain := back["bind_id"]; gain {
		t.Errorf("A's relay start of %s back from B names a bind: %v", returned.id, back)
	}
	if got := processSeries(t, a, moveSeries(moveMachine)); got != machineBefore+1 {
		t.Errorf("A's machine moves read %g once its start of %s back from B is written, want %g", got, returned.id, machineBefore+1)
	}
	returned.beat.register(t, b.Port, consumerRegistration(returned.id, "epoch-2"))
	if end := awaitLogRecords(t, a, relayEventEnd, map[string]any{"relay_id": back["relay_id"]}, 1)[0]; end["cause"] != "not_ours" {
		t.Errorf("A's relay of %s back from B ended %v, want not_ours as the session moved on to B", returned.id, end)
	}

	// Step 2: C, of A's machine id, takes the binding from A. The test reads the durable while A
	// holds it, and C's first read finds A holding it, within the test's reads of the server's time
	// around C's first failed bind.
	held := awaitDurableInfo(t, publisher, durable, true)
	if held.Config.DeliverSubject != aBind["deliver_subject"] {
		t.Fatalf("the durable A holds delivers to %s, and A's bind record names %v", held.Config.DeliverSubject, aBind["deliver_subject"])
	}
	beforeC := serverNow(t, publisher)
	c := startRelayLogListener(t, uri, machineA, relayLogOn)
	c.WaitForOutput(t, `"msg":"subscribe failed, retrying"`)
	afterRead := serverNow(t, publisher)
	thirdStandIn := listenertest.StartStandIn(t, testnats.Connect(t, uri), third, listenertest.Done)
	registerAsTheClientDoes(t, c.Port, consumerRegistration(third, "epoch-1"))
	requireFrameOf(t, thirdStandIn, publisher, third, "the third session through A, which holds the binding")
	aMoves := processSeries(t, a, moveSeries(moveBinding))
	aMachine := processSeries(t, a, moveSeries(moveMachine))
	a.Terminate(t)
	a.WaitExit(t, "SIGTERM")
	c.WaitForOutput(t, readyLine)
	requireFrameOf(t, thirdStandIn, publisher, third, "the third session through C")
	cBind := awaitLogRecords(t, c, relayEventBind, nil, 1)[0]
	cProcess := cBind["process_id"]
	if cProcess == aProcess || cBind["machine_id"] != machineA {
		t.Errorf("C's bind record %v, want A's machine id %s and a process id other than A's %v", cBind, machineA, aProcess)
	}
	requireLiveBindRecord(t, cBind, bindBranchHolder, held, time.Time{}, time.Time{}, beforeC, afterRead, bindReadConsumerInfo)
	thirdStart := awaitLogRecords(t, c, relayEventStart, map[string]any{"session_id": third}, 1)[0]
	if thirdStart["bind_id"] != cBind["bind_id"] || thirdStart["move_counted"] != true || thirdStart["cause"] != string(relayStartBinding) {
		t.Errorf("C's gain start of %s %v, want C's bind %v and a counted move", third, thirdStart, cBind["bind_id"])
	}
	if thirdStart["move_kind"] != moveBinding {
		t.Errorf("C's gain start of %s %v, want move_kind binding: C's bind read A holding the binding", third, thirdStart)
	}

	// Step 3: consumers for the fourth and fifth sessions made through C before D starts, the
	// fourth's with one delivery; then D starts held at its first bind, between two reads of the
	// server's time, and both register at it.
	fourthStandIn := listenertest.StartStandIn(t, testnats.Connect(t, uri), fourth, listenertest.Done)
	listenertest.StartStandIn(t, testnats.Connect(t, uri), fifth, listenertest.Done)
	registerAsTheClientDoes(t, c.Port, consumerRegistration(fourth, "epoch-1"))
	registerAsTheClientDoes(t, c.Port, consumerRegistration(fifth, "epoch-1"))
	requireFrameOf(t, fourthStandIn, publisher, fourth, "the fourth session's one delivery through C")
	awaitSessionConsumerStored(t, publisher.Conn, fourth)
	cMoves := processSeries(t, c, moveSeries(moveBinding))
	cMachine := processSeries(t, c, moveSeries(moveMachine))
	stopRelayLogListener(t, c, publisher, machineA)
	fourthInfo, fifthInfo := sessionConsumerInfo(t, publisher, fourth), sessionConsumerInfo(t, publisher, fifth)
	unbound := awaitDurableInfo(t, publisher, durable, false)
	startedFrom := serverNow(t, publisher)
	d := startMoveListener(t, uri, machineA, true, relayLogOn)
	startedTo := serverNow(t, publisher)
	registerMoveSession(t, d, fourth)
	registerMoveSession(t, d, fifth)
	delayed := d.Control.Arm(t, barrierRelayStartAfterJudgmentBeforeRecord, listenertest.Selector{SessionID: fifth, Acquisition: 1})
	bindFrom := serverNow(t, publisher)
	d.Control.Release(t, initialBindHold(t, d).ID)
	firstBind := awaitLogRecords(t, d, relayEventBind, nil, 1)[0]
	bindTo := serverNow(t, publisher)
	dProcess := firstBind["process_id"]
	if dProcess == aProcess || dProcess == cProcess {
		t.Errorf("D's process id %v is A's or C's", dProcess)
	}
	requireLiveBindRecord(t, firstBind, bindBranchNone, unbound, startedFrom, startedTo, bindFrom, bindTo, bindReadConsumerInfo)

	// Step 4: the fourth session's gain start carries its older consumer's creation, delivered
	// count and counted move; the fifth's is held after its judgment, and the hold names the bind.
	fourthStart := awaitLogRecords(t, d, relayEventStart, map[string]any{"session_id": fourth}, 1)[0]
	requireGainStart(t, fourthStart, firstBind["bind_id"], fourthInfo, true)
	reached := d.Control.AwaitReached(t, 0, delayed)
	if reached.BindID != firstBind["bind_id"] || reached.SessionID != fifth || reached.Acquisition != 1 {
		t.Fatalf("the held start reached %+v, want the fifth session's start of acquisition 1 by bind %v", reached, firstBind["bind_id"])
	}
	if starts := listenerRecords(d, relayEventStart, map[string]any{"session_id": fifth}); len(starts) != 0 {
		t.Fatalf("the held start was written: %v", starts)
	}

	// Step 5: D loses the binding to its durable's deletion through its own health check, and its
	// rebuild's bind, held and then released between two reads of the server's time, binds again.
	rebindHold := d.Control.Arm(t, barrierListenerBeforeBind, listenertest.Selector{})
	seq := d.Control.Seq(t)
	if err := publisher.JS().DeleteConsumer(bus.Stream, durable, natsgo.Context(testwait.Context(t))); err != nil {
		t.Fatalf("delete D's durable: %v", err)
	}
	fourthEnd := awaitLogRecords(t, d, relayEventEnd, map[string]any{"relay_id": fourthStart["relay_id"]}, 1)[0]
	if fourthEnd["cause"] != "binding_lost" {
		t.Errorf("the fourth session's old relay ended %v, want binding_lost", fourthEnd)
	}
	d.Control.AwaitReached(t, seq, rebindHold)
	rebindFrom := serverNow(t, publisher)
	d.Control.Release(t, rebindHold.ID)
	secondBind := awaitLogRecords(t, d, relayEventBind, nil, 2)[1]
	rebindTo := serverNow(t, publisher)
	requireLiveBindRecord(t, secondBind, bindBranchSame, nil, startedFrom, startedTo, rebindFrom, rebindTo, bindReadStreamInfo)
	if secondBind["bind_id"] == firstBind["bind_id"] {
		t.Errorf("D's second bind kept the first's id %v", firstBind["bind_id"])
	}

	// Step 6: the second gain's start of the fifth session carries the second bind and no move;
	// the held start, released after it, still carries the first bind, its consumer's inputs and
	// its counted move, and its relay ends after it.
	fifthNew := awaitLogRecords(t, d, relayEventStart, map[string]any{"session_id": fifth, "bind_id": secondBind["bind_id"]}, 1)[0]
	requireGainStart(t, fifthNew, secondBind["bind_id"], nil, false)
	awaitLogRecords(t, d, relayEventStart, map[string]any{"session_id": fourth, "bind_id": secondBind["bind_id"]}, 1)
	d.Control.Release(t, delayed.ID)
	fifthHeld := awaitLogRecords(t, d, relayEventStart, map[string]any{"relay_id": reached.RelayID}, 1)[0]
	requireGainStart(t, fifthHeld, firstBind["bind_id"], fifthInfo, true)
	if fifthHeld["run_id"] != reached.RunID {
		t.Errorf("the held start %v names a run other than the held %s", fifthHeld, reached.RunID)
	}
	if held, second := recordIndex(d, map[string]any{"relay_id": reached.RelayID, "event": relayEventStart}), recordIndex(d, map[string]any{"bind_id": secondBind["bind_id"], "event": relayEventBind}); held < second {
		t.Errorf("the held start was written at %d, before the second bind's record at %d", held, second)
	}
	if end := awaitLogRecords(t, d, relayEventEnd, map[string]any{"relay_id": reached.RelayID}, 1)[0]; end["cause"] != "binding_lost" {
		t.Errorf("the held start's relay ended %v, want binding_lost", end)
	}

	// Step 7: each process's gain starts, joined to its binds by bind id and judged by the binding rule,
	// give its binding series, and its starts that name a machine move its machine series; each
	// start a gain did not make names none, but A's start of the session back from B, machine;
	// each process wrote one bind record for each bind, and B none.
	for _, process := range []struct {
		name     string
		listener *listenertest.Listener
		binds    int
		moves    float64
		machine  float64
	}{
		{"A", a, 1, aMoves, aMachine},
		{"C", c, 1, cMoves, cMachine},
		{"D", d, 2, processSeries(t, d, moveSeries(moveBinding)), processSeries(t, d, moveSeries(moveMachine))},
	} {
		binds := listenerRecords(process.listener, relayEventBind, nil)
		if len(binds) != process.binds {
			t.Errorf("%s wrote %d bind records, want one for each of its %d binds: %v", process.name, len(binds), process.binds, binds)
		}
		if judged := judgeGainStarts(t, process.name, binds, listenerRecords(process.listener, relayEventStart, nil)); judged != process.moves {
			t.Errorf("%s's gain starts judged by the binding rule count %g binding moves, and its /metrics %g", process.name, judged, process.moves)
		}
		if machine := judgeStartKinds(t, process.name, listenerRecords(process.listener, relayEventStart, nil), back["relay_id"]); machine != process.machine {
			t.Errorf("%s's relay starts name %g machine moves, and its /metrics %g", process.name, machine, process.machine)
		}
	}
	if records := linesIn(b.Output.String(), relayLogRecord, nil); len(records) != 0 {
		t.Errorf("B, with the setting off, wrote relay log records: %v", records)
	}
}

// publishSeq stores a message for sessionID carrying text and returns its stream sequence.
func publishSeq(t *testing.T, publisher *bus.Client, sessionID, text string) uint64 {
	t.Helper()
	item := newEnvelope("agent", contracts.LegacyAgentSubject(sessionID), text)
	before := streamLastSeq(t, publisher)
	publish(t, publisher, item)
	after := streamLastSeq(t, publisher)
	if after != before+1 {
		t.Fatalf("the stream moved from %d to %d around one publish", before, after)
	}
	return after
}

// requireSeqBetween fails the test unless record's key is a sequence from from to to.
func requireSeqBetween(t *testing.T, record map[string]any, key string, from, to uint64) {
	t.Helper()
	if seq := recordNumber(t, record, key); seq < from || seq > to {
		t.Errorf("record %v names %s %d, not between the test's reads %d and %d", record, key, seq, from, to)
	}
}

// requireSessionSplit fails the test unless A's records of s are of A's machine and process and
// s's one relay, in the order of its events: its start by the first run; the first run's hand-over
// of the open message and the second run's replacement, in either order; the second run's
// recreations, as many as the test saw, each naming a last sequence between the reads around it,
// and among them its pause, which forgets the open message's copy and keeps the second's as its
// probe, and the probe's retirement, which forgets the second's; then its hand-over of the open
// message and the relay's end.
func requireSessionSplit(t *testing.T, a *listenertest.Listener, s *splitSession, process any, machine string) {
	t.Helper()
	var events []string
	var recreated []map[string]any
	var pauses [][]uint64
	for _, record := range linesIn(a.Output.String(), relayLogRecord, map[string]any{"session_id": s.id}) {
		if record["machine_id"] != machine || record["process_id"] != process || record["relay_id"] != s.relayID {
			t.Errorf("%s's record %v, want machine %s, process %v and relay %s", s.id, record, machine, process, s.relayID)
			return
		}
		event := record["event"].(string)
		run := "first"
		switch record["run_id"] {
		case s.secondRun:
			run = "second"
		case s.firstRun:
		default:
			t.Errorf("%s's record %v names neither run %s nor %s", s.id, record, s.firstRun, s.secondRun)
			return
		}
		if event == relayEventForget {
			event += ":" + record["cause"].(string)
			seqs := recordSeqs(t, record)
			if record["cause"] == string(relayForgetPause) {
				pauses = append(pauses, seqs)
			} else if !slices.Equal(seqs, []uint64{s.firstSeq}) {
				t.Errorf("%s's forget %v names %v, want %v", s.id, record, seqs, []uint64{s.firstSeq})
			}
		}
		if event == relayEventConsumerRecreated {
			recreated = append(recreated, record)
		}
		events = append(events, run+" "+event)
	}
	if len(events) < 7 || events[0] != "first relay_start" ||
		!slices.Equal(slices.Sorted(slices.Values(events[1:3])), []string{"first forget:hand_over", "second run_replaced"}) ||
		!slices.Equal(events[len(events)-2:], []string{"second forget:hand_over", "second relay_end"}) {
		t.Errorf("%s's records in order: %v", s.id, events)
		return
	}
	middle := events[3 : len(events)-2]
	if len(middle) != 2+s.recreations {
		t.Errorf("%s's records between its replacement and its end: %v, want its pause, its probe's retirement and its %d recreations", s.id, middle, s.recreations)
	}
	for _, event := range middle {
		if event != "second forget:pause" && event != "second consumer_recreated" {
			t.Errorf("%s's records between its replacement and its end: %v", s.id, middle)
		}
	}
	if want := [][]uint64{{s.firstSeq}, {s.secondSeq}}; !slices.EqualFunc(pauses, want, slices.Equal[[]uint64]) {
		t.Errorf("%s's pause forgets name %v, want %v: the pause's of the open message, then the probe's retirement's of the second", s.id, pauses, want)
	}
	for i, record := range recreated {
		if i < len(s.recreationSeqs) {
			requireSeqBetween(t, record, "last_seq", s.recreationSeqs[i][0], s.recreationSeqs[i][1])
		}
	}
}

// requireLiveBindRecord fails the test unless record is a bind record of branch, with holder
// evidence equal to holder (nil for none), a process start from startFrom to startTo where those
// are set, and a read time from readFrom to readTo named by source. It names no holder process.
func requireLiveBindRecord(t *testing.T, record map[string]any, branch string, holder *natsgo.ConsumerInfo, startFrom, startTo, readFrom, readTo time.Time, source string) {
	t.Helper()
	for key := range record {
		if !slices.Contains(bindRecordKeys, key) {
			t.Errorf("the bind record %v carries %s, which names no field of a bind record", record, key)
		}
	}
	if record["branch"] != branch || record["read_at_source"] != source {
		t.Errorf("the bind record %v, want branch %s and read time source %s", record, branch, source)
		return
	}
	if subject, _ := record["deliver_subject"].(string); subject == "" {
		t.Errorf("the bind record %v names no deliver subject of its own", record)
	}
	if !startFrom.IsZero() {
		if at := recordTime(t, record, "process_start"); at.Before(startFrom) || at.After(startTo) {
			t.Errorf("the bind record's process_start %s is not between the server's times %s and %s", at, startFrom, startTo)
		}
	}
	if at := recordTime(t, record, "read_at"); at.Before(readFrom) || at.After(readTo) {
		t.Errorf("the bind record's read_at %s is not between the server's times %s and %s", at, readFrom, readTo)
	}
	if holder == nil {
		if _, ok := record["holder_push_bound"]; ok {
			t.Errorf("the bind record %v names holder evidence of a durable that answered not found", record)
		}
		return
	}
	if record["holder_push_bound"] != holder.PushBound || record["holder_deliver_subject"] != holder.Config.DeliverSubject || !recordTime(t, record, "holder_created").Equal(holder.Created) {
		t.Errorf("the bind record %v, want the holder evidence push_bound=%t, deliver subject %s, created %s", record, holder.PushBound, holder.Config.DeliverSubject, holder.Created)
	}
}

// requireGainStart fails the test unless start is a relay start a gain made, by bind, with the
// consumer's creation and delivered count as info reads them (nil leaves them unchecked), and
// counted naming whether it counted a move, whose kind is then binding (gainMoveKind).
func requireGainStart(t *testing.T, start map[string]any, bind any, info *natsgo.ConsumerInfo, counted bool) {
	t.Helper()
	if start["cause"] != string(relayStartBinding) || start["bind_id"] != bind || start["move_counted"] != counted {
		t.Errorf("the gain start %v, want cause binding, bind %v and move_counted %t", start, bind, counted)
	}
	if want := gainMoveKind(counted); start["move_kind"] != want {
		t.Errorf("the gain start %v, want move_kind %s", start, want)
	}
	if info != nil && (!recordTime(t, start, "consumer_created").Equal(info.Created) || recordNumber(t, start, "consumer_delivered") != info.Delivered.Consumer) {
		t.Errorf("the gain start %v, want the consumer's creation %s and %d deliveries", start, info.Created, info.Delivered.Consumer)
	}
}

// gainMoveKind is the move_kind of a gain start of this proof that counted a move or not: binding
// or none, since no session a gain of this proof starts was relayed on another machine before.
func gainMoveKind(counted bool) string {
	if counted {
		return moveBinding
	}
	return relayMoveNone
}

// judgeGainStarts applies the binding-move rule to each gain start of starts, joined to its bind
// among binds by bind id, and returns how many it counts, failing the test where a start's
// move_counted or move_kind says otherwise.
func judgeGainStarts(t *testing.T, process string, binds, starts []map[string]any) float64 {
	t.Helper()
	byID := map[any]map[string]any{}
	for _, bind := range binds {
		byID[bind["bind_id"]] = bind
	}
	var counted float64
	for _, start := range starts {
		id, gain := start["bind_id"]
		if !gain {
			continue
		}
		bind, ok := byID[id]
		if !ok {
			t.Errorf("%s's gain start %v names a bind it has no record of", process, start)
			continue
		}
		var moved bool
		switch bind["branch"] {
		case bindBranchHolder:
			moved = true
		case bindBranchNone:
			created := recordTime(t, start, "consumer_created")
			moved = recordNumber(t, start, "consumer_delivered") > 0 || (!created.IsZero() && created.Before(recordTime(t, bind, "process_start")))
		}
		if moved != (start["move_counted"] == true) {
			t.Errorf("%s's gain start %v under bind %v: the binding rule gives %t", process, start, bind, moved)
		}
		if want := gainMoveKind(moved); start["move_kind"] != want {
			t.Errorf("%s's gain start %v under bind %v: the binding rule gives move_kind %s", process, start, bind, want)
		}
		if moved {
			counted++
		}
	}
	return counted
}

// judgeStartKinds checks the move_kind of each start of starts a gain did not make: machine for
// the start of relay returned, a session's registration through a process after a listener of
// another machine relayed it, and none for every other, whose session no other machine relayed
// before it. It returns how many of starts, gain starts among them, name a machine move.
func judgeStartKinds(t *testing.T, process string, starts []map[string]any, returned any) float64 {
	t.Helper()
	var machine float64
	for _, start := range starts {
		if start["move_kind"] == moveMachine {
			machine++
		}
		if _, gain := start["bind_id"]; gain {
			continue
		}
		want := relayMoveNone
		if start["relay_id"] == returned {
			want = moveMachine
		}
		if start["move_kind"] != want {
			t.Errorf("%s's relay start %v, which no gain made, names move_kind %v, want %s", process, start, start["move_kind"], want)
		}
	}
	return machine
}
