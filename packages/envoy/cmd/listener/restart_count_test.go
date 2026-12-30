package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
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

func (r *restartRig) startsWhile(t *testing.T, second bool, does func()) {
	t.Helper()
	consumers, did := r.deps.consumers.consumers, false
	once := sync.OnceFunc(func() { does(); did = true })
	if second {
		consumers.SetRequeueHold(func(context.Context) error { once(); return nil })
		defer consumers.SetRequeueHold(nil)
	} else {
		consumers.SetRequeueFault(func() bool { once(); return false })
		defer consumers.SetRequeueFault(nil)
	}
	r.leavesMessage(t)
	r.starts(t)
	if !did {
		t.Fatal("the plant did not take: the restart came to no update of its consumer")
	}
}

func (r *restartRig) goneThenCut(t *testing.T) (gone *jetstream.ConsumerInfo, held uint64) {
	t.Helper()
	held = r.leavesMessage(t)
	consumers := r.deps.consumers.consumers
	gone = r.info(t)
	consumers.SetRequeueFault(func() bool { r.vanishes(t); return false })
	consumers.SetRequeueHold(func(context.Context) error { r.hold.Cut(); return nil })
	failed := r.restart(t)
	consumers.SetRequeueFault(nil)
	consumers.SetRequeueHold(nil)
	r.hold.Restore()
	if failed.pull != nil || failed.outcome != relayReconnected || !bus.Reconnected(testwait.Context(t), r.run.connLost) {
		t.Fatalf("the plant did not take: the restart that lost its connection between its two updates = %+v, %v", failed, r.run.connLost)
	}
	return gone, held
}

func (r *restartRig) goneAtItsDelete(t *testing.T) *jetstream.ConsumerInfo {
	t.Helper()
	r.follows(t, heldAdded)
	r.starts(t)
	gone, consumers := r.info(t), r.deps.consumers.consumers
	if _, err := r.harness.registry.Remove(testwait.Context(t), landedCreateSession, []string{heldAdded}, store.RoleReleaseAuthority{}, nil); err != nil {
		t.Fatalf("drop the added topic: %v", err)
	}
	consumers.SetUpdateFault(func(string) error {
		consumers.SetUpdateFault(nil)
		r.vanishes(t)
		consumers.SetDeleteSendFault(func(string) error { return bus.ErrRequestLostWithConnection })
		return nil
	})
	if failed := r.restart(t); failed.pull != nil || !failed.start.CreatedAt.IsZero() {
		t.Fatalf("the plant did not take: the restart that lost its connection = %+v", failed)
	}
	consumers.SetDeleteSendFault(nil)
	return gone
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

func (r *restartRig) startsAtFilterUpdate(t *testing.T, does func()) {
	t.Helper()
	consumers, did := r.deps.consumers.consumers, false
	consumers.SetUpdateFault(func(string) error {
		consumers.SetUpdateFault(nil)
		does()
		did = true
		return nil
	})
	r.starts(t)
	if !did {
		t.Fatal("the plant did not take: the restart did not update its consumer's filter")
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
	if _, err := pull.Next(testwait.Context(t)); err != nil {
		t.Fatalf("take a message with no answer: %v", err)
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

func (r *restartRig) stopsElsewhere(t *testing.T, landed bool) (before *jetstream.ConsumerInfo) {
	t.Helper()
	r.holdsMessage(t)
	before = r.info(t)
	other := r.otherProcess(t, r.mode)
	if landed {
		r.createThrough(t, other, before.Config, before.AckFloor.Stream+1, before.Config.FilterSubjects, answerLost)
		other.SetInfoFault(func(name string) error {
			if name == before.Name {
				return nil
			}
			return errors.New("the created consumer was not read")
		})
	} else {
		other.SetCreateFault(func(string) error { return errors.New("the create was not sent") })
	}
	if start, err := other.RestartAtFloor(testwait.Context(t), landedCreateSession, before.Config.FilterSubjects); err == nil {
		t.Fatalf("the plant did not take: the other process finished its replacement: %+v", start)
	}
	return before
}

func (r *restartRig) vanishes(t *testing.T) {
	t.Helper()
	if err := r.harness.client.JS().DeleteConsumer(bus.Stream, r.info(t).Name); err != nil {
		t.Fatalf("delete the session's consumer: %v", err)
	}
}

func (r *restartRig) registrationFails(t *testing.T) {
	t.Helper()
	consumers := r.deps.consumers.consumers
	consumers.SetCreateFault(func(string) error { return errCreateRefused })
	consumers.SetUpdateFault(func(string) error { return errCreateRefused })
	defer consumers.SetCreateFault(nil)
	defer consumers.SetUpdateFault(nil)
	if code := serveReconnectRoute(t, r.sessionConsumerRig, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(landedCreateSession, "epoch-1", heldAdded)).Code; code == http.StatusOK {
		t.Fatal("the plant did not take: the registration that could not write the consumer was answered 200")
	}
}

func (r *restartRig) findsNone(t *testing.T) {
	t.Helper()
	if found := r.restart(t); found.pull != nil || found.outcome != relayMissing {
		t.Fatalf("the plant did not take: the relay's start on no consumer = %+v, want it to look again", found)
	}
}

func (r *restartRig) failsAtItsCreate(t *testing.T) {
	t.Helper()
	consumers, refused := r.deps.consumers.consumers, 0
	consumers.SetCreateFault(func(string) error { refused++; return errCreateRefused })
	defer consumers.SetCreateFault(nil)
	if failed := r.restart(t); failed.pull != nil || !failed.start.CreatedAt.IsZero() || refused == 0 {
		t.Fatalf("the plant did not take: the relay's start = %+v after %d refused creates, want it to fail at one", failed, refused)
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

func (r *restartRig) losesNextAnswer(t *testing.T, start uint64, before func()) {
	t.Helper()
	config := r.info(t).Config
	r.createThen(t, config, start, config.FilterSubjects, func() error {
		before()
		return answerLost()
	})
}

func (r *restartRig) endsDuringARestart(t *testing.T, told bool) {
	t.Helper()
	r.holdsMessage(t)
	before := r.info(t)
	r.run = r.nextRun(t, true)
	r.reads(t, byStart)
	ctx, cancel := context.WithCancelCause(testwait.Context(t))
	defer cancel(nil)
	consumers := r.deps.consumers.consumers
	r.losesNextAnswer(t, before.AckFloor.Stream+1, func() {
		consumers.SetInfoFault(func(name string) error {
			if r.mode == consumernames.ModeFresh && name == before.Name {
				return nil
			}
			return errors.New("the created consumer was not read")
		})
		r.ends(t)
		if told {
			cancel(relayCancelSessionGone)
		}
	})
	if _, pull, _ := r.relays.restart(ctx, r.run); pull != nil {
		t.Fatal("the plant did not take: the restart of an ended session opened a pull")
	}
	r.restarted(t, byStart)
	consumers.SetInfoFault(nil)
	r.relays.runExited(r.run, relayCancelSessionGone)
	r.deletes(t)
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
	if done := r.deps.consumers.tryDelete(testwait.Context(t), r.deps, landedCreateSession, nil); done != consumerDeleted {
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

func (r *restartRig) deleteReadsNothing(t *testing.T) {
	t.Helper()
	consumers := r.deps.consumers.consumers
	consumers.SetInfoFault(func(string) error { return errors.New("the consumer was not read") })
	defer consumers.SetInfoFault(nil)
	if done := r.deps.consumers.tryDelete(testwait.Context(t), r.deps, landedCreateSession, nil); done != consumerFailed {
		t.Fatalf("the plant did not take: the delete whose read of the consumer failed ended %v", done)
	}
}

func (r *restartRig) losesTheLease(t *testing.T) {
	t.Helper()
	r.relays.setOwned(false)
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

func restartRows() []restartRow {
	const redeliver, lost, repair, other = consumerRestartRedeliver, consumerRestartLost, consumerRestartRepair, metrics.Other
	return []restartRow{
		{name: "the relay starts again and keeps the consumer", play: func(t *testing.T, r *restartRig) { r.starts(t); r.starts(t) }},
		{name: "the relay's restart replaces the consumer", want: []countedRestart{{reason: redeliver, raises: true}}, play: func(t *testing.T, r *restartRig) { r.holdsMessage(t); r.starts(t) }},
		{name: "the relay's first start replaces the consumer it reads", want: []countedRestart{{reason: redeliver, raises: true}}, play: func(t *testing.T, r *restartRig) {
			r.takesOver()
			r.holdsMessage(t)
			r.starts(t)
		}},
		{name: "the relay's first start on the gain's list gives the consumer the filter of a new release", play: func(t *testing.T, r *restartRig) {
			listed := r.info(t)
			filters := listed.Config.FilterSubjects
			r.takesOver()
			r.filtersOn(t, contracts.TopicForms(r.agent))
			r.lists(r.info(t))
			r.starts(t)
			if got := r.info(t); !got.Created.Equal(listed.Created) || !slices.Equal(got.Config.FilterSubjects, filters) {
				t.Errorf("the relay's start left the consumer created at %s on %v, want the one created at %s on %v", got.Created, got.Config.FilterSubjects, listed.Created, filters)
			}
		}},
		{name: "a registration makes the consumer that vanished", want: []countedRestart{{reason: lost, from: byRegistration}}, play: func(t *testing.T, r *restartRig) { r.vanishes(t); r.registers(t) }},
		{name: "the relay finds none, and a registration makes one", want: []countedRestart{{reason: lost, from: byRegistration}}, play: func(t *testing.T, r *restartRig) { r.vanishes(t); r.findsNone(t); r.registers(t) }},
		{name: "the relay takes the session over, finds none and fails, and makes the consumer later", only: consumernames.ModeFresh, want: []countedRestart{{reason: lost, raises: true}}, play: func(t *testing.T, r *restartRig) {
			before := r.info(t)
			r.vanishes(t)
			other := r.otherProcess(t, r.mode)
			other.SetCreateFault(func(string) error { return errors.New("the create was not sent") })
			if start, err := other.Ensure(testwait.Context(t), landedCreateSession, before.Config.FilterSubjects, 0); err == nil {
				t.Fatalf("the plant did not take: the other process's create = %+v", start)
			}
			r.takesOver()
			r.failsAtItsCreate(t)
			r.starts(t)
		}},
		{name: "the relay takes the session over with its restart's start kept, fails, and makes the consumer later", only: consumernames.ModeFixed, want: []countedRestart{{reason: lost, raises: true}}, play: func(t *testing.T, r *restartRig) {
			r.holdsMessage(t)
			r.failsAtItsCreate(t)
			r.takesOver()
			r.failsAtItsCreate(t)
			r.starts(t)
		}},
		{name: "the relay's replacement is refused twice, and made by its third pass", want: []countedRestart{{reason: redeliver, raises: true}}, play: func(t *testing.T, r *restartRig) {
			r.holdsMessage(t)
			r.failsAtItsCreate(t)
			r.failsAtItsCreate(t)
			r.starts(t)
		}},
		{name: "the relay's first look finds none, and a registration makes one", want: []countedRestart{{reason: lost, from: byRegistration}}, play: func(t *testing.T, r *restartRig) {
			r.takesOver()
			r.vanishes(t)
			r.findsNone(t)
			r.registers(t)
		}},
		{name: "a registration makes the consumer that vanished, and its create gets no answer", want: []countedRestart{{reason: lost, from: byRegistration}}, play: func(t *testing.T, r *restartRig) {
			r.losesNextAnswer(t, 1, func() {})
			r.vanishes(t)
			r.registers(t)
		}},
		{name: "a repair makes the consumer that vanished, and its create gets no answer", want: []countedRestart{{reason: repair, from: byRepair}}, play: func(t *testing.T, r *restartRig) {
			r.losesNextAnswer(t, 1, func() {})
			r.vanishes(t)
			r.reads(t, byRepair)
			r.deps.consumers.repairRegistered(testwait.Context(t), r.deps, landedCreateSession, 0, repairAfterRegistration)
		}},
		{name: "the relay's restart gets no answer to its create, and a read outside the lock finds the consumer first", want: []countedRestart{{reason: redeliver, raises: true}}, play: func(t *testing.T, r *restartRig) {
			r.holdsMessage(t)
			r.losesNextAnswer(t, r.info(t).AckFloor.Stream+1, func() {
				r.info(t)
				storeAs(t, r.relayRig, landedCreateSession, "unsent-")
			})
			r.starts(t)
		}},
		{name: "the relay's restart gets no answer to its create, and that create lands before a later one is refused", only: consumernames.ModeFixed, want: []countedRestart{{reason: redeliver, from: byEarlierStart, raises: true}}, play: func(t *testing.T, r *restartRig) {
			r.holdsMessage(t)
			before := r.info(t)
			r.reads(t, byEarlierStart)
			consumers := r.deps.consumers.consumers
			consumers.SetCreateFault(func(string) error { consumers.SetCreateFault(nil); return answerLost() })
			if first := r.restart(t); first.pull != nil {
				t.Fatalf("the plant did not take: the restart whose create got no answer = %+v", first)
			}
			r.restarted(t, byEarlierStart)
			if _, err := r.harness.registry.Upsert(store.Interest{SessionID: landedCreateSession}, []string{heldAdded}); err != nil {
				t.Fatalf("store another topic for the session: %v", err)
			}
			r.reads(t, byStart)
			r.createThen(t, before.Config, before.AckFloor.Stream+1, before.Config.FilterSubjects, func() error { return nil })
			if second := r.restart(t); second.pull != nil {
				t.Fatalf("the plant did not take: the restart whose create was refused = %+v", second)
			}
		}},
		{name: "the relay's first look finds its own create after another process read that consumer", only: consumernames.ModeFresh, play: func(t *testing.T, r *restartRig) {
			before := r.stopsElsewhere(t, false)
			r.takesOver()
			r.createThen(t, before.Config, before.AckFloor.Stream+1, before.Config.FilterSubjects, func() error {
				r.info(t)
				storeAs(t, r.relayRig, landedCreateSession, "unsent-")
				return answerLost()
			})
			r.starts(t)
			if view, _ := r.relayOf(landedCreateSession); view.boundary != r.read[byStart] {
				t.Errorf("the relay's boundary is %d, want %d, read for the create", view.boundary, r.read[byStart])
			}
		}},
		{name: "a registration finds none and fails after the gain listed the consumer, and another process makes one", only: consumernames.ModeFixed, want: []countedRestart{{reason: lost}}, play: func(t *testing.T, r *restartRig) {
			listed := *r.info(t)
			listed.NumAckPending = 0
			r.lists(&listed)
			r.vanishes(t)
			r.registrationFails(t)
			r.findsNone(t)
			if start, err := r.otherProcess(t, r.mode).Ensure(testwait.Context(t), landedCreateSession, listed.Config.FilterSubjects, 0); err != nil || !start.Created {
				t.Fatalf("the plant did not take: the other process's create = %+v, %v", start, err)
			}
		}},
		{name: "a registration fails after the gain listed another process's consumer, and that process replaces it again", want: []countedRestart{{reason: other, from: byEarlierStart}, {reason: other}}, play: func(t *testing.T, r *restartRig) {
			r.replacedElsewhere(t)
			listed := *r.info(t)
			listed.NumAckPending = 0
			r.lists(&listed)
			r.registrationFails(t)
			r.starts(t)
			r.read[byEarlierStart] = r.read[byStart]
			r.replacedElsewhere(t)
			r.starts(t)
		}},
		{name: "the session ends during a restart whose create gets no answer, the relay is told, and a delete finds the consumer", want: []countedRestart{{reason: redeliver}}, play: func(t *testing.T, r *restartRig) {
			r.endsDuringARestart(t, true)
		}},
		{name: "the session ends during a restart whose create gets no answer, the relay is not told, and a delete finds the consumer", want: []countedRestart{{reason: redeliver}}, play: func(t *testing.T, r *restartRig) {
			r.endsDuringARestart(t, false)
		}},
		{name: "the session ends during a restart whose create is answered, another process replaces that consumer, and a delete finds it", want: []countedRestart{{reason: other, raises: true}}, play: func(t *testing.T, r *restartRig) {
			r.holdsMessage(t)
			r.run = r.nextRun(t, true)
			r.reads(t, byStart)
			r.deps.consumers.consumers.SetCreateFault(func(string) error {
				r.deps.consumers.consumers.SetCreateFault(nil)
				r.ends(t)
				return nil
			})
			if _, pull, _ := r.relays.restart(testwait.Context(t), r.run); pull != nil {
				pull.Stop()
			}
			r.restarted(t, byStart)
			r.relays.runExited(r.run, relayCancelSessionGone)
			r.replacedElsewhere(t)
			r.deletes(t)
		}},
		{name: "a registration makes the consumer, and the session bucket is made again without the session", want: []countedRestart{{reason: lost, from: byRegistration}}, play: func(t *testing.T, r *restartRig) {
			r.vanishes(t)
			r.registers(t)
			r.losesTheSessionBucket(t)
			r.pruneLate()
		}},
		{name: "a relay that ends before its first start writes the record of the last run", want: []countedRestart{{reason: other, from: beforeRow}}, play: func(t *testing.T, r *restartRig) {
			r.relays.runExited(r.run, relayCancelTermEnded)
			next := r.nextRun(t, false)
			r.replacedElsewhere(t)
			r.registers(t)
			r.relays.runExited(next, relayCancelTermEnded)
			r.ends(t)
			r.deletes(t)
		}},
		{name: "the session returns and moves away again before a relay runs, and the record names the last run", want: []countedRestart{{reason: lost, from: byRegistration}}, play: func(t *testing.T, r *restartRig) {
			r.relays.runExited(r.run, relayCancelNotOurs)
			registeredElsewhere(t, r.outcomeRig, landedCreateSession)
			r.registers(t)
			r.vanishes(t)
			r.registers(t)
			registeredElsewhere(t, r.outcomeRig, landedCreateSession)
			r.ends(t)
		}},
		{name: "the relay is told of none, and then finds the same consumer", play: func(t *testing.T, r *restartRig) {
			r.deps.consumers.consumers.SetInfoFault(func(string) error { return bus.ErrSessionConsumerNotFound })
			r.findsNone(t)
			r.deps.consumers.consumers.SetInfoFault(nil)
			r.starts(t)
		}},
		{name: "another process replaces the consumer, and the relay finds it", want: []countedRestart{{reason: other}}, play: func(t *testing.T, r *restartRig) { r.replacedElsewhere(t); r.starts(t) }},
		{name: "another process replaces the consumer, and a registration finds it", want: []countedRestart{{reason: other}}, play: func(t *testing.T, r *restartRig) { r.replacedElsewhere(t); r.registers(t) }},
		{name: "another process makes the consumer that vanished between a registration's two reads", only: consumernames.ModeFresh, window: windowMadeBetweenReads, want: []countedRestart{{reason: other}}, play: func(t *testing.T, r *restartRig) {
			gone := r.info(t)
			r.vanishes(t)
			other := r.otherProcess(t, r.mode)
			consumers := r.deps.consumers.consumers
			consumers.SetInfoFault(func(name string) error {
				if name != gone.Name {
					return nil
				}
				consumers.SetInfoFault(nil)
				if start, err := other.Ensure(testwait.Context(t), landedCreateSession, gone.Config.FilterSubjects, 0); err != nil || !start.Created {
					t.Errorf("the plant did not take: the other process's create = %+v, %v", start, err)
				}
				return nil
			})
			r.registers(t)
		}},
		{name: "another process replaces the consumer between a restart's two reads, and the relay does not pause", only: consumernames.ModeFresh, want: []countedRestart{{reason: other}}, play: func(t *testing.T, r *restartRig) {
			r.holdsMessage(t)
			before := r.info(t)
			other := r.otherProcess(t, r.mode)
			consumers := r.deps.consumers.consumers
			consumers.SetInfoFault(func(name string) error {
				if name != before.Name {
					return nil
				}
				consumers.SetInfoFault(nil)
				if start, err := other.RestartAtFloor(testwait.Context(t), landedCreateSession, before.Config.FilterSubjects); err != nil || start.Name == before.Name {
					t.Errorf("the plant did not take: the other process's restart = %+v, %v", start, err)
				}
				return nil
			})
			r.starts(t)
		}},
		{name: "a registration finds none and cannot read the stream, and another process makes the consumer before it tries again", want: []countedRestart{{reason: lost}}, play: func(t *testing.T, r *restartRig) {
			const read = "$JS.API.STREAM.INFO." + bus.Stream
			gone := r.info(t)
			r.vanishes(t)
			other := r.otherProcess(t, r.mode)
			resumes := fmt.Sprintf(`{"session_id":%q,"self_subscribed":true,"topics":[],"delivery":{"consumer":true,"epoch":"epoch-1","resume":{"stream_id":%q,"seq":%d}}}`,
				landedCreateSession, r.streamID(t), gone.AckFloor.Stream)
			consumers := r.deps.consumers.consumers
			consumers.SetInfoFault(func(name string) error {
				if name == gone.Name {
					consumers.SetInfoFault(nil)
					r.stall.stallFirst(1, read)
				}
				return nil
			})
			answered := make(chan int, 1)
			go func() {
				answered <- serveReconnectRoute(t, r.sessionConsumerRig, http.MethodPost, "/v1/interests/subscribe", resumes).Code
			}()
			dropped := testwait.Next(t, "the registration to read the stream after it found no consumer", &r.stall.dropped, func(request droppedRequest) bool { return request.subject == read })
			if start, err := other.Ensure(testwait.Context(t), landedCreateSession, gone.Config.FilterSubjects, 0); err != nil || !start.Created {
				t.Fatalf("the plant did not take: the other process's create = %+v, %v", start, err)
			}
			if err := errors.Join(r.admin.Publish(dropped.reply, leaderlessStreamAnswer), r.admin.FlushWithContext(testwait.Context(t))); err != nil {
				t.Fatalf("answer the stream read: %v", err)
			}
			if code := testwait.Receive(t, "the registration to answer", answered); code != http.StatusOK {
				r.registers(t)
			}
		}},
		{name: "another process stops before its replacement's create, and a registration makes that consumer", only: consumernames.ModeFresh, want: []countedRestart{{reason: other, from: byRegistration}}, play: func(t *testing.T, r *restartRig) {
			r.stopsElsewhere(t, false)
			r.registers(t)
		}},
		{name: "another process stops after its replacement's create, and the relay's start takes that consumer", only: consumernames.ModeFresh, want: []countedRestart{{reason: other}}, play: func(t *testing.T, r *restartRig) {
			r.stopsElsewhere(t, true)
			r.starts(t)
		}},
		{name: "an older run's start writes the record while a newer run waits", want: []countedRestart{{reason: other}}, play: func(t *testing.T, r *restartRig) {
			r.replacedElsewhere(t)
			r.registers(t)
			r.nextRun(t, true)
		}},
		{name: "an answer that gives the consumer no creation time is no look", play: func(t *testing.T, r *restartRig) {
			r.relays.looks.look(landedCreateSession, consumerLook{by: lookRepair, steps: []bus.SessionConsumerStep{{Kind: bus.ConsumerFound}}})
		}},
		{name: "a repair makes the consumer that vanished during a registration", want: []countedRestart{{reason: repair, from: byRepair}}, play: func(t *testing.T, r *restartRig) {
			r.deps.consumers.afterRepairPlan = func() { r.deps.consumers.afterRepairPlan = nil; r.vanishes(t); r.reads(t, byRepair) }
			r.registers(t)
		}},
		{name: "a repair makes the consumer, and the session ends before any relay of it ran", want: []countedRestart{{reason: repair, from: byRepair, noRelay: true}}, play: func(t *testing.T, r *restartRig) {
			r.takesOver()
			r.registers(t)
			r.vanishes(t)
			r.reads(t, byRepair)
			r.deps.consumers.repairRegistered(testwait.Context(t), r.deps, landedCreateSession, 0, repairAfterRegistration)
			r.ends(t)
			r.deletes(t)
		}},
		{name: "a repair after a delete makes the consumer", want: []countedRestart{{reason: repair, from: byRepair}}, play: func(t *testing.T, r *restartRig) {
			entry := r.recordNow(t)
			r.ends(t)
			r.deps.consumers.beforeDeleteRepair = func(string) {
				r.deps.consumers.beforeDeleteRepair = nil
				r.returnsElsewhere(t, entry)
				r.reads(t, byRepair)
			}
			r.deletes(t)
		}},
		{name: "a repair after a delete makes the consumer, and the ended session is due to be forgotten between the two", want: []countedRestart{{reason: repair, from: byRepair}}, play: func(t *testing.T, r *restartRig) {
			r.endsAndReturnsUnderItsDelete(t, r.pruneLate)
			r.deletes(t)
		}},
		{name: "a repair after a delete makes the consumer, and the ended session is due to be forgotten while that delete waits for the session's lock", want: []countedRestart{{reason: repair, from: byRepair}}, play: func(t *testing.T, r *restartRig) {
			r.endsAndReturnsUnderItsDelete(t, func() {})
			locks := &r.deps.consumers.locks
			unlock := locks.lock(landedCreateSession)
			queued := make(chan error, 1)
			go func() {
				defer unlock()
				queued <- testwait.InHelper(t.Name(), "the delete to wait for the session's lock", func() bool {
					locks.mu.Lock()
					defer locks.mu.Unlock()
					return locks.locks[landedCreateSession].users == 2
				})
				r.pruneLate()
			}()
			r.deletes(t)
			if err := testwait.Receive(t, "the delete's wait for the lock", queued); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "a delete finds the consumer that another process made", want: []countedRestart{{reason: other, from: beforeRow}}, play: func(t *testing.T, r *restartRig) { r.replacedElsewhere(t); r.ends(t); r.deletes(t) }},
		{name: "a delete reads the consumer and fails, and its retry finds none", want: []countedRestart{{reason: other, from: beforeRow}}, play: func(t *testing.T, r *restartRig) {
			r.replacedElsewhere(t)
			made := r.info(t).Name
			r.ends(t)
			r.deps.consumers.consumers.SetDeleteSendFault(func(string) error { return errors.New("the delete was not sent") })
			if done := r.deps.consumers.tryDelete(testwait.Context(t), r.deps, landedCreateSession, nil); done != consumerFailed {
				t.Fatalf("the plant did not take: the first delete ended %v, want a failure", done)
			}
			r.deps.consumers.consumers.SetDeleteSendFault(nil)
			if err := r.harness.client.JS().DeleteConsumer(bus.Stream, made); err != nil {
				t.Fatalf("delete the consumer before the retry: %v", err)
			}
			r.deletes(t)
		}},
		{name: "a registration and then a repair make the consumer before the relay's next start", want: []countedRestart{{reason: lost, from: byRegistration}, {reason: repair, from: byRepair}}, play: func(t *testing.T, r *restartRig) {
			r.vanishes(t)
			r.registers(t)
			r.vanishes(t)
			r.reads(t, byRepair)
			r.deps.consumers.repairRegistered(testwait.Context(t), r.deps, landedCreateSession, 0, repairAfterRegistration)
		}},
		{name: "a registration makes the consumer, the session ends, and another listener deletes it", want: []countedRestart{{reason: lost, from: byRegistration}}, play: func(t *testing.T, r *restartRig) {
			r.vanishes(t)
			r.registers(t)
			r.ends(t)
			r.sweeps(t, nil)
		}},
		{name: "a registration makes the consumer after the relay's end, the session ends, and the listener loses the lease", want: []countedRestart{{reason: lost, from: byRegistration}}, play: func(t *testing.T, r *restartRig) {
			r.relays.runExited(r.run, relayCancelTermEnded)
			r.vanishes(t)
			r.registers(t)
			r.ends(t)
			r.awaitEnded(t)
			r.losesTheLease(t)
			r.vanishes(t)
			r.prunesAlone(t)
		}},
		{name: "a registration makes the consumer after the relay's end, the listener loses the lease, and the session ends", want: []countedRestart{{reason: lost, from: byRegistration}}, play: func(t *testing.T, r *restartRig) {
			r.relays.runExited(r.run, relayCancelTermEnded)
			r.vanishes(t)
			r.registers(t)
			r.losesTheLease(t)
			r.ends(t)
			testwait.Eventually(t, "the standby to forget the session at its end", func() bool { return !r.relays.looks.remembers(landedCreateSession) })
			r.vanishes(t)
		}},
		{name: "a registration makes the consumer, and the session ends once the hub refuses this listener its consumers", want: []countedRestart{{reason: lost, from: byRegistration}}, play: func(t *testing.T, r *restartRig) {
			r.vanishes(t)
			r.registers(t)
			r.ends(t)
			r.deps.consumers.grantMu.Lock()
			r.deps.consumers.noGrantUntil = r.fake.Now().Add(24 * time.Hour)
			r.deps.consumers.grantMu.Unlock()
			r.sweeps(t, newSessionConsumerSweep(nil, r.deps.consumers, r.harness.sessions, r.deps, r.relays, r.harness.config.logger))
		}},
		{name: "the session moves away and back", play: func(t *testing.T, r *restartRig) {
			registeredElsewhere(t, r.outcomeRig, landedCreateSession)
			r.replacedElsewhere(t)
			r.registers(t)
		}},
		{name: "the session moves away and back, and this listener hears neither change", play: func(t *testing.T, r *restartRig) {
			r.relays.stopChange()
			registeredElsewhere(t, r.outcomeRig, landedCreateSession)
			r.replacedElsewhere(t)
			r.registers(t)
		}},
		{name: "a move heard only after the return keeps what the return found", want: []countedRestart{{reason: other}}, play: func(t *testing.T, r *restartRig) {
			r.relays.stopChange()
			moves := make(chan session.Change, 8)
			t.Cleanup(r.harness.sessions.OnChange(func(change session.Change) {
				if change.Entry != nil && change.Entry.MachineID == elsewhereMachine {
					moves <- change
				}
			}))
			registeredElsewhere(t, r.outcomeRig, landedCreateSession)
			r.registers(t)
			r.relays.onChange(testwait.Receive(t, "the change of the move", moves))
			r.replacedElsewhere(t)
			r.starts(t)
		}},
		{name: "the session ends, its consumer is deleted, and it registers again", play: func(t *testing.T, r *restartRig) { r.ends(t); r.deletes(t); r.registers(t) }},
		{name: "the session ends, another listener deletes its consumer, and it registers again", play: func(t *testing.T, r *restartRig) { r.vanishes(t); r.ends(t); r.registers(t) }},
		{name: "the session ends, another listener reserves its consumer's delete and stops, and it registers again", only: consumernames.ModeFresh, play: func(t *testing.T, r *restartRig) {
			before := r.info(t)
			r.ends(t)
			other := r.otherProcess(t, r.mode)
			other.SetDeleteSendFault(func(string) error { return errors.New("the delete was not sent") })
			_, _, err := other.DeleteAnswered(testwait.Context(t), landedCreateSession, nil)
			if _, held := r.harness.client.JS().ConsumerInfo(bus.Stream, before.Name); err == nil || held != nil {
				t.Fatalf("the plant did not take: the other process's delete = %v, and the server's answer for the consumer = %v", err, held)
			}
			r.registers(t)
			if r.info(t).Created.Equal(before.Created) {
				t.Fatal("the plant did not take: the registration kept the consumer whose delete was reserved")
			}
		}},
		{name: "the session ends and comes back through another process of the machine", play: func(t *testing.T, r *restartRig) {
			entry := r.recordNow(t)
			r.ends(t)
			r.awaitEnded(t)
			r.replacedElsewhere(t)
			r.returnsElsewhere(t, entry)
			r.starts(t)
		}},
		{name: "a replacement between two listeners' looks is missed", window: windowBetweenListeners, play: func(t *testing.T, r *restartRig) {
			r.replacedElsewhere(t)
			r.takesOver()
			r.starts(t)
		}},
		{name: "a replacement before the session's end is missed once its consumer is gone", window: windowSessionEnd, play: func(t *testing.T, r *restartRig) {
			r.replacedElsewhere(t)
			r.ends(t)
			r.vanishes(t)
			r.deletes(t)
		}},
		{name: "a replacement before the session's end is missed where the delete comes once the listener has forgotten the session", window: windowSessionEnd, play: func(t *testing.T, r *restartRig) {
			r.replacedElsewhere(t)
			r.ends(t)
			r.forgetsTheEnded(t)
			r.deletes(t)
		}},
		{name: "a replacement before the session's end is missed where each delete until the listener forgets the session fails before it reads the consumer", window: windowSessionEnd, play: func(t *testing.T, r *restartRig) {
			r.replacedElsewhere(t)
			r.ends(t)
			r.deleteReadsNothing(t)
			r.forgetsTheEnded(t)
			r.deletes(t)
		}},
		{name: "a replacement across the session's end and return is missed", window: windowSessionEnd, play: func(t *testing.T, r *restartRig) {
			r.replacedElsewhere(t)
			r.ends(t)
			r.registers(t)
		}},
		{name: "two replacements between two looks count as one", window: windowTwoInOne, want: []countedRestart{{reason: other}}, play: func(t *testing.T, r *restartRig) {
			r.replacedElsewhere(t)
			r.replacedElsewhere(t)
			r.starts(t)
		}},
		{name: "a replacement that the listener of an unheard move counted counts again", window: windowTwoListeners, want: []countedRestart{{reason: other}}, play: func(t *testing.T, r *restartRig) {
			entry := r.recordNow(t)
			r.relays.stopChange()
			registeredElsewhere(t, r.outcomeRig, landedCreateSession)
			r.replacedElsewhere(t)
			r.returnsElsewhere(t, entry)
			r.starts(t)
		}},
		{name: "a registration finishes a replacement whose reservation got no answer", only: consumernames.ModeFresh, window: windowUnknownBegin, want: []countedRestart{{reason: other, from: byRegistration}}, play: func(t *testing.T, r *restartRig) {
			r.holdsMessage(t)
			held, restarted := r.hold.Hold("$KV."+consumernames.SessionBucket+"."), make(chan landedRestart, 1)
			go func() {
				start, pull, outcome := r.relays.restart(testwait.Context(t), r.run)
				restarted <- landedRestart{start: start, pull: pull, outcome: outcome}
			}()
			testwait.Receive(t, "the relay's reservation to go unanswered", held.Withheld())
			r.hold.Cut()
			if failed := testwait.Receive(t, "the relay's restart to end", restarted); failed.pull != nil || !failed.start.CreatedAt.IsZero() {
				t.Fatalf("the plant did not take: the restart whose reservation got no answer = %+v", failed)
			}
			r.hold.Restore()
			testwait.Until(t, "the listener's connection to answer again", func() (error, bool) {
				_, _, _, err := r.deps.consumers.consumers.StreamIDAndSequences(testwait.Context(t))
				return err, err == nil
			})
			r.registers(t)
		}},
		{name: "a session's first consumer counts where the relay looked before it was made", window: windowFirstConsumer, want: []countedRestart{{reason: lost, from: byRegistration}}, play: func(t *testing.T, r *restartRig) {
			entry := r.recordNow(t)
			r.ends(t)
			r.deletes(t)
			r.returnsElsewhere(t, entry)
			r.findsNone(t)
			r.registers(t)
		}},
	}
}

func neverServedRows() (rows []restartRow) {
	for _, cause := range []struct {
		name string
		err  func(*testing.T, *restartRig) error
	}{
		{"the connection is down", requestUnsent},
		{"the call's window ended", requestPastItsWindow},
		{"no server answers for the stream", func(*testing.T, *restartRig) error { return natsgo.ErrNoResponders }},
	} {
		rows = append(rows, restartRow{name: "the relay's restart cannot send its delete, since " + cause.name + ", and the consumer goes before the next pass", only: consumernames.ModeFixed,
			want: []countedRestart{{reason: consumerRestartLost, raises: true}}, play: func(t *testing.T, r *restartRig) {
				r.holdsMessage(t)
				unsent, reached := cause.err(t, r), false
				r.deps.consumers.consumers.SetDeleteSendFault(func(string) error { reached = true; return unsent })
				if first := r.restart(t); first.pull != nil || !reached {
					t.Fatalf("the plant did not take: the restart whose delete was not sent = %+v, and it came to its delete: %t", first, reached)
				}
				r.deps.consumers.consumers.SetDeleteSendFault(nil)
				r.vanishes(t)
				r.starts(t)
			}}, restartRow{name: "the relay's restart cannot send its create, since " + cause.name + ", and another process makes the consumer", only: consumernames.ModeFixed,
			want: []countedRestart{{reason: consumerRestartRedeliver}}, play: func(t *testing.T, r *restartRig) {
				r.holdsMessage(t)
				before, unsent, reached := r.info(t), cause.err(t, r), false
				r.deps.consumers.consumers.SetCreateFault(func(string) error { reached = true; return unsent })
				if first := r.restart(t); first.pull != nil || !reached {
					t.Fatalf("the plant did not take: the restart whose create was not sent = %+v, and it came to its create: %t", first, reached)
				}
				r.deps.consumers.consumers.SetCreateFault(nil)
				storeAs(t, r.relayRig, landedCreateSession, "between-")
				if start, err := r.otherProcess(t, r.mode).Ensure(testwait.Context(t), landedCreateSession, before.Config.FilterSubjects, before.AckFloor.Stream+1); err != nil || !start.Created {
					t.Fatalf("the plant did not take: the other process's create = %+v, %v", start, err)
				}
				r.starts(t)
			}})
	}
	return rows
}

func restartUpdateRows() []restartRow {
	const lost, other = consumerRestartLost, metrics.Other
	requireNow := func(t *testing.T, r *restartRig, reason string) {
		t.Helper()
		if got, want := r.since(t), map[string]float64{reason: 1}; !maps.Equal(got, want) {
			t.Errorf("the start that found another consumer at its update counted %v, want %v", got, want)
		}
	}
	requireKept := func(t *testing.T, r *restartRig, made time.Time, raises int) {
		t.Helper()
		if made.IsZero() {
			t.Fatal("the plant did not take: the restart came to no second update of its consumer")
		}
		if stands := r.info(t).Created; !stands.Equal(made) {
			t.Errorf("the session's consumer was made at %s, want the other process's of %s kept", stands, made)
		}
		if raised := r.raises() - raises; raised != 0 {
			t.Errorf("the start on another process's consumer, which had nothing to put back, wrote %d raises, want none", raised)
		}
	}
	rows := []restartRow{
		{name: "the relay's restart keeps the consumer and has its unconfirmed message put back", play: func(t *testing.T, r *restartRig) {
			r.leavesMessage(t)
			before, raises := r.info(t).Created, r.raises()
			r.starts(t)
			if after := r.info(t).Created; !after.Equal(before) {
				t.Fatalf("the plant did not take: the restart made the consumer created at %s again at %s", before, after)
			}
			r.requireRaised(t, raises)
		}},
		{name: "the consumer is gone at the first update of the relay's restart", want: []countedRestart{{reason: lost, raises: true}}, play: func(t *testing.T, r *restartRig) {
			r.startsWhile(t, false, func() { r.vanishes(t) })
		}},
		{name: "the consumer goes between the two updates of the relay's restart", want: []countedRestart{{reason: lost, raises: true}}, play: func(t *testing.T, r *restartRig) {
			r.startsWhile(t, true, func() { r.vanishes(t) })
		}},
		{name: "another process makes the consumer again before the relay's restart updates its filter", only: consumernames.ModeFixed, want: []countedRestart{{reason: other}}, play: func(t *testing.T, r *restartRig) {
			r.follows(t, heldAdded)
			r.startsAtFilterUpdate(t, func() { r.madeAgainElsewhere(t, 0) })
			requireNow(t, r, other)
		}},
		{name: "the consumer is gone at an update of the relay's restart, which then loses its connection, and another process makes the consumer", only: consumernames.ModeFixed, want: []countedRestart{{reason: lost}}, play: func(t *testing.T, r *restartRig) {
			r.makesElsewhere(t, r.goneAtItsDelete(t), 0)
			r.starts(t)
			requireNow(t, r, lost)
		}},
		{name: "the consumer is gone at an update of the relay's restart, which then loses its connection, and nobody makes it", only: consumernames.ModeFixed, want: []countedRestart{{reason: lost, raises: true}}, play: func(t *testing.T, r *restartRig) {
			gone := r.goneAtItsDelete(t)
			_, missed := storeAs(t, r.relayRig, landedCreateSession, "missed-")
			r.createsAfterFloor(t, gone, missed)
			requireNow(t, r, lost)
		}},
		{name: "the consumer is gone at the first of the two updates of the relay's restart, which then loses its connection, and nobody makes it", only: consumernames.ModeFixed, want: []countedRestart{{reason: lost, raises: true}}, play: func(t *testing.T, r *restartRig) {
			gone, held := r.goneThenCut(t)
			r.createsAfterFloor(t, gone, held)
			requireNow(t, r, lost)
		}},
		{name: "the consumer is gone at the first of the two updates of the relay's restart, which then loses its connection, and another process makes one before the retry", only: consumernames.ModeFresh, want: []countedRestart{{reason: lost}}, play: func(t *testing.T, r *restartRig) {
			gone, _ := r.goneThenCut(t)
			if start, err := r.otherProcess(t, r.mode).Ensure(testwait.Context(t), landedCreateSession, gone.Config.FilterSubjects, 0); err != nil || !start.Created {
				t.Fatalf("the plant did not take: the other process's create = %+v, %v", start, err)
			}
			r.starts(t)
			requireNow(t, r, lost)
		}},
		{name: "the consumer is gone at the first of the two updates of the relay's restart, the second gets no answer, and nobody makes it", only: consumernames.ModeFresh, want: []countedRestart{{reason: lost, raises: true}}, play: func(t *testing.T, r *restartRig) {
			held := r.leavesMessage(t)
			gone, consumers := r.info(t), r.deps.consumers.consumers
			second := "$JS.API.CONSUMER.CREATE." + bus.Stream + "." + gone.Name
			consumers.SetRequeueFault(func() bool { r.vanishes(t); return false })
			defer consumers.SetRequeueFault(nil)
			consumers.SetRequeueHold(func(context.Context) error { r.stall.stall(second); return nil })
			defer consumers.SetRequeueHold(nil)
			r.createsAfterFloor(t, gone, held)
			r.stall.stall()
			testwait.Next(t, "the second update of the consumer that is gone to get no answer", &r.stall.dropped, func(request droppedRequest) bool { return strings.HasPrefix(request.subject, second) })
			requireNow(t, r, lost)
		}},
		{name: "another process replaces the consumer between the two updates of the relay's restart", only: consumernames.ModeFresh, want: []countedRestart{{reason: other}}, play: func(t *testing.T, r *restartRig) {
			r.startsWhile(t, true, func() { r.replaceElsewhere(t, r.mode) })
			requireNow(t, r, other)
		}},
	}
	for later, from := range []string{"the old one's start", "a later start"} {
		rows = append(rows,
			restartRow{name: "another process makes the consumer again from " + from + " between the two updates of the relay's restart", only: consumernames.ModeFixed, want: []countedRestart{{reason: other}}, play: func(t *testing.T, r *restartRig) {
				var made time.Time
				raises := r.raises()
				r.startsWhile(t, true, func() { made = r.madeAgainElsewhere(t, uint64(later)) })
				requireNow(t, r, other)
				requireKept(t, r, made, raises)
			}},
			restartRow{name: "the consumer is gone at the first of the two updates of the relay's restart, and another process makes it from " + from + " before the second", only: consumernames.ModeFixed, want: []countedRestart{{reason: lost}}, play: func(t *testing.T, r *restartRig) {
				var made time.Time
				gone, raises, consumers := r.info(t), r.raises(), r.deps.consumers.consumers
				consumers.SetRequeueHold(func(context.Context) error {
					made = r.makesElsewhere(t, gone, uint64(later))
					return nil
				})
				defer consumers.SetRequeueHold(nil)
				r.startsWhile(t, false, func() { r.vanishes(t) })
				requireNow(t, r, lost)
				requireKept(t, r, made, raises)
			}},
		)
	}
	return rows
}

func TestTheRestartCountInEachOrderOfTheLooks(t *testing.T) {
	t.Parallel()
	for _, mode := range []consumernames.Mode{consumernames.ModeFixed, consumernames.ModeFresh} {
		for _, row := range slices.Concat(restartRows(), restartUpdateRows(), neverServedRows()) {
			if row.only != "" && row.only != mode {
				continue
			}
			t.Run(fmt.Sprintf("names %s, %s", mode, row.name), func(t *testing.T) {
				t.Parallel()
				r := newRestartRig(t, mode)
				row.play(t, r)
				readings := r.readings(row.want)
				if _, err := r.harness.sessions.Get(landedCreateSession); err == nil {
					owed := len(r.recreatedRecords()) == r.wrote
					r.starts(t)
					if owed {
						readings = r.readings(row.want)
					}
					r.requireCounted(t, "after the relay's start", row.want, readings)
					r.ends(t)
					r.relays.runExited(r.run, relayCancelSessionGone)
					r.deletes(t)
				}
				r.relays.runExited(r.run, relayCancelSessionGone)
				if r.relays.looks.remembers(landedCreateSession) {
					t.Error("the listener still remembers the session once it ended and its consumer was deleted")
				}
				r.requireCounted(t, "after the session's end and its consumer's delete", row.want, readings)
			})
		}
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
	r.deps.consumers.retryFailedDeletes(testwait.Context(t), r.deps)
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

// The cases in which docs/architecture.md says the restart count is wrong are the ones a row
// plays. Control: the docs list with one left out fails, naming it.
func TestTheRestartCountsWrongCasesAreTheDocsList(t *testing.T) {
	t.Parallel()
	var played []string
	for _, row := range restartRows() {
		if row.window != "" && !slices.Contains(played, row.window) {
			played = append(played, row.window)
		}
	}
	for _, row := range loopRows() {
		if row.window != "" {
			played = append(played, row.window)
		}
	}
	listed := docsRestartWindows(t)
	for _, window := range played {
		if !slices.Contains(listed, window) {
			t.Errorf("a row plays the wrong case %s, which the docs list of %s does not name", window, architectureDoc)
		}
	}
	for _, window := range listed {
		if !slices.Contains(played, window) {
			t.Errorf("the docs list of %s names the wrong case %s, which no row plays", architectureDoc, window)
		}
	}
}

// A start past the stream's end stays judged so until a create is answered. So where a restart's
// create makes its consumer and loses its answer, the retry replaces that consumer too, and both
// replacements count.
func TestARetryForAStartPastTheStreamsEndCountsASecondReplacement(t *testing.T) {
	t.Parallel()
	r := newRestartRig(t, consumernames.ModeFixed)
	planted, marker := r.info(t), streamLastSeq(t, r.harness.client)+1
	r.vanishes(t)
	if err := r.createsConsumer(t, planted.Name, planted.Config, marker+10, planted.Config.FilterSubjects); err != nil {
		t.Fatalf("create the session's consumer past the stream's end: %v", err)
	}
	r.takesOver()
	r.losesNextAnswer(t, 1, func() {})
	if start := r.starts(t).start; !start.Created {
		t.Fatalf("the plant did not take: the restart after the lost answer = %+v, want the consumer made again", start)
	}
	r.read[byEarlierStart], r.read[byStart] = marker, marker+2
	want := []countedRestart{{reason: metrics.Other, from: byEarlierStart}, {reason: metrics.Other}}
	r.requireCounted(t, "after the retry", want, r.readings(want))
}

func TestARelaysOwnBoundaryIsInItsRecordsWhereTheNextRelayBeginsFirst(t *testing.T) {
	t.Parallel()
	for _, mode := range []consumernames.Mode{consumernames.ModeFixed, consumernames.ModeFresh} {
		for _, returned := range []bool{true, false} {
			t.Run(fmt.Sprintf("names %s, the old run returned first: %t", mode, returned), func(t *testing.T) {
				t.Parallel()
				r := newRestartRig(t, mode)
				r.holdsMessage(t)
				consumers := r.deps.consumers.consumers
				consumers.SetCreateFault(func(string) error { consumers.SetCreateFault(nil); return errCreateRefused })
				if first := r.restart(t); first.pull != nil {
					t.Fatalf("the plant did not take: the restart whose create was refused = %+v", first)
				}
				r.registers(t)
				old, want := r.run, []countedRestart{{reason: consumerRestartRedeliver, from: byRegistration}}
				if held := r.recreatedRecords()[r.wrote:]; len(held) != 0 {
					t.Fatalf("the plant did not take: the relay log holds %v before the relay's end", held)
				}
				old.endedFor.Store(uint32(relayCancelTermEnded))
				var next *relayRun
				if !returned {
					next = r.nextRun(t, false)
				}
				r.relays.runExited(old, relayCancelTermEnded)
				r.requireCounted(t, "at the old relay's end", want, r.readings(want))
				if returned {
					next = r.nextRun(t, false)
				}
				storeAs(t, r.relayRig, landedCreateSession, "later-")
				r.run = next
				r.starts(t)
				r.run = old
				r.requireCounted(t, "after the next relay's start", want, r.readings(want))
			})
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
