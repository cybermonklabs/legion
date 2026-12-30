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
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/metrics"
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
	pull, err := other.Pull(testwait.Context(t), landedCreateSession, before.Name)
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
// again at that floor. The relay then puts the newest topics on it at once. Controls: a restart that goes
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

// Another process makes the session's consumer again under a restart that keeps it, and the stream was
// replaced before that, or names no identity after it. The restart's start names the stream that it read
// first, so the relay does not pull from there: it restarts again, and then starts on the stream that the
// consumer stands on. Control: a relay that takes the first start names the old stream.
func TestARestartWhoseConsumerWasMadeAgainReadsItsStreamOnceMore(t *testing.T) {
	t.Parallel()
	for _, replaced := range []bool{true, false} {
		t.Run(fmt.Sprintf("the stream is replaced: %t", replaced), func(t *testing.T) {
			t.Parallel()
			r := newRestartRig(t, consumernames.ModeFixed)
			r.follows(t, heldAdded)
			before, consumers, js := r.info(t), r.deps.consumers.consumers, r.harness.client.JS()
			old, err := r.harness.client.StreamID(testwait.Context(t))
			if err != nil {
				t.Fatalf("read the stream's identity: %v", err)
			}
			names := func(id string) {
				info, err := js.StreamInfo(bus.Stream)
				if err != nil {
					t.Fatalf("read the stream: %v", err)
				}
				config := info.Config
				if config.Metadata = maps.Clone(config.Metadata); id == "" {
					delete(config.Metadata, bus.StreamIDMetadataKey)
				} else {
					config.Metadata[bus.StreamIDMetadataKey] = id
				}
				if _, err := js.UpdateStream(&config); err != nil {
					t.Fatalf("name the stream %q: %v", id, err)
				}
			}
			takes := false
			consumers.SetUpdateFault(func(string) error {
				consumers.SetUpdateFault(nil)
				if replaced {
					replaceStream(t, js)
				} else {
					r.vanishes(t)
					names("")
				}
				if err := r.createsConsumer(t, before.Name, before.Config, before.Config.OptStartSeq, before.Config.FilterSubjects); err != nil {
					t.Fatalf("make the consumer again on another process's behalf: %v", err)
				}
				takes = true
				return nil
			})
			if first := r.restart(t); !takes || first.pull != nil || first.outcome != relayRetry {
				t.Fatalf("the restart = %+v with the consumer made again: %t; want no pull, and another restart", first, takes)
			}
			if !replaced {
				names(old)
			}
			again := r.restart(t)
			now, err := r.harness.client.StreamID(testwait.Context(t))
			if err != nil || (now != old) != replaced {
				t.Fatalf("the plant did not take: the stream is %s (%v), and was %s", now, err, old)
			}
			if again.pull == nil || again.start.StreamID != now || again.start.Gap {
				t.Fatalf("the next restart = %+v, want a pull on the stream %s with no gap", again, now)
			}
			if filters := r.info(t).Config.FilterSubjects; !slices.Contains(filters, heldAdded) {
				t.Errorf("after it the consumer filters %q, want the topic that was added, %s", filters, heldAdded)
			}
			for stored := uint64(0); stored < before.Config.OptStartSeq; {
				_, stored = storeAs(t, r.relayRig, landedCreateSession, "stored-")
			}
			if _, err := again.pull.Next(testwait.Context(t)); err != nil {
				t.Fatalf("take a message of the stream: %v", err)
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

func (r *restartRig) restartUnsaved(t *testing.T, does func()) landedRestart {
	t.Helper()
	restarted := make(chan landedRestart, 1)
	go func() {
		start, pull, outcome := r.relays.restart(testwait.Context(t), r.run)
		restarted <- landedRestart{start: start, pull: pull, outcome: outcome}
	}()
	held := testwait.Until(t, "the restart to come to the write that saves the start", func() (*testnats.HeldReplies, bool) {
		held := r.held.Load()
		return held, held != nil
	})
	testwait.Receive(t, "the write that saves the start to go unanswered", held.Withheld())
	r.hold.Release()
	if record, _ := freshSessionRecord(t, r.admin, landedCreateSession); record.Op == nil {
		t.Fatalf("the plant did not take: the record is %+v, want an open operation", record)
	}
	does()
	r.fake.Set(r.fake.Now().Add(relayRestartCallBudget()))
	return testwait.Receive(t, "the restart to end", restarted)
}

// A restart opens the session's next consumer, saves its start and fails: the answer to that write does
// not come, or the consumer it kept is gone and the create is refused. The next restart makes the
// consumer at the saved start, with the newest topics, though another process confirmed everything that
// its waiting pull request took meanwhile.
func TestARestartThatLeavesTheNextConsumerOpenLosesNoMessage(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		gone bool
	}{
		{name: "the write that saves the start lands, and its answer does not come within the restart's time"},
		{name: "the consumer is gone, and the create is refused", gone: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newRestartRig(t, consumernames.ModeFresh)
			sent, came := map[string]uint64{"held": r.leavesMessage(t)}, map[uint64]bool{}
			before, consumers, other := r.info(t), r.deps.consumers.consumers, r.otherProcess(t, consumernames.ModeFresh)
			var open *bus.SessionPull
			var taken []bus.SessionMessage
			takesTo := func(seq uint64) {
				for len(taken) == 0 || taken[len(taken)-1].StreamSeq != seq {
					msg, err := open.Next(testwait.Context(t))
					if err != nil {
						t.Fatalf("take a message on another process's behalf: %v", err)
					}
					taken = append(taken, msg)
				}
			}
			stores := func() {
				ack, err := r.harness.client.JS().Publish(heldAddedMessage, marshalListenerEnvelope(t, listenerTestEnvelope(heldAddedMessage, "added-"+id.New())))
				if err != nil {
					t.Fatalf("store a message on the topic taken off: %v", err)
				}
				sent["on the topic taken off"] = ack.Sequence
				_, sent["of the session"] = storeAs(t, r.relayRig, landedCreateSession, "later-")
				if open != nil {
					takesTo(sent["of the session"])
					open.Stop()
				}
			}
			consumers.SetRequeueHold(func(context.Context) error {
				consumers.SetRequeueHold(nil)
				r.follows(t, heldAdded)
				if row.gone {
					r.vanishes(t)
					return nil
				}
				var err error
				if open, err = other.Pull(testwait.Context(t), landedCreateSession, before.Name); err != nil {
					t.Fatalf("pull on another process's behalf: %v", err)
				}
				t.Cleanup(open.Stop)
				takesTo(sent["held"])
				r.requests(t, true)
				r.holdRecordWrites()
				return nil
			})
			var failed landedRestart
			if row.gone {
				consumers.SetCreateFault(func(string) error { consumers.SetCreateFault(nil); stores(); return errCreateRefused })
				failed = r.restart(t)
			} else {
				failed = r.restartUnsaved(t, stores)
			}
			if failed.pull != nil || failed.outcome != relayRetry || len(sent) != 3 {
				t.Fatalf("the plant did not take: the restart = %+v after the messages %v, want a retry after three", failed, sent)
			}
			for _, msg := range taken {
				if err := msg.Ack(); err != nil {
					t.Fatalf("confirm a message on another process's behalf: %v", err)
				}
			}
			made := r.restart(t)
			if made.pull == nil {
				t.Fatalf("the restart after the failed one = %+v, want a pull", made)
			}
			if saved := before.AckFloor.Stream + 1; !made.start.Created || made.start.Name == before.Name || made.start.StartSeq != saved {
				t.Errorf("the restart after the failed one starts %s, created %t, at %d; want another consumer than %s, created at the saved start %d", made.start.Name, made.start.Created, made.start.StartSeq, before.Name, saved)
			}
			_, last := storeAs(t, r.relayRig, landedCreateSession, "last-")
			for !came[last] {
				msg, err := made.pull.Next(testwait.Context(t))
				if err != nil {
					t.Fatalf("take the messages of the next start: %v; %v came", err, came)
				}
				came[msg.StreamSeq] = true
			}
			for name, seq := range sent {
				if !came[seq] {
					t.Errorf("the message %s, at %d, never came; %v came", name, seq, came)
				}
			}
		})
	}
}

type failedRestartRow struct {
	name       string
	mode       consumernames.Mode
	madeAgain  bool
	unanswered bool
	unknown    bool
	confirms   bool
	elsewhere  bool
	goesOn     bool
}

// A restart puts its older filter on the consumer and then fails while it replaces that consumer.
// Meanwhile a message comes on a topic that another listener stored, and one of the session's own: the
// waiting pull request of another process passes the first and takes the second. The next restart, of
// this process or of another, still delivers every message. With fresh names it does so also where the
// other process confirmed all that it took, since the failed restart had saved its start. The test reads
// the old consumer by its name, since a read of the session's consumer gives the open one up. Controls: a
// correction after every failed restart, and one that gives an open consumer up.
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
		{name: "the create is answered not known, and the other process confirms all that it took", mode: fresh, unknown: true, confirms: true},
		{name: "made again, and the create is refused", mode: fresh, madeAgain: true},
		{name: "made again, the create is refused, and the other process confirms all that it took", mode: fresh, madeAgain: true, confirms: true},
		{name: "made again, and nothing fails", mode: fresh, madeAgain: true, goesOn: true},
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
				if open, err = other.Pull(testwait.Context(t), landedCreateSession, before.Name); err != nil {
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
			refused := &jetstream.APIError{Code: 503, ErrorCode: 10008, Description: "JetStream system temporarily unavailable"}
			if row.mode == fixed {
				consumers.SetDeleteSendFault(func(string) error {
					consumers.SetDeleteSendFault(nil)
					stores()
					if row.goesOn {
						return nil
					}
					return refused
				})
			} else {
				consumers.SetCreateFault(func(string) error {
					consumers.SetCreateFault(nil)
					stores()
					switch {
					case row.goesOn:
						return nil
					case row.unanswered:
						r.fake.Set(r.fake.Now().Add(relayRestartCallBudget()))
						return context.DeadlineExceeded
					case row.unknown:
						return fmt.Errorf("%w: %w", bus.ErrConsumerWriteUnconfirmed, refused)
					}
					return errCreateRefused
				})
			}
			var made landedRestart
			if row.unanswered && row.mode == fixed {
				restarted := make(chan landedRestart, 1)
				go func() {
					start, pull, outcome := r.relays.restart(testwait.Context(t), r.run)
					restarted <- landedRestart{start: start, pull: pull, outcome: outcome}
				}()
				testwait.Next(t, "the read of the stream to go unanswered", &r.stall.dropped, func(request droppedRequest) bool { return strings.HasPrefix(request.subject, "$JS.API.STREAM.INFO.") })
				consumers.SetDeleteSendFault(nil)
				stores()
				r.fake.Set(r.fake.Now().Add(relayRestartCallBudget()))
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
