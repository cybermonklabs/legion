package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const (
	windowBetweenListeners = "between-listeners"
	windowSessionEnd       = "session-end"
	windowTwoInOne         = "two-between-looks"
	windowTwoListeners     = "two-listeners"
	windowSameBinding      = "same-binding"
	windowFirstConsumer    = "first-consumer"
	windowUnknownBegin     = "unknown-begin"
	windowMadeBetweenReads = "made-between-reads"
)

const (
	restartWindowsBegin = "<!-- restart-count-windows:begin -->"
	restartWindowsEnd   = "<!-- restart-count-windows:end -->"
)

type restartRow struct {
	name   string
	window string
	only   consumernames.Mode
	play   func(t *testing.T, r *restartRig)
	want   []countedRestart
}

type countedRestart struct {
	reason  string
	from    restartStep
	raises  bool
	noRelay bool
}

type restartStep int

const (
	byStart restartStep = iota
	byRegistration
	byRepair
	byEarlierStart
	beforeRow
)

type restartRig struct {
	*landedCreateRig
	mode     consumernames.Mode
	counts   map[string]float64
	wrote    int
	boundary uint64
	relayID  string
	taken    bool
	read     map[restartStep]uint64
}

func newRestartRig(t *testing.T, mode consumernames.Mode) *restartRig {
	t.Helper()
	landed, _ := newLandedCreateRig(t, mode)
	r := &restartRig{landedCreateRig: landed, mode: mode, read: map[restartStep]uint64{}}
	r.starts(t)
	r.counts, r.wrote, r.read[beforeRow] = r.reasons(t), len(r.recreatedRecords()), r.read[byStart]
	view, _ := r.relayOf(landedCreateSession)
	r.boundary, r.relayID = view.boundary, view.id
	return r
}

func (r *restartRig) reads(t *testing.T, step restartStep) {
	t.Helper()
	_, r.read[step] = storeAs(t, r.relayRig, "ses_restart_reading", "reading-")
}

func (r *restartRig) restarted(t *testing.T, step restartStep) {
	t.Helper()
	r.read[step] = r.createRead(t, r.read[step])
}

func (r *restartRig) reasons(t *testing.T) map[string]float64 {
	t.Helper()
	return seriesOf(t, chainMetrics(r.met)(t), consumerRestartsMetric)
}

func (r *restartRig) since(t *testing.T) map[string]float64 {
	t.Helper()
	since := map[string]float64{}
	for labels, count := range r.reasons(t) {
		if counted := count - r.counts[labels]; counted != 0 {
			since[strings.TrimSuffix(strings.TrimPrefix(labels, `reason="`), `"`)] = counted
		}
	}
	return since
}

func (r *restartRig) recreatedRecords() []map[string]any {
	return relayRecordsIn(r.lines.String(), relayEventConsumerRecreated, map[string]any{"session_id": landedCreateSession})
}

func (r *restartRig) requireRaised(t *testing.T, before int) {
	t.Helper()
	wrote := relayRecordsIn(r.lines.String(), relayEventBoundaryRaised, map[string]any{"session_id": landedCreateSession})[before:]
	want := float64(r.read[byStart])
	if len(wrote) != 1 || wrote[0]["relay_id"] != r.relayID || wrote[0]["run_id"] != r.run.id || wrote[0]["last_seq"] != want || wrote[0]["boundary"] != want {
		t.Errorf("the start that had a message put back wrote the raises %v, want one of relay %s and run %s with last_seq and boundary %v", wrote, r.relayID, r.run.id, want)
	}
}

func (r *restartRig) raises() int {
	return len(relayRecordsIn(r.lines.String(), relayEventBoundaryRaised, map[string]any{"session_id": landedCreateSession}))
}

func (r *restartRig) createsAfterFloor(t *testing.T, gone *jetstream.ConsumerInfo, first uint64) {
	t.Helper()
	next := gone.AckFloor.Stream + 1
	r.reads(t, byStart)
	again := r.restart(t)
	if again.pull == nil || !again.start.Created || again.start.StartSeq != next {
		t.Fatalf("the start after the consumer was gone = %+v, want the consumer created at once at %d, after the floor of the one that is gone", again, next)
	}
	if msg, err := again.pull.Next(testwait.Context(t)); err != nil || msg.StreamSeq != first || msg.Ack() != nil {
		t.Fatalf("the created consumer first handed over message %d, %v; want %d, the first that the session had not acknowledged", msg.StreamSeq, err, first)
	}
	r.takes(t, again.pull)
}

func (r *restartRig) follows(t *testing.T, topic string) {
	t.Helper()
	if _, err := r.harness.registry.Upsert(store.Interest{SessionID: landedCreateSession}, []string{topic}); err != nil {
		t.Fatalf("store another topic for the session: %v", err)
	}
}

func (r *restartRig) madeAgainElsewhere(t *testing.T, later uint64) time.Time {
	t.Helper()
	before := r.info(t)
	r.vanishes(t)
	return r.makesElsewhere(t, before, later)
}

func (r *restartRig) makesElsewhere(t *testing.T, before *jetstream.ConsumerInfo, later uint64) time.Time {
	t.Helper()
	from := before.Config.OptStartSeq + later
	if start, err := r.otherProcess(t, r.mode).Ensure(testwait.Context(t), landedCreateSession, before.Config.FilterSubjects, from); err != nil || !start.Created || start.StartSeq != from {
		t.Fatalf("the plant did not take: the other process's create = %+v, %v, want one from %d", start, err, from)
	}
	return r.info(t).Created
}

func (r *restartRig) requireCounted(t *testing.T, what string, want []countedRestart, readings []uint64) {
	t.Helper()
	counts := map[string]float64{}
	for _, restart := range want {
		counts[restart.reason]++
	}
	if got := r.since(t); !maps.Equal(got, counts) {
		t.Errorf("%s: %s counted %v, want %v", what, consumerRestartsMetric, got, counts)
	}
	wrote := r.recreatedRecords()[r.wrote:]
	if len(wrote) != len(want) {
		t.Errorf("%s: the relay log holds %d new consumer_recreated records, want %d, one for each count: %v", what, len(wrote), len(want), wrote)
		return
	}
	for i, got := range wrote {
		relay, run, boundary := r.relayID, r.run.id, r.boundary
		if r.taken {
			boundary = r.read[byStart]
		}
		switch {
		case want[i].raises:
			boundary = readings[i]
		case want[i].noRelay:
			relay, run, boundary = "", "", 0
		}
		if got["relay_id"] != relay || got["run_id"] != run || got["last_seq"] != float64(readings[i]) || got["boundary"] != float64(boundary) {
			t.Errorf("%s: record %d says relay %v, run %v, last_seq %v and boundary %v, want %s, %s, %d and %d", what, i+1,
				got["relay_id"], got["run_id"], got["last_seq"], got["boundary"], relay, run, readings[i], boundary)
		}
	}
}

func (r *restartRig) readings(want []countedRestart) []uint64 {
	readings := make([]uint64, len(want))
	for i, restart := range want {
		readings[i] = r.read[restart.from]
	}
	return readings
}

func (r *restartRig) starts(t *testing.T) landedRestart {
	t.Helper()
	r.reads(t, byStart)
	next := r.restart(t)
	if next.pull == nil {
		next = r.restart(t)
	}
	if next.pull == nil {
		t.Fatalf("the relay's start = %+v, want a pull", next)
	}
	r.restarted(t, byStart)
	r.takes(t, next.pull)
	return next
}

func (r *restartRig) takes(t *testing.T, pull *bus.SessionPull) {
	t.Helper()
	taking, stop := context.WithCancel(testwait.Context(t))
	defer stop()
	ended := make(chan error, 1)
	go func() {
		for {
			msg, err := pull.Next(taking)
			if err == nil {
				err = msg.Ack()
			}
			if err != nil {
				ended <- err
				return
			}
		}
	}()
	testwait.Until(t, "the relay to have each message acknowledged", func() (string, bool) {
		select {
		case err := <-ended:
			t.Fatalf("acknowledge a message of the start: %v", err)
		default:
		}
		info := r.info(t)
		return fmt.Sprintf("%d pending, %d awaiting", info.NumPending, info.NumAckPending), info.NumPending == 0 && info.NumAckPending == 0
	})
	stop()
	testwait.Receive(t, "the start's messages to be taken no longer", ended)
	pull.Stop()
	testwait.Until(t, "the start's pull request to end", func() (int, bool) { waiting := r.info(t).NumWaiting; return waiting, waiting == 0 })
}

func (r *restartRig) holdsMessage(t *testing.T) {
	t.Helper()
	r.leavesMessage(t)
	r.leavesRequest(t)
}

func (r *restartRig) leavesMessage(t *testing.T) uint64 {
	t.Helper()
	_, held := storeAs(t, r.relayRig, landedCreateSession, "held-")
	pull := r.pullNow(t)
	for taken := uint64(0); taken != held; {
		msg, err := pull.Next(testwait.Context(t))
		if err != nil {
			t.Fatalf("take the messages up to %d with no answer: %v", held, err)
		}
		taken = msg.StreamSeq
	}
	pull.Stop()
	testwait.Until(t, "the consumer to hold a message with no answer and no pull request", func() (string, bool) {
		info := r.info(t)
		return fmt.Sprintf("%d messages, %d requests", info.NumAckPending, info.NumWaiting), info.NumAckPending > 0 && info.NumWaiting == 0
	})
	return held
}

func (r *restartRig) registers(t *testing.T) {
	t.Helper()
	r.reads(t, byRegistration)
	r.subscribe(t, consumerRegistration(landedCreateSession, "epoch-1"))
}

func (r *restartRig) replacedElsewhere(t *testing.T) {
	t.Helper()
	r.holdsMessage(t)
	r.replaceElsewhere(t, r.mode)
}

func (r *restartRig) vanishes(t *testing.T) {
	t.Helper()
	if err := r.harness.client.JS().DeleteConsumer(bus.Stream, r.info(t).Name); err != nil {
		t.Fatalf("delete the session's consumer: %v", err)
	}
}

func (r *restartRig) findsNone(t *testing.T) {
	t.Helper()
	if found := r.restart(t); found.pull != nil || found.outcome != relayMissing {
		t.Fatalf("the plant did not take: the relay's start on no consumer = %+v, want it to look again", found)
	}
}

func (r *restartRig) takesOver() {
	r.relays.runExited(r.run, relayCancelNotOurs)
	r.relays.looks.forget(landedCreateSession)
	r.relays.looks.mu.Lock()
	delete(r.relays.looks.latest, landedCreateSession)
	r.relays.looks.mu.Unlock()
	r.run = &relayRun{id: r.run.id, sessionID: landedCreateSession, done: make(chan struct{}), resume: make(chan uint64, 1), gain: &bindEvidence{}}
	r.relays.relayFor(landedCreateSession, nil, r.run, relayStartRegistration)
	r.relayID, r.taken = r.run.relay.id, true
}

func (r *restartRig) nextRun(t *testing.T, sameRelay bool) *relayRun {
	t.Helper()
	next := &relayRun{id: "run-next", sessionID: landedCreateSession, done: make(chan struct{}), resume: make(chan uint64, 1), gain: &bindEvidence{heldBefore: true}}
	if _, joined := r.relays.relayFor(landedCreateSession, r.run, next, relayStartRegistration); joined != sameRelay {
		t.Fatalf("the plant did not take: the next run joined the relay: %t, want %t", joined, sameRelay)
	}
	return next
}

func requestUnsent(t *testing.T, r *restartRig) error {
	t.Helper()
	proxy := testnats.StartProxy(t, r.url)
	consumers, err := bus.ConnectSessionConsumers([]string{proxy.URL()}, 0, nil, bus.WithReplicas(1), bus.WithConsumerNames(consumernames.ModeFixed))
	if err != nil {
		t.Fatalf("connect through the proxy: %v", err)
	}
	t.Cleanup(consumers.Close)
	proxy.Cut()
	unsent := testwait.Until(t, "a request that was not sent", func() (error, bool) {
		_, err := consumers.Info(bus.WithLockHeld(testwait.Context(t)), landedCreateSession)
		return err, bus.RequestUnsent(err)
	})
	proxy.Restore()
	if !bus.Reconnected(testwait.Context(t), unsent) {
		t.Fatalf("the plant did not take: the client did not connect again after %v", unsent)
	}
	return unsent
}

func requestPastItsWindow(t *testing.T, r *restartRig) error {
	t.Helper()
	ctx, cancel := context.WithDeadline(testwait.Context(t), time.Now().Add(-time.Second))
	defer cancel()
	_, err := r.deps.consumers.consumers.Info(ctx, landedCreateSession)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the plant did not take: a request past its window = %v", err)
	}
	return err
}

func (r *restartRig) losesTheSessionBucket(t *testing.T) {
	t.Helper()
	js := r.harness.client.JS()
	info, err := js.StreamInfo("KV_" + bus.SessionBucket)
	if err != nil {
		t.Fatalf("read the session bucket's stream: %v", err)
	}
	if err := js.DeleteKeyValue(bus.SessionBucket); err != nil {
		t.Fatalf("delete the session bucket: %v", err)
	}
	testnats.RecreateKeyValue(t, js, &natsgo.KeyValueConfig{
		Bucket: bus.SessionBucket, TTL: info.Config.MaxAge, History: uint8(info.Config.MaxMsgsPerSubject), Replicas: 1, Storage: natsgo.FileStorage,
	})
	r.awaitEnded(t)
}

func (r *restartRig) recordNow(t *testing.T) session.SessionEntry {
	t.Helper()
	entry, err := r.harness.sessions.Get(landedCreateSession)
	if err != nil {
		t.Fatalf("read the session's record: %v", err)
	}
	return entry
}

func (r *restartRig) ends(t *testing.T) {
	t.Helper()
	if err := r.harness.sessions.Delete(testwait.Context(t), landedCreateSession); err != nil {
		t.Fatalf("delete the session's record: %v", err)
	}
}

func (r *restartRig) awaitEnded(t *testing.T) {
	t.Helper()
	testwait.Until(t, "the listener to mark the session ended", func() (ended time.Time, marked bool) {
		r.relays.looks.mu.Lock()
		defer r.relays.looks.mu.Unlock()
		if seen := r.relays.looks.seen[landedCreateSession]; seen != nil {
			ended = seen.ended
		}
		return ended, !ended.IsZero()
	})
}

func (r *restartRig) deletes(t *testing.T) {
	t.Helper()
	if done := r.deps.consumers.tryDelete(testwait.Context(t), r.deps, landedCreateSession, nil, nil); done != consumerDeleted {
		t.Fatalf("the delete ended %v, want the consumer deleted", done)
	}
}

func (r *restartRig) returnsElsewhere(t *testing.T, entry session.SessionEntry) {
	t.Helper()
	if err := r.harness.sessions.Put(landedCreateSession, entry); err != nil {
		t.Fatalf("register the session through another process of the machine: %v", err)
	}
}

func (r *restartRig) sweeps(t *testing.T, sweep *sessionConsumerSweep) {
	t.Helper()
	r.awaitEnded(t)
	r.vanishes(t)
	interval := time.Minute
	ctx, cancel := context.WithCancel(context.Background())
	done := startSessionConsumerSweep(ctx, r.fake, r.deps.consumers, r.deps, sweep, interval, 0)
	pruned := startEndedSessionPrune(ctx, r.fake, r.deps.consumers, interval, 0)
	defer func() {
		cancel()
		testwait.Receive(t, "the sweep's timer to stop", done)
		testwait.Receive(t, "the prune's timer to stop", pruned)
	}()
	r.passes(t, interval, 2, 2)
	if !r.relays.looks.remembers(landedCreateSession) {
		t.Fatal("the listener forgot the session before the second retry of its delete")
	}
	r.passes(t, interval, 2, 1)
}

func (r *restartRig) passes(t *testing.T, interval time.Duration, timers, n int) {
	t.Helper()
	at := r.fake.Now().Truncate(interval)
	for range n {
		at = at.Add(interval)
		r.fake.AwaitArmedCountAt(t, "the timers' next pass", at, timers)
		r.fake.Set(at)
	}
	r.fake.AwaitArmedCountAt(t, "the timers to wait again once their last pass returned", at.Add(interval), timers)
}

func (r *restartRig) endsAndReturnsUnderItsDelete(t *testing.T, beforeRepair func()) {
	t.Helper()
	entry := r.recordNow(t)
	r.ends(t)
	r.awaitEnded(t)
	r.deps.consumers.beforeDeleteRepair = func(sessionID string) {
		if sessionID != landedCreateSession {
			return
		}
		r.deps.consumers.beforeDeleteRepair = nil
		beforeRepair()
		r.returnsElsewhere(t, entry)
		r.reads(t, byRepair)
	}
}

func (r *restartRig) pruneLate() { r.relays.looks.prune(r.fake.Now().Add(24 * time.Hour)) }

func (r *restartRig) forgetsTheEnded(t *testing.T) {
	t.Helper()
	r.awaitEnded(t)
	r.pruneLate()
	if r.relays.looks.remembers(landedCreateSession) {
		t.Fatal("the plant did not take: the listener still remembers the ended session")
	}
}

func (r *restartRig) losesTheLease(t *testing.T) {
	t.Helper()
	r.relays.clearOwned(nil)
	r.relays.looks.relaysBy(r.relays.wantedInOrder)
	if ours, why, _ := r.relays.wantedInOrder(landedCreateSession); ours || why != relayCancelTermEnded {
		t.Fatalf("the plant did not take: the listener relays the session %t, %v, want the term ended", ours, why)
	}
}

func (r *restartRig) prunesAlone(t *testing.T) {
	t.Helper()
	r.awaitEnded(t)
	owes := len(r.recreatedRecords())
	interval := time.Minute
	ctx, cancel := context.WithCancel(context.Background())
	done := startEndedSessionPrune(ctx, r.fake, r.deps.consumers, interval, 0)
	defer func() {
		cancel()
		testwait.Receive(t, "the prune's timer to stop", done)
	}()
	r.passes(t, interval, 1, 1)
	if !r.relays.looks.remembers(landedCreateSession) || len(r.recreatedRecords()) != owes {
		t.Fatal("UNKNOWN: the listener forgot the ended session, or wrote its record, before the prune was due")
	}
	r.passes(t, interval, 1, 2)
	if got := len(r.recreatedRecords()) - owes; got != 1 {
		t.Errorf("the prune wrote %d consumer_recreated records two to three intervals after the session's end, want the one it owed", got)
	}
}

func (r *restartRig) filtersOn(t *testing.T, filters []string) {
	t.Helper()
	before := r.info(t)
	config := before.Config
	config.FilterSubjects = filters
	js, err := jetstream.New(r.admin, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.UpdateConsumer(testwait.Context(t), bus.Stream, config); err != nil {
		t.Fatalf("give the consumer the filter %v: %v", filters, err)
	}
	if after := r.info(t); slices.Equal(after.Config.FilterSubjects, before.Config.FilterSubjects) || !after.Created.Equal(before.Created) || after.NumAckPending != 0 {
		t.Fatalf("the plant did not take: the consumer = %+v, want the same one with another filter and nothing awaiting", after)
	}
}

// A consumer that a relay's look finds missing is one loss, also where a registration makes it again
// before the relay decides to look again. Control: a relay that counts the find once more there fails.
func TestALossThatEndsBeforeTheRelayLooksAgainCountsOnce(t *testing.T) {
	t.Parallel()
	for _, mode := range []consumernames.Mode{consumernames.ModeFixed, consumernames.ModeFresh} {
		t.Run(fmt.Sprintf("names %s", mode), func(t *testing.T) {
			t.Parallel()
			r := newRestartRig(t, mode)
			missing := seriesValue(t, r.met, consumerMissingMetric)
			r.vanishes(t)
			ctx := testwait.Context(t)
			lost := fmt.Errorf("%w: session %s", bus.ErrSessionConsumerNotFound, landedCreateSession)
			newLoss := r.relays.looked(ctx, r.run, bus.SessionConsumerStart{}, lost)
			r.registers(t)
			if _, pull, outcome := r.relays.restartFailed(ctx, r.run, lost, newLoss); pull != nil || outcome != relayMissing {
				t.Fatalf("UNKNOWN: the relay that found no consumer ended its restart %v, want it to look again", outcome)
			}
			requireCounts(t, r.met, outcomeCounts{consumerMissingMetric: missing + 1, sessionsWithoutConsumerMetric: 0})
		})
	}
}

func docsRestartWindows(t *testing.T) []string {
	t.Helper()
	raw, err := os.ReadFile(architectureDoc)
	if err != nil {
		t.Fatalf("read %s: %v", architectureDoc, err)
	}
	_, rest, begun := strings.Cut(string(raw), restartWindowsBegin)
	list, _, ended := strings.Cut(rest, restartWindowsEnd)
	if !begun || !ended {
		t.Fatalf("%s holds no list between %s and %s", architectureDoc, restartWindowsBegin, restartWindowsEnd)
	}
	var windows []string
	for line := range strings.Lines(list) {
		if item, isItem := strings.CutPrefix(line, "- `"); isItem {
			name, _, _ := strings.Cut(item, "`")
			windows = append(windows, name)
		}
	}
	return windows
}

func TestABatchOfRepeatedDeletesForgetsNoSessionThatWaitsForItsTurn(t *testing.T) {
	t.Parallel()
	r := newRestartRig(t, consumernames.ModeFixed)
	const second = "ses_second_of_the_batch"
	r.register(t, second)
	r.ends(t)
	if err := r.harness.sessions.Delete(testwait.Context(t), second); err != nil {
		t.Fatalf("delete the second session's record: %v", err)
	}
	looks := &r.relays.looks
	for _, sessionID := range []string{landedCreateSession, second} {
		testwait.Eventually(t, "the listener to mark "+sessionID+" ended", func() bool {
			looks.mu.Lock()
			defer looks.mu.Unlock()
			seen := looks.seen[sessionID]
			return seen != nil && !seen.ended.IsZero()
		})
		r.deps.consumers.failed.keep(sessionID)
	}
	var turns []string
	r.deps.consumers.beforeConsumerDelete = func(sessionID string) {
		if turns = append(turns, sessionID); !looks.remembers(sessionID) {
			t.Errorf("the listener forgot %s while it waited for its turn, %d of its batch", sessionID, len(turns))
		}
		r.pruneLate()
	}
	r.deps.consumers.retryFailedDeletes(testwait.Context(t), r.deps, nil)
	if slices.Sort(turns); !slices.Equal(turns, []string{landedCreateSession, second}) {
		t.Fatalf("the batch deleted %v, want both sessions", turns)
	}
	r.pruneLate()
	for _, sessionID := range turns {
		if looks.remembers(sessionID) {
			t.Errorf("the listener still remembers %s after its delete and a prune", sessionID)
		}
	}
}

func TestTheListenersStopWritesTheRecordOfACountThatNoRelayOwes(t *testing.T) {
	t.Parallel()
	for _, mode := range []consumernames.Mode{consumernames.ModeFixed, consumernames.ModeFresh} {
		t.Run(fmt.Sprintf("names %s", mode), func(t *testing.T) {
			t.Parallel()
			r := newRestartRig(t, mode)
			r.relays.runExited(r.run, relayCancelTermEnded)
			r.replacedElsewhere(t)
			r.registers(t)
			want := []countedRestart{{reason: metrics.Other, from: byRegistration}}
			if wrote := r.recreatedRecords()[r.wrote:]; len(wrote) != 0 {
				t.Fatalf("the plant did not take: the relay log holds %v before the listener's stop", wrote)
			}
			r.relays.stop(testwait.Context(t))
			r.deps.consumers.drain(testwait.Context(t))
			r.read[byRegistration] = r.read[beforeRow]
			r.requireCounted(t, "after the listener's stop", want, r.readings(want))
		})
	}
}
