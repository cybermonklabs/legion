//go:build testhooks

package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/eventline"
	"github.com/cybermonklabs/legion/packages/envoy/eventline/eventlinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/config"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func freshSweepRig(t *testing.T, uri string) *sweepRig {
	t.Helper()
	return newSweepRigVia(t, uri, uri, sweepRecordTTL, heldSweepClock(), bus.WithConsumerNames(consumernames.ModeFresh))
}

func watchFinishedDeletes(ctx context.Context, m *sessionDelivery, d *listenerDeps) *finishedDeletes {
	finished := newFinishedDeletes(ctx, m, d.sessions)
	m.consumers.SetDeleteFinished(finished.finished)
	return finished
}

func leaveDeleteOpen(t *testing.T, rig *sweepRig, admin *natsgo.Conn, sessionID, current string, del func()) {
	t.Helper()
	consumers := rig.deps.consumers.consumers
	consumers.SetDeleteSendFault(func(name string) error {
		if name == current {
			return errors.New("the delete never reached the server")
		}
		return nil
	})
	del()
	consumers.SetDeleteSendFault(nil)
	record, _ := freshSessionRecord(t, admin, sessionID)
	if record.Op == nil || record.Op.Kind != consumernames.OpDelete || record.Op.Old != current || !slices.Contains(consumersOf(t, admin, sessionID), current) {
		t.Fatalf("UNKNOWN: the record of %s is %+v; want the delete of %s open and the stream holding it", sessionID, record, current)
	}
}

func openLapsedDelete(t *testing.T, rig *sweepRig, admin *natsgo.Conn, sessionID string) string {
	t.Helper()
	rig.register(t, sessionID)
	record, _ := freshSessionRecord(t, admin, sessionID)
	rig.dropRecord(t, sessionID)
	leaveDeleteOpen(t, rig, admin, sessionID, record.Current, func() {
		if got := rig.deps.consumers.tryDelete(testwait.Context(t), rig.deps, sessionID, nil, nil); got != consumerFailed {
			t.Fatalf("UNKNOWN: the delete of %s whose request never reached the server came to %d, want it failed", sessionID, got)
		}
	})
	return record.Current
}

func retireBeside(t *testing.T, admin *natsgo.Conn, sessionID string) string {
	t.Helper()
	ctx := testwait.Context(t)
	record, revision := freshSessionRecord(t, admin, sessionID)
	js, err := jetstream.New(admin, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatal(err)
	}
	consumer, err := js.Consumer(ctx, bus.Stream, record.Current)
	if err != nil {
		t.Fatal(err)
	}
	config := consumer.CachedInfo().Config
	config.Name = consumernames.FreshName(consumernames.SessionPrefix)
	config.Durable = config.Name
	if _, err := js.CreateConsumer(ctx, bus.Stream, config); err != nil {
		t.Fatal(err)
	}
	record.Retired = append(record.Retired, config.Name)
	if _, err := consumernames.NewKVStore(bus.ConnRequester{Conn: admin}).Write(ctx, sessionID, record, revision); err != nil {
		t.Fatal(err)
	}
	return record.Current
}

var lapsedOnce = map[eventline.SessionEndHow]int{eventline.SessionEndLapsed: 1}

var noEnds = map[eventline.SessionEndHow]int{}

// A pass whose delete of a lapsed session's consumer fails before it reaches the server leaves that
// delete open, and the same pass's cleanup of the session's retired names, whose selection step
// finishes it first, takes the consumer: the session has one lapsed line, decided from its key once
// the cleanup returned. The retry by name of the failed delete, and the pass after it, find the
// consumer gone and write none. A cleanup that dropped the delete it finished writes none at all.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestAPassWhoseCleanupFinishesItsOwnFailedDeleteWritesOneLapsedLine(t *testing.T) {
	lines := eventlinetest.Install(t, eventline.Listener, "finished-deletes", time.Hour)
	uri, admin := selectionHub(t)
	rig := freshSweepRig(t, uri)
	ctx := testwait.Context(t)
	finished := watchFinishedDeletes(ctx, rig.deps.consumers, rig.deps)
	t.Cleanup(finished.running.Wait)
	const lapsing = "ses_finished_same_pass"
	rig.register(t, lapsing)
	current := retireBeside(t, admin, lapsing)
	rig.lapse(t, lapsing)
	consumers := rig.deps.consumers.consumers
	var deletes atomic.Int32
	consumers.SetDeleteSendFault(func(name string) error {
		if name == current && deletes.Add(1) == 1 {
			return errors.New("the delete never reached the server")
		}
		return nil
	})
	t.Cleanup(func() { consumers.SetDeleteSendFault(nil) })
	rig.sweep.pass(ctx)
	finished.running.Wait()
	if sent := deletes.Load(); sent != 2 {
		t.Fatalf("UNKNOWN: the pass sent %d deletes of %s; want its own, which failed, and its cleanup's", sent, current)
	}
	if held := consumersOf(t, admin, lapsing); len(held) != 0 {
		t.Fatalf("after the pass the stream holds %v of %s; want none", held, lapsing)
	}
	lines.RequireSessionEnds(t, lapsing, "once the pass's cleanup finished the delete its own delete left open", lapsedOnce)
	rig.deps.consumers.retryFailedDeletes(ctx, rig.deps, nil)
	rig.sweep.pass(ctx)
	finished.running.Wait()
	lines.RequireSessionEnds(t, lapsing, "after the retry by name and another pass", lapsedOnce)
}

// A consumer call of another listener whose selection step finishes the delete a lapsed session's
// sweep left open writes the session's one lapsed line, on that listener, from its own read of the
// key: an info read, which then finds no current, and a registration's create, which makes the
// session a fresh current. bus's TestEveryFreshCallButDeleteTellsOfTheDeleteItsSelectionFinished
// holds every call that finishes such a delete to telling the hook. The same call again writes
// none, and neither does the first listener's retry by name of its failed delete, which finds the
// consumer gone; a call that made the session a fresh current is left out of that retry, which
// would take that current as a registration whose entry never landed.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestAnotherListenersCallThatFinishesALapsedSessionsDeleteWritesOneLapsedLine(t *testing.T) {
	lines := eventlinetest.Install(t, eventline.Listener, "finished-deletes", time.Hour)
	uri, admin := selectionHub(t)
	deleting, finishing := freshSweepRig(t, uri), freshSweepRig(t, uri)
	ctx := testwait.Context(t)
	deletingWatch := watchFinishedDeletes(ctx, deleting.deps.consumers, deleting.deps)
	finishingWatch := watchFinishedDeletes(ctx, finishing.deps.consumers, finishing.deps)
	wait := func() { deletingWatch.running.Wait(); finishingWatch.running.Wait() }
	t.Cleanup(wait)
	for _, c := range []struct {
		name    string
		creates bool
		call    func(consumers *bus.SessionConsumers, sessionID string) error
	}{
		{"Info", false, func(consumers *bus.SessionConsumers, sessionID string) error {
			_, err := consumers.Info(ctx, sessionID)
			return err
		}},
		{"Ensure", true, func(consumers *bus.SessionConsumers, sessionID string) error {
			_, err := consumers.Ensure(ctx, sessionID, sessionConsumerFilter(sessionID, nil), 0)
			return err
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			lapsing := "ses_finished_" + strings.ToLower(c.name)
			current := openLapsedDelete(t, deleting, admin, lapsing)
			err := c.call(finishing.deps.consumers.consumers, lapsing)
			wait()
			if slices.Contains(consumersOf(t, admin, lapsing), current) {
				t.Fatalf("after the other listener's %s, which answered %v, the stream still holds %s", c.name, err, current)
			}
			lines.RequireSessionEnds(t, lapsing, fmt.Sprintf("once the other listener's %s, which answered %v, finished the delete", c.name, err), lapsedOnce)
			_ = c.call(finishing.deps.consumers.consumers, lapsing)
			if !c.creates {
				deleting.deps.consumers.retryFailedDeletes(ctx, deleting.deps, nil)
			}
			wait()
			lines.RequireSessionEnds(t, lapsing, "after the call again and the retry by name", lapsedOnce)
		})
	}
}

// A finished delete writes no lapsed line where no lapse ended the session, or where the call that
// finished it took no consumer: a stop's marker on the key, where the stop wrote its own end, a
// delete the server refused, which a later call finishes and decides once, a consumer the server
// no longer held, and a cleanup of the session's retired names alone.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestAFinishedDeleteWritesNoLapsedLineWithoutALapseOrADeleteItTook(t *testing.T) {
	lines := eventlinetest.Install(t, eventline.Listener, "finished-deletes", time.Hour)
	uri, admin := selectionHub(t)
	deleting, finishing := freshSweepRig(t, uri), freshSweepRig(t, uri)
	ctx := testwait.Context(t)
	deletingWatch := watchFinishedDeletes(ctx, deleting.deps.consumers, deleting.deps)
	finishingWatch := watchFinishedDeletes(ctx, finishing.deps.consumers, finishing.deps)
	wait := func() { deletingWatch.running.Wait(); finishingWatch.running.Wait() }
	t.Cleanup(wait)
	info := func(sessionID string) error {
		_, err := finishing.deps.consumers.consumers.Info(ctx, sessionID)
		return err
	}
	t.Run("a stop's marker", func(t *testing.T) {
		const stopped = "ses_finished_stopped"
		deleting.register(t, stopped)
		record, _ := freshSessionRecord(t, admin, stopped)
		leaveDeleteOpen(t, deleting, admin, stopped, record.Current, func() { deleting.deregister(t, stopped, "") })
		ended := map[eventline.SessionEndHow]int{eventline.SessionEndCleanStop: 1}
		lines.RequireSessionEnds(t, stopped, "once the stop deleted the record", ended)
		err := info(stopped)
		wait()
		if slices.Contains(consumersOf(t, admin, stopped), record.Current) {
			t.Fatalf("UNKNOWN: after the other listener's info read, which answered %v, the stream still holds %s", err, record.Current)
		}
		lines.RequireSessionEnds(t, stopped, "once the other listener's info read finished the stop's delete", ended)
		deleting.deps.consumers.retryFailedDeletes(ctx, deleting.deps, nil)
		wait()
		lines.RequireSessionEnds(t, stopped, "after the retry by name", ended)
	})
	t.Run("a finishing delete the server refuses", func(t *testing.T) {
		const lapsing = "ses_finished_refused"
		current := openLapsedDelete(t, deleting, admin, lapsing)
		consumers := finishing.deps.consumers.consumers
		consumers.SetDeleteSendFault(func(name string) error {
			if name == current {
				return fmt.Errorf("the grant leaves the call out: %w", bus.ErrPublishDenied)
			}
			return nil
		})
		err := info(lapsing)
		consumers.SetDeleteSendFault(nil)
		wait()
		if err == nil || !slices.Contains(consumersOf(t, admin, lapsing), current) {
			t.Fatalf("UNKNOWN: the info read whose delete was refused answered %v, the stream holding %s: %t; want an error and the consumer held",
				err, current, slices.Contains(consumersOf(t, admin, lapsing), current))
		}
		lines.RequireSessionEnds(t, lapsing, "after the refused delete", noEnds)
		err = info(lapsing)
		wait()
		lines.RequireSessionEnds(t, lapsing, fmt.Sprintf("once the next info read, which answered %v, finished the delete", err), lapsedOnce)
	})
	t.Run("a finishing delete that finds the consumer gone", func(t *testing.T) {
		const lapsing = "ses_finished_gone"
		current := openLapsedDelete(t, deleting, admin, lapsing)
		js, err := admin.JetStream()
		if err != nil {
			t.Fatal(err)
		}
		if err := js.DeleteConsumer(bus.Stream, current); err != nil {
			t.Fatal(err)
		}
		err = info(lapsing)
		wait()
		lines.RequireSessionEnds(t, lapsing, fmt.Sprintf("after an info read, which answered %v, found the consumer gone", err), noEnds)
	})
	t.Run("a cleanup of retired names alone", func(t *testing.T) {
		const lapsing = "ses_finished_retired_only"
		deleting.register(t, lapsing)
		retireBeside(t, admin, lapsing)
		deleting.dropRecord(t, lapsing)
		deleted, err := finishing.deps.consumers.consumers.CleanRetired(ctx, lapsing)
		wait()
		if err != nil || deleted != 1 {
			t.Fatalf("UNKNOWN: CleanRetired of %s = %d, %v; want its one retired name deleted", lapsing, deleted, err)
		}
		lines.RequireSessionEnds(t, lapsing, "after a cleanup of its retired name alone", noEnds)
	})
}

// A delete that a clean stop or a sweep leaves open, and that a call of another listener finishes,
// counts what the consumer owed once, expired under session_gone, with one line, on the listener
// that finished it, and before that call returns: the finishing listener's stop has begun, so its
// read of the session's key fails. The failed delete counts nothing, and neither does the same call
// again or the retry by name.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestAFinishedDeleteCountsWhatItsConsumerOwedOnce(t *testing.T) {
	const owed = 2
	uri, admin := selectionHub(t)
	deleting, finishing := freshSweepRig(t, uri), freshSweepRig(t, uri)
	ctx := testwait.Context(t)
	stopping, stop := context.WithCancel(context.Background())
	stop()
	watch := watchFinishedDeletes(stopping, finishing.deps.consumers, finishing.deps)
	t.Cleanup(watch.running.Wait)
	for _, row := range []struct {
		name   string
		delete func(t *testing.T, sessionID, current string)
	}{
		{"a clean stop", func(t *testing.T, sessionID, current string) {
			leaveDeleteOpen(t, deleting, admin, sessionID, current, func() { deleting.deregister(t, sessionID, "") })
		}},
		{"the sweep", func(t *testing.T, sessionID, current string) {
			deleting.lapse(t, sessionID)
			leaveDeleteOpen(t, deleting, admin, sessionID, current, func() { deleting.sweep.pass(ctx) })
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			lines := eventlinetest.Install(t, eventline.Listener, "finished-deletes", time.Hour)
			deleted, finished := metrics.New(), metrics.New()
			deleting.deps.consumers.outcomes, finishing.deps.consumers.outcomes = newDeliveryOutcomes(deleted), newDeliveryOutcomes(finished)
			sessionID := "ses_finished_owed_" + id.New()
			row.delete(t, sessionID, registerOwed(t, deleting, admin, sessionID, owed))
			counted := func(when string, want float64) {
				t.Helper()
				requireCounts(t, deleted, outcomeCounts{outcomeSeries(outcomeExpired): 0, expirySeries(expirySessionGone): 0})
				requireSessionGoneOnce(t, when, finished, lines, sessionID, want)
			}
			counted("while the delete is open", 0)
			for _, when := range []string{"once another listener's info read finished the delete", "after the same read again"} {
				if _, err := finishing.deps.consumers.consumers.Info(ctx, sessionID); !errors.Is(err, bus.ErrSessionConsumerNotFound) {
					t.Fatalf("the info read answered %v, want %v", err, bus.ErrSessionConsumerNotFound)
				}
				counted(when, owed)
			}
			deleting.deps.consumers.retryFailedDeletes(ctx, deleting.deps, nil)
			counted("after the retry by name", owed)
		})
	}
	t.Run("the same listener's retry, whose read of the position finishes the delete", func(t *testing.T) {
		lines := eventlinetest.Install(t, eventline.Listener, "finished-deletes", time.Hour)
		retrying, met := freshSweepRig(t, uri), metrics.New()
		relays := startUnownedRelayRig(t, retrying.sessionConsumerRig, uri, nil).relays
		known := openKnownSessionsOn(t, retrying.harness.client.Conn, time.Now)
		retrying.deps.known, retrying.deps.delivery.known, relays.cfg.known = known, known, known
		watch := watchFinishedDeletes(stopping, retrying.deps.consumers, retrying.deps)
		t.Cleanup(watch.running.Wait)
		retrying.deps.consumers.outcomes = newDeliveryOutcomes(met)
		sessionID := "ses_finished_owed_" + id.New()
		current := registerOwed(t, retrying, admin, sessionID, owed)
		leaveDeleteOpen(t, retrying, admin, sessionID, current, func() { retrying.deregister(t, sessionID, "") })
		requireSessionGoneOnce(t, "while the delete is open", met, lines, sessionID, 0)
		for _, when := range []string{"after the retry by name", "after the next retry"} {
			retrying.deps.consumers.retryFailedDeletes(ctx, retrying.deps, nil)
			if left := consumersOf(t, admin, sessionID); slices.Contains(left, current) {
				t.Fatalf("%s the stream still holds %s", when, current)
			}
			requireSessionGoneOnce(t, when, met, lines, sessionID, owed)
		}
	})
}

func registerOwed(t *testing.T, rig *sweepRig, admin *natsgo.Conn, sessionID string, owed uint64) (current string) {
	t.Helper()
	rig.register(t, sessionID)
	for range owed {
		publish(t, rig.harness.client, newEnvelope("agent", contracts.LegacyAgentSubject(sessionID), "owed"))
	}
	testwait.Eventually(t, "the session's consumer to owe every message", func() bool {
		info, err := rig.consumers.Info(testwait.Context(t), sessionID)
		return err == nil && info.NumPending == owed
	})
	record, _ := freshSessionRecord(t, admin, sessionID)
	return record.Current
}

func requireSessionGoneOnce(t *testing.T, when string, met *metrics.Registry, lines *eventlinetest.Lines, sessionID string, want float64) {
	t.Helper()
	requireCounts(t, met, outcomeCounts{outcomeSeries(outcomeExpired): want, expirySeries(expirySessionGone): want})
	var messages, wanted []any
	for _, entry := range lines.Entries(t) {
		if entry["event"] == "envoy.delivery" && entry["outcome"] == "expired" && entry["reason"] == "session_gone" && entry["recipient"] == sessionID {
			messages = append(messages, entry["messages"])
		}
	}
	if want > 0 {
		wanted = []any{want}
	}
	if !slices.Equal(messages, wanted) {
		t.Errorf("%s the session_gone lines hold the messages %v, want %v", when, messages, wanted)
	}
}

// A finished delete whose read of the session's key does not answer writes no line, as an accepted
// delete whose answer was lost writes none: here every read does not, since the decisions'
// context has ended, as the listener's stop ends it.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestAFinishedDeleteWhoseReadOfTheKeyFailsWritesNoLine(t *testing.T) {
	lines := eventlinetest.Install(t, eventline.Listener, "finished-deletes", time.Hour)
	uri, admin := selectionHub(t)
	rig := freshSweepRig(t, uri)
	ended, end := context.WithCancel(context.Background())
	end()
	finished := watchFinishedDeletes(ended, rig.deps.consumers, rig.deps)
	t.Cleanup(finished.running.Wait)
	const lapsing = "ses_finished_unread"
	current := openLapsedDelete(t, rig, admin, lapsing)
	if _, err := rig.deps.consumers.consumers.Info(testwait.Context(t), lapsing); !errors.Is(err, bus.ErrSessionConsumerNotFound) {
		t.Fatalf("the info read that finished the delete answered %v, want %v", err, bus.ErrSessionConsumerNotFound)
	}
	finished.running.Wait()
	if slices.Contains(consumersOf(t, admin, lapsing), current) {
		t.Fatalf("UNKNOWN: after the info read the stream still holds %s", current)
	}
	lines.RequireSessionEnds(t, lapsing, "after a finished delete whose read failed", noEnds)
}

// A finished delete's read of the session's key comes after the call that finished it has
// returned, and waits for nothing that call's caller holds: an info read made under the session's
// lock, as a relay's restart makes it, returns while the read is held, and the line is written once
// the read is let go, with that lock still held. A decision made on the call's own goroutine would
// hold the info read until the give-up.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestAFinishedDeletesReadComesAfterItsCallReturnedAndTakesNoLock(t *testing.T) {
	lines := eventlinetest.Install(t, eventline.Listener, "finished-deletes", time.Hour)
	uri, admin := selectionHub(t)
	rig := freshSweepRig(t, uri)
	ctx := testwait.Context(t)
	finished := watchFinishedDeletes(ctx, rig.deps.consumers, rig.deps)
	reached, release := make(chan string, 1), make(chan struct{})
	finished.beforeRead = func(sessionID string) {
		reached <- sessionID
		<-release
	}
	releaseRead := sync.OnceFunc(func() { close(release) })
	t.Cleanup(finished.running.Wait)
	t.Cleanup(releaseRead)
	const lapsing = "ses_finished_held_read"
	openLapsedDelete(t, rig, admin, lapsing)
	unlock := rig.deps.consumers.locks.lock(lapsing)
	defer unlock()
	var err error
	testwait.Returns(t, "the info read that finished the delete, while the delete's read of the key is held", func() {
		_, err = rig.deps.consumers.consumers.Info(ctx, lapsing)
	})
	if !errors.Is(err, bus.ErrSessionConsumerNotFound) {
		t.Fatalf("the info read that finished the delete answered %v, want %v", err, bus.ErrSessionConsumerNotFound)
	}
	if got := testwait.Receive(t, "the finished delete's decision to reach its read", reached); got != lapsing {
		t.Fatalf("the decision read the key of %s, want %s", got, lapsing)
	}
	lines.RequireSessionEnds(t, lapsing, "while the read is held", noEnds)
	releaseRead()
	finished.running.Wait()
	lines.RequireSessionEnds(t, lapsing, "once the read was let go, the session's lock still held", lapsedOnce)
}

// A listener decides the deletes its consumer calls finish from the start of its consumer naming
// (startConsumerNaming), which comes before its first consumer call.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestAListenerDecidesTheDeletesItsCallsFinishFromItsConsumerNamingsStart(t *testing.T) {
	lines := eventlinetest.Install(t, eventline.Listener, "finished-deletes", time.Hour)
	uri, admin := selectionHub(t)
	rig := freshSweepRig(t, uri)
	ctx := testwait.Context(t)
	finished := newFinishedDeletes(ctx, rig.deps.consumers, rig.deps.sessions)
	t.Cleanup(finished.running.Wait)
	converted := func(err error) { t.Errorf("the fresh naming mode stopped the listener: %v", err) }
	if err := startConsumerNaming(config.Service{}, rig.deps.consumers.consumers, finished, rig.deps.client, metrics.New(), rig.harness.config.logger, converted); err != nil {
		t.Fatalf("start the consumer naming: %v", err)
	}
	const lapsing = "ses_finished_after_naming"
	current := openLapsedDelete(t, rig, admin, lapsing)
	if _, err := rig.deps.consumers.consumers.Info(ctx, lapsing); !errors.Is(err, bus.ErrSessionConsumerNotFound) {
		t.Fatalf("the info read that finished the delete answered %v, want %v", err, bus.ErrSessionConsumerNotFound)
	}
	finished.running.Wait()
	if slices.Contains(consumersOf(t, admin, lapsing), current) {
		t.Fatalf("UNKNOWN: after the info read the stream still holds %s", current)
	}
	lines.RequireSessionEnds(t, lapsing, "once the info read finished the delete", lapsedOnce)
}

// A read of a session consumer's floor (bus.Client.SessionReadFloor, as a held copy's decision, a
// takeover's start and an agent message with no record make it) whose selection step finishes the
// delete a lapsed session's sweep left open writes the session's one lapsed line: it asks for the
// consumer over the session consumers' client, which the start of the consumer naming hooks
// (startConsumerNaming). The same read again writes none, and neither does the retry by
// name of the failed delete, which finds the consumer gone.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestAFloorReadThatFinishesALapsedSessionsDeleteWritesOneLapsedLine(t *testing.T) {
	lines := eventlinetest.Install(t, eventline.Listener, "finished-deletes", time.Hour)
	uri, admin := selectionHub(t)
	rig := freshSweepRig(t, uri)
	ctx := testwait.Context(t)
	finished := newFinishedDeletes(ctx, rig.deps.consumers, rig.deps.sessions)
	t.Cleanup(finished.running.Wait)
	converted := func(err error) { t.Errorf("the fresh naming mode stopped the listener: %v", err) }
	if err := startConsumerNaming(config.Service{}, rig.deps.consumers.consumers, finished, rig.deps.client, metrics.New(), rig.harness.config.logger, converted); err != nil {
		t.Fatalf("start the consumer naming: %v", err)
	}
	const lapsing = "ses_finished_by_floor_read"
	current := openLapsedDelete(t, rig, admin, lapsing)
	read := func() error {
		_, _, err := rig.deps.client.SessionReadFloor(ctx, lapsing)
		return err
	}
	err := read()
	finished.running.Wait()
	if slices.Contains(consumersOf(t, admin, lapsing), current) {
		t.Fatalf("UNKNOWN: after the floor read, which answered %v, the stream still holds %s", err, current)
	}
	lines.RequireSessionEnds(t, lapsing, fmt.Sprintf("once the floor read, which answered %v, finished the delete", err), lapsedOnce)
	err = read()
	rig.deps.consumers.retryFailedDeletes(ctx, rig.deps, nil)
	finished.running.Wait()
	lines.RequireSessionEnds(t, lapsing, fmt.Sprintf("after the floor read again, which answered %v, and the retry by name", err), lapsedOnce)
}

func TestADeleteWhoseAnswerIsLostCountsWhatItsConsumerOwedOnce(t *testing.T) {
	t.Parallel()
	unanswered := func(string) error { return fmt.Errorf("the answer is lost: %w", context.DeadlineExceeded) }
	unsent := func(string) error { return errors.New("the delete never reached the server") }
	for _, tt := range []struct {
		name    string
		id      string
		fail    func(consumers *bus.SessionConsumers)
		returns bool
		settles bool
		want    float64
	}{
		{name: "the server made the delete", id: "ses_owed_made", want: 1,
			fail: func(consumers *bus.SessionConsumers) { consumers.SetDeleteAnswerFault(unanswered) }},
		{name: "the delete never reached the server", id: "ses_owed_unsent", want: 1,
			fail: func(consumers *bus.SessionConsumers) { consumers.SetDeleteSendFault(unsent) }},
		{name: "the session registered again before the retry", id: "ses_owed_back", returns: true, want: 0,
			fail: func(consumers *bus.SessionConsumers) { consumers.SetDeleteAnswerFault(unanswered) }},
		{name: "the session registered again, read the message and left before the retry", id: "ses_owed_read", returns: true, settles: true, want: 0,
			fail: func(consumers *bus.SessionConsumers) { consumers.SetDeleteAnswerFault(unanswered) }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rig := newSessionConsumerRig(t)
			met := metrics.New()
			rig.deps.consumers.outcomes = newDeliveryOutcomes(met)
			consumers := rig.deps.consumers.consumers
			rig.subscribe(t, consumerRegistration(tt.id, "epoch-1"))
			publish(t, rig.harness.client, newEnvelope("agent", contracts.LegacyAgentSubject(tt.id), "owed"))
			testwait.Until(t, "the consumer of "+tt.id+" to owe the message", func() (uint64, bool) {
				info, err := rig.consumers.Info(testwait.Context(t), tt.id)
				if err != nil {
					return 0, false
				}
				return info.NumPending, info.NumPending == 1
			})

			leave := func() {
				t.Helper()
				tt.fail(consumers)
				rig.deregister(t, tt.id, "")
				consumers.SetDeleteAnswerFault(nil)
				consumers.SetDeleteSendFault(nil)
				requireCounts(t, met, outcomeCounts{expirySeries(expirySessionGone): 0, outcomeSeries(outcomeExpired): 0})
			}
			leave()

			if tt.returns {
				rig.subscribe(t, consumerRegistration(tt.id, "epoch-2"))
			}
			if tt.settles {
				rig.settle(t, tt.id, 1)
				leave()
			}
			for range 2 {
				rig.deps.consumers.retryFailedDeletes(testwait.Context(t), rig.deps, nil)
				requireCounts(t, met, outcomeCounts{expirySeries(expirySessionGone): tt.want, outcomeSeries(outcomeExpired): tt.want})
			}
		})
	}
}
