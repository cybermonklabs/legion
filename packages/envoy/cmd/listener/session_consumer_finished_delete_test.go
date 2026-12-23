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

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/eventline/eventlinetest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// freshSweepRig is a sweep rig (newSweepRigVia) in the fresh naming mode on uri, a selection hub's
// (selectionHub), whose connections all name session consumers by the selection bucket.
func freshSweepRig(t *testing.T, uri string) *sweepRig {
	t.Helper()
	return newSweepRigVia(t, uri, uri, sweepRecordTTL, heldSweepClock(), bus.WithConsumerNames(consumernames.ModeFresh))
}

// leaveDeleteOpen runs del, a delete of sessionID's consumer current, with every delete request
// rig sends for current failing before it reaches the server, and fails the row unless the
// session's selection record then holds that delete open while the stream still holds current.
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

// openLapsedDelete registers sessionID on rig, drops its record as the bucket's maximum age drops
// one (dropRecord), and has rig's delete of its consumer fail before the request reaches the
// server (leaveDeleteOpen). It answers the consumer.
func openLapsedDelete(t *testing.T, rig *sweepRig, admin *natsgo.Conn, sessionID string) string {
	t.Helper()
	rig.register(t, sessionID)
	record, _ := freshSessionRecord(t, admin, sessionID)
	rig.dropRecord(t, sessionID)
	leaveDeleteOpen(t, rig, admin, sessionID, record.Current, func() {
		if got := rig.deps.consumers.tryDelete(testwait.Context(t), rig.deps, sessionID, nil); got != consumerFailed {
			t.Fatalf("UNKNOWN: the delete of %s whose request never reached the server came to %d, want it failed", sessionID, got)
		}
	})
	return record.Current
}

// retireBeside makes a consumer of sessionID beside its current, as a replacement whose
// predecessor's delete failed leaves one, and names it retired in the session's record, so the
// stream holds two consumers of the session and a fresh pass cleans its retired names
// (cleanRetired). It answers the current.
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

// lapsedOnce is the end lines of a session that lapsed, written once.
var lapsedOnce = map[eventline.SessionEndHow]int{eventline.SessionEndLapsed: 1}

// noEnds is the end lines of a session with none.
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
	requireSessionEnds(t, lines, lapsing, "once the pass's cleanup finished the delete its own delete left open,", lapsedOnce)
	rig.deps.consumers.retryFailedDeletes(ctx, rig.deps)
	rig.sweep.pass(ctx)
	finished.running.Wait()
	requireSessionEnds(t, lines, lapsing, "after the retry by name and another pass,", lapsedOnce)
}

// finishingConsumerCalls is each call of a listener's session consumers but Delete whose selection
// step finishes a delete an earlier call left open: a relay's info read and restarts, a filter
// write, a registration's and a repair's creates, and the sweep's cleanup. creates says the call
// makes the session a fresh current.
var finishingConsumerCalls = []struct {
	name    string
	creates bool
	call    func(ctx context.Context, consumers *bus.SessionConsumers, sessionID string) error
}{
	{"Info", false, func(ctx context.Context, consumers *bus.SessionConsumers, sessionID string) error {
		_, err := consumers.Info(ctx, sessionID)
		return err
	}},
	{"UpdateFilter", false, func(ctx context.Context, consumers *bus.SessionConsumers, sessionID string) error {
		return consumers.UpdateFilter(ctx, sessionID, sessionConsumerFilter(sessionID, nil))
	}},
	{"RestartAtFloor", false, func(ctx context.Context, consumers *bus.SessionConsumers, sessionID string) error {
		_, err := consumers.RestartAtFloor(ctx, sessionID, sessionConsumerFilter(sessionID, nil))
		return err
	}},
	{"RestartAtFloorDroppingRequests", false, func(ctx context.Context, consumers *bus.SessionConsumers, sessionID string) error {
		_, err := consumers.RestartAtFloorDroppingRequests(ctx, sessionID, sessionConsumerFilter(sessionID, nil))
		return err
	}},
	{"CleanRetired", false, func(ctx context.Context, consumers *bus.SessionConsumers, sessionID string) error {
		_, err := consumers.CleanRetired(ctx, sessionID)
		return err
	}},
	{"Ensure", true, func(ctx context.Context, consumers *bus.SessionConsumers, sessionID string) error {
		_, err := consumers.Ensure(ctx, sessionID, sessionConsumerFilter(sessionID, nil), 0)
		return err
	}},
	{"EnsureAfterStop", true, func(ctx context.Context, consumers *bus.SessionConsumers, sessionID string) error {
		_, err := consumers.EnsureAfterStop(ctx, sessionID, sessionConsumerFilter(sessionID, nil), 0)
		return err
	}},
	{"Prepare", true, func(ctx context.Context, consumers *bus.SessionConsumers, sessionID string) error {
		_, _, err := consumers.Prepare(ctx, sessionID, sessionConsumerFilter(sessionID, nil), 0, 0, false)
		return err
	}},
}

// A consumer call of another listener whose selection step finishes the delete a lapsed session's
// sweep left open writes the session's one lapsed line, on that listener, from its own read of the
// key, whichever call it is. The same call again writes none, and neither does the first
// listener's retry by name of its failed delete, which finds the consumer gone; a call that made
// the session a fresh current is left out of that retry, which would take that current as a
// registration whose entry never landed.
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
	for _, c := range finishingConsumerCalls {
		t.Run(c.name, func(t *testing.T) {
			lapsing := "ses_finished_" + strings.ToLower(c.name)
			current := openLapsedDelete(t, deleting, admin, lapsing)
			err := c.call(ctx, finishing.deps.consumers.consumers, lapsing)
			wait()
			if slices.Contains(consumersOf(t, admin, lapsing), current) {
				t.Fatalf("after the other listener's %s, which answered %v, the stream still holds %s", c.name, err, current)
			}
			requireSessionEnds(t, lines, lapsing, fmt.Sprintf("once the other listener's %s, which answered %v, finished the delete,", c.name, err), lapsedOnce)
			_ = c.call(ctx, finishing.deps.consumers.consumers, lapsing)
			if !c.creates {
				deleting.deps.consumers.retryFailedDeletes(ctx, deleting.deps)
			}
			wait()
			requireSessionEnds(t, lines, lapsing, "after the call again and the retry by name,", lapsedOnce)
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
		requireSessionEnds(t, lines, stopped, "once the stop deleted the record,", ended)
		err := info(stopped)
		wait()
		if slices.Contains(consumersOf(t, admin, stopped), record.Current) {
			t.Fatalf("UNKNOWN: after the other listener's info read, which answered %v, the stream still holds %s", err, record.Current)
		}
		requireSessionEnds(t, lines, stopped, "once the other listener's info read finished the stop's delete,", ended)
		deleting.deps.consumers.retryFailedDeletes(ctx, deleting.deps)
		wait()
		requireSessionEnds(t, lines, stopped, "after the retry by name,", ended)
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
		requireSessionEnds(t, lines, lapsing, "after the refused delete,", noEnds)
		err = info(lapsing)
		wait()
		requireSessionEnds(t, lines, lapsing, fmt.Sprintf("once the next info read, which answered %v, finished the delete,", err), lapsedOnce)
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
		requireSessionEnds(t, lines, lapsing, fmt.Sprintf("after an info read, which answered %v, found the consumer gone,", err), noEnds)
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
		requireSessionEnds(t, lines, lapsing, "after a cleanup of its retired name alone,", noEnds)
	})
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
	requireSessionEnds(t, lines, lapsing, "after a finished delete whose read failed,", noEnds)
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
	requireSessionEnds(t, lines, lapsing, "while the read is held,", noEnds)
	releaseRead()
	finished.running.Wait()
	requireSessionEnds(t, lines, lapsing, "once the read was let go, the session's lock still held,", lapsedOnce)
}

// Every listener decides the deletes its consumer calls finish from the start of its sweep's loop
// (startSessionConsumerSweep), an edge listener's included, and decides one a call finished before
// that start, while /v1 already served, at it.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestAListenerDecidesADeleteItsCallFinishedBeforeItsSweepLoopStarted(t *testing.T) {
	lines := eventlinetest.Install(t, eventline.Listener, "finished-deletes", time.Hour)
	uri, admin := selectionHub(t)
	for _, edge := range []bool{false, true} {
		kind := map[bool]string{false: "shared", true: "edge"}[edge]
		t.Run("an "+kind+" listener", func(t *testing.T) {
			rig := freshSweepRig(t, uri)
			if edge {
				rig.sweep = newSessionConsumerSweep(testEdgeGrant(t, metrics.New()), rig.deps.consumers, rig.harness.sessions, rig.deps, &sessionRelays{}, rig.harness.config.logger)
			}
			lapsing := "ses_finished_before_loop_" + kind
			current := openLapsedDelete(t, rig, admin, lapsing)
			if _, err := rig.deps.consumers.consumers.Info(testwait.Context(t), lapsing); !errors.Is(err, bus.ErrSessionConsumerNotFound) {
				t.Fatalf("the info read that finished the delete answered %v, want %v", err, bus.ErrSessionConsumerNotFound)
			}
			if slices.Contains(consumersOf(t, admin, lapsing), current) {
				t.Fatalf("UNKNOWN: after the info read the stream still holds %s", current)
			}
			requireSessionEnds(t, lines, lapsing, "before the sweep's loop started,", noEnds)
			rig.startLoop(t, newSweepLoopClock())
			testwait.Eventually(t, "the lapsed line of "+lapsing+" once the sweep's loop started", func() bool {
				return sessionEnds(t, lines, lapsing)[eventline.SessionEndLapsed] > 0
			})
			requireSessionEnds(t, lines, lapsing, "once the sweep's loop started,", lapsedOnce)
		})
	}
}
