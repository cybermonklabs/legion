//go:build testhooks

package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/metrics"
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
			restartRow{name: "the consumer is gone at the first of the two updates of the relay's restart, and another process makes it from " + from + " before the second", only: consumernames.ModeFixed, want: []countedRestart{{reason: lost, raises: true}}, play: func(t *testing.T, r *restartRig) {
				var made time.Time
				gone, consumers := r.info(t), r.deps.consumers.consumers
				consumers.SetRequeueHold(func(context.Context) error {
					made = r.makesElsewhere(t, gone, uint64(later))
					return nil
				})
				defer consumers.SetRequeueHold(nil)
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

// A consumer that is gone at the first update of the relay's restart leaves its delivered position to
// the relay, so a message sent again counts as redelivered. The restart makes its own consumer from
// the lost one's floor, whatever its second update answers, and the recreation writes its line once.
// Controls: a restart that keeps the consumer another process made, and one that writes the line
// again as it makes the consumer from a saved start.
func TestAConsumerGoneAtTheFirstUpdateLeavesItsDeliveredPosition(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name           string
		cut, elsewhere bool
		later          uint64
	}{
		{"the second update finds none", false, false, 0},
		{"another process's consumer answers the second update", false, true, 0},
		{"another process's consumer refuses the second update", false, true, 1},
		{"the second update loses its connection", true, false, 0},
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
				consumers.SetRequeueHold(func(context.Context) error {
					if row.elsewhere {
						r.makesElsewhere(t, gone, row.later)
					}
					return nil
				})
				defer consumers.SetRequeueHold(nil)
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

// A restart that finds another process's consumer at its second update still tells the relay what the
// one it read had delivered, whether it keeps the found one or makes its own because the found one
// goes too. Control: a restart that forgets the consumer it read first leaves the relay at the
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
			consumers.SetRequeueHold(func(ctx context.Context) error {
				if found != nil {
					return nil
				}
				r.vanishes(t)
				r.makesElsewhere(t, gone, 0)
				if row.makes {
					if _, err := r.harness.client.Connection().RequestWithContext(ctx, "$JS.API.CONSUMER.MSG.NEXT."+bus.Stream+"."+gone.Name, []byte(`{"batch":1}`)); err != nil {
						t.Errorf("take the other process's first message with no answer: %v", err)
					}
				}
				found = r.info(t)
				return nil
			})
			next := r.restart(t)
			consumers.SetRequeueFault(nil)
			consumers.SetRequeueHold(nil)
			if next.pull == nil || found == nil || next.start.Created != row.makes || r.info(t).Created.Equal(found.Created) == row.makes || found.Delivered.Stream >= lost {
				t.Fatalf("the plant did not take: the restart = %+v, the other process's consumer %+v, want it at a position below %d and gone too: %t", next, found, lost, row.makes)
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

// Another listener stores a topic and makes the consumer again between the two updates of a restart,
// whose second update then takes that topic off the consumer. The restart reads the consumer again,
// and where that read is refused, or gets no answer within the restart's time, it still sets the
// filter from the session's newest row. Controls: a relay that takes the refusal for a restart which
// wrote nothing, and one that sets the filter in what is left of the restart's time.
func TestARefusedRestartCorrectsTheFilterItWrote(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		mode       consumernames.Mode
		moved      bool
		unanswered bool
	}{
		{name: "fixed names", mode: consumernames.ModeFixed},
		{name: "fixed names, and the read gets no answer within the restart's time", mode: consumernames.ModeFixed, unanswered: true},
		{name: "fixed names, and the refused read follows another process's write of the resume record", mode: consumernames.ModeFixed, moved: true},
		{name: "fresh names", mode: consumernames.ModeFresh},
		{name: "fresh names, and the read gets no answer within the restart's time", mode: consumernames.ModeFresh, unanswered: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newRestartRig(t, row.mode)
			r.leavesMessage(t)
			before, consumers := r.info(t), r.deps.consumers.consumers
			var atTheRead []string
			refuseNextRead := func() {
				consumers.SetInfoFault(func(name string) error {
					consumers.SetInfoFault(nil)
					stands, err := r.harness.client.JS().ConsumerInfo(bus.Stream, name)
					if err != nil {
						t.Errorf("read the consumer at the restart's refused read: %v", err)
						return err
					}
					atTheRead = stands.Config.FilterSubjects
					if row.unanswered {
						r.fake.Set(r.fake.Now().Add(relayRestartCallBudget()))
						return context.DeadlineExceeded
					}
					return &jetstream.APIError{Code: 503, ErrorCode: 10008, Description: "JetStream system temporarily unavailable"}
				})
			}
			var made time.Time
			consumers.SetRequeueHold(func(context.Context) error {
				consumers.SetRequeueHold(nil)
				r.vanishes(t)
				r.follows(t, heldAdded)
				if err := r.createsConsumer(t, before.Name, before.Config, before.Config.OptStartSeq, append(slices.Clone(before.Config.FilterSubjects), heldAdded)); err != nil {
					t.Errorf("make the consumer again on another process's behalf: %v", err)
				}
				made = r.info(t).Created
				if !row.moved {
					refuseNextRead()
					return nil
				}
				r.holdsMessage(t)
				r.recordsFirst(t, refuseNextRead)
				return nil
			})
			failed := r.restart(t)
			if failed.pull != nil || failed.outcome != relayRetry || atTheRead == nil || slices.Contains(atTheRead, heldAdded) {
				t.Fatalf("the plant did not take: the restart's outcome is %v, with a pull: %t, and the consumer filtered %q at its refused read; want a retry, and a filter from before the topic %s", failed.outcome, failed.pull != nil, atTheRead, heldAdded)
			}
			after := r.info(t)
			if !after.Created.Equal(made) {
				t.Fatalf("the plant did not take: the consumer was made at %s, want the other process's of %s", after.Created, made)
			}
			if !slices.Contains(after.Config.FilterSubjects, heldAdded) {
				t.Errorf("after the refused restart the consumer filters %q, want the topic stored since the restart's read, %s", after.Config.FilterSubjects, heldAdded)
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

// A session whose consumer is gone and whose creates the server refuses has none until a create is
// taken, however the consumer went, and it enters the gauge once. Control: a relay that counts only
// a restart which answers that it found none leaves the gauge at 0.
func TestASessionWhoseConsumerCannotBeMadeAgainCountsAsWithoutOne(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                string
		deletes, afterwards bool
	}{
		{name: "the consumer is gone at the restart's update"},
		{name: "the restart deletes the consumer itself", deletes: true},
		{name: "the restart deletes the consumer after its update, and the session's row is newer than its filter", deletes: true, afterwards: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newRestartRig(t, consumernames.ModeFixed)
			r.leavesMessage(t)
			name, consumers := r.info(t).Name, r.deps.consumers.consumers
			missing := seriesValue(t, r.met, consumerMissingMetric)
			switch {
			case row.afterwards:
				consumers.SetRequeueHold(func(context.Context) error {
					consumers.SetRequeueHold(nil)
					r.follows(t, heldAdded)
					r.leavesRequest(t)
					return nil
				})
			case row.deletes:
				leavePullRequest(t, r.relayRig, landedCreateSession)
			default:
				consumers.SetRequeueFault(func() bool { r.vanishes(t); return false })
			}
			for try := range 3 {
				consumers.SetCreateFault(func(string) error {
					consumers.SetCreateFault(nil)
					return errCreateRefused
				})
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
		if updates++; updates > 1 {
			return errors.New("the other process's consumer was not updated")
		}
		return nil
	})
	r.recordsFirst(t, func() {
		made = r.makesElsewhere(t, gone, 0)
		r.leavesMessage(t)
	})
	failed := r.restart(t)
	consumers.SetRequeueFault(nil)
	consumers.SetRequeueHold(nil)
	if failed.pull != nil || failed.outcome != relayRetry || updates != 2 || !r.info(t).Created.Equal(made) {
		t.Fatalf("the plant did not take: the restart = %+v after %d updates, want a retry after 2, with the other process's consumer of %s in place", failed, updates, made)
	}
	requireCounts(t, r.met, outcomeCounts{sessionsWithoutConsumerMetric: 0, consumerMissingMetric: missing})
	if next := r.restart(t); next.pull == nil {
		t.Fatalf("the next restart = %+v, want a pull", next)
	}
	requireCounts(t, r.met, outcomeCounts{sessionsWithoutConsumerMetric: 0, consumerMissingMetric: missing})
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
