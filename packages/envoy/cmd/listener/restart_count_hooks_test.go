//go:build testhooks

package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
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
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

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
	gone = r.info(t)
	failed := r.goneAtItsRecord(t, r.hold.Cut)
	r.hold.Restore()
	if failed.pull != nil || failed.outcome != relayReconnected || !bus.Reconnected(testwait.Context(t), r.run.connLost) {
		t.Fatalf("the plant did not take: the restart that lost its connection after its first update = %+v, %v", failed, r.run.connLost)
	}
	return gone, held
}

func (r *restartRig) goneAtItsRecord(t *testing.T, ends func()) landedRestart {
	t.Helper()
	return r.goneAtItsRecordBy(t, func() { r.vanishes(t) }, ends)
}

func (r *restartRig) goneAtItsRecordBy(t *testing.T, goes, ends func()) landedRestart {
	t.Helper()
	record, consumers := bus.SessionResumeSubject(landedCreateSession), r.deps.consumers.consumers
	if r.mode == consumernames.ModeFresh {
		record = "$KV." + consumernames.SessionBucket + "."
	}
	consumers.SetRequeueFault(func() bool { goes(); r.stall.stallFirst(1, record); return false })
	defer consumers.SetRequeueFault(nil)
	restarted := make(chan landedRestart, 1)
	go func() {
		start, pull, outcome := r.relays.restart(testwait.Context(t), r.run)
		restarted <- landedRestart{start: start, pull: pull, outcome: outcome}
	}()
	testwait.Next(t, "the write of the session's record to get no answer", &r.stall.dropped, func(request droppedRequest) bool { return strings.HasPrefix(request.subject, record) })
	ends()
	return testwait.Receive(t, "the restart to end", restarted)
}

func (r *restartRig) recordsFirst(t *testing.T, does func()) {
	t.Helper()
	consumers := r.deps.consumers.consumers
	consumers.SetRecordFault(func(string) error {
		consumers.SetRecordFault(nil)
		does()
		_, err := r.harness.client.JS().Publish(bus.SessionResumeSubject(landedCreateSession), []byte("{}"))
		r.reads(t, byStart)
		return err
	})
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
		{name: "the consumer is gone at the first of the two updates of the relay's restart, the write of the session's record gets no answer, and a registration makes it", only: consumernames.ModeFresh, want: []countedRestart{{reason: lost, from: byRegistration}}, play: func(t *testing.T, r *restartRig) {
			r.leavesMessage(t)
			failed := r.goneAtItsRecord(t, func() {
				r.fake.Set(r.fake.Now().Add(relayRestartCallBudget()))
				r.calls.Advance(bus.SessionConsumerCallTimeout)
			})
			if failed.pull != nil {
				t.Fatalf("the plant did not take: the restart whose record's write got no answer = %+v", failed)
			}
			r.registers(t)
			requireNow(t, r, lost)
		}},
		{name: "the consumer is gone at the first of the two updates of the relay's restart, and another process makes it and writes the session's resume record before the restart does", only: consumernames.ModeFixed, want: []countedRestart{{reason: lost}}, play: func(t *testing.T, r *restartRig) {
			var made time.Time
			gone, raises := r.info(t), r.raises()
			r.recordsFirst(t, func() { made = r.makesElsewhere(t, gone, 0) })
			r.startsWhile(t, false, func() { r.vanishes(t) })
			requireNow(t, r, lost)
			requireKept(t, r, made, raises)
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
			restartRow{name: "the consumer is gone at the first of the two updates of the relay's restart, and another process makes it from " + from + " before the restart's record is written", only: consumernames.ModeFixed, want: []countedRestart{{reason: lost, raises: true}}, play: func(t *testing.T, r *restartRig) {
				var made time.Time
				gone, consumers := r.info(t), r.deps.consumers.consumers
				consumers.SetRecordFault(func(string) error {
					consumers.SetRecordFault(nil)
					made = r.makesElsewhere(t, gone, uint64(later))
					return nil
				})
				r.startsWhile(t, false, func() { r.vanishes(t) })
				requireNow(t, r, lost)
				stands, floor := r.info(t), max(gone.AckFloor.Stream+1, gone.Config.OptStartSeq)
				if made.IsZero() || stands.Created.Equal(made) || stands.Config.OptStartSeq != floor {
					t.Errorf("the session's consumer was made at %s and starts at %d, want the restart's own from %d, and not the other process's of %s", stands.Created, stands.Config.OptStartSeq, floor, made)
				}
			}},
		)
	}
	return rows
}

func (r *restartRig) cutElsewhere(t *testing.T) (gone *jetstream.ConsumerInfo) {
	t.Helper()
	r.holdsMessage(t)
	gone = r.info(t)
	other := r.otherProcess(t, r.mode)
	other.SetCreateFault(func(string) error { return errCreateRefused })
	_, err := other.RestartAtFloor(testwait.Context(t), landedCreateSession, gone.Config.FilterSubjects)
	if _, missing := r.harness.client.JS().ConsumerInfo(bus.Stream, gone.Name); !errors.Is(err, errCreateRefused) || !errors.Is(missing, natsgo.ErrConsumerNotFound) {
		t.Fatalf("the plant did not take: the other process's restart = %v, and the read of the consumer says %v, want a refused create and no consumer", err, missing)
	}
	return gone
}

func (r *restartRig) createsSecond(t *testing.T, gone *jetstream.ConsumerInfo) {
	t.Helper()
	var made time.Time
	consumers, raises := r.deps.consumers.consumers, r.raises()
	consumers.SetCreateFault(func(string) error {
		consumers.SetCreateFault(nil)
		made = r.makesElsewhere(t, gone, 0)
		return nil
	})
	r.reads(t, byStart)
	next := r.restart(t)
	if next.pull == nil || next.start.Created || made.IsZero() || !r.info(t).Created.Equal(made) {
		t.Fatalf("the plant did not take: the restart whose create another process was first at = %+v, want that process's consumer of %s kept", next, made)
	}
	r.restarted(t, byStart)
	r.takes(t, next.pull)
	if raised := r.raises() - raises; raised != 0 {
		t.Errorf("the start on another process's consumer, which had nothing to put back, wrote %d raises, want none", raised)
	}
}

func restartRecordRows() []restartRow {
	const fixed, lost = consumernames.ModeFixed, consumerRestartLost
	return []restartRow{
		{name: "another process replaces the consumer before an update of the relay's restart, whose own write then gets no answer", only: consumernames.ModeFresh, want: []countedRestart{{reason: metrics.Other}}, play: func(t *testing.T, r *restartRig) {
			r.leavesMessage(t)
			gone := r.info(t)
			failed := r.goneAtItsRecordBy(t, func() { r.replaceElsewhere(t, r.mode) }, func() {
				r.fake.Set(r.fake.Now().Add(relayRestartCallBudget()))
				r.calls.Advance(bus.SessionConsumerCallTimeout)
			})
			if failed.pull != nil || r.info(t).Name == gone.Name {
				t.Fatalf("the plant did not take: the restart whose record's write got no answer = %+v, and the consumer is %s, want another than %s", failed, r.info(t).Name, gone.Name)
			}
		}},
		{name: "another process's restart stops between its delete and its create, and the relay's restart makes the consumer", only: fixed, want: []countedRestart{{reason: lost, raises: true}}, play: func(t *testing.T, r *restartRig) {
			r.cutElsewhere(t)
			if next := r.starts(t); !next.start.Created {
				t.Fatalf("the plant did not take: the restart after another process's cut one = %+v, want it to make the consumer", next)
			}
		}},
		{name: "another process's restart stops between its delete and its create, and a relay that never looked makes the consumer", only: fixed, play: func(t *testing.T, r *restartRig) {
			r.cutElsewhere(t)
			r.takesOver()
			if next := r.starts(t); !next.start.Created {
				t.Fatalf("the plant did not take: the restart after another process's cut one = %+v, want it to make the consumer", next)
			}
		}},
		{name: "the relay's restart finds none and cannot read the resume record, and another process makes the consumer", only: fixed, want: []countedRestart{{reason: lost}}, play: func(t *testing.T, r *restartRig) {
			gone, consumers := r.info(t), r.deps.consumers.consumers
			r.vanishes(t)
			consumers.SetInfoFault(func(string) error {
				consumers.SetInfoFault(nil)
				r.hold.Cut()
				return bus.ErrSessionConsumerNotFound
			})
			failed := r.restart(t)
			r.hold.Restore()
			if failed.pull != nil || failed.outcome != relayReconnected || !bus.Reconnected(testwait.Context(t), r.run.connLost) {
				t.Fatalf("the plant did not take: the restart that lost its connection at the read of the record = %+v, %v", failed, r.run.connLost)
			}
			r.makesElsewhere(t, gone, 0)
		}},
		{name: "another process makes the consumer first once the relay's restart has deleted it", only: fixed, want: []countedRestart{{reason: consumerRestartRedeliver}}, play: func(t *testing.T, r *restartRig) {
			r.holdsMessage(t)
			r.createsSecond(t, r.info(t))
		}},
		{name: "another process's restart stops between its delete and its create, and another one makes the consumer before a relay that never looked", only: fixed, play: func(t *testing.T, r *restartRig) {
			gone := r.cutElsewhere(t)
			r.takesOver()
			r.createsSecond(t, gone)
		}},
		{name: "the relay's restart ends between its two updates and reads another process's consumer, which that process makes again", only: fixed, want: []countedRestart{{reason: metrics.Other}, {reason: metrics.Other}}, play: func(t *testing.T, r *restartRig) {
			r.leavesMessage(t)
			consumers := r.deps.consumers.consumers
			consumers.SetRequeueHold(func(ctx context.Context) error {
				r.madeAgainElsewhere(t, 0)
				r.fake.Set(r.fake.Now().Add(relayRestartCallBudget()))
				<-ctx.Done()
				return ctx.Err()
			})
			failed := r.restart(t)
			consumers.SetRequeueHold(nil)
			if failed.pull != nil {
				t.Fatalf("the plant did not take: the restart whose time ended between its two updates = %+v", failed)
			}
			r.madeAgainElsewhere(t, 0)
		}},
	}
}

func TestTheRestartCountInEachOrderOfTheLooks(t *testing.T) {
	t.Parallel()
	for _, mode := range []consumernames.Mode{consumernames.ModeFixed, consumernames.ModeFresh} {
		for _, row := range slices.Concat(restartRows(), restartUpdateRows(), restartRecordRows(), neverServedRows()) {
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

// A consumer that is gone at the first update of the relay's restart leaves its delivered position to
// the relay, so a message sent again counts as redelivered. The restart makes its own consumer from
// the lost one's floor, whatever another process makes meanwhile, and the recreation writes its line
// once.
// Controls: a restart that keeps the consumer another process made, and one that writes the line
// again as it makes the consumer from a saved start.
func TestAConsumerGoneAtTheFirstUpdateLeavesItsDeliveredPosition(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name           string
		cut, elsewhere bool
		later          uint64
	}{
		{"nobody else makes one", false, false, 0},
		{"another process makes one before the restart's record is written", false, true, 0},
		{"another process makes one from a later start before the restart's record is written", false, true, 1},
		{"the restart loses its connection at its record", true, false, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newRestartRig(t, consumernames.ModeFixed)
			const line = "a relay restart makes the session's consumer again"
			logged := strings.Count(r.harness.logs.String(), line)
			var gone *jetstream.ConsumerInfo
			if row.cut {
				gone, _ = r.goneThenCut(t)
			} else {
				r.leavesMessage(t)
				gone = r.info(t)
				consumers := r.deps.consumers.consumers
				consumers.SetRequeueFault(func() bool { r.vanishes(t); return false })
				defer consumers.SetRequeueFault(nil)
				consumers.SetRecordFault(func(string) error {
					consumers.SetRecordFault(nil)
					if row.elsewhere {
						r.makesElsewhere(t, gone, row.later)
					}
					return nil
				})
			}
			delivered := gone.Delivered.Stream
			if before, _ := r.relayOf(landedCreateSession); before.priorDelivered >= delivered {
				t.Fatalf("the plant did not take: the relay already takes messages up to %d for ones sent before, want less than %d", before.priorDelivered, delivered)
			}
			next := r.restart(t)
			if floor := max(gone.AckFloor.Stream+1, gone.Config.OptStartSeq); next.pull == nil || !next.start.Created || next.start.StartSeq != floor {
				t.Fatalf("the restart = %+v, want the consumer made again from %d", next, floor)
			}
			if view, _ := r.relayOf(landedCreateSession); view.priorDelivered < delivered {
				t.Errorf("the relay takes messages up to %d for ones sent before, want up to %d, what the lost consumer had delivered", view.priorDelivered, delivered)
			}
			if wrote := strings.Count(r.harness.logs.String(), line) - logged; wrote != 1 {
				t.Errorf("the recreation wrote %d lines %q, want 1", wrote, line)
			}
		})
	}
}

// A restart that finds another process's consumer at an update still tells the relay what the one it
// read had delivered, whether it keeps the found one or makes its own because the found one is gone at
// the next update. Control: a restart that forgets the consumer it read first leaves the relay at the
// found one's position. The start's PriorDelivered, which the relay's pull waits by, stays what the
// found consumer had delivered.
func TestTheLostConsumersDeliveredPositionOutlivesAnotherProcesssConsumer(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		makes bool
	}{
		{"the restart keeps the other process's consumer", false},
		{"the other process's consumer goes too, and the restart makes its own", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newRestartRig(t, consumernames.ModeFixed)
			r.leavesMessage(t)
			r.leavesMessage(t)
			gone, consumers := r.info(t), r.deps.consumers.consumers
			lost := gone.Delivered.Stream
			var found *jetstream.ConsumerInfo
			consumers.SetRequeueFault(func() bool {
				if found != nil {
					r.vanishes(t)
				}
				return false
			})
			makes := func() {
				r.vanishes(t)
				r.makesElsewhere(t, gone, 0)
				if row.makes {
					if _, err := r.harness.client.Connection().RequestWithContext(testwait.Context(t), "$JS.API.CONSUMER.MSG.NEXT."+bus.Stream+"."+gone.Name, []byte(`{"batch":1}`)); err != nil {
						t.Errorf("take the other process's first message with no answer: %v", err)
					}
				}
				found = r.info(t)
			}
			if row.makes {
				js, err := jetstream.New(r.admin, testnats.RequestTimeout(t))
				if err == nil {
					config := gone.Config
					config.AckWait += time.Second
					_, err = js.UpdateConsumer(testwait.Context(t), bus.Stream, config)
				}
				if err != nil {
					t.Fatalf("give the consumer another AckWait, which the restart sets right first: %v", err)
				}
				consumers.SetUpdateFault(func(string) error { consumers.SetUpdateFault(nil); makes(); return nil })
			} else {
				consumers.SetRequeueHold(func(context.Context) error { consumers.SetRequeueHold(nil); makes(); return nil })
			}
			next := r.restart(t)
			consumers.SetRequeueFault(nil)
			if next.pull == nil || found == nil || next.start.Created != row.makes || r.info(t).Created.Equal(found.Created) == row.makes || found.Delivered.Stream >= lost {
				t.Fatalf("the plant did not take: the restart = %+v, the other process's consumer %+v, want it at a position below %d and gone too: %t", next, found, lost, row.makes)
			}
			if row.makes && next.start.StartSeq != gone.AckFloor.Stream+1 {
				t.Errorf("the restart starts at %d, want %d, after what the consumer that it read first had confirmed", next.start.StartSeq, gone.AckFloor.Stream+1)
			}
			if view, _ := r.relayOf(landedCreateSession); view.priorDelivered != lost {
				t.Errorf("the relay takes messages up to %d for ones sent before, want up to %d, what the lost consumer had delivered", view.priorDelivered, lost)
			}
			if next.start.PriorDelivered != found.Delivered.Stream {
				t.Errorf("the start's own prior position is %d, want %d, what the other process's consumer had delivered", next.start.PriorDelivered, found.Delivered.Stream)
			}
		})
	}
}

const heldStored = "notifications.dispatch.issue.HELDSTORED.>"

func (r *restartRig) madeAgainAndConfirmed(t *testing.T, before *jetstream.ConsumerInfo, waits, lower bool) (made time.Time, floor uint64) {
	t.Helper()
	other := r.otherProcess(t, r.mode)
	r.vanishes(t)
	r.follows(t, heldStored)
	filters := append(slices.Clone(before.Config.FilterSubjects), heldAdded, heldStored)
	slices.Sort(filters)
	if err := r.createsConsumer(t, before.Name, before.Config, before.Config.OptStartSeq, slices.Compact(filters)); err != nil {
		t.Fatalf("make the consumer again on another process's behalf: %v", err)
	}
	if lower {
		again := r.info(t)
		if floor = again.Config.OptStartSeq - 1; again.AckFloor.Consumer != 0 || floor >= before.AckFloor.Stream {
			t.Fatalf("the plant did not take: the consumer made again starts after %d and has confirmed %d messages, and the old one has confirmed through %d", floor, again.AckFloor.Consumer, before.AckFloor.Stream)
		}
		return again.Created, floor
	}
	_, floor = storeAs(t, r.relayRig, landedCreateSession, "elsewhere-")
	pull, err := other.Pull(testwait.Context(t), landedCreateSession, before.Name, bus.PullRequeued(bus.SessionConsumerMaxAckPending))
	if err != nil {
		t.Fatalf("pull on another process's behalf: %v", err)
	}
	t.Cleanup(pull.Stop)
	for seq := uint64(0); seq != floor; {
		msg, err := pull.Next(testwait.Context(t))
		if err == nil {
			err = msg.Ack()
		}
		if err != nil {
			t.Fatalf("take and confirm a message on another process's behalf: %v", err)
		}
		seq = msg.StreamSeq
	}
	awaitAcked(t, other, landedCreateSession, floor)
	if !waits {
		pull.Stop()
	}
	r.requests(t, waits)
	return r.info(t).Created, floor
}

func (r *restartRig) requests(t *testing.T, waiting bool) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("a pull request to wait: %t", waiting), func() (int, bool) {
		n := r.info(t).NumWaiting
		return n, n > 0 == waiting
	})
}

// Another process makes the session's consumer again under a restart that keeps it, follows one more
// topic and confirms everything, or nothing. The answer to the restart's update describes that consumer,
// and the restart goes on with it: it starts after its floor, also where that is lower, and reads nothing
// again, though every later read is refused here. Where a pull request waits there it makes the consumer
// again, after all that the other process has confirmed, since nothing there awaits an answer. The relay
// then puts the newest topics on it at once. Controls: a restart that goes
// on with what it first read names the deleted consumer and its floor, and one that keeps the higher
// floor starts too late.
func TestARestartGoesOnWithTheConsumerThatAnotherProcessMadeAgain(t *testing.T) {
	t.Parallel()
	const (
		atTheFilter  = "at the update of its filter"
		atTheAckWait = "between its two updates of AckWait"
	)
	for _, mode := range []consumernames.Mode{consumernames.ModeFixed, consumernames.ModeFresh} {
		for _, row := range []struct {
			at    string
			waits bool
			relay bool
			lower bool
		}{
			{at: atTheFilter},
			{at: atTheFilter, lower: true},
			{at: atTheAckWait, lower: true},
			{at: atTheFilter, relay: true},
			{at: atTheAckWait},
			{at: atTheAckWait, relay: true},
			{at: atTheAckWait, waits: true},
		} {
			if row.waits && mode == consumernames.ModeFresh {
				continue
			}
			t.Run(fmt.Sprintf("%s names, %s, a request waits: %t, the relay's restart: %t, nothing confirmed: %t", mode, row.at, row.waits, row.relay, row.lower), func(t *testing.T) {
				t.Parallel()
				r := newRestartRig(t, mode)
				if row.lower {
					pull := r.pullNow(t)
					r.takes(t, pull)
					pull.Stop()
					r.requests(t, false)
				}
				if row.at == atTheFilter {
					r.follows(t, heldAdded)
				} else {
					r.leavesMessage(t)
				}
				before, consumers := r.info(t), r.deps.consumers.consumers
				var made time.Time
				var floor uint64
				makesAgain := func() {
					made, floor = r.madeAgainAndConfirmed(t, before, row.waits, row.lower)
					if !row.relay {
						consumers.SetInfoFault(func(string) error {
							return errors.New("the restart read the consumer again")
						})
					}
				}
				if row.at == atTheFilter {
					consumers.SetUpdateFault(func(string) error { consumers.SetUpdateFault(nil); makesAgain(); return nil })
				} else {
					consumers.SetRequeueHold(func(context.Context) error { consumers.SetRequeueHold(nil); makesAgain(); return nil })
				}
				var start bus.SessionConsumerStart
				if row.relay {
					landed := r.restart(t)
					if landed.pull == nil {
						t.Fatalf("the restart = %+v, want a pull", landed)
					}
					start = landed.start
				} else {
					asked := slices.Clone(before.Config.FilterSubjects)
					if row.at == atTheFilter {
						asked = append(asked, heldAdded)
					}
					var err error
					start, err = consumers.RestartAtFloor(testwait.Context(t), landedCreateSession, asked)
					consumers.SetInfoFault(nil)
					if err != nil {
						t.Fatalf("the restart: %v", err)
					}
				}
				if made.IsZero() {
					t.Fatal("the plant did not take: the restart came to no such update")
				}
				if start.Created != row.waits || start.StartSeq != floor+1 || !start.PriorCreated.Equal(made) || !row.waits && !start.CreatedAt.Equal(made) {
					t.Errorf("the restart starts at %d on the consumer of %s, after the one of %s, created: %t; want %d, after the other process's of %s, created: %t", start.StartSeq, start.CreatedAt, start.PriorCreated, start.Created, floor+1, made, row.waits)
				}
				if filters := r.info(t).Config.FilterSubjects; row.relay && !slices.Contains(filters, heldStored) {
					t.Errorf("after the relay's restart the consumer filters %q, want the topic that the other process stored, %s", filters, heldStored)
				}
			})
		}
	}
}

// Another process makes the session's consumer again under a restart that keeps it, and the stream is
// replaced, before that or after the restart's last update. The restart read the stream first, so the
// relay reads it once more, and its start names the stream that the kept consumer stands on. Controls: a
// relay that takes the start as it is names the old stream in the first case, and one that takes whatever
// stream is there counts the new stream's first messages as sent before in the second.
func TestARestartThatKeepsAConsumerMadeAgainStartsOnThatConsumersStream(t *testing.T) {
	t.Parallel()
	for _, after := range []bool{false, true} {
		t.Run(fmt.Sprintf("the stream is replaced after the last update: %t", after), func(t *testing.T) {
			t.Parallel()
			r := newRestartRig(t, consumernames.ModeFixed)
			r.follows(t, heldAdded)
			before, consumers, js := r.info(t), r.deps.consumers.consumers, r.harness.client.JS()
			streamID := func() string {
				id, err := r.harness.client.StreamID(testwait.Context(t))
				if err != nil {
					t.Fatalf("read the stream's identity: %v", err)
				}
				return id
			}
			makes := func(start uint64) {
				if err := r.createsConsumer(t, before.Name, before.Config, start, before.Config.FilterSubjects); err != nil {
					t.Fatalf("make the consumer again on another process's behalf: %v", err)
				}
			}
			old, read := streamID(), false
			consumers.SetUpdateFault(func(string) error {
				consumers.SetUpdateFault(nil)
				if !after {
					replaceStream(t, js)
					makes(before.Config.OptStartSeq)
					return nil
				}
				r.madeAgainAndConfirmed(t, before, false, false)
				consumers.SetInfoFault(func(string) error {
					consumers.SetInfoFault(nil)
					replaceStream(t, js)
					read = true
					return bus.ErrSessionConsumerNotFound
				})
				return nil
			})
			next, first := r.restart(t), before.Config.OptStartSeq
			if read != after || next.pull == nil || !next.start.MadeAgain {
				t.Fatalf("the plant did not take: the restart = %+v, the correction found no consumer: %t", next, read)
			}
			if after {
				if next.start.StreamID != old {
					t.Errorf("the start names the stream %s for a consumer that went with the stream %s", next.start.StreamID, old)
				}
				next.pull.Stop()
				makes(1)
				first = 1
				if next = r.restart(t); next.pull == nil {
					t.Fatalf("the restart on the new stream's consumer = %+v, want a pull", next)
				}
			}
			now := streamID()
			if now == old || next.start.StreamID != now || next.start.Position.StreamID != now || next.start.Gap || next.start.LostDelivered != 0 {
				t.Fatalf("the relay's start = %+v, want one on the stream %s, which replaced %s, with no gap and nothing delivered by the old consumer", next.start, now, old)
			}
			var stored uint64
			for stored < first {
				_, stored = storeAs(t, r.relayRig, landedCreateSession, "stored-")
			}
			r.relays.framesMu.Lock()
			sent := r.run.relay.positions[now].priorDelivered
			r.relays.framesMu.Unlock()
			if sent >= stored {
				t.Errorf("the relay takes the new stream's messages up to %d for ones sent before, and nobody was sent the consumer's first one, at %d", sent, stored)
			}
			if msg, err := next.pull.Next(testwait.Context(t)); err != nil || msg.StreamSeq != stored {
				t.Fatalf("take the consumer's first message on the new stream: %+v, %v, want the one at %d", msg, err, stored)
			}
		})
	}
}

// Another process makes the session's consumer again under a restart that keeps it, and messages have
// left the front of the stream. Whether the session missed one is judged from the floor that the restart
// read first, and the new consumer's own floor does not hide a loss, nor make one up. Control: a start
// that judges from its own floor.
func TestARestartThatKeepsAConsumerMadeAgainJudgesALossFromTheFloorItReadFirst(t *testing.T) {
	t.Parallel()
	for _, lost := range []bool{true, false} {
		t.Run(fmt.Sprintf("a message is lost: %t", lost), func(t *testing.T) {
			t.Parallel()
			r := newRestartRig(t, consumernames.ModeFixed)
			r.follows(t, heldAdded)
			storeAs(t, r.relayRig, landedCreateSession, "confirmed-")
			r.takes(t, r.pullNow(t))
			before, consumers, js := r.info(t), r.deps.consumers.consumers, r.harness.client.JS()
			floor, first := before.Delivered.Stream, before.Delivered.Stream
			if lost {
				storeAs(t, r.relayRig, landedCreateSession, "gone-")
				_, first = storeAs(t, r.relayRig, landedCreateSession, "kept-")
			}
			for seq := uint64(1); seq < first; seq++ {
				if err := js.DeleteMsg(bus.Stream, seq); err != nil && !errors.Is(err, natsgo.ErrMsgNotFound) {
					t.Fatalf("remove the message at %d from the stream's front: %v", seq, err)
				}
			}
			var own uint64
			consumers.SetUpdateFault(func(string) error {
				consumers.SetUpdateFault(nil)
				if lost {
					_, own = r.madeAgainAndConfirmed(t, before, false, false)
					return nil
				}
				replaceStream(t, js)
				own = before.Config.OptStartSeq - 1
				if err := r.createsConsumer(t, before.Name, before.Config, before.Config.OptStartSeq, before.Config.FilterSubjects); err != nil {
					t.Fatalf("make the consumer again on another process's behalf: %v", err)
				}
				return nil
			})
			start, err := consumers.RestartAtFloor(testwait.Context(t), landedCreateSession, append(slices.Clone(before.Config.FilterSubjects), heldAdded))
			if err != nil || start.AckFloor != own || start.FirstSeq != first || (own+1 >= first) != lost {
				t.Fatalf("the plant did not take: the restart = %+v, %v; want it after %d on a stream that begins at %d", start, err, own, first)
			}
			if start.Gap != lost || start.GapFloor() != floor {
				t.Errorf("the start tells of a loss: %t, from %d; want %t, from %d", start.Gap, start.GapFloor(), lost, floor)
			}
			started, _ := r.relays.recordRelayStart(r.run, start)
			notice, front := r.relays.startNotice(r.run, started)
			if (notice != nil) != lost || lost && (front.position != floor || front.first != first) {
				t.Errorf("the relay's notice of a loss = %+v from %+v; want one: %t, from %d to the first message at %d", notice, front, lost, floor, first)
			}
		})
	}
}

// A restart that finds another process's consumer and deletes it itself does not say whether the
// session has one, so a session that the gauge counts stays counted while the create is refused.
// Control: a restart whose last look is the consumer it found takes the session off the gauge.
func TestARestartThatDeletesTheFoundConsumerLeavesTheSessionCounted(t *testing.T) {
	t.Parallel()
	r := newRestartRig(t, consumernames.ModeFixed)
	r.leavesMessage(t)
	gone, consumers := r.info(t), r.deps.consumers.consumers
	missing := seriesValue(t, r.met, consumerMissingMetric)
	consumers.SetRequeueFault(func() bool { r.vanishes(t); return false })
	consumers.SetCreateFault(func(string) error { return errCreateRefused })
	if first := r.restart(t); first.pull != nil || first.outcome != relayRetry {
		t.Fatalf("the plant did not take: the restart whose create is refused = %+v", first)
	}
	consumers.SetRequeueFault(nil)
	requireCounts(t, r.met, outcomeCounts{sessionsWithoutConsumerMetric: 1, consumerMissingMetric: missing + 1})
	r.makesElsewhere(t, gone, 0)
	r.holdsMessage(t)
	name := r.info(t).Name
	failed := r.restart(t)
	if _, err := r.harness.client.JS().ConsumerInfo(bus.Stream, name); failed.pull != nil || failed.outcome != relayRetry || !errors.Is(err, natsgo.ErrConsumerNotFound) {
		t.Fatalf("the plant did not take: the restart = %+v, and the read of the consumer says %v, want a retry and no consumer", failed, err)
	}
	requireCounts(t, r.met, outcomeCounts{sessionsWithoutConsumerMetric: 1, consumerMissingMetric: missing + 1})
	consumers.SetCreateFault(nil)
	if next := r.restart(t); next.pull == nil {
		t.Fatalf("the restart whose create is taken = %+v, want a pull", next)
	}
	requireCounts(t, r.met, outcomeCounts{sessionsWithoutConsumerMetric: 0, consumerMissingMetric: missing + 1})
}

type failedRestartRow struct {
	name       string
	mode       consumernames.Mode
	madeAgain  bool
	unanswered bool
	confirms   bool
	elsewhere  bool
	goesOn     bool
}

// A restart puts its older filter on the consumer and then fails while it replaces that consumer.
// Meanwhile a message comes on a topic that another listener stored, and one of the session's own: the
// waiting pull request of another process passes the first and takes the second. The next restart, of
// this process or of another, still delivers every message. With fresh names it does so also where the
// other process confirmed all that it took, since the failed restart had saved its start. The test reads
// the old consumer by its name, since a read of the session's consumer gives the open one up. A delete
// that gets no answer has no row: it loses the first message (docs/architecture.md). Control: a
// correction after every failed restart.
func TestTheRestartAfterAFailedOneLosesNoMessage(t *testing.T) {
	t.Parallel()
	fixed, fresh := consumernames.ModeFixed, consumernames.ModeFresh
	for _, row := range []failedRestartRow{
		{name: "the delete is refused", mode: fixed},
		{name: "the delete is refused, and the next restart is another process's", mode: fixed, elsewhere: true},
		{name: "the read of the stream before the delete gets no answer", mode: fixed, unanswered: true},
		{name: "made again, and the delete is refused", mode: fixed, madeAgain: true},
		{name: "made again, the delete is refused, and the next restart is another process's", mode: fixed, madeAgain: true, elsewhere: true},
		{name: "made again, and nothing fails", mode: fixed, madeAgain: true, goesOn: true},
		{name: "the create is refused", mode: fresh},
		{name: "the create is refused, and the other process confirms all that it took", mode: fresh, confirms: true},
		{name: "the create gets no answer, and the other process confirms all that it took", mode: fresh, unanswered: true, confirms: true},
	} {
		t.Run(fmt.Sprintf("%s names, %s", row.mode, row.name), func(t *testing.T) {
			t.Parallel()
			r := newRestartRig(t, row.mode)
			held, before, consumers, other := r.leavesMessage(t), r.info(t), r.deps.consumers.consumers, r.otherProcess(t, row.mode)
			sent, came := map[string]uint64{"held": held}, map[uint64]bool{}
			filters := append(slices.Clone(before.Config.FilterSubjects), heldAdded)
			next := func(pull *bus.SessionPull) bus.SessionMessage {
				msg, err := pull.Next(testwait.Context(t))
				if err != nil {
					t.Fatalf("take a message: %v; of %v came %v", err, sent, came)
				}
				return msg
			}
			var open *bus.SessionPull
			var taken []bus.SessionMessage
			takesTo := func(seq uint64) {
				for len(taken) == 0 || taken[len(taken)-1].StreamSeq != seq {
					taken = append(taken, next(open))
				}
			}
			consumers.SetRequeueHold(func(context.Context) error {
				consumers.SetRequeueHold(nil)
				if row.madeAgain {
					r.vanishes(t)
				}
				r.follows(t, heldAdded)
				if row.madeAgain {
					if err := r.createsConsumer(t, before.Name, before.Config, before.Config.OptStartSeq, filters); err != nil {
						t.Fatalf("make the consumer again on another process's behalf: %v", err)
					}
				}
				var err error
				if open, err = other.Pull(testwait.Context(t), landedCreateSession, before.Name, bus.PullRequeued(bus.SessionConsumerMaxAckPending)); err != nil {
					t.Fatalf("pull on another process's behalf: %v", err)
				}
				t.Cleanup(open.Stop)
				takesTo(held)
				r.requests(t, true)
				if row.unanswered && row.mode == fixed {
					r.stall.stallFirst(1, "$JS.API.STREAM.INFO."+bus.Stream)
				}
				return nil
			})
			stores := func() {
				ack, err := r.harness.client.JS().Publish(heldAddedMessage, marshalListenerEnvelope(t, listenerTestEnvelope(heldAddedMessage, "added-"+id.New())))
				if err != nil {
					t.Fatalf("store a message on the topic that was added: %v", err)
				}
				sent["on the added topic"] = ack.Sequence
				_, sent["of the session"] = storeAs(t, r.relayRig, landedCreateSession, "later-")
				takesTo(sent["of the session"])
				open.Stop()
			}
			withheld := row.mode == fixed && !row.goesOn
			switch {
			case withheld:
				if !row.unanswered {
					r.stall.stallFirst(1, "$JS.API.CONSUMER.DELETE."+bus.Stream)
				}
			case row.mode == fixed:
				consumers.SetDeleteSendFault(func(string) error {
					consumers.SetDeleteSendFault(nil)
					stores()
					return nil
				})
			default:
				consumers.SetCreateFault(func(string) error {
					consumers.SetCreateFault(nil)
					stores()
					switch {
					case row.goesOn:
						return nil
					case row.unanswered:
						r.fake.Set(r.fake.Now().Add(relayRestartCallBudget()))
						return context.DeadlineExceeded
					}
					return errCreateRefused
				})
			}
			var made landedRestart
			if withheld {
				restarted := make(chan landedRestart, 1)
				go func() {
					start, pull, outcome := r.relays.restart(testwait.Context(t), r.run)
					restarted <- landedRestart{start: start, pull: pull, outcome: outcome}
				}()
				request := testwait.Next(t, "the read of the stream, or the delete, to be kept from the server", &r.stall.dropped, func(droppedRequest) bool { return true })
				stores()
				if row.unanswered {
					r.fake.Set(r.fake.Now().Add(relayRestartCallBudget()))
				} else {
					answerDropped(t, r.admin, request, []byte(`{"type":"io.nats.jetstream.api.v1.consumer_delete_response","error":{"code":503,"err_code":10008,"description":"JetStream system temporarily unavailable"}}`))
				}
				made = testwait.Receive(t, "the restart to end", restarted)
			} else {
				made = r.restart(t)
			}
			if (made.pull != nil) != row.goesOn || !row.goesOn && made.outcome != relayRetry || len(sent) != 3 {
				t.Fatalf("the plant did not take: the restart = %+v after the messages %v, want a pull: %t", made, sent, row.goesOn)
			}
			if row.confirms {
				for _, msg := range taken {
					if err := msg.Ack(); err != nil {
						t.Fatalf("confirm a message on another process's behalf: %v", err)
					}
					came[msg.StreamSeq] = true
				}
				testwait.Until(t, "the old consumer to have everything confirmed", func() (uint64, bool) {
					info, err := r.harness.client.JS().ConsumerInfo(bus.Stream, before.Name)
					if err != nil {
						t.Fatalf("read the old consumer: %v", err)
					}
					return info.AckFloor.Stream, info.AckFloor.Stream >= sent["of the session"]
				})
			}
			pull := made.pull
			switch {
			case row.goesOn:
			case row.elsewhere:
				start, err := other.RestartAtFloor(testwait.Context(t), landedCreateSession, filters)
				if err == nil {
					pull, err = other.Pull(testwait.Context(t), landedCreateSession, start.Name)
				}
				if err != nil {
					t.Fatalf("the other process's restart: %v", err)
				}
				t.Cleanup(pull.Stop)
			default:
				if made = r.restart(t); made.pull == nil {
					t.Fatalf("the restart after the failed one = %+v, want a pull", made)
				}
				pull = made.pull
			}
			_, last := storeAs(t, r.relayRig, landedCreateSession, "last-")
			for !came[last] {
				came[next(pull).StreamSeq] = true
			}
			for name, seq := range sent {
				if !came[seq] {
					t.Errorf("the message %s, at %d, never came; %v came", name, seq, came)
				}
			}
		})
	}
}

// A start that is refused ends what made its restart replace the consumer, as a start that is taken does.
// So the next restart keeps the consumer that the refused one made, where another listener's relay of
// the session works on a message of it or has a request waiting, and a message confirmed through that
// relay does not come again. A registration heard during the refused restart does not end the wait before the next one.
// Here the create gets no answer, so the start of the adopted consumer names no stream. Control: a
// refused start that leaves the run as it was has the next restart make the consumer again.
func TestARefusedStartEndsWhatMadeItsRestartReplaceTheConsumer(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		works bool
		plant func(t *testing.T, r *restartRig)
	}{
		{name: "a message outside the filter", works: true, plant: func(t *testing.T, r *restartRig) {
			r.leavesMessage(t)
			r.run.unfollowed = true
		}},
		{name: "a pull that ended", plant: func(t *testing.T, r *restartRig) {
			r.run.lost = r.pullNow(t)
			t.Cleanup(r.run.lost.Stop)
			r.leavesRequest(t)
		}},
		{name: "a request that an earlier run left", plant: func(t *testing.T, r *restartRig) {
			r.run.requestLeft = r.fake.Now().Add(r.deps.consumers.consumers.PullExpires())
			r.leavesRequest(t)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newRestartRig(t, consumernames.ModeFresh)
			row.plant(t, r)
			before := r.info(t)
			r.createThen(t, before.Config, before.AckFloor.Stream+1, before.Config.FilterSubjects, func() error {
				r.run.resume <- r.deps.consumers.mark()
				return answerLost()
			})
			refused, made := r.restart(t), r.info(t)
			if refused.pull != nil || refused.outcome != relayRetry || made.Name == before.Name {
				t.Fatalf("the plant did not take: the restart = %+v and left the consumer %s after %s, want a retry and a new consumer", refused, made.Name, before.Name)
			}
			if len(r.run.resume) != 0 {
				t.Error("the registration heard during the refused restart would end the wait before the next one")
			}
			elsewhere, err := r.otherProcess(t, consumernames.ModeFresh).Pull(testwait.Context(t), landedCreateSession, made.Name)
			if err != nil {
				t.Fatalf("pull on another listener's behalf: %v", err)
			}
			t.Cleanup(elsewhere.Stop)
			storeAs(t, r.relayRig, landedCreateSession, "worked-on-")
			_, confirmed := storeAs(t, r.relayRig, landedCreateSession, "confirmed-")
			unconfirmed := 0
			for taken := uint64(0); taken != confirmed; {
				msg, err := elsewhere.Next(testwait.Context(t))
				if err != nil {
					t.Fatalf("take the messages up to %d on another listener's behalf: %v", confirmed, err)
				}
				if taken = msg.StreamSeq; row.works && taken != confirmed {
					unconfirmed++
				} else if err := msg.Ack(); err != nil {
					t.Fatalf("confirm message %d on another listener's behalf: %v", taken, err)
				}
			}
			if row.works {
				elsewhere.Stop()
			}
			testwait.Until(t, "the other listener's session to have confirmed its messages", func() (string, bool) {
				info := r.info(t)
				return fmt.Sprintf("%d messages, %d requests", info.NumAckPending, info.NumWaiting), info.NumAckPending == unconfirmed && info.NumWaiting > 0 != row.works
			})
			next := r.restart(t)
			if now := r.info(t); next.pull == nil || next.start.Created || now.Name != made.Name {
				t.Fatalf("the next restart = %+v and left the consumer %s, want a pull on the one that the refused restart made, %s", next, now.Name, made.Name)
			}
			if !row.works {
				return
			}
			_, last := storeAs(t, r.relayRig, landedCreateSession, "last-")
			for came := uint64(0); came != last; {
				msg, err := next.pull.Next(testwait.Context(t))
				if err != nil {
					t.Fatalf("take the messages up to %d: %v", last, err)
				}
				if came = msg.StreamSeq; came == confirmed {
					t.Errorf("message %d came again, which the other listener's session had confirmed", came)
				}
			}
		})
	}
}

// A restart adopts the consumer of a create that got no answer, and cannot give it the topic that the
// session has stored since. Another listener's relay passes a message on that topic and leaves the later
// ones unconfirmed, and the session's row moves meanwhile. The restart leaves the consumer its old filter,
// so the next one makes it again from its floor, and the message comes. Controls: a correction after a
// refused update, and one that gets time of its own after an update with no answer, each lose the message.
// The adoption can have changed the consumer under a registration that this listener keeps, so the next
// heartbeat registers in full. Control: a restart that forgets a registration only for a consumer that it
// made, or after a call with no answer, keeps it where the update is refused.
func TestAnAdoptedConsumerThatKeepsItsOldFilterLosesNoMessage(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		fails func(r *restartRig) error
	}{
		{"the update of its filter is refused", func(*restartRig) error { return errCreateRefused }},
		{"the update of its filter gets no answer", func(r *restartRig) error {
			r.fake.Set(r.fake.Now().Add(relayRestartCallBudget()))
			return context.DeadlineExceeded
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newRestartRig(t, consumernames.ModeFresh)
			r.leavesMessage(t)
			before, consumers, other := r.info(t), r.deps.consumers.consumers, r.otherProcess(t, consumernames.ModeFresh)
			r.follows(t, heldAdded)
			r.createThen(t, before.Config, before.AckFloor.Stream+1, before.Config.FilterSubjects, answerLost)
			takesTo := func(pull *bus.SessionPull, last uint64) map[uint64]bool {
				came := map[uint64]bool{}
				for !came[last] {
					msg, err := pull.Next(testwait.Context(t))
					if err != nil {
						t.Fatalf("take the messages up to %d: %v; %v came", last, err, came)
					}
					came[msg.StreamSeq] = true
				}
				return came
			}
			var passed uint64
			consumers.SetUpdateFault(func(name string) error {
				consumers.SetUpdateFault(nil)
				pull, err := other.Pull(testwait.Context(t), landedCreateSession, name)
				if err != nil {
					t.Fatalf("pull on another listener's behalf: %v", err)
				}
				ack, err := r.harness.client.JS().Publish(heldAddedMessage, marshalListenerEnvelope(t, listenerTestEnvelope(heldAddedMessage, "added-"+id.New())))
				if err != nil {
					t.Fatalf("store a message on the topic that was added: %v", err)
				}
				_, later := storeAs(t, r.relayRig, landedCreateSession, "later-")
				if passed = ack.Sequence; takesTo(pull, later)[passed] {
					t.Fatalf("the plant did not take: the adopted consumer delivers message %d of the topic that it lacks", passed)
				}
				pull.Stop()
				r.requests(t, false)
				r.follows(t, "notifications.dispatch.issue.HELDLATER.>")
				return row.fails(r)
			})
			registrations := &r.deps.consumers.registrations
			registrations.finish(landedCreateSession, registrations.begin(landedCreateSession), &keptRegistration{})
			if failed := r.restart(t); failed.pull != nil || failed.outcome != relayRetry || passed == 0 {
				t.Fatalf("the plant did not take: the restart = %+v after message %d was passed, want a retry", failed, passed)
			}
			if kept, _ := registrations.get(landedCreateSession); kept != nil {
				t.Error("the listener keeps the session's registration after the adoption, want the next heartbeat registered in full")
			}
			next := r.restart(t)
			if next.pull == nil {
				t.Fatalf("the next restart = %+v, want a pull", next)
			}
			_, last := storeAs(t, r.relayRig, landedCreateSession, "last-")
			if came := takesTo(next.pull, last); !came[passed] {
				t.Errorf("message %d on the added topic never came; %v came", passed, came)
			}
		})
	}
}

// The session's row is missing for a moment, and the restart's read of it is answered only after the
// restart's time. The relay starts all the same: where it restarts once more, another listener's relay can
// have taken a message from the new consumer meanwhile, and that message comes again. Control: a read of
// the row that gets time of its own finds it missing and holds the start.
func TestARowFoundMissingAfterTheRestartsTimeHoldsNoStart(t *testing.T) {
	t.Parallel()
	for _, mode := range []consumernames.Mode{consumernames.ModeFixed, consumernames.ModeFresh} {
		t.Run(fmt.Sprintf("%s names", mode), func(t *testing.T) {
			t.Parallel()
			const left = 500 * time.Millisecond
			r := newRestartRig(t, mode)
			r.holdsMessage(t)
			rows, err := r.harness.client.JS().KeyValue(bus.InterestBucket)
			if err != nil {
				t.Fatalf("open the bucket of the sessions' rows: %v", err)
			}
			read, consumers := "$JS.API.DIRECT.GET.KV_"+bus.InterestBucket, r.deps.consumers.consumers
			consumers.SetCreateFault(func(string) error {
				consumers.SetCreateFault(nil)
				if err := rows.Delete(landedCreateSession); err != nil {
					t.Errorf("delete the session's row: %v", err)
				}
				r.fake.Set(r.fake.Now().Add(relayRestartCallBudget() - left))
				r.landedCreateRig.reads.stallFirst(1, read)
				return nil
			})
			restarted := make(chan landedRestart, 1)
			go func() {
				start, pull, outcome := r.relays.restart(testwait.Context(t), r.run)
				restarted <- landedRestart{start: start, pull: pull, outcome: outcome}
			}()
			withheld := testwait.Next(t, "the restart to read the session's row again", &r.landedCreateRig.reads.dropped, func(sent droppedRequest) bool { return strings.HasPrefix(sent.subject, read) })
			r.fake.Set(r.fake.Now().Add(left))
			if err := r.admin.PublishRequest(withheld.subject, withheld.reply, nil); err != nil {
				t.Fatalf("send the read on to the server: %v", err)
			}
			made := testwait.Receive(t, "the restart to end", restarted)
			if made.pull == nil || !made.start.Created {
				t.Fatalf("the restart = %+v, want a pull on the consumer that it made", made)
			}
			made.pull.Stop()
		})
	}
}

// While a replacement of another listener is open, the relay reads its own consumer for a floor to prune
// its record to, whether its done ranges or the entries beside them pass the bound. The read hands on the
// consumer's floor and leaves the session's record as it is, so that the next restart finishes the
// replacement. Control: a read by the session gives the replacement up.
func TestAFloorReadLeavesAnOpenReplacement(t *testing.T) {
	t.Parallel()
	for _, ranges := range []bool{true, false} {
		t.Run(fmt.Sprintf("the done ranges alone pass the bound: %t", ranges), func(t *testing.T) {
			t.Parallel()
			r := newRestartRig(t, consumernames.ModeFresh)
			r.stopsElsewhere(t, false)
			open, before := freshSessionRecord(t, r.admin, landedCreateSession)
			if open.Op == nil {
				t.Fatalf("the plant did not take: the session's record %+v names no open replacement", open)
			}
			r.relays.doneRangesBound, r.relays.floorReadInterval = 1, time.Minute
			ended := func() (relayConsumerFloor, bool) {
				r.relays.framesMu.Lock()
				defer r.relays.framesMu.Unlock()
				return r.run.relay.pending, r.run.relay.endFloorRead == nil
			}
			r.relays.framesMu.Lock()
			record := r.run.relay
			streamID := record.consumer.streamID
			record.pending, record.floorReadAt = relayConsumerFloor{}, time.Time{}
			for _, seq := range []uint64{100, 102} {
				if ranges {
					record.settledOn(streamID).all.add(seq)
					continue
				}
				if record.unacked == nil {
					record.unacked = map[relayIdentityKey]bool{}
				}
				record.unacked[relayIdentityKey{streamID: streamID, seq: seq}] = false
			}
			r.relays.floorReadDueLocked(record)
			r.relays.framesMu.Unlock()
			if floor := testwait.Until(t, "the relay's read of its consumer to end", ended); !record.consumer.matches(floor) {
				t.Errorf("the read hands on the floor %+v, want that of the consumer %+v", floor, record.consumer)
			}
			if now, revision := freshSessionRecord(t, r.admin, landedCreateSession); revision != before {
				t.Errorf("after the read the session's record is %+v at %d, want it as it was, %+v at %d", now, revision, open, before)
			}
		})
	}
}

// The session answered the message that its relay paused on, and the relay reads its consumer before it
// acknowledges that message. Once the listener stops, the read leaves the replacement that another
// listener left open, so that the next restart finishes it. Before the stop the read goes by the session
// and gives the replacement up. Controls: a read by the session at the stop, and a read by name before it.
func TestTheCheckOfAPausedMessageAtTheStopLeavesAnOpenReplacement(t *testing.T) {
	t.Parallel()
	for _, stops := range []bool{true, false} {
		t.Run(fmt.Sprintf("the listener stops: %t", stops), func(t *testing.T) {
			t.Parallel()
			r := newRestartRig(t, consumernames.ModeFresh)
			storeAs(t, r.relayRig, landedCreateSession, "paused-")
			pull := r.pullNow(t)
			msg, err := pull.Next(testwait.Context(t))
			if err != nil {
				t.Fatalf("take the message that the relay pauses on: %v", err)
			}
			pull.Stop()
			r.stopsElsewhere(t, false)
			answers := &probeTerminalAnswers{SessionAcker: msg.SessionAcker}
			ctx, cancel := context.WithCancelCause(r.relays.ctx)
			defer cancel(nil)
			r.run.probe = &relayFrame{run: r.run, relay: r.run.relay, acker: answers, streamID: r.streamID(t), streamSeq: msg.StreamSeq,
				subject: msg.Subject, storedAt: msg.StoredAt, probed: true, answered: true, probeReply: bus.RelayReplyDone, whole: &relayToken{}}
			open, before := freshSessionRecord(t, r.admin, landedCreateSession)
			if open.Op == nil {
				t.Fatalf("the plant did not take: the session's record %+v names no open replacement", open)
			}
			r.relays.owned.Store(true)
			if stops {
				r.relays.beginStop(testwait.Context(t))
				r.relays.relayReturned(ctx, r.run)
			} else {
				r.relays.settleProbeBeforeRewind(ctx, r.run)
			}
			if !r.relays.lines.wait(testwait.Context(t)) {
				t.Fatal("the settlement of the message that the relay paused on did not end")
			}
			if acks := answers.acks.Load(); acks != 1 {
				t.Errorf("the relay acknowledged the message that it paused on %d times, want once", acks)
			}
			now, revision := freshSessionRecord(t, r.admin, landedCreateSession)
			if stops && revision != before || !stops && now.Op != nil {
				t.Errorf("after the check the session's record is %+v at %d, with %+v at %d before it; want the replacement left open: %t", now, revision, open, before, stops)
			}
		})
	}
}

// A session whose consumer is gone and whose creates the server refuses has none until a create is
// taken, however the consumer went, and it enters the gauge once. Control: a relay that counts only
// a restart which answers that it found none leaves the gauge at 0.
func TestASessionWhoseConsumerCannotBeMadeAgainCountsAsWithoutOne(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		deletes bool
	}{
		{"the consumer is gone at the restart's update", false},
		{"the restart deletes the consumer itself", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newRestartRig(t, consumernames.ModeFixed)
			r.leavesMessage(t)
			name, consumers := r.info(t).Name, r.deps.consumers.consumers
			missing := seriesValue(t, r.met, consumerMissingMetric)
			if row.deletes {
				leavePullRequest(t, r.relayRig, landedCreateSession)
			} else {
				consumers.SetRequeueFault(func() bool { r.vanishes(t); return false })
			}
			consumers.SetCreateFault(func(string) error { return errCreateRefused })
			for try := range 3 {
				failed := r.restart(t)
				consumers.SetRequeueFault(nil)
				if _, err := r.harness.client.JS().ConsumerInfo(bus.Stream, name); failed.pull != nil || failed.outcome != relayRetry || !errors.Is(err, natsgo.ErrConsumerNotFound) {
					t.Fatalf("the plant did not take: restart %d = %+v, and the read of the consumer says %v, want a retry and no consumer", try+1, failed, err)
				}
			}
			requireCounts(t, r.met, outcomeCounts{sessionsWithoutConsumerMetric: 1, consumerMissingMetric: missing + 1})
			consumers.SetCreateFault(nil)
			if made := r.restart(t); made.pull == nil {
				t.Fatalf("the restart whose create is taken = %+v, want a pull", made)
			}
			requireCounts(t, r.met, outcomeCounts{sessionsWithoutConsumerMetric: 0, consumerMissingMetric: missing + 1})
		})
	}
}

// The last look of a restart decides: one that found the consumer gone, read another process's
// because that one wrote the session's resume record first, and then failed leaves a session that has
// a consumer. Control: a relay that counts any restart which once found none.
func TestARestartThatFindsTheConsumerAgainCountsNoSessionWithoutOne(t *testing.T) {
	t.Parallel()
	r := newRestartRig(t, consumernames.ModeFixed)
	r.leavesMessage(t)
	gone, consumers := r.info(t), r.deps.consumers.consumers
	missing := seriesValue(t, r.met, consumerMissingMetric)
	var made time.Time
	updates, vanishes := 0, sync.OnceFunc(func() { r.vanishes(t) })
	consumers.SetRequeueFault(func() bool { vanishes(); return false })
	consumers.SetRequeueHold(func(context.Context) error {
		updates++
		return errors.New("the other process's consumer was not updated")
	})
	r.recordsFirst(t, func() {
		made = r.makesElsewhere(t, gone, 0)
		r.leavesMessage(t)
	})
	failed := r.restart(t)
	consumers.SetRequeueFault(nil)
	consumers.SetRequeueHold(nil)
	if failed.pull != nil || failed.outcome != relayRetry || updates != 1 || !r.info(t).Created.Equal(made) {
		t.Fatalf("the plant did not take: the restart = %+v, cut %d times between two updates, want a retry after 1, with the other process's consumer of %s in place", failed, updates, made)
	}
	requireCounts(t, r.met, outcomeCounts{sessionsWithoutConsumerMetric: 0, consumerMissingMetric: missing})
	if next := r.restart(t); next.pull == nil {
		t.Fatalf("the next restart = %+v, want a pull", next)
	}
	requireCounts(t, r.met, outcomeCounts{sessionsWithoutConsumerMetric: 0, consumerMissingMetric: missing})
}

// With fresh names, the consumer is gone, and another listener makes it again while the relay reads it,
// and its session works on a message. The relay looks again after its wait: it leaves that consumer
// alone, and counts no session without one. Controls: a restart that goes on with the new consumer at
// once has the message sent again, and one that takes every find of none for a session without a
// consumer puts it in the gauge.
func TestARestartLooksAgainWhereAnotherListenerMakesTheConsumerThatItReads(t *testing.T) {
	t.Parallel()
	r := newRestartRig(t, consumernames.ModeFresh)
	filters, consumers, other := r.info(t).Config.FilterSubjects, r.deps.consumers.consumers, r.otherProcess(t, consumernames.ModeFresh)
	missing := seriesValue(t, r.met, consumerMissingMetric)
	r.vanishes(t)
	var made time.Time
	var works int
	consumers.SetInfoFault(func(string) error {
		consumers.SetInfoFault(nil)
		start, err := other.Ensure(testwait.Context(t), landedCreateSession, filters, 0)
		if err != nil || !start.Created {
			t.Errorf("the plant did not take: the other listener's consumer = %+v, %v", start, err)
		}
		made = start.CreatedAt
		r.leavesMessage(t)
		works = r.info(t).NumAckPending
		return nil
	})
	if first := r.restart(t); first.pull != nil || first.outcome != relayMissing {
		t.Fatalf("the restart = %+v, want no pull and another look", first)
	}
	if info := r.info(t); !info.Created.Equal(made) || info.NumAckPending != works {
		t.Errorf("after the restart the consumer of %s has %d unconfirmed messages, want the other listener's of %s with %d", info.Created, info.NumAckPending, made, works)
	}
	requireCounts(t, r.met, outcomeCounts{sessionsWithoutConsumerMetric: 0, consumerMissingMetric: missing})
	if next := r.restart(t); next.pull == nil || !next.start.CreatedAt.Equal(made) {
		t.Fatalf("the next look = %+v, want a pull on the consumer of %s", next, made)
	}
	requireCounts(t, r.met, outcomeCounts{sessionsWithoutConsumerMetric: 0, consumerMissingMetric: missing})
	if got, want := r.since(t), map[string]float64{metrics.Other: 1}; !maps.Equal(got, want) {
		t.Errorf("%s counted %v, want %v, for a consumer that another listener made", consumerRestartsMetric, got, want)
	}
}

// A session in the gauge has a consumer again as soon as a restart finds one, also where that restart
// then fails. Control: a relay that takes a session out only at a restart which succeeds leaves the
// gauge at 1.
func TestASessionLeavesTheGaugeOnceARestartFindsItsConsumer(t *testing.T) {
	t.Parallel()
	r := newRestartRig(t, consumernames.ModeFixed)
	r.leavesMessage(t)
	gone, consumers := r.info(t), r.deps.consumers.consumers
	missing := seriesValue(t, r.met, consumerMissingMetric)
	consumers.SetRequeueFault(func() bool { r.vanishes(t); return false })
	consumers.SetCreateFault(func(string) error { return errCreateRefused })
	if first := r.restart(t); first.pull != nil || first.outcome != relayRetry {
		t.Fatalf("the plant did not take: the restart whose create is refused = %+v, want a retry", first)
	}
	consumers.SetRequeueFault(nil)
	consumers.SetCreateFault(nil)
	requireCounts(t, r.met, outcomeCounts{sessionsWithoutConsumerMetric: 1, consumerMissingMetric: missing + 1})
	made := r.makesElsewhere(t, gone, 0)
	r.leavesMessage(t)
	consumers.SetRequeueHold(func(context.Context) error { return errors.New("the consumer was not updated") })
	for try := range 3 {
		if failed := r.restart(t); failed.pull != nil || failed.outcome != relayRetry || !r.info(t).Created.Equal(made) {
			t.Fatalf("the plant did not take: restart %d = %+v, want a retry with the other process's consumer in place", try+1, failed)
		}
		requireCounts(t, r.met, outcomeCounts{sessionsWithoutConsumerMetric: 0, consumerMissingMetric: missing + 1})
	}
	consumers.SetRequeueHold(nil)
	if next := r.restart(t); next.pull == nil {
		t.Fatalf("the restart whose update is answered = %+v, want a pull", next)
	}
	requireCounts(t, r.met, outcomeCounts{sessionsWithoutConsumerMetric: 0, consumerMissingMetric: missing + 1})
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

func (r *restartRig) failsAtItsCreate(t *testing.T) {
	t.Helper()
	consumers, refused := r.deps.consumers.consumers, 0
	consumers.SetCreateFault(func(string) error { refused++; return errCreateRefused })
	defer consumers.SetCreateFault(nil)
	if failed := r.restart(t); failed.pull != nil || !failed.start.CreatedAt.IsZero() || refused == 0 {
		t.Fatalf("the plant did not take: the relay's start = %+v after %d refused creates, want it to fail at one", failed, refused)
	}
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

func (r *restartRig) cutsAtItsRepair() (looked func() []consumerLook) {
	consumers, looks := r.deps.consumers, &r.relays.looks
	consumers.afterRepairPlan = func() {
		consumers.afterRepairPlan = nil
		r.hold.Cut()
	}
	var repairs []consumerLook
	looks.mu.Lock()
	defer looks.mu.Unlock()
	before := looks.onLook
	looks.onLook = func(look consumerLook) {
		if before != nil {
			before(look)
		}
		if look.by == lookRepairAfterDelete {
			r.hold.Restore()
			repairs = append(repairs, look)
		}
	}
	return func() []consumerLook {
		looks.mu.Lock()
		defer looks.mu.Unlock()
		return repairs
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
			r.deps.consumers.repairRegistered(testwait.Context(t), r.deps, landedCreateSession, repairFloor{}, repairAfterRegistration)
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
			second := r.restart(t)
			if second.pull == nil || second.start.Created {
				t.Fatalf("the plant did not take: the restart whose create was refused = %+v, want the earlier create's consumer kept", second)
			}
			r.restarted(t, byStart)
			r.takes(t, second.pull)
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
			if first := r.restart(t); first.pull == nil || !first.start.CreatedAt.Equal(listed.Created) {
				t.Fatalf("the relay's first start = %+v, want a pull on the consumer that the gain listed, created at %s", first, listed.Created)
			}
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
		{name: "a registration makes the consumer that vanished, and its next read of the session's record is refused", only: consumernames.ModeFresh, window: windowMadeBetweenReads, want: []countedRestart{{reason: other, from: byRegistration}}, play: func(t *testing.T, r *restartRig) {
			const read = "$JS.API.STREAM.MSG.GET.KV_" + consumernames.SessionBucket
			gone := r.info(t)
			r.vanishes(t)
			r.reads(t, byRegistration)
			r.stall.pass(consumernames.SentinelKey)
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
				answered <- serveReconnectRoute(t, r.sessionConsumerRig, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(landedCreateSession, "epoch-1")).Code
			}()
			dropped := testwait.Next(t, "the registration to read the session's record after it found no consumer", &r.stall.dropped, func(request droppedRequest) bool { return request.subject == read })
			answerDropped(t, r.admin, dropped, leaderlessStreamAnswer)
			if code := testwait.Receive(t, "the registration to answer", answered); code != http.StatusOK {
				t.Fatalf("the registration whose read was refused answered %d, want it to make the consumer", code)
			}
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
			answerDropped(t, r.admin, dropped, leaderlessStreamAnswer)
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
			r.deps.consumers.repairRegistered(testwait.Context(t), r.deps, landedCreateSession, repairFloor{}, repairAfterRegistration)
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
		{name: "a repair after a delete loses its connection before it reads the consumer, and its next try makes one", want: []countedRestart{{reason: repair, from: byRepair}}, play: func(t *testing.T, r *restartRig) {
			var looked func() []consumerLook
			r.endsAndReturnsUnderItsDelete(t, func() { looked = r.cutsAtItsRepair() })
			r.deletes(t)
			if repairs := looked(); len(repairs) != 2 || len(repairs[0].steps) != 0 {
				t.Fatalf("the plant did not take: the repair after the delete looked %+v, want a first look that read nothing and a second one", repairs)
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
			r.deps.consumers.repairRegistered(testwait.Context(t), r.deps, landedCreateSession, repairFloor{}, repairAfterRegistration)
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

// Where the create of a restart past the stream's end makes its consumer and loses its answer, the
// retry finds that consumer, made after the loss was judged, and keeps it. So the session's consumer
// changed once, and one restart counts, with the boundary that stood before that create.
func TestARetryAfterALostCreatePastTheStreamsEndCountsOneRestart(t *testing.T) {
	t.Parallel()
	r := newRestartRig(t, consumernames.ModeFixed)
	planted, marker := r.info(t), streamLastSeq(t, r.harness.client)+1
	r.vanishes(t)
	if err := r.createsConsumer(t, planted.Name, planted.Config, marker+10, planted.Config.FilterSubjects); err != nil {
		t.Fatalf("create the session's consumer past the stream's end: %v", err)
	}
	r.takesOver()
	r.losesNextAnswer(t, 1, func() {})
	if start := r.starts(t).start; start.Created || start.CreatedAt.Equal(planted.Created) {
		t.Errorf("the restart after the lost answer = %+v, want the consumer that the lost create made", start)
	}
	r.read[byEarlierStart] = marker
	want := []countedRestart{{reason: metrics.Other, from: byEarlierStart}}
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
