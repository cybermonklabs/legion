//go:build testhooks

package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/eventline"
	"github.com/cybermonklabs/legion/packages/envoy/eventline/eventlinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	natsgo "github.com/nats-io/nats.go"
)

func TestAFailedConsumerDeleteIsTriedAgainByNameWithNoList(t *testing.T) {
	t.Parallel()
	const gone, back = "ses_sweep_retry_gone", "ses_sweep_retry_back"
	failDeletes := func(t *testing.T, rig *sweepRig, deleter func()) {
		t.Helper()
		consumers := rig.deps.consumers.consumers
		consumers.SetDeleteSendFault(func(string) error { return errors.New("the delete never reached the server") })
		defer consumers.SetDeleteSendFault(nil)
		deleter()
	}
	reaper := func(t *testing.T, rig *sweepRig, loop *sweepLoop) {
		loop.intervals(t, 1)
		rig.now.advance(sweepLapse)
		failDeletes(t, rig, func() {
			reaped := rig.harness.sessions.ReapSessions(testwait.Context(t), session.SessionReaper{
				DeleteConsumer: func(ctx context.Context, sessionID string) {
					rig.deps.consumers.deleteConsumer(ctx, rig.deps, sessionID, nil, nil)
				},
			})
			if reaped != 2 {
				t.Fatalf("the reaper deleted %d records, want both sessions'", reaped)
			}
		})
	}
	cleanStop := func(t *testing.T, rig *sweepRig, loop *sweepLoop) {
		loop.intervals(t, 1)
		failDeletes(t, rig, func() {
			rig.deregister(t, gone, "")
			rig.deregister(t, back, "")
		})
	}
	sweepPass := func(t *testing.T, rig *sweepRig, loop *sweepLoop) {
		for _, sessionID := range []string{gone, back} {
			if err := rig.harness.sessions.Delete(testwait.Context(t), sessionID); err != nil {
				t.Fatalf("delete %s's record: %v", sessionID, err)
			}
		}
		failDeletes(t, rig, func() { loop.intervals(t, 1) })
	}
	refusedElsewhere := func(t *testing.T, rig *sweepRig, loop *sweepLoop) {
		loop.intervals(t, 1)
		reaping := newSweepRigVia(t, rig.url, rig.url, time.Hour, heldSweepClock())
		for _, sessionID := range []string{gone, back} {
			testwait.Until(t, "the reaping listener's copy to hold the record of "+sessionID, func() (session.State, bool) {
				_, state := reaping.harness.sessions.Lookup(sessionID)
				return state, state == session.Live
			})
		}
		ended := make(chan string, 16)
		stop := rig.harness.sessions.OnChange(func(change session.Change) {
			if _, state := rig.harness.sessions.Lookup(change.SessionID); state == session.Gone {
				select {
				case ended <- change.SessionID:
				default:
				}
			}
		})
		defer stop()
		refused := func(string) error { return fmt.Errorf("the grant leaves the call out: %w", bus.ErrPublishDenied) }
		reaping.deps.consumers.consumers.SetInfoFault(refused)
		reaping.deps.consumers.consumers.SetDeleteSendFault(refused)
		reaping.now.advance(sweepLapse)
		reaped := reaping.harness.sessions.ReapSessions(testwait.Context(t), session.SessionReaper{
			DeleteConsumer: func(ctx context.Context, sessionID string) {
				reaping.deps.consumers.deleteConsumer(ctx, reaping.deps, sessionID, nil, nil)
			},
		})
		if reaped != 2 {
			t.Fatalf("the reaping listener deleted %d records, want both sessions'", reaped)
		}
		if !reaping.deps.consumers.grantRefused() {
			t.Fatal("the reaping listener's consumer delete started no refusal episode")
		}
		for seen := map[string]bool{}; !seen[gone] || !seen[back]; {
			seen[testwait.Receive(t, "the rig's copy to read the records of "+gone+" and "+back+" gone", ended)] = true
		}
	}
	for _, row := range []struct {
		name string
		edge bool
		fail func(t *testing.T, rig *sweepRig, loop *sweepLoop)
	}{
		{"the reaper's, on a shared listener", false, reaper},
		{"a clean stop's, on a shared listener", false, cleanStop},
		{"a sweep pass's, on a shared listener", false, sweepPass},
		{"the reaper's on another listener without the consumer grant, on a shared listener", false, refusedElsewhere},
		{"the reaper's, on an edge listener", true, reaper},
		{"a clean stop's, on an edge listener", true, cleanStop},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			url := testnats.URL(t)
			rig := newSweepRigVia(t, url, url, time.Hour, heldSweepClock())
			if row.edge {
				rig.sweep = newSessionConsumerSweep(testEdgeGrant(t, metrics.New()), rig.deps.consumers, rig.harness.sessions, rig.deps, &sessionRelays{}, rig.harness.config.logger)
			}
			wire := watchConsumerLists(t, testnats.Connect(t, url))
			rig.register(t, gone)
			rig.register(t, back)
			loop := rig.startLoop(t, newSweepLoopClock())

			row.fail(t, rig, loop)

			rig.requireConsumer(t, gone)
			rig.requireConsumer(t, back)
			floor := lastResumeRecord(t, rig.harness.client, gone)
			rig.register(t, back)
			before := wire.through(rig.deps.consumers, rig.inbox)
			loop.intervals(t, 1)

			if sent := wire.through(rig.deps.consumers, rig.inbox).since(before); sent.pages != 0 {
				t.Fatalf("the interval after the failed deletes sent %s, want none", sent)
			}
			rig.requireNoConsumer(t, gone)
			if after := lastResumeRecord(t, rig.harness.client, gone); after <= floor {
				t.Fatalf("the retry of %s's delete wrote no resume record (newest at sequence %d, %d before it)", gone, after, floor)
			}
			rig.requireConsumer(t, back)
		})
	}
}

func TestTheHolderRetriesAStandbysFailedDeleteAfterItsEmptyTermListBeforeItsLoopsStart(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	holder := newSweepRigVia(t, url, url, time.Hour, heldSweepClock())
	standby := newSweepRigVia(t, url, url, time.Hour, heldSweepClock())
	standby.sweep.relays.owned.Store(false)
	relays := holder.startRelays(t, "sweep-holder-machine")
	loops := &holderLoops{deps: holder.deps, sweep: holder.sweep}
	wire := watchConsumerLists(t, testnats.Connect(t, url))
	receiver := newDurableReceiver(durableReceiverOptions{
		client:                     holder.harness.client,
		consumer:                   bus.ListenerDurable("test-machine"),
		undecided:                  newUndecidedMessages(&firstReadiness{}),
		handle:                     func(_ context.Context, msg *natsgo.Msg) { _ = msg.Ack() },
		relays:                     relays,
		observeSessionConsumerEnds: loops.observeSessionConsumerEnds,
		refused:                    func(err error) { t.Errorf("the holder refused its durable: %v", err) },
		logger:                     holder.harness.config.logger,
		timing:                     testReceiveTiming(),
	})
	startLoops := make(chan struct{})
	loopsReached := make(chan struct{})
	loopsStarted := make(chan struct{})
	clk := newSweepLoopClock()
	receiver.Start(func(ctx context.Context) []<-chan struct{} {
		close(loopsReached)
		select {
		case <-ctx.Done():
			return nil
		case <-startLoops:
		}
		done := startSessionConsumerSweep(ctx, clk, holder.deps.consumers, holder.deps, holder.sweep,
			defaultSessionConsumerSweepInterval, sweepPhase(holder.inbox, defaultSessionConsumerSweepInterval))
		close(loopsStarted)
		return []<-chan struct{}{done}
	})
	t.Cleanup(func() {
		select {
		case <-startLoops:
		default:
			close(startLoops)
		}
		receiver.Stop(testwait.Context(t))
	})
	testwait.Receive(t, "the receiver to reach its holder loops after beginning the term", loopsReached)
	holder.awaitTermList(t)
	holder.sweep.mu.Lock()
	listed := len(holder.sweep.termList)
	holder.sweep.mu.Unlock()
	if listed != 0 {
		t.Fatalf("the holder's completed term list holds %d session consumers, want none", listed)
	}
	if !holder.deps.consumers.consumerGrantHeld() {
		t.Fatal("the completed term list recorded no answered consumer call")
	}

	const gone, back = "ses_activation_retry_gone", "ses_activation_retry_back"
	ended := make(chan string, 16)
	t.Cleanup(holder.harness.sessions.OnChange(func(change session.Change) {
		if _, state := holder.harness.sessions.Lookup(change.SessionID); state == session.Gone {
			select {
			case ended <- change.SessionID:
			default:
			}
		}
	}))
	standby.deps.consumers.consumers.SetDeleteSendFault(func(string) error {
		return errors.New("the standby's delete never reached the server")
	})
	defer standby.deps.consumers.consumers.SetDeleteSendFault(nil)
	for _, sessionID := range []string{gone, back} {
		standby.register(t, sessionID)
		testwait.Until(t, "the holder's copy to hold "+sessionID+" before its removal", func() (session.State, bool) {
			_, state := holder.harness.sessions.Lookup(sessionID)
			return state, state == session.Live
		})
		standby.deregister(t, sessionID, "")
		for testwait.Receive(t, "the holder's copy to observe "+sessionID+" removed", ended) != sessionID {
		}
		holder.requireConsumer(t, sessionID)
	}
	failed := &standby.deps.consumers.failed
	failed.mu.Lock()
	_, goneFailed := failed.ids[gone]
	_, backFailed := failed.ids[back]
	failed.mu.Unlock()
	if !goneFailed || !backFailed {
		t.Fatal("the standby did not retain both failed deletes")
	}
	if standby.sweep.relays.owned.Load() {
		t.Fatal("the listener whose deletes failed became the holder")
	}

	floor := lastResumeRecord(t, holder.harness.client, gone)
	standby.register(t, back)
	newer, err := holder.consumers.Info(testwait.Context(t), back)
	if err != nil {
		t.Fatalf("read the consumer of the newer registration: %v", err)
	}
	before := wire.through(holder.deps.consumers, holder.inbox)
	close(startLoops)
	testwait.Receive(t, "the holder's sweep loop to start after the failed deletes", loopsStarted)
	(&sweepLoop{clock: clk}).intervals(t, 1)

	if sent := wire.through(holder.deps.consumers, holder.inbox).since(before); sent.pages != 0 {
		t.Fatalf("the first holder pass after the failed deletes sent %s, want no lists", sent)
	}
	holder.requireNoConsumer(t, gone)
	if after := lastResumeRecord(t, holder.harness.client, gone); after <= floor {
		t.Fatalf("the holder wrote no new resume record for %s's deleted consumer: sequence %d, before %d", gone, after, floor)
	}
	kept, err := holder.consumers.Info(testwait.Context(t), back)
	if err != nil || kept == nil || !kept.Created.Equal(newer.Created) {
		t.Fatalf("the holder replaced the newer registration's consumer: before %+v, after %+v, error %v", newer, kept, err)
	}
}

func TestAListenerThatNeverHeldTheConsumerGrantKeepsNoObservedDelete(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	registering := newSweepRigVia(t, url, url, time.Hour, heldSweepClock())
	observing := newSweepRigVia(t, url, url, time.Hour, heldSweepClock())
	episodes := clocktest.New(time.Now())
	observing.deps.consumers.now = episodes.Now
	var calls atomic.Int32
	refused := func(string) error {
		calls.Add(1)
		return fmt.Errorf("the grant leaves the call out: %w", bus.ErrPublishDenied)
	}
	observing.deps.consumers.consumers.SetInfoFault(refused)
	observing.deps.consumers.consumers.SetDeleteSendFault(refused)
	t.Cleanup(observing.harness.sessions.OnDelete(observing.deps.consumers.keepObserved))
	ended := make(chan string, 16)
	t.Cleanup(observing.harness.sessions.OnChange(func(change session.Change) {
		if _, state := observing.harness.sessions.Lookup(change.SessionID); state == session.Gone {
			select {
			case ended <- change.SessionID:
			default:
			}
		}
	}))
	const before, during, after = "ses_sweep_no_grant_before", "ses_sweep_no_grant_during", "ses_sweep_no_grant_after"
	for _, sessionID := range []string{before, during, after} {
		registering.register(t, sessionID)
		testwait.Until(t, "the observing listener's copy to hold the record of "+sessionID, func() (session.State, bool) {
			_, state := observing.harness.sessions.Lookup(sessionID)
			return state, state == session.Live
		})
	}
	if observing.deps.consumers.consumerGrantHeld() {
		t.Fatal("precondition: the server answered a session consumer call of the observing listener")
	}
	observing.deregister(t, "ses.no.consumer", "")
	if made := calls.Load(); made != 0 {
		t.Fatalf("the cleanup of a session that names no consumer made %d consumer calls, want none", made)
	}
	if observing.deps.consumers.consumerGrantHeld() {
		t.Fatal("the cleanup that made no consumer call recorded the session-consumer grant as held")
	}
	observe := func(sessionID string) {
		t.Helper()
		if err := registering.harness.sessions.Delete(testwait.Context(t), sessionID); err != nil {
			t.Fatalf("delete %s's record: %v", sessionID, err)
		}
		for {
			if testwait.Receive(t, "the observing listener's copy to read "+sessionID+" gone", ended) == sessionID {
				return
			}
		}
	}
	kept := func() []string {
		failed := &observing.deps.consumers.failed
		failed.mu.Lock()
		defer failed.mu.Unlock()
		var names []string
		for sessionID := range failed.ids {
			names = append(names, sessionID)
		}
		return names
	}

	observe(before)
	observing.deps.consumers.grantRefusal("delete a session consumer", "", bus.ErrPublishDenied)
	observe(during)
	episodes.Advance(noGrantBackoff)
	if observing.deps.consumers.grantRefused() {
		t.Fatal("the refusal episode stands past noGrantBackoff")
	}
	observe(after)

	if names := kept(); len(names) != 0 {
		t.Fatalf("the listener that never held the grant kept %v for its retry by name, want none", names)
	}
	observing.deps.consumers.retryFailedDeletes(testwait.Context(t), observing.deps, nil)
	if made := calls.Load(); made != 0 {
		t.Fatalf("the retry by name of the listener that never held the grant made %d consumer calls, want none", made)
	}

	observing.deps.consumers.consumers.SetInfoFault(nil)
	observing.deps.consumers.consumers.SetDeleteSendFault(nil)
	const control = "ses_sweep_no_grant_control"
	observing.register(t, control)
	testwait.Until(t, "the registering listener's copy to hold the record of "+control, func() (session.State, bool) {
		_, state := registering.harness.sessions.Lookup(control)
		return state, state == session.Live
	})
	observe(control)
	if names := kept(); !slices.Equal(names, []string{control}) {
		t.Fatalf("once the server answered a session consumer call of its own, the listener kept %v for its retry by name, want %s", names, control)
	}
}

func TestTheSweepDeletesTheConsumerOfASessionThatAListenerWithoutTheGrantReaped(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	shared := newSweepRigVia(t, url, url, time.Hour, heldSweepClock())
	reaping := newSweepRigVia(t, url, url, time.Hour, heldSweepClock())
	const ended = "ses_sweep_reaped_without_the_grant"
	shared.register(t, ended)
	loop := shared.startLoop(t, newSweepLoopClock())
	loop.intervals(t, 2)
	testwait.Until(t, "the reaping listener's copy to hold the record of "+ended, func() (session.State, bool) {
		_, state := reaping.harness.sessions.Lookup(ended)
		return state, state == session.Live
	})
	refused := func(string) error { return fmt.Errorf("the grant leaves the call out: %w", bus.ErrPublishDenied) }
	reaping.deps.consumers.consumers.SetInfoFault(refused)
	reaping.deps.consumers.consumers.SetDeleteSendFault(refused)
	reaping.now.advance(sweepLapse)

	reaped := reaping.harness.sessions.ReapSessions(testwait.Context(t), session.SessionReaper{
		DeleteConsumer: func(ctx context.Context, sessionID string) {
			reaping.deps.consumers.deleteConsumer(ctx, reaping.deps, sessionID, nil, nil)
		},
	})

	if reaped != 1 {
		t.Fatalf("the reaping listener deleted %d records, want %s's", reaped, ended)
	}
	if !reaping.deps.consumers.grantRefused() {
		t.Fatal("the reaping listener's consumer delete started no refusal episode")
	}
	testwait.Until(t, "the shared listener's copy to read "+ended+" gone", func() (session.State, bool) {
		_, state := shared.harness.sessions.Lookup(ended)
		return state, state == session.Gone
	})
	shared.requireConsumer(t, ended)
	floor := lastResumeRecord(t, shared.harness.client, ended)

	loop.intervals(t, 2)

	shared.requireNoConsumer(t, ended)
	if after := lastResumeRecord(t, shared.harness.client, ended); after <= floor {
		t.Fatalf("no resume record of %s was written by the delete of its consumer (newest at sequence %d, %d before it)", ended, after, floor)
	}
}

// A session whose record lapsed with no delete has its lapsed end line written once, by the delete
// of its consumer that the server accepts, which reads the session's key with no message at all:
// the sweep pass's, or the retry's by name after the pass's delete failed, or, once the retry
// failed too, the pass's that lists the consumer in the retry's interval; a pass of a listener
// that started after the lapse and so never heard it; and the session's own stop, which ends no
// registration since its record is gone, and so writes no clean_stop. A second delete of the same
// consumer writes none, and so do the passes that run while the accepted delete's answer is held.
// A delete that wrote the line and then failed, as a fresh-mode delete whose selection clear the
// bucket refused does, leaves the delete of the consumer a later registration of the session made
// to the marker that registration's stop left, which writes none. A lapse the sweep hears while a
// pass runs arms the next pass, whose delete writes the line; so does a lapse that a pass over a
// copy not to be trusted passed over.
// A record a stop or the reaper deleted leaves a marker, so the consumer delete that follows it
// writes no lapsed line beside that end's own, whichever listener's it is: another listener's pass
// or the retry after the stop's own delete failed, or this listener's delete after the session
// registered again here and stopped.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestALapsedSessionsEndLineIsWrittenOnceByTheDeleteThatTakesItsConsumer(t *testing.T) {
	newRig := func(t *testing.T) (*sweepRig, *eventlinetest.Lines) {
		t.Helper()
		lines := eventlinetest.Install(t, eventline.Listener, "sweep-lapses", time.Hour)
		url := testnats.URL(t)
		return newSweepRigVia(t, url, url, sweepRecordTTL, heldSweepClock()), lines
	}
	t.Run("a lapse whose delete lands, and a second delete", func(t *testing.T) {
		rig, lines := newRig(t)
		ctx := testwait.Context(t)
		const lapsing = "ses_sweep_lapse_lands"
		rig.register(t, lapsing)
		rig.lapse(t, lapsing)
		rig.sweep.pass(ctx)
		rig.requireNoConsumer(t, lapsing)
		requireLapsedLines(t, lines, lapsing, "once the pass deleted the consumer", 1)
		rig.sweep.lapsed(lapsing)
		if got := rig.deps.consumers.tryDelete(ctx, rig.deps, lapsing, nil, nil); got != consumerDeleted {
			t.Fatalf("the second delete of the consumer of %s came to %d, want it found gone", lapsing, got)
		}
		rig.sweep.pass(ctx)
		requireLapsedLines(t, lines, lapsing, "after a second delete and a pass", 1)
	})
	t.Run("a failed delete retried by name", func(t *testing.T) {
		rig, lines := newRig(t)
		ctx := testwait.Context(t)
		const lapsing = "ses_sweep_lapse_retried"
		rig.register(t, lapsing)
		rig.lapse(t, lapsing)
		consumers := rig.deps.consumers.consumers
		consumers.SetDeleteSendFault(func(string) error { return errors.New("the delete never reached the server") })
		rig.sweep.pass(ctx)
		consumers.SetDeleteSendFault(nil)
		rig.requireConsumer(t, lapsing)
		requireLapsedLines(t, lines, lapsing, "after the pass whose delete failed", 0)
		rig.deps.consumers.retryFailedDeletes(ctx, rig.deps, nil)
		rig.requireNoConsumer(t, lapsing)
		requireLapsedLines(t, lines, lapsing, "once the retry by name deleted the consumer", 1)
		rig.deps.consumers.retryFailedDeletes(ctx, rig.deps, nil)
		rig.sweep.pass(ctx)
		requireLapsedLines(t, lines, lapsing, "after another retry and a pass", 1)
	})
	t.Run("two failed deletes, then the pass in the second's interval", func(t *testing.T) {
		rig, lines := newRig(t)
		ctx := testwait.Context(t)
		const lapsing, other = "ses_sweep_lapse_failed_twice", "ses_sweep_lapse_other"
		rig.register(t, lapsing)
		rig.lapse(t, lapsing)
		var deletes atomic.Int32
		rig.deps.consumers.consumers.SetDeleteSendFault(func(string) error {
			if deletes.Add(1) > 2 {
				return nil
			}
			return errors.New("the delete never reached the server")
		})
		rig.sweep.pass(ctx)
		rig.requireConsumer(t, lapsing)
		rig.deps.consumers.retryFailedDeletes(ctx, rig.deps, nil)
		rig.requireConsumer(t, lapsing)
		requireLapsedLines(t, lines, lapsing, "after the pass's and the retry's failed deletes", 0)
		rig.sweep.lapsed(other)
		rig.sweep.pass(ctx)
		rig.requireNoConsumer(t, lapsing)
		requireLapsedLines(t, lines, lapsing, "once the second pass deleted the consumer", 1)
		rig.deps.consumers.retryFailedDeletes(ctx, rig.deps, nil)
		rig.sweep.pass(ctx)
		requireLapsedLines(t, lines, lapsing, "after another retry and a pass", 1)
	})
	t.Run("a delete that failed after its line", func(t *testing.T) {
		lines := eventlinetest.Install(t, eventline.Listener, "sweep-lapses", time.Hour)
		uri, admin := selectionHub(t)
		client, err := bus.ConnectOwningStream([]string{uri}, heldClient(t, bus.WithConsumerNames(consumernames.ModeFresh))...)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(client.Close)
		rig := newSessionConsumerRigOn(t, client, uri)
		freezeRegistrationBudgets(rig.deps)
		ctx := testwait.Context(t)
		const lapsing = "ses_sweep_lapse_clear_refused"
		rig.subscribe(t, consumerRegistration(lapsing, "epoch-1"))
		current, _ := freshSessionRecord(t, admin, lapsing)
		rig.dropRecord(t, lapsing)
		js, err := admin.JetStream()
		if err != nil {
			t.Fatal(err)
		}
		selection, err := js.StreamInfo("KV_"+consumernames.SessionBucket, natsgo.Context(ctx))
		if err != nil {
			t.Fatal(err)
		}
		consumers := rig.deps.consumers
		consumers.consumers.SetDeleteAnswerFault(func(name string) error {
			if name != current.Current {
				return nil
			}
			refusing := selection.Config
			refusing.MaxMsgSize = 1
			_, err := js.UpdateStream(&refusing, natsgo.Context(ctx))
			return err
		})
		if got := consumers.tryDelete(ctx, rig.deps, lapsing, nil, nil); got != consumerFailed {
			t.Fatalf("the delete of %s whose clear the bucket refused came to %d, want it failed", lapsing, got)
		}
		requireLapsedLines(t, lines, lapsing, "once the delete took the consumer and its clear was refused", 1)
		consumers.consumers.SetDeleteAnswerFault(nil)
		if _, err := js.UpdateStream(&selection.Config, natsgo.Context(ctx)); err != nil {
			t.Fatal(err)
		}
		rig.subscribe(t, consumerRegistration(lapsing, "epoch-2"))
		if held := consumersOf(t, admin, lapsing); len(held) != 1 {
			t.Fatalf("UNKNOWN: after its registration again the stream holds %v of %s, want its one new current", held, lapsing)
		}
		if err := rig.harness.sessions.Delete(ctx, lapsing); err != nil {
			t.Fatal(err)
		}
		consumers.deleteConsumer(ctx, rig.deps, lapsing, nil, nil)
		if held := consumersOf(t, admin, lapsing); len(held) != 0 {
			t.Fatalf("UNKNOWN: after the delete of its new current the stream holds %v of %s, want none", held, lapsing)
		}
		requireLapsedLines(t, lines, lapsing, "once the delete of the session's new current landed", 1)
	})
	t.Run("a lapse heard while a pass runs", func(t *testing.T) {
		rig, lines := newRig(t)
		ctx := testwait.Context(t)
		const during, before = "ses_sweep_lapse_during", "ses_sweep_lapse_before"
		rig.register(t, during)
		rig.register(t, before)
		rig.dropRecord(t, during)
		rig.dropRecord(t, before)
		rig.now.advance(sweepLapse)
		held := &atomic.Bool{}
		held.Store(true)
		rig.sweep.sessions = heldLive{sweptSessions: rig.harness.sessions, sessionID: during, held: held}
		rig.sweep.lapsed(before)
		rig.deps.consumers.beforeConsumerDelete = func(sessionID string) {
			if sessionID == before {
				rig.sweep.lapsed(during)
			}
		}
		rig.sweep.pass(ctx)
		rig.requireNoConsumer(t, before)
		rig.requireConsumer(t, during)
		requireLapsedLines(t, lines, before, "once the pass deleted the consumer", 1)
		requireLapsedLines(t, lines, during, "after the pass that heard the lapse", 0)
		held.Store(false)
		rig.sweep.pass(ctx)
		rig.requireNoConsumer(t, during)
		requireLapsedLines(t, lines, during, "once the next pass deleted the consumer", 1)
	})
	t.Run("a lapse a pass over a cold copy passed over", func(t *testing.T) {
		rig, lines := newRig(t)
		ctx := testwait.Context(t)
		const lapsing = "ses_sweep_lapse_cold"
		rig.register(t, lapsing)
		rig.lapse(t, lapsing)
		rig.sweep.sessions = coldSessions{rig.harness.sessions}
		rig.sweep.pass(ctx)
		rig.requireConsumer(t, lapsing)
		rig.sweep.sessions = rig.harness.sessions
		rig.sweep.pass(ctx)
		rig.requireNoConsumer(t, lapsing)
		requireLapsedLines(t, lines, lapsing, "once the trusted pass deleted the consumer", 1)
	})
	t.Run("a stop a listener serves after the lapse", func(t *testing.T) {
		rig, lines := newRig(t)
		ctx := testwait.Context(t)
		const lapsing = "ses_sweep_lapse_stopped"
		rig.register(t, lapsing)
		rig.lapse(t, lapsing)
		rig.deregister(t, lapsing, "")
		rig.requireNoConsumer(t, lapsing)
		lapsed := map[eventline.SessionEndHow]int{eventline.SessionEndLapsed: 1}
		lines.RequireSessionEnds(t, lapsing, "once the stop's delete took the consumer", lapsed)
		rig.deps.consumers.retryFailedDeletes(ctx, rig.deps, nil)
		rig.sweep.pass(ctx)
		lines.RequireSessionEnds(t, lapsing, "after a retry and a pass", lapsed)
	})
	t.Run("a lapse another listener's pass took, then a later registration's stop here", func(t *testing.T) {
		rig, lines := newRig(t)
		other := newSweepRigVia(t, rig.url, rig.url, sweepRecordTTL, heldSweepClock())
		ctx := testwait.Context(t)
		const lapsing = "ses_sweep_lapse_registered_again"
		rig.register(t, lapsing)
		testwait.Until(t, "the other listener's copy to hold the record of "+lapsing, func() (session.State, bool) {
			_, state := other.harness.sessions.Lookup(lapsing)
			return state, state == session.Live
		})
		rig.lapse(t, lapsing)
		other.lapse(t, lapsing)
		consumers := rig.deps.consumers.consumers
		consumers.SetDeleteSendFault(func(string) error { return errors.New("the delete never reached the server") })
		rig.sweep.pass(ctx)
		consumers.SetDeleteSendFault(nil)
		rig.requireConsumer(t, lapsing)
		other.sweep.pass(ctx)
		rig.requireNoConsumer(t, lapsing)
		lines.RequireSessionEnds(t, lapsing, "once the other listener's pass took the consumer",
			map[eventline.SessionEndHow]int{eventline.SessionEndLapsed: 1})
		rig.register(t, lapsing)
		rig.deregister(t, lapsing, "")
		rig.requireNoConsumer(t, lapsing)
		ended := map[eventline.SessionEndHow]int{eventline.SessionEndLapsed: 1, eventline.SessionEndCleanStop: 1}
		lines.RequireSessionEnds(t, lapsing, "once the later registration's stop took its consumer", ended)
		rig.deps.consumers.retryFailedDeletes(ctx, rig.deps, nil)
		rig.sweep.pass(ctx)
		lines.RequireSessionEnds(t, lapsing, "after a retry and a pass", ended)
	})
	t.Run("a listener that started after the lapse", func(t *testing.T) {
		rig, lines := newRig(t)
		ctx := testwait.Context(t)
		const lapsing = "ses_sweep_lapse_restarted"
		rig.register(t, lapsing)
		rig.lapse(t, lapsing)
		started := newSweepRigVia(t, rig.url, rig.url, sweepRecordTTL, heldSweepClock())
		testwait.Eventually(t, "the started listener's copy to finish its first read", started.harness.sessions.CacheReady)
		started.sweep.pass(ctx)
		rig.requireNoConsumer(t, lapsing)
		lapsed := map[eventline.SessionEndHow]int{eventline.SessionEndLapsed: 1}
		lines.RequireSessionEnds(t, lapsing, "once the started listener's pass took the consumer", lapsed)
		rig.sweep.pass(ctx)
		lines.RequireSessionEnds(t, lapsing, "after the pass of the listener that heard the lapse", lapsed)
	})
	t.Run("passes that run while a stop's accepted delete has no answer yet", func(t *testing.T) {
		rig, lines := newRig(t)
		other := newSweepRigVia(t, rig.url, rig.url, sweepRecordTTL, heldSweepClock())
		ctx := testwait.Context(t)
		const lapsing = "ses_sweep_lapse_answer_held"
		rig.register(t, lapsing)
		testwait.Until(t, "the other listener's copy to hold the record of "+lapsing, func() (session.State, bool) {
			_, state := other.harness.sessions.Lookup(lapsing)
			return state, state == session.Live
		})
		rig.lapse(t, lapsing)
		other.lapse(t, lapsing)
		var passed atomic.Bool
		rig.deps.consumers.consumers.SetDeleteAnswerFault(func(string) error {
			rig.sweep.pass(ctx)
			other.sweep.pass(ctx)
			passed.Store(true)
			return nil
		})
		rig.deregister(t, lapsing, "")
		rig.deps.consumers.consumers.SetDeleteAnswerFault(nil)
		if !passed.Load() {
			t.Fatal("UNKNOWN: no pass ran while the stop's delete held its answer")
		}
		rig.requireNoConsumer(t, lapsing)
		lines.RequireSessionEnds(t, lapsing, "once the stop's delete had its answer",
			map[eventline.SessionEndHow]int{eventline.SessionEndLapsed: 1})
	})
	stoppedRecord := func(t *testing.T, take func(ctx context.Context, rig, other *sweepRig)) {
		rig, lines := newRig(t)
		other := newSweepRigVia(t, rig.url, rig.url, sweepRecordTTL, heldSweepClock())
		ctx := testwait.Context(t)
		const stopped = "ses_sweep_stopped_failed_delete"
		rig.register(t, stopped)
		testwait.Until(t, "the other listener's copy to hold the record of "+stopped, func() (session.State, bool) {
			_, state := other.harness.sessions.Lookup(stopped)
			return state, state == session.Live
		})
		consumers := rig.deps.consumers.consumers
		consumers.SetDeleteSendFault(func(string) error { return errors.New("the delete never reached the server") })
		rig.deregister(t, stopped, "")
		consumers.SetDeleteSendFault(nil)
		rig.requireConsumer(t, stopped)
		ended := map[eventline.SessionEndHow]int{eventline.SessionEndCleanStop: 1}
		lines.RequireSessionEnds(t, stopped, "once the stop deleted the record", ended)
		testwait.Until(t, "the other listener's copy to read "+stopped+" gone", func() (session.State, bool) {
			_, state := other.harness.sessions.Lookup(stopped)
			return state, state == session.Gone
		})
		take(ctx, rig, other)
		rig.requireNoConsumer(t, stopped)
		lines.RequireSessionEnds(t, stopped, "once a later delete took the consumer", ended)
	}
	t.Run("a stopped record whose consumer another listener's pass takes", func(t *testing.T) {
		stoppedRecord(t, func(ctx context.Context, _, other *sweepRig) { other.sweep.pass(ctx) })
	})
	t.Run("a stopped record whose consumer the retry takes", func(t *testing.T) {
		stoppedRecord(t, func(ctx context.Context, rig, _ *sweepRig) { rig.deps.consumers.retryFailedDeletes(ctx, rig.deps, nil) })
	})
}
