//go:build testhooks

package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
)

func (r *landedCreateRig) createThen(t *testing.T, config jetstream.ConsumerConfig, start uint64, filters []string, then func() error) {
	t.Helper()
	r.createThrough(t, r.deps.consumers.consumers, config, start, filters, then)
}

func (r *landedCreateRig) createThrough(t *testing.T, consumers *bus.SessionConsumers, config jetstream.ConsumerConfig, start uint64, filters []string, then func() error) {
	t.Helper()
	consumers.SetCreateFault(func(name string) error {
		consumers.SetCreateFault(nil)
		if err := r.createsConsumer(t, name, config, start, filters); err != nil {
			t.Errorf("create the consumer in the restart's place: %v", err)
		}
		return then()
	})
}

func (r *landedCreateRig) leaveStartBelowFirst(t *testing.T) contracts.Envelope {
	t.Helper()
	consumers := r.deps.consumers.consumers
	consumers.SetCreateFault(func(string) error { return errors.New("the create was not sent") })
	if first := r.restart(t); first.pull != nil {
		t.Fatalf("the plant did not take: the restart whose create failed = %+v", first)
	}
	consumers.SetCreateFault(nil)
	later, last := storeAs(t, r.relayRig, landedCreateSession, "later-")
	if err := r.harness.client.JS().PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Sequence: last}); err != nil {
		t.Fatalf("purge the stream below %d: %v", last, err)
	}
	return later
}

// A create that lands gives the session a new consumer also where the stream is then read as another
// one that ends before the consumer's start, or names no identity. The restart counts it, invalidates the registration and
// checks the filter against the stored row, and starts no pull. The relay's next start writes the
// filter where it is still wrong, before it pulls. Where that start keeps the create's consumer, the
// session's move is judged by the consumer that the create replaced. Where that start is on the stream
// the create named, it has the positions that the create decided.
func TestALandedCreateKeepsItsFactsForTheRelaysNextStart(t *testing.T) {
	t.Parallel()
	const (
		misread       = "the stream's read names another stream"
		nameless      = "the stream names no identity"
		namelessStart = "the stream names no identity at the relay's first start either"
		anotherCreate = "the next start creates another consumer"
		ended         = "the relay ends before its next start"
		belowFirst    = "the consumer starts below the stream's first message"
		filterHeld    = "the session's row is not decodable after the create"
		uncorrected   = "the create's answer is lost, and its consumer cannot be given its filter"
		recovered     = "an earlier restart's create is recovered, and its consumer cannot be given its filter"
	)
	for _, mode := range []consumernames.Mode{consumernames.ModeFixed, consumernames.ModeFresh} {
		rows := []string{misread, nameless, namelessStart, anotherCreate, ended, belowFirst, filterHeld}
		if mode == consumernames.ModeFresh {
			rows = append(rows, uncorrected, recovered)
		}
		for _, row := range rows {
			t.Run(fmt.Sprintf("names %s, %s", mode, row), func(t *testing.T) {
				t.Parallel()
				r, replaced := newLandedCreateRig(t, mode)
				consumers := r.deps.consumers.consumers
				planned := r.streamID(t)
				redelivering, records := 1.0, 1
				addTopic := func() {
					if _, err := r.harness.registry.Upsert(store.Interest{SessionID: landedCreateSession}, []string{heldAdded}); err != nil {
						t.Errorf("store a newer row for the session: %v", err)
					}
				}
				r.deps.consumers.consumerCounts.foundNone(testwait.Context(t), landedCreateSession)
				requireCounts(t, r.met, outcomeCounts{sessionsWithoutConsumerMetric: 1})
				before, began := r.pulls(), streamLastSeq(t, r.harness.client)
				var failed landedRestart
				switch row {
				case nameless, namelessStart:
					r.nameStream(t, "")
					failed = r.restart(t)
				case belowFirst:
					r.leaveStartBelowFirst(t)
					failed = r.restartMisread(t)
				case uncorrected, recovered:
					r.createThen(t, replaced.Config, 3, []string{contracts.LegacyAgentSubject("ses_landed_create_other")}, answerLost)
					if row == recovered {
						consumers.SetInfoFault(func(name string) error {
							if name == replaced.Name {
								return nil
							}
							return errors.New("the created consumer was not read")
						})
						if first := r.restart(t); first.pull != nil {
							t.Fatalf("the plant did not take: the restart whose create's answer was lost = %+v", first)
						}
						consumers.SetInfoFault(nil)
						r.requireRestarts(t, "after the restart whose create's answer was lost", nil, 0)
					}
					consumers.SetUpdateFault(func(string) error {
						consumers.SetUpdateFault(nil)
						return errors.New("the update was not sent")
					})
					failed = r.restart(t)
				case filterHeld:
					r.deps.consumers.afterStoredRowRead = func() {
						r.deps.consumers.afterStoredRowRead = nil
						if _, err := interestBucket(t, r.sessionConsumerRig).Put(landedCreateSession, []byte("{no interest row")); err != nil {
							t.Errorf("store an undecodable row for the session: %v", err)
						}
					}
					failed = r.restart(t)
				default:
					r.deps.consumers.afterStoredRowRead = addTopic
					failed = r.restartMisread(t)
				}
				r.deps.consumers.afterStoredRowRead = nil
				created := r.info(t)
				if created.Created.Equal(replaced.Created) {
					t.Fatalf("the plant did not take: the restart kept the consumer created at %s", created.Created)
				}
				if failed.pull != nil || failed.outcome != relayRetry {
					t.Fatalf("the restart that gives the relay no start = %+v, want no pull and a retry", failed)
				}
				if sent := r.pulls() - before; sent != 0 {
					t.Errorf("the restart that gives the relay no start sent %d pull requests, want none", sent)
				}
				view, _ := r.relayOf(landedCreateSession)
				if view.started {
					t.Errorf("the restart that gives the relay no start started it: %+v", view)
				}
				if row == misread {
					if !slices.Contains(created.Config.FilterSubjects, heldAdded) {
						t.Errorf("the created consumer filters %q, want the topic stored since the restart's read, %s", created.Config.FilterSubjects, heldAdded)
					}
					if answer := r.subscribe(t, consumerRegistration(landedCreateSession, "epoch-1")); answer.Delivery == nil || answer.Delivery.ConsumerStart != created.Config.OptStartSeq {
						t.Errorf("the registration after the create landed answered %s, want consumer_start %d", answer.raw, created.Config.OptStartSeq)
					}
				}
				r.requireRestarts(t, "after the create landed", map[string]float64{consumerRestartRedeliver: redelivering}, 0)
				requireCounts(t, r.met, outcomeCounts{sessionsWithoutConsumerMetric: 0})
				readings := []uint64{r.createRead(t, began)}
				if row == belowFirst {
					readings[0] = streamLastSeq(t, r.harness.client)
				}
				if row == anotherCreate {
					r.takeHeld(t, r.pullNow(t))
				}
				_, last := storeAs(t, r.relayRig, landedCreateSession, "since-")

				switch row {
				case nameless:
					readings[0] = last
					r.nameStream(t, planned)
				case namelessStart:
					if unnamed := r.restart(t); unnamed.pull == nil || unnamed.start.StreamID != "" {
						t.Fatalf("the restart that reads no identity = %+v, want a pull on a stream that it cannot name", unnamed)
					}
					r.requireRestarts(t, "after a start that reads no identity", map[string]float64{consumerRestartRedeliver: 1}, 0)
					r.leavesRequest(t)
					r.nameStream(t, planned)
					if named := r.restart(t); named.pull == nil || named.start.StreamID != planned || !named.start.Created {
						t.Fatalf("the restart that reads the identity = %+v, want a pull on the stream %s by a consumer it created", named, planned)
					}
					r.requireRestarts(t, "after the start that reads the identity", map[string]float64{consumerRestartRedeliver: 2}, 2)
					return
				case filterHeld:
					r.subscribe(t, consumerRegistration(landedCreateSession, "epoch-1"))
				case anotherCreate:
					redelivering, records = 2, 2
					testwait.Until(t, "the pull request that waits on the consumer to take the message stored after it", func() (uint64, bool) {
						delivered := r.info(t).Delivered.Stream
						return delivered, delivered == last
					})
				case ended:
					r.relays.runExited(r.run, relayCancelNotOurs)
					r.requireReadings(t, r.requireRestarts(t, "after the relay ended", map[string]float64{consumerRestartRedeliver: 1}, 1), r.run.id, 0, readings...)
					return
				}
				var filter []string
				r.relays.beforeStartRecord = func(observationPoint) { filter = r.info(t).Config.FilterSubjects }
				next := r.restart(t)
				if row != misread && row != anotherCreate && !slices.Equal(filter, replaced.Config.FilterSubjects) {
					t.Errorf("the consumer filters %q when the relay starts on it, before its pull; want the session's own, %q", filter, replaced.Config.FilterSubjects)
				}
				if next.pull == nil || next.start.StreamID != r.streamID(t) {
					t.Fatalf("the next restart = %+v, want a pull on the stream %s", next, r.streamID(t))
				}
				if (row == anotherCreate) != next.start.Created {
					t.Fatalf("the plant did not take: the next restart = %+v", next.start)
				}
				type facts struct {
					priorCreated              string
					priorSent, priorDelivered uint64
					gap                       bool
				}
				want := facts{priorCreated: replaced.Created.UTC().String(), priorSent: replaced.Delivered.Consumer, priorDelivered: created.Delivered.Stream}
				switch row {
				case nameless:
					want.priorDelivered = next.start.AckFloor
				case anotherCreate:
					want.priorCreated, want.priorSent, want.priorDelivered = created.Created.UTC().String(), 2, last
				case belowFirst:
					want.gap = true
				}
				judged := moveOf(t, r.outcomeRig, landedCreateSession)
				if got := (facts{priorCreated: judged.consumerCreated.UTC().String(), priorSent: judged.consumerDelivered, priorDelivered: next.start.PriorDelivered, gap: next.start.Gap}); got != want {
					t.Errorf("the next start and the judgement of its move say %+v, want %+v", got, want)
				}
				if view, _ := r.relayOf(landedCreateSession); row != nameless && view.priorDelivered < replaced.Delivered.Stream {
					t.Errorf("the relay takes messages up to %d for ones sent before, want up to %d, what the replaced consumer had delivered", view.priorDelivered, replaced.Delivered.Stream)
				}
				read := r.createRead(t, last)
				if row == anotherCreate {
					readings = append(readings, read)
				}
				wrote := r.requireRestarts(t, "after the next start", map[string]float64{consumerRestartRedeliver: redelivering}, records)
				r.requireReadings(t, wrote, r.run.id, read, readings...)
				requireCounts(t, r.met, outcomeCounts{moveSeries(moveBinding): 1})
			})
		}
	}
}

// The read of the stream after a restart's create leaves the relay its start, also where it fails, and
// where the stream was made again before the create and the start lies within it: the start then has that
// stream's facts. Another listener's pull takes the message at the start from the new consumer during
// that read, and its session works on it, so it comes once. The consumer has the newest filter before
// that read, since a message that comes meanwhile on a topic that it lacks is lost. Controls: a restart
// that starts no pull after such a read is made again, and has the message sent again, and one that
// reads the stream first leaves the old filter for that long.
func TestTheReadOfTheStreamAfterACreateLeavesTheRelayItsStart(t *testing.T) {
	t.Parallel()
	for _, mode := range []consumernames.Mode{consumernames.ModeFixed, consumernames.ModeFresh} {
		for _, row := range []struct {
			name      string
			answer    []byte
			passes    time.Duration
			madeAgain bool
		}{
			{name: "is refused", answer: leaderlessStreamAnswer},
			{name: "is not decodable", answer: []byte("{")},
			{name: "gets no answer", passes: storeRequestWaitOr(relayFactReadMost)},
			{name: "finds the stream made again", madeAgain: true},
		} {
			t.Run(fmt.Sprintf("names %s, the read %s", mode, row.name), func(t *testing.T) {
				t.Parallel()
				r, replaced := newLandedCreateRig(t, mode)
				planned, other, from := r.streamID(t), r.otherProcess(t, mode), replaced.AckFloor.Stream+1
				r.deps.consumers.afterStoredRowRead = func() {
					r.deps.consumers.afterStoredRowRead = nil
					if _, err := r.harness.registry.Upsert(store.Interest{SessionID: landedCreateSession}, []string{heldAdded}); err != nil {
						t.Errorf("store a newer row for the session: %v", err)
					}
				}
				if row.madeAgain {
					consumers, direct := r.deps.consumers.consumers, relayRigClient(t, r.url, bus.WithConsumerNames(mode))
					consumers.SetCreateFault(func(string) error {
						consumers.SetCreateFault(nil)
						recreateStream(t, direct, false)
						for range from {
							storeAs(t, r.relayRig, landedCreateSession, "again-")
						}
						return nil
					})
				}
				var held uint64
				next := r.restartReading(t, func() []byte {
					if filter := r.info(t).Config.FilterSubjects; !slices.Contains(filter, heldAdded) {
						t.Errorf("the created consumer filters %q during the read of the stream, want the topic stored since the restart's read, %s", filter, heldAdded)
					}
					pull, err := other.Pull(testwait.Context(t), landedCreateSession, r.info(t).Name, nil)
					if err != nil {
						t.Fatalf("pull on another listener's behalf: %v", err)
					}
					msg, err := pull.Next(testwait.Context(t))
					if err != nil {
						t.Fatalf("take the message at the start on another listener's behalf: %v", err)
					}
					held = msg.StreamSeq
					pull.Stop()
					testwait.Until(t, "the other listener's request to leave the consumer", func() (int, bool) {
						waiting := r.info(t).NumWaiting
						return waiting, waiting == 0
					})
					r.fake.Set(r.fake.Now().Add(row.passes))
					if !row.madeAgain {
						return row.answer
					}
					read, err := r.admin.RequestWithContext(testwait.Context(t), "$JS.API.STREAM.INFO."+bus.Stream, nil)
					if err != nil {
						t.Fatalf("read the stream on the restart's behalf: %v", err)
					}
					return read.Data
				})
				if held != from || r.info(t).Created.Equal(replaced.Created) || (r.streamID(t) != planned) != row.madeAgain {
					t.Fatalf("the plant did not take: the restart kept the consumer created at %s, or the other listener took message %d, not %d, or the stream is %s after %s", replaced.Created, held, from, r.streamID(t), planned)
				}
				if next.pull == nil {
					t.Errorf("the restart = %+v, want a pull", next)
					next = r.restart(t)
				}
				delivered := replaced.Delivered.Stream
				if row.madeAgain {
					delivered = from - 1
				}
				if start := next.start; next.pull == nil || !start.Created || start.StreamID != r.streamID(t) || start.StartSeq != from || start.PriorDelivered != delivered || start.Gap || !start.PriorCreated.Equal(replaced.Created) {
					t.Fatalf("the restart = %+v, want a pull from %d on the stream %s, by a consumer it created after one that had delivered up to %d", next, from, r.streamID(t), delivered)
				}
				_, later := storeAs(t, r.relayRig, landedCreateSession, "later-")
				if msg, err := next.pull.Next(testwait.Context(t)); err != nil || msg.StreamSeq != later {
					t.Fatalf("the relay is sent message %d, %v; want %d, since the other listener's session works on %d", msg.StreamSeq, err, later, held)
				}
				wrote := r.requireRestarts(t, "after the restart", map[string]float64{consumerRestartRedeliver: 1}, 1)
				if row.madeAgain {
					r.requireReadings(t, wrote, r.run.id, from, from)
				}
			})
		}
	}
}

func TestARecreationARestartLeftUnfinishedIsReportedOnce(t *testing.T) {
	t.Parallel()
	const (
		nothing         = "nothing comes between"
		reads           = "the relay reads the consumer"
		rowMoved        = "the session's row moved during the restart"
		registered      = "the session registers"
		pulled          = "the consumer holds a message with no answer"
		uncreated       = "no consumer was created"
		registerCreates = "no consumer was created, and the session registers"
		repairCreates   = "no consumer was created, and a repair makes it"
		deleteUnsent    = "the delete of the consumer never reached the server"
		deleteLost      = "the delete's answer is lost"
		swept           = "the sweep cleans the session's retired consumers"
		listed          = "a gain of the binding listed the consumer"
		readInCreate    = "another process reads the consumer before the restart records it"
		anotherRelay    = "the relay ends, and the session registers with the next relay"
		publishLost     = "the write that records the consumer lands, and its answer is lost"
	)
	for _, mode := range []consumernames.Mode{consumernames.ModeFixed, consumernames.ModeFresh} {
		rows := []string{nothing, reads, rowMoved, registered, pulled, uncreated, registerCreates, repairCreates}
		if mode == consumernames.ModeFixed {
			rows = append(rows, deleteUnsent, deleteLost)
		} else {
			rows = append(rows, swept, listed, readInCreate, anotherRelay, publishLost)
		}
		for _, row := range rows {
			t.Run(fmt.Sprintf("names %s, %s", mode, row), func(t *testing.T) {
				t.Parallel()
				r, replaced := newLandedCreateRig(t, mode)
				consumers := r.deps.consumers.consumers
				r.deps.consumers.consumerCounts.foundNone(testwait.Context(t), landedCreateSession)
				records := 1
				if row == rowMoved {
					r.deps.consumers.afterStoredRowRead = func() {
						r.deps.consumers.afterStoredRowRead = nil
						if _, err := r.harness.registry.Upsert(store.Interest{SessionID: landedCreateSession}, []string{heldAdded}); err != nil {
							t.Errorf("store a newer row for the session: %v", err)
						}
					}
				}
				switch row {
				case uncreated, registerCreates, repairCreates:
					consumers.SetCreateFault(func(string) error { return errors.New("the create was not sent") })
				case deleteUnsent:
					consumers.SetDeleteSendFault(func(string) error { return errors.New("the delete was not sent") })
				case publishLost:
					consumers.SetCreateFault(func(string) error {
						consumers.SetCreateFault(nil)
						r.holdRecordWrites()
						return nil
					})
				case deleteLost:
					consumers.SetDeleteAnswerFault(func(string) error { return errors.New("the delete's answer was lost") })
				case readInCreate:
					r.createThen(t, replaced.Config, 3, replaced.Config.FilterSubjects, func() error {
						if created := r.info(t); created.Created.Equal(replaced.Created) {
							t.Errorf("the plant did not take: the read before the restart records its consumer found %s", created.Name)
						}
						return nil
					})
				default:
					r.createThen(t, replaced.Config, 3, replaced.Config.FilterSubjects, answerLost)
				}
				began, before := r.run.id, streamLastSeq(t, r.harness.client)
				switch row {
				case readInCreate:
				case publishLost:
					r.restartUnanswered(t, replaced)
				default:
					consumers.SetInfoFault(func(name string) error {
						if mode == consumernames.ModeFixed || name == replaced.Name {
							return nil
						}
						return errors.New("the created consumer was not read")
					})
					if first := r.restart(t); first.pull != nil {
						t.Fatalf("the plant did not take: the restart that was left unfinished = %+v", first)
					}
					consumers.SetInfoFault(nil)
					consumers.SetCreateFault(nil)
					consumers.SetDeleteSendFault(nil)
					consumers.SetDeleteAnswerFault(nil)
					r.requireRestarts(t, "after the restart that was left unfinished", nil, 0)
				}
				switch row {
				case reads:
					r.info(t)
				case pulled:
					records = 2
					r.takeHeld(t, r.pullNow(t))
				case swept:
					if _, err := consumers.CleanRetired(testwait.Context(t), landedCreateSession); err != nil {
						t.Fatalf("clean the session's retired consumers: %v", err)
					}
				case listed:
					all, _, err := consumers.ListSessionConsumers(testwait.Context(t))
					if err != nil || all[landedCreateSession] == nil || all[landedCreateSession].Created.Equal(replaced.Created) {
						t.Fatalf("the plant did not take: the listed consumer is %+v: %v", all[landedCreateSession], err)
					}
					r.lists(all[landedCreateSession])
				case registered, registerCreates:
					r.subscribe(t, consumerRegistration(landedCreateSession, "epoch-1"))
				case repairCreates:
					r.deps.consumers.repairRegistered(testwait.Context(t), r.deps, landedCreateSession, repairFloor{}, repairAfterCreate)
				case anotherRelay:
					r.relays.runExited(r.run, relayCancelNotOurs)
					r.subscribe(t, consumerRegistration(landedCreateSession, "epoch-1"))
					r.run = &relayRun{id: "run-another", sessionID: landedCreateSession, done: make(chan struct{}), resume: make(chan uint64, 1), gain: &bindEvidence{}}
					r.relays.relayFor(landedCreateSession, nil, r.run, relayStartRegistration)
				}
				_, last := storeAs(t, r.relayRig, landedCreateSession, "since-")
				next := r.restart(t)
				for range 2 {
					if next.pull == nil {
						next = r.restart(t)
					}
				}
				if next.pull == nil || r.info(t).Created.Equal(replaced.Created) {
					t.Fatalf("the restart = %+v on the consumer created at %s, want a pull on another than %s", next, r.info(t).Created, replaced.Created)
				}
				read := r.createRead(t, last)
				readings := slices.Repeat([]uint64{read}, records)
				if row != uncreated && row != deleteUnsent && row != deleteLost && row != readInCreate {
					readings[0] = r.createRead(t, before)
				}
				reason := consumerRestartRedeliver
				if row == repairCreates {
					reason = consumerRestartRepair
				}
				r.requireReadings(t, r.requireRestarts(t, "after the relay's start", map[string]float64{reason: float64(records)}, records), began, read, readings...)
				if view, _ := r.relayOf(landedCreateSession); view.boundary != read {
					t.Errorf("the relay's boundary is %d, want %d, the stream's last sequence when it started on the recreated consumer", view.boundary, read)
				}
				requireCounts(t, r.met, outcomeCounts{sessionsWithoutConsumerMetric: 0})
			})
		}
	}
}

func TestARecreationThatVanishedCountsOnce(t *testing.T) {
	t.Parallel()
	for _, registers := range []bool{false, true} {
		t.Run(fmt.Sprintf("the session registers before the relay's restart: %t", registers), func(t *testing.T) {
			t.Parallel()
			r, replaced := newLandedCreateRig(t, consumernames.ModeFresh)
			consumers := r.deps.consumers.consumers
			r.createThen(t, replaced.Config, 3, replaced.Config.FilterSubjects, answerLost)
			consumers.SetInfoFault(func(name string) error {
				if name == replaced.Name {
					return nil
				}
				return errors.New("the created consumer was not read")
			})
			if first := r.restart(t); first.pull != nil {
				t.Fatalf("the plant did not take: the restart that was left unfinished = %+v", first)
			}
			consumers.SetInfoFault(nil)
			if err := r.harness.client.JS().DeleteConsumer(bus.Stream, r.info(t).Name); err != nil {
				t.Fatalf("delete the created consumer: %v", err)
			}
			if !registers {
				if looks := r.restart(t); looks.outcome != relayMissing {
					t.Fatalf("the restart that found no consumer = %+v, want the relay to look again", looks)
				}
				r.requireRestarts(t, "after the restart that found no consumer", nil, 0)
				requireCounts(t, r.met, outcomeCounts{sessionsWithoutConsumerMetric: 1, consumerMissingMetric: 1})
			}
			r.subscribe(t, consumerRegistration(landedCreateSession, "epoch-1"))
			want := map[string]float64{consumerRestartLost: 1}
			r.requireRestarts(t, "after the registration", want, 0)
			requireCounts(t, r.met, outcomeCounts{sessionsWithoutConsumerMetric: 0})
			if next := r.restart(t); next.pull == nil {
				t.Fatalf("the relay's restart = %+v, want a pull", next)
			}
			r.requireRestarts(t, "after the relay's start", want, 1)
		})
	}
}

func TestARegistrationsUnansweredCreateCountsOnce(t *testing.T) {
	t.Parallel()
	const (
		restarts    = "a restart adopts it"
		readFirst   = "the consumer is read, and a restart takes it"
		registers   = "the session registers again"
		readThen    = "the consumer is read, and the session registers again"
		uncorrected = "the next registration cannot give it its filter"
	)
	for _, row := range []string{restarts, readFirst, registers, readThen, uncorrected} {
		for _, lacked := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, the relay found no consumer: %t", row, lacked), func(t *testing.T) {
				t.Parallel()
				r, first := newLandedCreateRig(t, consumernames.ModeFresh)
				consumers := r.deps.consumers.consumers
				if err := r.harness.client.JS().DeleteConsumer(bus.Stream, first.Name); err != nil {
					t.Fatalf("delete the session's consumer: %v", err)
				}
				if lacked {
					r.relayFoundNone(t)
				}
				filters := first.Config.FilterSubjects
				if row == uncorrected {
					filters = []string{contracts.LegacyAgentSubject("ses_landed_create_other")}
				}
				r.createThen(t, first.Config, first.Config.OptStartSeq, filters, answerLost)
				consumers.SetInfoFault(func(name string) error {
					if name == first.Name {
						return nil
					}
					return errors.New("the created consumer was not read")
				})
				register := func() int {
					return serveReconnectRoute(t, r.sessionConsumerRig, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(landedCreateSession, "epoch-1")).Code
				}
				if code := register(); code == http.StatusOK {
					t.Fatal("the plant did not take: the registration whose create's answer was lost was answered 200")
				}
				consumers.SetInfoFault(nil)
				if row == readFirst || row == readThen {
					r.info(t)
				}
				if row == uncorrected {
					consumers.SetUpdateFault(func(string) error {
						consumers.SetUpdateFault(nil)
						return errors.New("the update was not sent")
					})
					if code := register(); code == http.StatusOK {
						t.Fatal("the plant did not take: the registration that could not give the consumer its filter was answered 200")
					}
				}
				if row != restarts && row != readFirst {
					if code := register(); code != http.StatusOK {
						t.Fatalf("the next registration was answered %d", code)
					}
				}
				next := r.restart(t)
				if next.pull == nil {
					next = r.restart(t)
				}
				if next.pull == nil {
					t.Fatalf("the relay's restart = %+v, want a pull", next)
				}
				r.requireRestarts(t, "after the relay's start", map[string]float64{consumerRestartLost: 1}, 1)
				requireCounts(t, r.met, outcomeCounts{sessionsWithoutConsumerMetric: 0})
			})
		}
	}
}

// A first look counts nothing, so the create that finished another process's replacement is all that
// remembers the messages missing below the new consumer. Control: keep no uncounted create.
func TestTheGapOfAReplacementFinishedForAnotherProcessWaitsForAStart(t *testing.T) {
	t.Parallel()
	for _, answered := range []bool{true, false} {
		t.Run(fmt.Sprintf("the create is answered: %t", answered), func(t *testing.T) {
			t.Parallel()
			r, replaced := newLandedCreateRig(t, consumernames.ModeFresh)
			other := r.otherProcess(t, consumernames.ModeFresh)
			other.SetCreateFault(func(string) error { return errors.New("the create was not sent") })
			if start, err := other.RestartAtFloor(testwait.Context(t), landedCreateSession, replaced.Config.FilterSubjects); err == nil {
				t.Fatalf("the plant did not take: the other process finished its replacement: %+v", start)
			}
			_, last := storeAs(t, r.relayRig, landedCreateSession, "later-")
			if err := r.harness.client.JS().PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Sequence: last}); err != nil {
				t.Fatalf("purge the stream below %d: %v", last, err)
			}
			r.relays.looks.forget(landedCreateSession)
			var first landedRestart
			if answered {
				first = r.restartMisread(t)
			} else {
				r.createThen(t, replaced.Config, replaced.AckFloor.Stream+1, replaced.Config.FilterSubjects, answerLost)
				first = r.restart(t)
			}
			if first.pull != nil || r.info(t).Created.Equal(replaced.Created) {
				t.Fatalf("the plant did not take: the restart = %+v, want a new consumer and no pull", first)
			}
			next := r.restart(t)
			if next.pull == nil || next.start.Created {
				t.Fatalf("the plant did not take: the next start = %+v, want the new consumer kept and a pull", next)
			}
			if !next.start.Gap {
				t.Errorf("the next start = %+v, want the gap below message %d that the create found", next.start, last)
			}
			r.requireRestarts(t, "after the next start", nil, 0)
		})
	}
}

// The server moves a consumer created below the stream's first message up to it, so the relay
// alone remembers that messages went missing. It does so from the start that found it until a
// frame says so, whether the pull after that start failed to open or ended with no frame, and also
// where the server puts back the message of that pull too late for the relay's next start.
func TestAStartsGapIsHeldUntilAFrameCarriesIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		mode         consumernames.Mode
		opened, late bool
	}{
		{mode: consumernames.ModeFixed, opened: true}, {mode: consumernames.ModeFixed, opened: true, late: true}, {mode: consumernames.ModeFixed},
		{mode: consumernames.ModeFresh, opened: true}, {mode: consumernames.ModeFresh, opened: true, late: true}, {mode: consumernames.ModeFresh},
	} {
		t.Run(fmt.Sprintf("names %s, the pull after the start opened: %t, its message put back late: %t", row.mode, row.opened, row.late), func(t *testing.T) {
			t.Parallel()
			r, replaced := newLandedCreateRig(t, row.mode)
			later := r.leaveStartBelowFirst(t)
			starting, end := context.WithCancel(testwait.Context(t))
			defer end()
			if !row.opened {
				r.relays.beforeStartRecord = func(observationPoint) { end() }
			}
			start, pull, _ := r.relays.restart(starting, r.run)
			if view, _ := r.relayOf(landedCreateSession); (pull != nil) != row.opened || !view.started || r.info(t).Created.Equal(replaced.Created) {
				t.Fatalf("the plant did not take: the restart below the stream's first message = %+v, a pull %t and the relay %+v; want a created consumer, a started relay and a pull %t", start, pull != nil, view, row.opened)
			}
			switch {
			case row.late:
				r.takeUnanswered(t, pull)
				consumers := r.deps.consumers.consumers
				consumers.SetRequeueFault(func() bool { consumers.SetRequeueFault(nil); return true })
			case pull != nil:
				pull.Stop()
			}

			r.relays.owned.Store(true)
			standIn := startSessionStandIn(t, r.url, landedCreateSession, nil)
			for _, want := range []string{"true", ""} {
				ctx, end := context.WithCancel(testwait.Context(t))
				ended := make(chan relayCancelReason, 1)
				go func() { ended <- r.relays.relay(ctx, r.run) }()
				frame := testwait.UntilBeforeAnswer(t, "a frame for the session", "the relay", ended, func() (frame relayedFrame, came bool) {
					select {
					case frame = <-standIn.frames:
						return frame, true
					default:
						return frame, false
					}
				})
				requireFrames(t, []relayedFrame{frame}, later)
				if got := frame.msg.Header.Get(bus.RelayHeaderGap); got != want {
					t.Errorf("the frame carries %s %q, want %q", bus.RelayHeaderGap, got, want)
				}
				end()
				testwait.Receive(t, "the relay to end", ended)
			}
			const again = "session relay restarts again: not all of the unconfirmed messages its restart had the server put back came"
			if row.late && len(linesIn(r.harness.logs.String(), again, nil)) == 0 {
				t.Error("the plant did not take: no start of the relay missed the message that the server put back late")
			}
		})
	}
}

// The next start keeps a consumer that a create made late, and the session has messages of it by then. What the
// server has not put back in time is counted by what this consumer has sent, and not by what the one before
// had. So the relay restarts for a missing message, and the session gets it before a newer one.
func TestAStartOnALandedCreatesConsumerCountsItsOwnMissingMessages(t *testing.T) {
	t.Parallel()
	for _, mode := range []consumernames.Mode{consumernames.ModeFixed, consumernames.ModeFresh} {
		t.Run("names "+string(mode), func(t *testing.T) {
			t.Parallel()
			r, replaced := newLandedCreateRig(t, mode)
			if failed := r.restartMisread(t); failed.pull != nil || r.info(t).Created.Equal(replaced.Created) {
				t.Fatalf("the plant did not take: the restart whose create landed = %+v, want another consumer and no pull", failed)
			}
			storeAs(t, r.relayRig, landedCreateSession, "confirmed-")
			returned, _ := storeAs(t, r.relayRig, landedCreateSession, "returned-")
			missing, _ := storeAs(t, r.relayRig, landedCreateSession, "missing-")
			pull, held := r.pullNow(t), []bus.SessionMessage(nil)
			for range replaced.NumAckPending + 3 {
				msg, err := pull.Next(testwait.Context(t))
				if err != nil {
					t.Fatalf("take a message of the landed create's consumer: %v", err)
				}
				held = append(held, msg)
			}
			pull.Stop()
			confirmed, unconfirmed := held[:len(held)-2], held[len(held)-2:]
			for _, msg := range confirmed {
				if err := msg.Ack(); err != nil {
					t.Fatalf("confirm the message at %d: %v", msg.StreamSeq, err)
				}
			}
			now := testwait.Until(t, "the landed create's consumer to hold two messages and no pull request", func() (*jetstream.ConsumerInfo, bool) {
				info := r.info(t)
				return info, info.NumAckPending == len(unconfirmed) && info.NumWaiting == 0
			})
			if now.Delivered.Consumer <= replaced.Delivered.Consumer {
				t.Fatalf("the plant did not take: the landed create's consumer has sent %d messages and the one before %d, want more", now.Delivered.Consumer, replaced.Delivered.Consumer)
			}
			if err := unconfirmed[0].NakWithDelay(0); err != nil {
				t.Fatalf("give back the message at %d: %v", unconfirmed[0].StreamSeq, err)
			}
			consumers := r.deps.consumers.consumers
			consumers.SetRequeueFault(func() bool { consumers.SetRequeueFault(nil); return true })

			r.relays.owned.Store(true)
			standIn := startSessionStandIn(t, r.url, landedCreateSession, answerDone)
			ctx, end := context.WithCancel(testwait.Context(t))
			ended := make(chan relayCancelReason, 1)
			go func() { ended <- r.relays.relay(ctx, r.run) }()
			frames := []relayedFrame{testwait.Receive(t, "the first frame after the restart", standIn.frames)}
			newer, _ := storeAs(t, r.relayRig, landedCreateSession, "newer-")
			for _, want := range [][]contracts.Envelope{{returned, missing}, {returned, missing, newer}} {
				frames = append(frames, testwait.Receive(t, "the next frame after the restart", standIn.frames))
				requireFrames(t, frames, want...)
			}
			end()
			testwait.Receive(t, "the relay to end", ended)
		})
	}
}

// A relay starts on a consumer, and then on one that a create made late in its place. What the session has
// answered is still proved from where the relay's first start began, since this relay had each message from
// there. Control: start the proof with the next start's own facts, which do not name the consumer before.
func TestAStartOnALandedCreatesConsumerGoesOnWithTheProofOfTheOneBefore(t *testing.T) {
	t.Parallel()
	for _, mode := range []consumernames.Mode{consumernames.ModeFixed, consumernames.ModeFresh} {
		t.Run("names "+string(mode), func(t *testing.T) {
			t.Parallel()
			r, _ := newLandedCreateRig(t, mode)
			proves := func(start bus.SessionConsumerStart) session.ExpiryProof {
				relay := r.relays.expiryRelay(landedCreateSession, start.StreamID)
				return session.ExpiryAnswer{Position: start.ExpiryPosition(), Relay: relay}.Prove(relay, 0, time.Time{})
			}
			first := r.restart(t)
			if first.pull == nil {
				t.Fatalf("the relay's first start = %+v, want a pull", first)
			}
			began := proves(first.start)
			if msg, err := first.pull.Next(testwait.Context(t)); err != nil || msg.Ack() != nil {
				t.Fatalf("confirm a message of the first start's consumer: %v", err)
			}
			storeAs(t, r.relayRig, landedCreateSession, "unanswered-")
			r.takeHeld(t, first.pull)
			before := r.info(t)
			failed, late := r.restartMisread(t), r.info(t)
			if failed.pull != nil || late.Created.Equal(before.Created) || began.From == 0 || late.Config.OptStartSeq <= began.From {
				t.Fatalf("the plant did not take: the restart whose create landed = %+v, want no pull and another consumer that starts after %d, where the relay's proof began, not at %d", failed, began.From, late.Config.OptStartSeq)
			}
			next := r.restart(t)
			if next.pull == nil || next.start.Created {
				t.Fatalf("the plant did not take: the next start = %+v, want the late consumer kept and a pull", next)
			}
			if proof := proves(next.start); !proof.Began.Equal(late.Created) || proof.From != began.From {
				t.Errorf("the proof is of the consumer made at %s and begins at message %d, want the one made at %s and %d, where the relay's first proof began", proof.Began, proof.From, late.Created, began.From)
			}
		})
	}
}
