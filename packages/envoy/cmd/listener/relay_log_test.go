package main

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	natsgo "github.com/nats-io/nats.go"
)

const relayLogMachine = "relay-log-machine"

func withRelayLog(t *testing.T, rig *outcomeRig) (*relayLog, *cmdtest.LockedBuffer) {
	t.Helper()
	log, lines := newTestRelayLog(t)
	rig.relays.setLog(log)
	return log, lines
}

func newTestRelayLog(t *testing.T) (*relayLog, *cmdtest.LockedBuffer) {
	t.Helper()
	lines := &cmdtest.LockedBuffer{}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("relay log records:\n%s", lines.String())
		}
	})
	return newRelayLog(true, logging.NewWithWriter(relayLogMachine, lines), metrics.NewProcessIdentity()), lines
}

func relayRecordsIn(logs string, event string, where map[string]any) []map[string]any {
	match := map[string]any{"event": event}
	maps.Copy(match, where)
	return linesIn(logs, relayLogRecord, match)
}

func awaitRelayRecords(t *testing.T, lines *cmdtest.LockedBuffer, event string, where map[string]any, n int) []map[string]any {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("%d %s record(s) matching %v", n, event, where), func() ([]map[string]any, bool) {
		found := relayRecordsIn(lines.String(), event, where)
		return found, len(found) >= n
	})
}

func recordNumber(t *testing.T, record map[string]any, key string) uint64 {
	t.Helper()
	value, ok := record[key].(float64)
	if !ok {
		t.Fatalf("record %v has no number %s", record, key)
	}
	return uint64(value)
}

func recordTime(t *testing.T, record map[string]any, key string) time.Time {
	t.Helper()
	text, ok := record[key].(string)
	if !ok {
		t.Fatalf("record %v has no time %s", record, key)
	}
	at, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		t.Fatalf("record %v: %s %q: %v", record, key, text, err)
	}
	return at
}

func recordSeqs(t *testing.T, record map[string]any) []uint64 {
	t.Helper()
	raw, ok := record["stream_seqs"].([]any)
	if !ok {
		t.Fatalf("forget record %v has no stream_seqs", record)
	}
	seqs := make([]uint64, 0, len(raw))
	for _, value := range raw {
		seqs = append(seqs, uint64(value.(float64)))
	}
	return seqs
}

var processIDForm = regexp.MustCompile(`^[0-9a-f]{32}$`)

func requireRecordIdentity(t *testing.T, log *relayLog, record map[string]any) {
	t.Helper()
	if record["machine_id"] != relayLogMachine || record["process_id"] != log.processID || !processIDForm.MatchString(log.processID) {
		t.Fatalf("record %v names machine %v and process %v, want %s and the lifetime id %s", record, record["machine_id"], record["process_id"], relayLogMachine, log.processID)
	}
}

func serverNow(t *testing.T, client *bus.Client) time.Time {
	t.Helper()
	at, err := client.StreamInfoTime(bus.Stream, natsgo.Context(testwait.Context(t)))
	if err != nil {
		t.Fatalf("read the server's time: %v", err)
	}
	return at
}

// Every event of a relay's life writes one record of its own with the setting on, each naming the
// machine, the process, the session, the relay and the run, its cause and its payload, and a
// reconnect's new pass writes no start and no replacement. Two sessions' events interleave and
// split by their ids. The causes of a relay start (binding, registration, cache) and of a run
// replacement (new_epoch, resumed_after_end, returning) each write theirs, every start with the
// kind of the move it counted, none where it counted none, and a gain's start with its bind's id
// and its judgment.
// Each relay end of the run-end inventory writes one relay_end, with its cause and the
// open receipts its counts agree with, and a run end that leaves the relay writes none; a pull
// that itself ended forgets its frames as pull_end; and a cause outside an event's fixed list is
// written as other.
func TestEachRelayEventWritesItsRecordWhenTheSettingIsOn(t *testing.T) {
	t.Parallel()
	t.Run("two sessions' relays interleaved", func(t *testing.T) {
		t.Parallel()
		interleavedRelayRecords(t)
	})
	t.Run("the causes of a relay start and of a run replacement", func(t *testing.T) {
		t.Parallel()
		relayCauseRecords(t)
	})
	t.Run("each relay end of the run-end inventory", func(t *testing.T) {
		t.Parallel()
		relayEndRecords(t)
	})
	t.Run("a pull that itself ended forgets its frames as pull_end", func(t *testing.T) {
		t.Parallel()
		pullEndForgetRecord(t)
	})
	t.Run("a registration heard while the run returns on its own replaces it as returning", func(t *testing.T) {
		t.Parallel()
		returningRecord(t)
	})
	t.Run("a cause outside each fixed list is written as other", func(t *testing.T) {
		t.Parallel()
		otherCauseRecords(t)
	})
}

// A registration that the relay loop takes before the binding is gained, and works on after it,
// starts its relay as the gain's: with cause binding, once, and with its move counted. The gain
// comes at each of the two moments that a pass leaves open: after the pass took its events and
// before it reads the ownership, and after that read, between two of its sessions.
func TestAGainDuringAPassStartsEachRelayAsTheGains(t *testing.T) {
	t.Parallel()
	gainDuring := func(t *testing.T, gainInPass func(t *testing.T, rig *outcomeRig, gate *loopGate, gain func())) {
		rig := newOutcomeRig(t)
		log, lines := withRelayLog(t, rig)
		holder := rig.relays.bindings
		holder.log = log
		sessions := []string{"ses_log_gain_in_pass_one", "ses_log_gain_in_pass_two"}
		gate := newLoopGate(t, rig.relays)
		gate.holdLoop(t, rig.relays)
		for _, sessionID := range sessions {
			startSessionStandIn(t, rig.url, sessionID, answerByPrefix)
			rig.register(t, sessionID)
		}
		holder.started(serverNow(t, rig.harness.client))
		holder.acquire().bound("own-deliver-subject")

		gainInPass(t, rig, gate, func() { rig.relays.setOwned(endlessTerm()) })

		for _, sessionID := range sessions {
			start := awaitRelayRecords(t, lines, relayEventStart, map[string]any{"session_id": sessionID}, 1)[0]
			if start["cause"] != string(relayStartBinding) || start["move_kind"] != moveBinding || start["move_counted"] != true {
				t.Fatalf("%s's relay start %v, want cause binding and a counted binding move", sessionID, start)
			}
		}
		awaitCounts(t, rig.met, outcomeCounts{moveSeries(moveBinding): float64(len(sessions))})
		for _, sessionID := range sessions {
			if starts := relayRecordsIn(lines.String(), relayEventStart, map[string]any{"session_id": sessionID}); len(starts) != 1 {
				t.Fatalf("%s's relay starts %v, want one", sessionID, starts)
			}
		}
	}
	t.Run("before the pass reads the ownership", func(t *testing.T) {
		t.Parallel()
		gainDuring(t, func(t *testing.T, rig *outcomeRig, gate *loopGate, gain func()) {
			registrations := rig.relays.registrations
			registrations.mu.Lock()
			resume := sync.OnceFunc(registrations.mu.Unlock)
			t.Cleanup(resume)
			gate.release()
			testwait.Until(t, "the pass to take its events", func() (int, bool) {
				rig.relays.eventsMu.Lock()
				defer rig.relays.eventsMu.Unlock()
				return len(rig.relays.events), len(rig.relays.events) == 0
			})
			gain()
			resume()
		})
	})
	t.Run("between two sessions of the pass", func(t *testing.T) {
		t.Parallel()
		gainDuring(t, func(_ *testing.T, rig *outcomeRig, gate *loopGate, gain func()) {
			once := sync.OnceFunc(gain)
			rig.relays.beforeGapSettle = func(string, relayCancelReason, uint64) { once() }
			gate.release()
		})
	})
}

type interleavedSession struct {
	standIn            *sessionStandIn
	relayID, firstRun  string
	boundary           uint64
	openSeq, silentSeq uint64
	open, silent       contracts.Envelope
	secondRun          string
}

func interleavedRelayRecords(t *testing.T) {
	rig := newOutcomeRig(t)
	log, lines := withRelayLog(t, rig)
	rig.relays.setOwned(endlessTerm())
	client := rig.harness.client
	sessions := []string{"ses_log_interleaved_one", "ses_log_interleaved_two"}
	held := map[string]*interleavedSession{}

	before := streamLastSeq(t, client)
	for _, sessionID := range sessions {
		held[sessionID] = &interleavedSession{standIn: startSessionStandIn(t, rig.url, sessionID, answerByPrefix)}
		rig.register(t, sessionID)
	}
	for _, sessionID := range sessions {
		view := rig.awaitStarted(t, sessionID)
		held[sessionID].relayID, held[sessionID].firstRun, held[sessionID].boundary = view.id, view.owner, view.boundary
	}
	after := streamLastSeq(t, client)
	for _, sessionID := range sessions {
		s := held[sessionID]
		starts := awaitRelayRecords(t, lines, relayEventStart, map[string]any{"session_id": sessionID}, 1)
		start := starts[0]
		requireRecordIdentity(t, log, start)
		if len(starts) != 1 || start["relay_id"] != s.relayID || start["run_id"] != s.firstRun || start["cause"] != string(relayStartRegistration) {
			t.Fatalf("%s's relay starts %v, want one of relay %s and run %s made by its registration", sessionID, starts, s.relayID, s.firstRun)
		}
		if seq := recordNumber(t, start, "last_seq"); seq < before || seq > after || seq != s.boundary {
			t.Fatalf("%s's relay start names last_seq %d, want the boundary %d between the reads %d and %d", sessionID, seq, s.boundary, before, after)
		}
		if _, gain := start["bind_id"]; gain {
			t.Fatalf("a relay a registration made names a bind: %v", start)
		}
		if start["move_kind"] != relayMoveNone {
			t.Fatalf("the first relay of %s, which no other machine or process relayed, names move kind %v, want none: %v", sessionID, start["move_kind"], start)
		}
	}

	for _, sessionID := range sessions {
		item, seq := storeAs(t, rig.relayRig, sessionID, "open-")
		requireFrames(t, held[sessionID].standIn.receive(t, 1), item)
		held[sessionID].openSeq, held[sessionID].open = seq, item
	}
	for _, sessionID := range sessions {
		rig.awaitRelay(t, sessionID, "hold one open receipt", func(view relayView) bool { return view.open == 1 })
		s := held[sessionID]
		s.standIn.silent.Store(true)
		item, seq := storeAs(t, rig.relayRig, sessionID, "silent-")
		requireFrames(t, s.standIn.receive(t, 1), item)
		s.silentSeq, s.silent = seq, item
	}
	for _, sessionID := range sessions {
		awaitSessionConsumerStored(t, client.Conn, sessionID)
	}
	expireReceiptWait(t, rig.fake)
	for _, sessionID := range sessions {
		s := held[sessionID]
		forget := awaitRelayRecords(t, lines, relayEventForget, map[string]any{"session_id": sessionID, "cause": string(relayForgetPause)}, 1)[0]
		requireRecordIdentity(t, log, forget)
		if forget["relay_id"] != s.relayID || forget["run_id"] != s.firstRun || !slices.Equal(recordSeqs(t, forget), []uint64{s.openSeq}) {
			t.Fatalf("%s's pause forget %v, want relay %s, run %s and the open frame's sequence %d alone", sessionID, forget, s.relayID, s.firstRun, s.openSeq)
		}
	}

	before = streamLastSeq(t, client)
	for _, sessionID := range sessions {
		held[sessionID].standIn.silent.Store(false)
		leavePullWaiting(t, client.Conn, sessionID)
		rig.followDuringPause(t, sessionID, pauseFollowedTopic)
	}
	for _, sessionID := range sessions {
		s := held[sessionID]
		requireFrames(t, s.standIn.receive(t, 2), s.open, s.silent)
		requireRewinds(t, rig.relayRig, sessionID, relayRewindWakeFilterChanged.String())
	}
	after = streamLastSeq(t, client)
	for _, sessionID := range sessions {
		s := held[sessionID]
		retired := awaitRelayRecords(t, lines, relayEventForget, map[string]any{"session_id": sessionID, "cause": string(relayForgetPause)}, 2)[1]
		if retired["relay_id"] != s.relayID || retired["run_id"] != s.firstRun || !slices.Equal(recordSeqs(t, retired), []uint64{s.silentSeq}) {
			t.Fatalf("%s's forget of its probe %v, want relay %s, run %s and the probe's sequence %d alone", sessionID, retired, s.relayID, s.firstRun, s.silentSeq)
		}
		recreated := awaitRelayRecords(t, lines, relayEventConsumerRecreated, map[string]any{"session_id": sessionID}, 1)[0]
		requireRecordIdentity(t, log, recreated)
		seq, boundary := recordNumber(t, recreated, "last_seq"), recordNumber(t, recreated, "boundary")
		if recreated["relay_id"] != s.relayID || recreated["run_id"] != s.firstRun || seq < before || seq > after || boundary != max(s.boundary, seq) {
			t.Fatalf("%s's recreation %v, want relay %s, run %s, last_seq between %d and %d and the boundary the higher of %d and it", sessionID, recreated, s.relayID, s.firstRun, before, after, s.boundary)
		}
		s.boundary = boundary
	}

	for _, sessionID := range sessions {
		awaitSessionConsumerStored(t, client.Conn, sessionID)
		rig.subscribe(t, consumerRegistration(sessionID, "epoch-2"))
	}
	for _, sessionID := range sessions {
		s := held[sessionID]
		replaced := awaitRelayRecords(t, lines, relayEventRunReplaced, map[string]any{"session_id": sessionID}, 1)[0]
		requireRecordIdentity(t, log, replaced)
		s.secondRun = replaced["run_id"].(string)
		if replaced["relay_id"] != s.relayID || s.secondRun == s.firstRun || replaced["cause"] != string(runReplacedNewEpoch) {
			t.Fatalf("%s's replacement %v, want relay %s, a run other than %s and the cause new_epoch", sessionID, replaced, s.relayID, s.firstRun)
		}
		handOver := awaitRelayRecords(t, lines, relayEventForget, map[string]any{"session_id": sessionID, "cause": string(relayForgetHandOver), "run_id": s.firstRun}, 1)[0]
		if !slices.Equal(recordSeqs(t, handOver), []uint64{s.openSeq, s.silentSeq}) {
			t.Fatalf("%s's replaced run handed over %v, want the sequences %d and %d", sessionID, handOver, s.openSeq, s.silentSeq)
		}
		s.standIn.receive(t, 2)
		testwait.Until(t, "the relay of "+sessionID+" to be held by its new run", func() (string, bool) {
			view, _ := rig.relayOf(sessionID)
			return view.owner, view.owner == s.secondRun
		})
	}

	rig.relays.clearOwned(nil)
	awaitCounts(t, rig.met, outcomeCounts{openReceiptsTotalMetric: 2, openReceiptsMetric: 0})
	for _, sessionID := range sessions {
		s := held[sessionID]
		end := awaitRelayRecords(t, lines, relayEventEnd, map[string]any{"session_id": sessionID}, 1)[0]
		requireRecordIdentity(t, log, end)
		if end["relay_id"] != s.relayID || end["run_id"] != s.secondRun || end["cause"] != "binding_lost" || recordNumber(t, end, "open_receipts") != 1 {
			t.Fatalf("%s's relay end %v, want relay %s, run %s, binding_lost and one open receipt", sessionID, end, s.relayID, s.secondRun)
		}
		awaitRelayRecords(t, lines, relayEventForget, map[string]any{"session_id": sessionID, "cause": string(relayForgetHandOver), "run_id": s.secondRun}, 1)
	}

	for _, sessionID := range sessions {
		s := held[sessionID]
		var events []string
		for _, record := range linesIn(lines.String(), relayLogRecord, map[string]any{"session_id": sessionID}) {
			requireRecordIdentity(t, log, record)
			if record["relay_id"] != s.relayID {
				t.Fatalf("%s's record %v names another relay than %s", sessionID, record, s.relayID)
			}
			event := record["event"].(string)
			if cause, ok := record["cause"].(string); ok && event == relayEventForget {
				event += ":" + cause
			}
			run := "first"
			if record["run_id"] == s.secondRun {
				run = "second"
			} else if record["run_id"] != s.firstRun {
				t.Fatalf("%s's record %v names a run of neither %s nor %s", sessionID, record, s.firstRun, s.secondRun)
			}
			events = append(events, run+" "+event)
		}
		want := []string{"first relay_start", "first forget:pause", "first forget:pause", "first consumer_recreated"}
		if len(events) < len(want)+4 || !slices.Equal(events[:len(want)], want) ||
			!slices.Equal(slices.Sorted(slices.Values(events[len(want):len(want)+2])), []string{"first forget:hand_over", "second run_replaced"}) ||
			!slices.Equal(events[len(events)-2:], []string{"second forget:hand_over", "second relay_end"}) {
			t.Fatalf("%s's records in order: %v, want %v, the old run's hand-over and the replacement, the new run's boundary readings if any, then its hand-over and the relay's end", sessionID, events, want)
		}
		for _, event := range events[len(want)+2 : len(events)-2] {
			if event != "second consumer_recreated" && event != "second boundary_raised" {
				t.Fatalf("%s's records in order: %v; between the replacement and the end only the new run's boundary readings belong", sessionID, events)
			}
		}
	}
}

func relayCauseRecords(t *testing.T) {
	rig := newOutcomeRig(t)
	log, lines := withRelayLog(t, rig)
	client := rig.harness.client
	holder := rig.relays.bindings
	holder.log = log

	const gained, cached, resumed = "ses_log_cause_binding", "ses_log_cause_cache", "ses_log_cause_resumed"
	startSessionStandIn(t, rig.url, gained, answerByPrefix)
	rig.register(t, gained)
	name, _ := bus.SessionConsumerName(gained)
	info, err := client.JS().ConsumerInfo(bus.Stream, name, natsgo.Context(testwait.Context(t)))
	if err != nil {
		t.Fatalf("read %s's consumer: %v", gained, err)
	}
	holder.started(serverNow(t, client))
	holder.acquire().bound("own-deliver-subject")
	bind := holder.evidence()
	rig.relays.setOwned(endlessTerm())
	start := awaitRelayRecords(t, lines, relayEventStart, map[string]any{"session_id": gained}, 1)[0]
	requireRecordIdentity(t, log, start)
	if start["cause"] != string(relayStartBinding) || start["bind_id"] != bind.bindID || start["move_counted"] != true ||
		!recordTime(t, start, "consumer_created").Equal(info.Created) || recordNumber(t, start, "consumer_delivered") != info.Delivered.Consumer {
		t.Fatalf("the gain's relay start %v, want cause binding, bind %s, the consumer's creation %s and %d deliveries, and a counted move", start, bind.bindID, info.Created, info.Delivered.Consumer)
	}
	awaitCounts(t, rig.met, outcomeCounts{moveSeries(moveBinding): 1})
	if start["move_kind"] != moveBinding {
		t.Fatalf("the gain's relay start %v names move kind %v, want binding: the binding series counted its consumer, older than the process's start", start, start["move_kind"])
	}
	binds := relayRecordsIn(lines.String(), relayEventBind, nil)
	if len(binds) != 1 || binds[0]["bind_id"] != bind.bindID {
		t.Fatalf("bind records %v, want the one bind %s", binds, bind.bindID)
	}

	if _, err := rig.consumers.Ensure(testwait.Context(t), cached, []string{contracts.LegacyAgentSubject(cached)}, 0); err != nil {
		t.Fatalf("create %s's consumer: %v", cached, err)
	}
	if _, err := rig.harness.registry.Upsert(store.Interest{SessionID: cached, MachineID: "test-machine"}, nil); err != nil {
		t.Fatalf("store %s's interest row: %v", cached, err)
	}
	if err := rig.harness.sessions.Put(cached, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true, Delivery: session.DeliveryConsumer, Epoch: "epoch-1", Projects: []string{}}); err != nil {
		t.Fatalf("write %s's entry: %v", cached, err)
	}
	start = awaitRelayRecords(t, lines, relayEventStart, map[string]any{"session_id": cached}, 1)[0]
	if start["cause"] != string(relayStartCache) {
		t.Fatalf("the cache's relay start %v, want cause cache", start)
	}
	if start["move_kind"] != relayMoveNone {
		t.Fatalf("the cache's relay start %v, of a session no other machine or process relayed, names move kind %v, want none", start, start["move_kind"])
	}
	if _, gain := start["bind_id"]; gain {
		t.Fatalf("a relay the cache made names a bind: %v", start)
	}

	standIn, open := rig.openReceipt(t, resumed)
	view, _ := rig.relayOf(resumed)
	returnRun(t, relayEndCase{rig: rig, sessionID: resumed, standIn: standIn, open: open})
	standIn.silent.Store(false)
	rig.register(t, resumed)
	replaced := awaitRelayRecords(t, lines, relayEventRunReplaced, map[string]any{"session_id": resumed}, 1)[0]
	if replaced["relay_id"] != view.id || replaced["run_id"] == view.owner || replaced["cause"] != string(runReplacedResumedAfterEnd) {
		t.Fatalf("the resumed relay's replacement %v, want relay %s, a run other than %s, and resumed_after_end", replaced, view.id, view.owner)
	}
	if starts := relayRecordsIn(lines.String(), relayEventStart, map[string]any{"session_id": resumed}); len(starts) != 1 || starts[0]["cause"] != string(relayStartRegistration) {
		t.Fatalf("%s's relay starts %v, want its one, made by its registration", resumed, starts)
	}
	if got := relayRecordsIn(lines.String(), relayEventStart, map[string]any{"session_id": resumed})[0]; got["move_kind"] != relayMoveNone {
		t.Fatalf("%s's relay start %v names move kind %v, want none: no other machine or process relayed it", resumed, got, got["move_kind"])
	}
}

func relayEndCauseOf(name string) (string, bool) {
	var found []string
	for _, reason := range []relayCancelReason{relayCancelNotOurs, relayCancelSessionGone, relayCancelTermEnded, relayCancelListenerStopping} {
		cause := relayEndCause(reason)
		if reason == relayCancelTermEnded {
			cause = "binding_lost"
		}
		if strings.Contains(name, cause) {
			found = append(found, cause)
		}
	}
	if len(found) != 1 {
		return "", false
	}
	return found[0], true
}

// A relay writes each replacement of its run and its end before any run of it has started the
// session's consumer too, and no start where none did. A new epoch comes after the first run's start
// and before the line of that start, and its replacement is written then; a run ends on a missing
// consumer, and a registration resumes the relay; and a relay ends after such a run, or while its
// first run waits for its turn to restart. With the setting off it writes nothing. Control: write a
// replacement only once the line of the relay's start is written.
func TestARelayThatHasNotStartedItsConsumerRecordsItsReplacementsAndItsEnd(t *testing.T) {
	t.Parallel()
	deleteConsumer := func(t *testing.T, rig *outcomeRig, sessionID string) {
		t.Helper()
		awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)
		name, _ := bus.SessionConsumerName(sessionID)
		if err := rig.harness.client.JS().DeleteConsumer(bus.Stream, name, natsgo.Context(testwait.Context(t))); err != nil {
			t.Fatalf("delete the consumer of %s: %v", sessionID, err)
		}
	}
	unstarted := func(t *testing.T, rig *outcomeRig, sessionID string) {
		t.Helper()
		if view, held := rig.relayOf(sessionID); !held || view.started {
			t.Fatalf("UNKNOWN: the relay is %+v (held: %t), want one that has not started its consumer", view, held)
		}
	}
	returnsWithNoConsumer := func(t *testing.T, rig *outcomeRig, sessionID string) (runID string) {
		t.Helper()
		deleteConsumer(t, rig, sessionID)
		rig.relays.setOwned(endlessTerm())
		rig.awaitRelay(t, sessionID, "have a run", func(relayView) bool { return true })
		run := rig.ownerOf(t, sessionID)
		outlastMissingConsumer(t, rig.fake, rig.fake.Now())
		awaitEnded(t, run)
		unstarted(t, rig, sessionID)
		return run.id
	}
	losesTheBinding := func(t *testing.T, rig *outcomeRig, sessionID string) {
		t.Helper()
		rig.relays.clearOwned(nil)
		testwait.Eventually(t, "the relay of "+sessionID+" to end", func() bool { return len(rig.relayIDs(sessionID)) == 0 })
	}
	for _, row := range []struct {
		name  string
		off   bool
		drive func(t *testing.T, c relayEndCase, lines *cmdtest.LockedBuffer) (runs []string)
		want  []string
	}{
		{name: "a new epoch between the first run's start and the line of that start",
			drive: func(t *testing.T, c relayEndCase, lines *cmdtest.LockedBuffer) []string {
				rig, sessionID := c.rig, c.sessionID
				locks, held := &rig.deps.consumers.locks, make(chan struct{})
				rig.deps.consumers.afterStoredRowRead = sync.OnceFunc(func() { locks.mu.Lock(); close(held) })
				release := sync.OnceFunc(locks.mu.Unlock)
				rig.relays.setOwned(endlessTerm())
				testwait.Receive(t, "the first run to read the session's topics under its lock", held)
				t.Cleanup(release)
				first := rig.awaitRelay(t, sessionID, "record its start", func(view relayView) bool { return view.restarted && view.started })
				rig.relays.registered(sessionID, true, rig.deps.consumers.mark(), relayConsumerFloor{})
				second := rig.awaitRelay(t, sessionID, "pass to the new epoch's run", func(view relayView) bool { return view.owner != first.owner })
				c.gate.holdLoop(t, rig.relays)
				replaced := relayRecordsIn(lines.String(), relayEventRunReplaced, map[string]any{"session_id": sessionID, "run_id": second.owner})
				starts := relayRecordsIn(lines.String(), relayEventStart, map[string]any{"session_id": sessionID})
				if len(replaced) != 1 || len(starts) != 0 {
					t.Errorf("before the line of the first run's start the relay wrote the replacements %v and the starts %v, want one replacement and no start", replaced, starts)
				}
				c.gate.release()
				release()
				rig.awaitRelay(t, sessionID, "restart in the new run", func(view relayView) bool { return view.started && view.restarted })
				losesTheBinding(t, rig, sessionID)
				return []string{first.owner, second.owner}
			},
			want: []string{"run 1 relay_start binding", "run 2 relay_end binding_lost", "run 2 run_replaced new_epoch"}},
		{name: "a registration after the first run found no consumer",
			drive: func(t *testing.T, c relayEndCase, _ *cmdtest.LockedBuffer) []string {
				first := returnsWithNoConsumer(t, c.rig, c.sessionID)
				c.rig.register(t, c.sessionID)
				second := c.rig.awaitStarted(t, c.sessionID)
				losesTheBinding(t, c.rig, c.sessionID)
				return []string{first, second.owner}
			},
			want: []string{"run 2 relay_end binding_lost", "run 2 relay_start binding", "run 2 run_replaced resumed_after_end"}},
		{name: "the binding lost after the only run found no consumer",
			drive: func(t *testing.T, c relayEndCase, _ *cmdtest.LockedBuffer) []string {
				only := returnsWithNoConsumer(t, c.rig, c.sessionID)
				losesTheBinding(t, c.rig, c.sessionID)
				return []string{only}
			},
			want: []string{"run 1 relay_end binding_lost"}},
		{name: "the listener's stop while the only run waits to restart",
			drive: func(t *testing.T, c relayEndCase, _ *cmdtest.LockedBuffer) []string {
				deleteConsumer(t, c.rig, c.sessionID)
				for range cap(c.rig.relays.restarts) {
					c.rig.relays.restarts <- struct{}{}
				}
				c.rig.relays.setOwned(endlessTerm())
				only := c.rig.awaitRelay(t, c.sessionID, "have a run", func(relayView) bool { return true })
				unstarted(t, c.rig, c.sessionID)
				return []string{only.owner}
			},
			want: []string{"run 1 relay_end listener_stopping"}},
		{name: "the binding lost after the only run found no consumer, with the setting off", off: true,
			drive: func(t *testing.T, c relayEndCase, _ *cmdtest.LockedBuffer) []string {
				only := returnsWithNoConsumer(t, c.rig, c.sessionID)
				losesTheBinding(t, c.rig, c.sessionID)
				return []string{only}
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, sessionID := newOutcomeRig(t), "ses_log_unstarted_"+id.New()
			gate := newLoopGate(t, rig.relays)
			log, lines := withRelayLog(t, rig)
			if row.off {
				rig.relays.setLog(newRelayLog(false, logging.NewWithWriter(relayLogMachine, lines), metrics.NewProcessIdentity()))
			}
			rig.register(t, sessionID)
			runs := row.drive(t, relayEndCase{rig: rig, sessionID: sessionID, gate: gate}, lines)
			stopOutcomeRelays(t, rig)

			var events []string
			relays := map[any]bool{}
			for _, record := range linesIn(lines.String(), relayLogRecord, map[string]any{"session_id": sessionID}) {
				requireRecordIdentity(t, log, record)
				event := record["event"].(string)
				if event == relayEventEnd && recordNumber(t, record, "open_receipts") != 0 {
					t.Errorf("the relay's end %v counts open receipts, want none", record)
				}
				if event != relayEventStart && event != relayEventRunReplaced && event != relayEventEnd {
					continue
				}
				relays[record["relay_id"]] = true
				events = append(events, fmt.Sprintf("run %d %s %s", 1+slices.Index(runs, record["run_id"].(string)), event, record["cause"]))
			}
			slices.Sort(events)
			if !slices.Equal(events, row.want) {
				t.Errorf("the relay wrote %q, want %q", events, row.want)
			}
			if len(relays) > 1 {
				t.Errorf("the records name %d relays, want one: %v", len(relays), relays)
			}
		})
	}
}

func relayEndRecords(t *testing.T) {
	for _, row := range relayEndRows() {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c := relayEndCase{sessionID: "ses_log_end_" + id.New()}
			if row.lapses {
				c.rig, c.clock = sessionClockRig(t)
			} else {
				c.rig = newOutcomeRig(t)
			}
			log, lines := withRelayLog(t, c.rig)
			c.gate = newLoopGate(t, c.rig.relays)
			c.rig.relays.setOwned(endlessTerm())
			c.standIn, c.open = c.rig.openReceipt(t, c.sessionID)
			before, _ := c.rig.relayOf(c.sessionID)
			run := c.rig.runOf(t, c.open)
			row.end(t, c)
			requireRelayEnd(t, c.rig, c.sessionID, before.id, row.ends)
			if !row.ends {
				if ends := relayRecordsIn(lines.String(), relayEventEnd, map[string]any{"relay_id": before.id}); len(ends) != 0 {
					t.Fatalf("a run end that leaves its relay wrote %v", ends)
				}
				return
			}
			cause, ok := relayEndCauseOf(row.name)
			if !ok {
				t.Fatalf("the row %q names no relay_end cause", row.name)
			}
			end := awaitRelayRecords(t, lines, relayEventEnd, map[string]any{"relay_id": before.id}, 1)[0]
			requireRecordIdentity(t, log, end)
			if end["session_id"] != c.sessionID || end["run_id"] != before.owner || end["cause"] != cause || recordNumber(t, end, "open_receipts") != 1 {
				t.Fatalf("the relay end %v, want session %s, run %s, cause %s and the one open receipt the count adds", end, c.sessionID, before.owner, cause)
			}
			awaitEnded(t, run)
			if ends := relayRecordsIn(lines.String(), relayEventEnd, map[string]any{"relay_id": before.id}); len(ends) != 1 {
				t.Fatalf("the relay %s ended %d times: %v", before.id, len(ends), ends)
			}
		})
	}
}

func pullEndForgetRecord(t *testing.T) {
	_, url := testnats.Start(t)
	proxy := testnats.StartProxy(t, url)
	client, err := bus.ConnectOwningStream([]string{url}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
	t.Cleanup(client.Close)
	consumerRig := newSessionConsumerRigWithConnections(t, client, url, proxy.URL(), nil, []bus.ConnectOption{bus.WithPromptReconnect()})
	rig := outcomeRigOver(startUnownedRelayRig(t, consumerRig, url, nil))
	log, lines := withRelayLog(t, rig)
	rig.relays.setOwned(endlessTerm())
	const sessionID = "ses_log_pull_end"
	_, open := rig.openReceipt(t, sessionID)
	view, _ := rig.relayOf(sessionID)
	awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)
	awaitPulled(t, rig.consumers, []string{sessionID})
	proxy.Cut()
	proxy.Restore()
	forget := awaitRelayRecords(t, lines, relayEventForget, map[string]any{"session_id": sessionID, "cause": string(relayForgetPullEnd)}, 1)[0]
	requireRecordIdentity(t, log, forget)
	if forget["relay_id"] != view.id || forget["run_id"] != view.owner || !slices.Equal(recordSeqs(t, forget), []uint64{open.seq}) {
		t.Fatalf("the ended pull's forget %v, want relay %s, run %s and the open frame's sequence %d", forget, view.id, view.owner, open.seq)
	}
}

func returningRecord(t *testing.T) {
	rig := newOutcomeRig(t)
	log, lines := withRelayLog(t, rig)
	gate := newLoopGate(t, rig.relays)
	rig.relays.setOwned(endlessTerm())
	const sessionID = "ses_log_returning"
	rig.openReceipt(t, sessionID)
	view, _ := rig.relayOf(sessionID)
	run := rig.ownerOf(t, sessionID)
	gate.holdLoop(t, rig.relays)
	run.exitMu.Lock()
	run.exiting = true
	run.exitMu.Unlock()
	rig.register(t, sessionID)
	gate.release()
	replaced := awaitRelayRecords(t, lines, relayEventRunReplaced, map[string]any{"session_id": sessionID}, 1)[0]
	requireRecordIdentity(t, log, replaced)
	if replaced["relay_id"] != view.id || replaced["run_id"] == view.owner || replaced["cause"] != string(runReplacedReturning) {
		t.Fatalf("the replacement of a returning run %v, want relay %s, a run other than %s, and returning", replaced, view.id, view.owner)
	}
	if starts := relayRecordsIn(lines.String(), relayEventStart, map[string]any{"session_id": sessionID}); len(starts) != 1 {
		t.Fatalf("%s's relay starts %v, want its one: the new run joined the relay", sessionID, starts)
	}
	if ends := relayRecordsIn(lines.String(), relayEventEnd, map[string]any{"relay_id": view.id}); len(ends) != 0 {
		t.Fatalf("a run replaced as returning ended its relay: %v", ends)
	}
}

func otherCauseRecords(t *testing.T) {
	log, lines := newTestRelayLog(t)
	log.relayStart(relayStartRecord{sessionID: "ses_log_other", relayID: "relay-other", runID: "run-other", cause: "unlisted", lastSeq: 7})
	log.runReplaced("ses_log_other", "relay-other", "run-other", "unlisted")
	log.forget("ses_log_other", "relay-other", "run-other", "unlisted", map[string]*relayFrame{"token": {streamSeq: 7}})
	log.forget("ses_log_other", "relay-other", "run-other", relayForgetOther, map[string]*relayFrame{"token": {streamSeq: 8}})
	log.relayEnd("ses_log_other", "relay-other", "run-other", relayCancelUnknown, 0)
	log.relayEnd("ses_log_other", "relay-other", "run-other", relayCancelNewEpoch, 0)
	for _, event := range []string{relayEventStart, relayEventRunReplaced, relayEventForget, relayEventEnd} {
		records := relayRecordsIn(lines.String(), event, nil)
		if len(records) == 0 {
			t.Fatalf("no %s record was written", event)
		}
		for _, record := range records {
			requireRecordIdentity(t, log, record)
			if record["cause"] != relayCauseOther {
				t.Errorf("the %s record %v names %v, want other", event, record, record["cause"])
			}
		}
	}
	log.relayStart(relayStartRecord{sessionID: "ses_log_listed", relayID: "relay-listed", runID: "run-listed", cause: relayStartCache})
	log.runReplaced("ses_log_listed", "relay-listed", "run-listed", runReplacedReturning)
	log.forget("ses_log_listed", "relay-listed", "run-listed", relayForgetPullEnd, map[string]*relayFrame{"token": {streamSeq: 9}})
	for event, cause := range map[string]string{relayEventStart: string(relayStartCache), relayEventRunReplaced: string(runReplacedReturning), relayEventForget: string(relayForgetPullEnd)} {
		if records := relayRecordsIn(lines.String(), event, map[string]any{"session_id": "ses_log_listed"}); len(records) != 1 || records[0]["cause"] != cause {
			t.Errorf("the listed %s records %v, want one naming %s", event, records, cause)
		}
	}
}

func startReceiverForBindLog(t *testing.T, client *bus.Client, consumer string, holder *bindEvidenceHolder) (*durableReceiver, <-chan receivedMessage, *cmdtest.LockedBuffer) {
	t.Helper()
	handle, received := recordingHandler()
	logs := &cmdtest.LockedBuffer{}
	receiver := newDurableReceiver(durableReceiverOptions{
		client:    client,
		consumer:  consumer,
		bindings:  holder,
		undecided: newUndecidedMessages(&firstReadiness{}),
		handle:    handle,
		refused:   func(err error) { t.Errorf("the receiver refused %s: %v", consumer, err) },
		logger:    logging.NewWithWriter("test", logs),
		timing:    testReceiveTiming(),
	})
	receiver.Start(nil)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		receiver.Stop(ctx)
		if t.Failed() {
			t.Logf("receiver log:\n%s", logs.String())
		}
	})
	return receiver, received, logs
}

func requireBindForwarding(t *testing.T, client *bus.Client, received <-chan receivedMessage, payload string) {
	t.Helper()
	publishDurable(t, client, payload)
	if message := testwait.Receive(t, "the bound receiver to handle "+payload, received); message.data != payload || message.delivered != 1 {
		t.Fatalf("the bound receiver handled %q on delivery %d, want %q on its first delivery", message.data, message.delivered, payload)
	}
}

var bindRecordKeys = []string{"time", "level", "msg", "machine_id", "instance", "ts", "event", "process_id", "bind_id", "branch",
	"holder_push_bound", "holder_deliver_subject", "holder_created", "deliver_subject", "process_start", "read_at", "read_at_source"}

func requireBindRecord(t *testing.T, log *relayLog, record map[string]any, branch, own string, holder *natsgo.ConsumerInfo, start, from, to time.Time, source string) {
	t.Helper()
	requireRecordIdentity(t, log, record)
	for key := range record {
		if !slices.Contains(bindRecordKeys, key) {
			t.Fatalf("the bind record %v carries %s, which no bind record names", record, key)
		}
	}
	if id, _ := record["bind_id"].(string); id == "" || record["branch"] != branch || record["deliver_subject"] != own || record["read_at_source"] != source {
		t.Fatalf("the bind record %v, want a bind id, branch %s, deliver subject %s and the read's source %s", record, branch, own, source)
	}
	if !recordTime(t, record, "process_start").Equal(start) {
		t.Fatalf("the bind record %v names process_start other than %s", record, start)
	}
	if at := recordTime(t, record, "read_at"); at.Before(from) || at.After(to) {
		t.Fatalf("the bind record's read_at %s is not between the server's times %s and %s", at, from, to)
	}
	if holder == nil {
		for _, key := range []string{"holder_push_bound", "holder_deliver_subject", "holder_created"} {
			if _, ok := record[key]; ok {
				t.Fatalf("the bind record %v names holder evidence of a durable that answered not found", record)
			}
		}
		return
	}
	if _, created := record["holder_created"]; created == holder.Created.IsZero() {
		t.Fatalf("the bind record %v names the holder's creation time: %t, want %t", record, created, !created)
	}
	if record["holder_push_bound"] != holder.PushBound || record["holder_deliver_subject"] != holder.Config.DeliverSubject || (!holder.Created.IsZero() && !recordTime(t, record, "holder_created").Equal(holder.Created)) {
		t.Fatalf("the bind record %v, want the holder evidence push_bound=%t, deliver subject %s, created %s", record, holder.PushBound, holder.Config.DeliverSubject, holder.Created)
	}
}

func awaitDurableInfo(t *testing.T, client *bus.Client, consumer string, pushBound bool) *natsgo.ConsumerInfo {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("%s to read push_bound=%t", consumer, pushBound), func() (*natsgo.ConsumerInfo, bool) {
		info, err := client.JS().ConsumerInfo(bus.Stream, consumer, natsgo.Context(testwait.Context(t)))
		return info, err == nil && info.PushBound == pushBound
	})
}

type bindLogGate struct {
	armed   atomic.Bool
	entered chan struct{}
	release chan struct{}
}

func (g *bindLogGate) Write(p []byte) (int, error) {
	if g.armed.CompareAndSwap(true, false) {
		close(g.entered)
		<-g.release
	}
	return len(p), nil
}

func TestAReboundDeliveryWaitsForItsBindEvidence(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { bustest.Close(t, client) })
	const consumer = "listener-bind-evidence-rebind"
	gate := &bindLogGate{entered: make(chan struct{}), release: make(chan struct{})}
	release := sync.OnceFunc(func() { close(gate.release) })
	defer release()
	holder := &bindEvidenceHolder{log: newRelayLog(true, logging.NewWithWriter(relayLogMachine, gate), metrics.NewProcessIdentity())}
	holder.started(serverNow(t, client))
	receiver, received, _ := startReceiverForBindLog(t, client, consumer, holder)
	awaitReceiving(t, receiver, "the receiver to bind before the rebind")
	requireBindForwarding(t, client, received, "before rebind")
	first := holder.evidence()
	if err := client.JS().DeleteConsumer(bus.Stream, consumer); err != nil {
		t.Fatalf("delete the durable before rebind: %v", err)
	}
	gate.armed.Store(true)
	done := make(chan error, 1)
	go func() { done <- receiver.resubscribe(t.Context()) }()
	testwait.Receive(t, "the rebound subscription to be held in bind evidence publication", gate.entered)
	if next := holder.evidence(); next == nil || next == first {
		t.Fatal("the rebind did not replace its initial evidence")
	}
	publishDurable(t, client, "during rebind")
	testwait.Until(t, "the server to send the message to the rebound subscription", func() (int, bool) {
		info, err := client.JS().ConsumerInfo(bus.Stream, consumer, natsgo.Context(testwait.Context(t)))
		if err != nil {
			return 0, false
		}
		return info.NumAckPending, info.NumAckPending == 1
	})
	testwait.Quiet(t, "the receiver's handler", received, 100*time.Millisecond, "bind evidence is still being published")
	release()
	if err := testwait.Receive(t, "the rebind to finish", done); err != nil {
		t.Fatal(err)
	}
	if got := testwait.Receive(t, "the rebound handler to process the message", received); got.data != "during rebind" {
		t.Fatalf("the rebound handler received %q, want the message sent during rebind", got.data)
	}
}

// The holder cases bound read_at before the old subscription is released, so evidence from a
// later poll (including one after reconnect) cannot pass as the original holder's evidence.
func TestEachSuccessfulBindWritesOneRecordOfItsJudgment(t *testing.T) {
	t.Parallel()
	t.Run("a first bind that found the durable unbound", func(t *testing.T) {
		t.Parallel()
		uri := testnats.URL(t)
		const consumer = "listener-bind-record-unbound"
		old, _ := durableHeldElsewhere(t, uri, consumer)
		bustest.Close(t, old)
		client, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1))
		if err != nil {
			t.Fatalf("connect the listener: %v", err)
		}
		t.Cleanup(func() { bustest.Close(t, client) })
		unbound := awaitDurableInfo(t, client, consumer, false)
		log, lines := newTestRelayLog(t)
		holder := &bindEvidenceHolder{log: log}
		start := serverNow(t, client)
		holder.started(start)
		from := serverNow(t, client)
		receiver, received, _ := startReceiverForBindLog(t, client, consumer, holder)
		awaitReceiving(t, receiver, "the receiver to bind the unbound durable")
		to := serverNow(t, client)
		binds := relayRecordsIn(lines.String(), relayEventBind, nil)
		if len(binds) != 1 {
			t.Fatalf("bind records %v, want one", binds)
		}
		bound := awaitDurableInfo(t, client, consumer, true)
		requireBindRecord(t, log, binds[0], bindBranchNone, bound.Config.DeliverSubject, unbound, start, from, to, bindReadConsumerInfo)
		requireBindForwarding(t, client, received, "after binding the unbound durable")
	})

	t.Run("a first bind that found no durable", func(t *testing.T) {
		t.Parallel()
		client, err := bus.ConnectOwningStream([]string{testnats.URL(t)}, bus.WithReplicas(1))
		if err != nil {
			t.Fatalf("connect the listener: %v", err)
		}
		t.Cleanup(func() { bustest.Close(t, client) })
		const consumer = "listener-bind-record-missing"
		log, lines := newTestRelayLog(t)
		holder := &bindEvidenceHolder{log: log}
		start := serverNow(t, client)
		holder.started(start)
		from := serverNow(t, client)
		receiver, received, _ := startReceiverForBindLog(t, client, consumer, holder)
		awaitReceiving(t, receiver, "the receiver to create and bind its durable")
		to := serverNow(t, client)
		binds := relayRecordsIn(lines.String(), relayEventBind, nil)
		if len(binds) != 1 {
			t.Fatalf("bind records %v, want one", binds)
		}
		info := awaitDurableInfo(t, client, consumer, true)
		requireBindRecord(t, log, binds[0], bindBranchNone, info.Config.DeliverSubject, nil, start, from, to, bindReadStreamInfo)
		requireBindForwarding(t, client, received, "after creating and binding the missing durable")
	})

	for _, row := range []struct {
		name      string
		reconnect bool
	}{
		{name: "a bind that read a holder and bound once it let go"},
		{name: "a bind that read a holder before reconnecting and bound once it let go", reconnect: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			const consumer = "listener-bind-record-holder"
			old, _ := durableHeldElsewhere(t, uri, consumer)
			held := awaitDurableInfo(t, old, consumer, true)
			replacementURI := uri
			var proxy *testnats.Proxy
			if row.reconnect {
				proxy = testnats.StartProxy(t, uri)
				replacementURI = proxy.URL()
			}
			replacement, err := bus.ConnectOwningStream([]string{replacementURI}, bus.WithReplicas(1), bus.WithPromptReconnect())
			if err != nil {
				t.Fatalf("connect the replacement: %v", err)
			}
			t.Cleanup(func() { bustest.Close(t, replacement) })
			log, lines := newTestRelayLog(t)
			holder := &bindEvidenceHolder{log: log}
			start := serverNow(t, replacement)
			holder.started(start)
			from := serverNow(t, replacement)
			receiver, received, bindLogs := startReceiverForBindLog(t, replacement, consumer, holder)
			waitFor(t, "the receiver to read the old holder and wait out its binding", func() bool {
				return receiver.report().State == receiveAwaitingBinding
			})
			to := serverNow(t, replacement)
			if binds := relayRecordsIn(lines.String(), relayEventBind, nil); len(binds) != 0 {
				t.Fatalf("waiting for the old holder wrote bind records %v", binds)
			}
			seq := publishDurable(t, old, "while the old holder is bound")
			waitFor(t, "the old holder to acknowledge the message published while it is bound", func() bool {
				info, err := old.JS().ConsumerInfo(bus.Stream, consumer, natsgo.Context(testwait.Context(t)))
				return err == nil && info.AckFloor.Stream >= seq
			})
			consumerField := map[string]any{"consumer": consumer}
			if proxy != nil {
				proxy.Cut()
				waitFor(t, "a durable read to fail while the connection is cut", func() bool {
					return len(linesIn(bindLogs.String(), "durable consumer read failed; retrying", consumerField)) == 1
				})
			}
			bustest.Close(t, old)
			if proxy != nil {
				if binds := relayRecordsIn(lines.String(), relayEventBind, nil); len(binds) != 0 {
					t.Fatalf("a failed read while disconnected wrote bind records %v", binds)
				}
				proxy.Restore()
				waitFor(t, "the waiting receiver to read the durable again after reconnect", func() bool {
					return len(linesIn(bindLogs.String(), "durable consumer read recovered", consumerField)) == 1
				})
			}
			awaitReceiving(t, receiver, "the replacement to bind once the old holder releases the durable")
			requireBindForwarding(t, replacement, received, "after the old holder releases the durable")
			if waiting, ended := linesIn(bindLogs.String(), "durable is push-bound by a subscriber without the lease; waiting for its binding to end", consumerField),
				linesIn(bindLogs.String(), "durable push binding ended", consumerField); len(waiting) != 1 || len(ended) != 1 {
				t.Fatalf("receiver logged %v waits and %v releases, want one of each", waiting, ended)
			}
			binds := relayRecordsIn(lines.String(), relayEventBind, nil)
			if len(binds) != 1 {
				t.Fatalf("bind records %v, want one", binds)
			}
			bound := awaitDurableInfo(t, replacement, consumer, true)
			requireBindRecord(t, log, binds[0], bindBranchHolder, bound.Config.DeliverSubject, held, start, from, to, bindReadConsumerInfo)
			if evidence := holder.evidence(); evidence == nil || evidence.branch() != bindBranchHolder || !evidence.countsMove(time.Time{}, 0) {
				t.Fatalf("the published evidence %+v judges otherwise than its record", evidence)
			}
		})
	}

	t.Run("a rebuild's rebind of the same process", func(t *testing.T) {
		t.Parallel()
		client, err := bus.ConnectOwningStream([]string{testnats.URL(t)}, bus.WithReplicas(1))
		if err != nil {
			t.Fatalf("connect the listener: %v", err)
		}
		t.Cleanup(func() { bustest.Close(t, client) })
		const consumer = "listener-bind-record-rebind"
		log, lines := newTestRelayLog(t)
		holder := &bindEvidenceHolder{log: log}
		start := serverNow(t, client)
		holder.started(start)
		receiver, received, bindLogs := startReceiverForBindLog(t, client, consumer, holder)
		awaitReceiving(t, receiver, "the receiver's first bind")
		first := awaitDurableInfo(t, client, consumer, true)
		requireBindForwarding(t, client, received, "before the rebuild")
		if err := client.JS().DeleteConsumer(bus.Stream, consumer, natsgo.Context(testwait.Context(t))); err != nil {
			t.Fatalf("delete the durable: %v", err)
		}
		from := serverNow(t, client)
		ctx := testwait.Context(t)
		if err := rebuildListenerDependencies(ctx, client, nil, func() error { return receiver.probe(ctx) }, receiver.resubscribe); err != nil {
			t.Fatalf("rebuild: %v", err)
		}
		to := serverNow(t, client)
		rebound := awaitDurableInfo(t, client, consumer, true)
		if rebound.Config.DeliverSubject == first.Config.DeliverSubject {
			t.Fatalf("the rebuilt durable kept the deleted durable's deliver subject %s", first.Config.DeliverSubject)
		}
		requireBindForwarding(t, client, received, "after the rebuild")
		binds := relayRecordsIn(lines.String(), relayEventBind, nil)
		rebuilds := linesIn(bindLogs.String(), "durable resubscribed", map[string]any{"consumer": consumer, "deliver_subject": rebound.Config.DeliverSubject})
		if len(binds) != 2 || len(rebuilds) != 1 {
			t.Fatalf("bind records %v and resubscribe lines %v, want two binds and one resubscribe", binds, rebuilds)
		}
		requireBindRecord(t, log, binds[1], bindBranchSame, rebound.Config.DeliverSubject, nil, start, from, to, bindReadStreamInfo)
		if binds[0]["bind_id"] == binds[1]["bind_id"] {
			t.Fatalf("the rebind kept the first bind's id: %v", binds)
		}
	})
}

// The first gain's record must keep its committed judgment if the process rebinds before it
// can write it. An independent session proves the new gain is serving while the original
// session's next run waits for its stopped predecessor.
func TestAGainStartKeepsItsBindAfterTheProcessRebinds(t *testing.T) {
	t.Parallel()
	rig := newOutcomeRig(t)
	log, lines := withRelayLog(t, rig)
	client := rig.harness.client
	holder := rig.relays.bindings
	holder.log = log
	const sessionID = "ses_log_gain_start_held"
	startSessionStandIn(t, rig.url, sessionID, answerByPrefix)
	rig.register(t, sessionID)
	name, _ := bus.SessionConsumerName(sessionID)
	info, err := client.JS().ConsumerInfo(bus.Stream, name, natsgo.Context(testwait.Context(t)))
	if err != nil {
		t.Fatalf("read %s's consumer: %v", sessionID, err)
	}
	holder.started(serverNow(t, client))
	reached := make(chan observationPoint, 1)
	release := make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	rig.relays.beforeStartRecord = func(point observationPoint) {
		if point.SessionID == sessionID && point.Acquisition == 1 {
			reached <- point
			<-release
		}
	}

	holder.acquire().bound("own-deliver-subject")
	first := holder.evidence()
	rig.relays.setOwned(endlessTerm())
	held := testwait.Receive(t, "the first gain's start of "+sessionID+" to reach its record's hold", reached)
	if held.BindID != first.bindID {
		t.Fatalf("the held start names bind %s, want the first bind %s", held.BindID, first.bindID)
	}
	awaitCounts(t, rig.met, outcomeCounts{moveSeries(moveBinding): 1})
	if starts := relayRecordsIn(lines.String(), relayEventStart, nil); len(starts) != 0 {
		t.Fatalf("a held start wrote %v", starts)
	}
	rig.relays.setOwned(endlessTerm())
	if binds := relayRecordsIn(lines.String(), relayEventBind, nil); len(binds) != 1 {
		t.Fatalf("an unchanged ownership notice wrote bind records: %v", binds)
	}

	rig.relays.clearOwned(nil)
	const independentSession = "ses_log_gain_start_independent"
	standIn := startSessionStandIn(t, rig.url, independentSession, answerDone)
	rig.register(t, independentSession)
	holder.acquire().bound("own-deliver-subject")
	second := holder.evidence()
	rig.relays.setOwned(endlessTerm())
	independent := awaitRelayRecords(t, lines, relayEventStart, map[string]any{"session_id": independentSession}, 1)[0]
	if independent["bind_id"] != second.bindID || independent["move_counted"] != false ||
		independent["move_kind"] != relayMoveNone || independent["cause"] != string(relayStartBinding) {
		t.Fatalf("the independent start %v, want bind %s, cause binding, and no move", independent, second.bindID)
	}
	marker, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(independentSession))
	requireFrames(t, standIn.receive(t, 1), marker)
	if starts := relayRecordsIn(lines.String(), relayEventStart, map[string]any{"session_id": sessionID}); len(starts) != 0 {
		t.Fatalf("the original session wrote relay starts %v before the stopped run was released", starts)
	}
	requireCounts(t, rig.met, outcomeCounts{moveSeries(moveBinding): 1})

	close(release)
	old := awaitRelayRecords(t, lines, relayEventStart, map[string]any{"relay_id": held.RelayID}, 1)[0]
	if old["bind_id"] != first.bindID || old["run_id"] != held.RunID || old["move_counted"] != true || old["cause"] != string(relayStartBinding) ||
		!recordTime(t, old, "consumer_created").Equal(info.Created) || recordNumber(t, old, "consumer_delivered") != info.Delivered.Consumer {
		t.Fatalf("the held start %v, want bind %s, run %s, the consumer's creation %s and %d deliveries, and its counted move", old, first.bindID, held.RunID, info.Created, info.Delivered.Consumer)
	}
	if old["move_kind"] != moveBinding {
		t.Fatalf("the held start %v names move kind %v, want the binding move its judgment counted under the first bind, which the second bind changes nothing of", old, old["move_kind"])
	}
	end := awaitRelayRecords(t, lines, relayEventEnd, map[string]any{"relay_id": held.RelayID}, 1)[0]
	if end["cause"] != "binding_lost" || recordNumber(t, end, "open_receipts") != 0 {
		t.Fatalf("the held relay's end %v, want binding_lost and no open receipt", end)
	}
	starts := awaitRelayRecords(t, lines, relayEventStart, map[string]any{"session_id": sessionID}, 2)
	if len(starts) != 2 || starts[0]["relay_id"] != held.RelayID {
		t.Fatalf("the original session wrote starts %v, want the held relay %s followed by its replacement", starts, held.RelayID)
	}
	next := starts[1]
	if next["bind_id"] != second.bindID || next["relay_id"] == held.RelayID || next["run_id"] == held.RunID ||
		next["move_counted"] != false || next["move_kind"] != relayMoveNone || next["cause"] != string(relayStartBinding) {
		t.Fatalf("the second gain's start %v, want bind %s, a new relay and run, and no move", next, second.bindID)
	}
	requireCounts(t, rig.met, outcomeCounts{moveSeries(moveBinding): 1})
	binds := relayRecordsIn(lines.String(), relayEventBind, nil)
	if len(binds) != 2 || binds[0]["bind_id"] != first.bindID || binds[1]["bind_id"] != second.bindID || binds[0]["branch"] != bindBranchNone || binds[1]["branch"] != bindBranchSame {
		t.Fatalf("bind records %v, want the first bind's (none) and the second's (same)", binds)
	}
}

// With the setting off the writer is nil, and a relay's whole life, a bind among it, writes no
// relay log record to any log: neither the writer's nor the listener's. The life holds a pause
// that forgets a frame, its probe's resend, the session's received to the probe, whose rewind
// forgets the probe and has both messages put back in a new pass, a run replaced by a new epoch,
// and the relay's end.
func TestNoRelayRecordIsWrittenWhenTheSettingIsOff(t *testing.T) {
	t.Parallel()
	off := &cmdtest.LockedBuffer{}
	log := newRelayLog(false, logging.NewWithWriter(relayLogMachine, off), metrics.NewProcessIdentity())
	if log != nil {
		t.Fatalf("the setting off made a writer: %+v", log)
	}
	rig := newOutcomeRig(t)
	rig.relays.setLog(log)
	if rig.relays.registrations != nil || rig.deps.consumers.registrationsUnderWay != nil {
		t.Fatal("disabled relay logging keeps start-cause registration tracking")
	}
	holder := rig.relays.bindings
	holder.log = log
	holder.started(serverNow(t, rig.harness.client))
	holder.acquire().bound("own-deliver-subject")
	rig.relays.setOwned(endlessTerm())
	const sessionID = "ses_log_off"
	standIn, open := rig.openReceipt(t, sessionID)
	view, _ := rig.relayOf(sessionID)
	unanswered, deadline := rig.pauseOn(t, standIn, sessionID)
	rig.fake.Set(deadline)
	probe := standIn.receive(t, 1)
	requireFrames(t, probe, unanswered.item)
	standIn.reply(probe[0], bus.RelayReplyReceived)
	requireFrames(t, standIn.receive(t, 2), open.item, unanswered.item)
	awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-2"))
	testwait.Until(t, "the relay of "+sessionID+" to be held by a new run", func() (string, bool) {
		now, _ := rig.relayOf(sessionID)
		return now.owner, now.owner != "" && now.owner != view.owner
	})
	rig.relays.clearOwned(nil)
	awaitCounts(t, rig.met, outcomeCounts{openReceiptsTotalMetric: 2})
	for name, logs := range map[string]string{"the writer's": off.String(), "the listener's": rig.harness.logs.String()} {
		if records := linesIn(logs, relayLogRecord, nil); len(records) != 0 {
			t.Fatalf("%s log holds relay log records with the setting off: %v", name, records)
		}
	}
}

// Empty takes retain no snapshot and allocate nothing. A completed window is consumed once;
// registrations still open are carried to the next window.
func TestRelayRegistrationWindowsKeepOnlyTheRegistrationsTheyNeed(t *testing.T) {
	// Not parallel: testing.AllocsPerRun measures process-wide allocations and changes GOMAXPROCS.
	var disabled *relayRegistrations
	disabled.begin("disabled")
	disabled.end("disabled")
	if got := disabled.take(); got != nil {
		t.Fatalf("disabled tracking answered %v, want no snapshot", got)
	}
	tracking := &relayRegistrations{}
	if allocations := testing.AllocsPerRun(10, func() { tracking.take() }); allocations != 0 {
		t.Fatalf("an empty registration take allocates %g times, want none", allocations)
	}
	tracking.begin("open")
	tracking.begin("finished")
	tracking.end("finished")
	first := tracking.take()
	if _, ok := first["open"]; !ok || len(first) != 2 {
		t.Fatalf("the first window is %v, want open and finished", first)
	}
	second := tracking.take()
	if _, ok := second["open"]; !ok || len(second) != 1 {
		t.Fatalf("the next window is %v, want open alone", second)
	}
	tracking.end("open")
	tracking.take()
	if allocations := testing.AllocsPerRun(10, func() { tracking.take() }); allocations != 0 {
		t.Fatalf("a settled registration take allocates %g times, want none", allocations)
	}
	tracking.begin("later")
	tracking.end("later")
	if got := tracking.take(); len(got) != 1 {
		t.Fatalf("a new window after an empty take is %v, want later alone", got)
	}
}
