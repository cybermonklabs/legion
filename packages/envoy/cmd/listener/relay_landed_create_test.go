package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const landedCreateSession = "ses_landed_create"

type landedCreateRig struct {
	*outcomeRig
	stall *subjectStallRelay
	reads *subjectStallRelay
	hold  *testnats.ReplyHold
	calls *heldBounds
	admin *natsgo.Conn
	run   *relayRun
	agent string
	pulls func() int
	held  atomic.Pointer[testnats.HeldReplies]
	lines *cmdtest.LockedBuffer
}

type landedRestart struct {
	start   bus.SessionConsumerStart
	pull    *bus.SessionPull
	outcome relayOutcome
}

func newLandedCreateRig(t *testing.T, mode consumernames.Mode) (*landedCreateRig, *jetstream.ConsumerInfo) {
	t.Helper()
	url := testnats.URL(t)
	hold := testnats.StartReplyHold(t, url)
	r := &landedCreateRig{admin: testnats.Connect(t, url), hold: hold, calls: heldBoundsToTheGiveUp(t), stall: startSubjectStallRelay(t, hold.URL()), reads: startSubjectStallRelay(t, url), agent: contracts.LegacyAgentSubject(landedCreateSession)}
	if mode == consumernames.ModeFresh {
		if _, err := consumernames.CreateSessionBucket(testwait.Context(t), r.admin, bus.ConnRequester{Conn: r.admin}, 1, consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 1}); err != nil {
			t.Fatalf("create the selection bucket: %v", err)
		}
	}
	named := bus.WithConsumerNames(mode)
	consumers := newSessionConsumerRigWithConnections(t, relayRigClient(t, r.reads.relayed, named), url, r.stall.relayed, []bus.ConnectOption{named}, []bus.ConnectOption{bus.WithClock(r.calls)})
	r.outcomeRig = outcomeRigOver(relayRigOver(t, consumers, url, relayPauseFirst, relayPauseMax, nil))
	r.deps.consumers.consumerCounts = newSessionConsumerCounts(r.met)
	r.relays.looksAsHolder()
	_, r.lines = withRelayLog(t, r.outcomeRig)
	if fresh := r.deps.consumers.consumers.Fresh(); fresh != (mode == consumernames.ModeFresh) {
		t.Fatalf("the plant did not take: the listener names its consumers fresh %t, want the mode %s", fresh, mode)
	}
	r.register(t, landedCreateSession)
	pull := r.pullNow(t)
	for range 2 {
		storeAs(t, r.relayRig, landedCreateSession, "acked-")
		if msg, err := pull.Next(testwait.Context(t)); err != nil || msg.Ack() != nil {
			t.Fatalf("ack a message before the restart: %v", err)
		}
	}
	storeAs(t, r.relayRig, landedCreateSession, "held-")
	r.takeHeld(t, pull)
	r.run = &relayRun{id: "run-landed", sessionID: landedCreateSession, done: make(chan struct{}), resume: make(chan uint64, 1), gain: &bindEvidence{}}
	r.relays.relayFor(landedCreateSession, nil, r.run, relayStartRegistration)
	r.pulls = requestsOn(t, r.outcomeRig, "$JS.API.CONSUMER.MSG.NEXT."+bus.Stream+".>")
	r.playsWhatTheWalkPlays(t, mode)
	return r, r.info(t)
}

func (r *landedCreateRig) info(t *testing.T) *jetstream.ConsumerInfo {
	t.Helper()
	info, err := r.deps.consumers.consumers.Info(testwait.Context(t), landedCreateSession)
	if err != nil {
		t.Fatalf("read the session's consumer: %v", err)
	}
	return info
}

func (r *landedCreateRig) pullNow(t *testing.T) *bus.SessionPull {
	t.Helper()
	pull, err := r.deps.consumers.consumers.Pull(testwait.Context(t), landedCreateSession, r.info(t).Name)
	if err != nil {
		t.Fatalf("pull the session's consumer: %v", err)
	}
	return pull
}

func (r *landedCreateRig) takeHeld(t *testing.T, pull *bus.SessionPull) {
	t.Helper()
	if _, err := pull.Next(testwait.Context(t)); err != nil {
		t.Fatalf("take a message with no answer: %v", err)
	}
	pull.Stop()
	testwait.Until(t, "the consumer to hold one message with no answer and no pull request", func() (string, bool) {
		info := r.info(t)
		return fmt.Sprintf("%d messages, %d requests", info.NumAckPending, info.NumWaiting), info.NumAckPending == 1 && info.NumWaiting == 0
	})
	r.leavesRequest(t)
}

func (r *landedCreateRig) leavesRequest(t *testing.T) {
	t.Helper()
	leavePullWaitingOn(t, r.admin, r.info(t).Name)
}

func (l *consumerLooks) relaysBy(relays func(sessionID string) (bool, relayCancelReason, uint64)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.relays = relays
}

func (m *sessionRelays) looksAsHolder() {
	m.looks.relaysBy(func(sessionID string) (bool, relayCancelReason, uint64) {
		entry, order, err := m.sessions.GetOrdered(sessionID)
		switch {
		case err != nil:
			return false, relayCancelSessionGone, order
		case entry.MachineID != m.machineID:
			return false, relayCancelNotOurs, order
		}
		return true, relayCancelUnknown, order
	})
}

func (r *landedCreateRig) relayFoundNone(t *testing.T) {
	t.Helper()
	r.deps.consumers.consumerCounts.foundNone(testwait.Context(t), landedCreateSession)
	r.relays.looks.look(landedCreateSession, consumerLook{by: lookRestart, pauses: true})
}

func (r *landedCreateRig) restart(t *testing.T) landedRestart {
	t.Helper()
	start, pull, outcome := r.relays.restart(testwait.Context(t), r.run)
	if pull != nil {
		t.Cleanup(pull.Stop)
	}
	return landedRestart{start: start, pull: pull, outcome: outcome}
}

func (r *landedCreateRig) restartWithheld(t *testing.T, stall *subjectStallRelay, request string, during func() (answer []byte)) landedRestart {
	t.Helper()
	stall.pass(`"subjects_filter"`)
	stall.stallFirst(1, request)
	restarted := make(chan landedRestart, 1)
	go func() {
		start, pull, outcome := r.relays.restart(testwait.Context(t), r.run)
		restarted <- landedRestart{start: start, pull: pull, outcome: outcome}
	}()
	dropped := testwait.Next(t, "the restart to send "+request, &stall.dropped, func(sent droppedRequest) bool { return strings.HasPrefix(sent.subject, request) })
	if answer := during(); answer != nil {
		answerDropped(t, r.admin, dropped, answer)
	}
	return testwait.Receive(t, "the restart to end", restarted)
}

func (r *landedCreateRig) restartReading(t *testing.T, during func() (answer []byte)) landedRestart {
	t.Helper()
	return r.restartWithheld(t, r.reads, "$JS.API.STREAM.INFO."+bus.Stream, during)
}

func (r *landedCreateRig) restartMisread(t *testing.T) landedRestart {
	t.Helper()
	return r.restartReading(t, func() []byte { return anotherStreamAnswer })
}

func (r *landedCreateRig) requireReadings(t *testing.T, wrote []map[string]any, run string, boundary uint64, readings ...uint64) {
	t.Helper()
	for i, reading := range readings {
		if got := wrote[i]; got["run_id"] != run || got["last_seq"] != float64(reading) || got["boundary"] != float64(boundary) {
			t.Errorf("the record of recreation %d says run %v, last_seq %v and boundary %v; want %s, %d and %d", i+1, got["run_id"], got["last_seq"], got["boundary"], run, reading, boundary)
		}
	}
}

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

func (r *landedCreateRig) createsConsumer(t *testing.T, name string, config jetstream.ConsumerConfig, start uint64, filters []string) error {
	t.Helper()
	return createConsumerOn(t, r.admin, name, config, start, filters)
}

func createConsumerOn(t *testing.T, conn *natsgo.Conn, name string, config jetstream.ConsumerConfig, start uint64, filters []string) error {
	t.Helper()
	js, err := jetstream.New(conn, testnats.RequestTimeout(t))
	if err != nil {
		return err
	}
	config.Name, config.Durable, config.OptStartSeq = name, name, start
	config.FilterSubject, config.FilterSubjects = "", filters
	config.Metadata = maps.Clone(config.Metadata)
	maps.DeleteFunc(config.Metadata, func(key, _ string) bool { return strings.HasPrefix(key, "_nats.") })
	_, err = js.CreateConsumer(testwait.Context(t), bus.Stream, config)
	return err
}

// With fixed names, a restart that deletes the consumer writes a resume record first, and its create
// reads the stream after that. So a create of a restart that began with the stream at since read the
// first such record above since, and since itself where the restart wrote none.
func (r *landedCreateRig) createRead(t *testing.T, since uint64) uint64 {
	t.Helper()
	stored, err := r.harness.client.NextStoredMessage(testwait.Context(t), bus.SessionResumeSubject(landedCreateSession), since+1)
	if errors.Is(err, natsgo.ErrMsgNotFound) {
		return since
	}
	var record bus.SessionResumeRecord
	if err == nil {
		err = json.Unmarshal(stored.Data, &record)
	}
	if err != nil {
		t.Fatalf("read the session's resume record above %d: %v", since, err)
	}
	if record.Restart == "" {
		return since
	}
	return stored.Sequence
}

func answerLost() error { return errors.New("the create's answer was lost") }

var errCreateRefused = &jetstream.APIError{Code: http.StatusBadRequest, ErrorCode: 10026, Description: "maximum consumers limit reached"}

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
// filter where it is still wrong, before it pulls, and has what the create decided: the facts of the
// consumer where that start keeps it, and those of its positions where that start is on the stream
// the create named.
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
				of := func(start bus.SessionConsumerStart) facts {
					return facts{priorCreated: start.PriorCreated.UTC().String(), priorSent: start.PriorSent, priorDelivered: start.PriorDelivered, gap: start.Gap}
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
				if got := of(next.start); got != want {
					t.Errorf("the next start says %+v, want %+v", got, want)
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
					pull, err := other.Pull(testwait.Context(t), landedCreateSession, r.info(t).Name)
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
					r.deps.consumers.repairRegistered(testwait.Context(t), r.deps, landedCreateSession, 0, repairAfterCreate)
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

func (r *landedCreateRig) holdRecordWrites() {
	r.held.Store(r.hold.Hold("$KV." + consumernames.SessionBucket + "."))
}

func (r *landedCreateRig) restartUnanswered(t *testing.T, replaced *jetstream.ConsumerInfo) {
	t.Helper()
	restarted := make(chan landedRestart, 1)
	go func() {
		start, pull, outcome := r.relays.restart(testwait.Context(t), r.run)
		restarted <- landedRestart{start: start, pull: pull, outcome: outcome}
	}()
	held := testwait.Until(t, "the restart to come to the write of the session's record", func() (*testnats.HeldReplies, bool) {
		held := r.held.Load()
		return held, held != nil
	})
	testwait.Receive(t, "the write of the session's record to go unanswered", held.Withheld())
	if record, _ := freshSessionRecord(t, r.admin, landedCreateSession); record.Op != nil || record.Current == replaced.Name {
		t.Fatalf("the plant did not take: the record is %+v, want another consumer than %s and no operation", record, replaced.Name)
	}
	r.hold.Cut()
	if failed := testwait.Receive(t, "the restart to end", restarted); failed.pull != nil || failed.outcome != relayReconnected {
		t.Fatalf("the plant did not take: the restart whose write went unanswered = %+v", failed)
	}
	r.hold.Restore()
	if !bus.Reconnected(testwait.Context(t), r.run.connLost) {
		t.Fatalf("the connection was not back by the test's deadline: %v", r.run.connLost)
	}
	r.run.connLost = nil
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

func (r *landedCreateRig) requireRestarts(t *testing.T, what string, want map[string]float64, records int) []map[string]any {
	t.Helper()
	series := seriesOf(t, string(r.met.Text(consumerRestartsMetric)), consumerRestartsMetric)
	for _, reason := range []string{consumerRestartRedeliver, consumerRestartLost, consumerRestartRepair, metrics.Other} {
		if got := series[`reason="`+reason+`"`]; got != want[reason] {
			t.Errorf("%s: %s counts %g for %s, want %g", what, consumerRestartsMetric, got, reason, want[reason])
		}
	}
	wrote := relayRecordsIn(r.lines.String(), relayEventConsumerRecreated, map[string]any{"session_id": landedCreateSession})
	if len(wrote) != records {
		t.Fatalf("%s: the relay wrote %d consumer_recreated records, want %d: %v", what, len(wrote), records, wrote)
	}
	return wrote
}

func (r *landedCreateRig) nameStream(t *testing.T, id string) {
	t.Helper()
	info, err := r.harness.client.JS().StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	if delete(info.Config.Metadata, bus.StreamIDMetadataKey); id != "" {
		info.Config.Metadata[bus.StreamIDMetadataKey] = id
	}
	if _, err := r.harness.client.JS().UpdateStream(&info.Config); err != nil {
		t.Fatalf("name the stream %q: %v", id, err)
	}
}

// The server moves a consumer created below the stream's first message up to it, so the relay
// alone remembers that messages went missing. It does so from the start that found it until a
// frame says so, whether the pull after that start failed to open or ended with no frame.
func TestAStartsGapIsHeldUntilAFrameCarriesIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		mode   consumernames.Mode
		opened bool
	}{{consumernames.ModeFixed, true}, {consumernames.ModeFixed, false}, {consumernames.ModeFresh, true}, {consumernames.ModeFresh, false}} {
		t.Run(fmt.Sprintf("names %s, the pull after the start opened: %t", row.mode, row.opened), func(t *testing.T) {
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
			if pull != nil {
				pull.Stop()
			}

			standIn := startSessionStandIn(t, r.url, landedCreateSession, nil)
			for _, want := range []string{"true", ""} {
				ctx, end := context.WithCancel(testwait.Context(t))
				ended := make(chan struct{})
				go func() {
					defer close(ended)
					r.relays.relayNATS(ctx, r.run)
				}()
				frame := standIn.next(t, later)
				if got := frame.msg.Header.Get(bus.RelayHeaderGap); got != want {
					t.Errorf("the frame carries %s %q, want %q", bus.RelayHeaderGap, got, want)
				}
				end()
				testwait.Receive(t, "the relay's pass to end", ended)
			}
		})
	}
}

// A landed create raises the boundary of the stream its consumer is then found on, on a stream
// the relay has already started on, and waits for a start that names one.
func TestALandedCreateRaisesTheBoundaryOfTheStreamItsConsumerIsFoundOn(t *testing.T) {
	t.Parallel()
	const otherStream = "stream-landed-other"
	created := presenceStart.Add(-time.Hour)
	recreated := created.Add(time.Minute)
	for _, row := range []struct {
		name   string
		landed bus.SessionConsumerStart
		starts []bus.SessionConsumerStart
		want   uint64
	}{
		{name: "the stream it named", landed: bus.SessionConsumerStart{CreatedAt: recreated, StreamID: floorStream, LastSeq: 40},
			starts: []bus.SessionConsumerStart{{CreatedAt: recreated, StreamID: floorStream, LastSeq: 50}}, want: 40},
		{name: "another stream", landed: bus.SessionConsumerStart{CreatedAt: recreated, StreamID: otherStream, LastSeq: 900},
			starts: []bus.SessionConsumerStart{{CreatedAt: recreated, StreamID: floorStream, LastSeq: 50}}, want: 50},
		{name: "no stream named by the create", landed: bus.SessionConsumerStart{CreatedAt: recreated},
			starts: []bus.SessionConsumerStart{{CreatedAt: recreated, StreamID: floorStream, LastSeq: 50}}, want: 50},
		{name: "a start that names no stream first", landed: bus.SessionConsumerStart{CreatedAt: recreated, StreamID: floorStream, LastSeq: 40},
			starts: []bus.SessionConsumerStart{{CreatedAt: recreated, LastSeq: 45}, {CreatedAt: recreated, StreamID: floorStream, LastSeq: 50}}, want: 40},
		{name: "another consumer on the stream it named", landed: bus.SessionConsumerStart{CreatedAt: recreated, StreamID: floorStream, LastSeq: 40},
			starts: []bus.SessionConsumerStart{{CreatedAt: created, StreamID: floorStream, LastSeq: 50}}, want: 40},
		{name: "another consumer on another stream", landed: bus.SessionConsumerStart{CreatedAt: recreated, StreamID: otherStream, LastSeq: 900},
			starts: []bus.SessionConsumerStart{{CreatedAt: created, StreamID: floorStream, LastSeq: 50}}, want: 10},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newFloorRig(created)
			first := bus.SessionConsumerStart{CreatedAt: created, StreamID: floorStream, LastSeq: 10}
			makes(rig.relays, rig.run, first)
			createsOwn(rig.relays, rig.run, row.landed)
			for _, start := range row.starts {
				rig.relays.relayStarted(rig.run, start)
			}
			if got := rig.boundary(floorStream); got != row.want {
				t.Errorf("the relay's boundary is %d, want %d", got, row.want)
			}
		})
	}
}

func (r *floorRig) boundary(streamID string) uint64 {
	r.relays.framesMu.Lock()
	defer r.relays.framesMu.Unlock()
	return r.run.relay.positions[streamID].boundary
}

// A run's create is recorded for that run, though another run owns the relay by then: at the start
// of the run that took the relay over, at the relay's end under that run, or at once, at the
// first run's own start. Several creates can wait for one start.
func TestALandedCreateIsRecordedForTheRunThatMadeIt(t *testing.T) {
	t.Parallel()
	created := presenceStart.Add(-time.Hour)
	for _, row := range []struct {
		name     string
		end      func(rig *floorRig, next *relayRun, last bus.SessionConsumerStart)
		boundary float64
		records  int
		third    string
	}{
		{name: "the next run's start", boundary: 60, records: 2, end: func(rig *floorRig, next *relayRun, last bus.SessionConsumerStart) {
			last.LastSeq = 70
			rig.relays.relayStarted(next, last)
		}},
		{name: "the next run's own create", boundary: 80, records: 3, third: "run-next", end: func(rig *floorRig, next *relayRun, last bus.SessionConsumerStart) {
			last.CreatedAt, last.Created, last.LastSeq = last.CreatedAt.Add(time.Minute), true, 80
			createsOwn(rig.relays, next, last)
			rig.relays.relayStarted(next, last)
		}},
		{name: "the first run's own create, once the next run owns the relay", boundary: 80, records: 3, third: "run-first", end: func(rig *floorRig, next *relayRun, last bus.SessionConsumerStart) {
			if rig.run.relay.owner != next {
				t.Error("the plant did not take: the next run does not own the relay")
			}
			last.CreatedAt, last.Created, last.LastSeq = last.CreatedAt.Add(time.Minute), true, 80
			createsOwn(rig.relays, rig.run, last)
			rig.relays.relayStarted(rig.run, last)
		}},
		{name: "the relay's end", boundary: 10, records: 2, end: func(rig *floorRig, next *relayRun, _ bus.SessionConsumerStart) {
			rig.relays.runExited(next, relayCancelNotOurs)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newFloorRig(created)
			log, lines := newTestRelayLog(t)
			rig.relays.setLog(log)
			rig.run.id = "run-first"
			rig.relays.relayStarted(rig.run, bus.SessionConsumerStart{CreatedAt: created, StreamID: floorStream, LastSeq: 10})
			rig.relays.framesMu.Lock()
			rig.run.relay.positions[floorStream] = relayPositions{boundary: 10}
			rig.relays.framesMu.Unlock()
			var last bus.SessionConsumerStart
			for i, reading := range []uint64{40, 60} {
				last = bus.SessionConsumerStart{CreatedAt: created.Add(time.Duration(i+1) * time.Minute), StreamID: floorStream, LastSeq: reading}
				createsOwn(rig.relays, rig.run, last)
			}
			next := &relayRun{id: "run-next", sessionID: rig.run.sessionID}
			if record, joined := rig.relays.relayFor(rig.run.sessionID, rig.run, next, relayStartRegistration); record != rig.run.relay || !joined {
				t.Fatal("the plant did not take: the next run did not take the relay over")
			}
			row.end(rig, next, last)
			wrote := relayRecordsIn(lines.String(), relayEventConsumerRecreated, map[string]any{"session_id": rig.run.sessionID})
			if len(wrote) != row.records {
				t.Fatalf("the relay wrote %d consumer_recreated records, want %d: %v", len(wrote), row.records, wrote)
			}
			for i, want := range []struct {
				run     string
				reading float64
			}{{"run-first", 40}, {"run-first", 60}, {row.third, 80}}[:row.records] {
				if got := wrote[i]; got["run_id"] != want.run || got["last_seq"] != want.reading || got["boundary"] != row.boundary {
					t.Errorf("record %d says run %v, last_seq %v and boundary %v; want %s, %g and %g", i+1, got["run_id"], got["last_seq"], got["boundary"], want.run, want.reading, row.boundary)
				}
			}
		})
	}
}

// A consumer whose start named no stream has no floor, under a blank stream or under a named one.
func TestAConsumerOnNoNamedStreamTakesNoFloor(t *testing.T) {
	t.Parallel()
	created := presenceStart.Add(-time.Hour)
	rig := newFloorRig(created)
	rig.relays.relayStarted(rig.run, bus.SessionConsumerStart{CreatedAt: created})
	for _, streamID := range []string{"", floorStream} {
		rig.offer(relayConsumerFloor{streamID: streamID, created: created, ackFloor: 8, delivered: 8})
		if pending := rig.view().pending; !pending.created.IsZero() {
			t.Errorf("a floor filed under stream %q is pending, %+v, want none", streamID, pending)
		}
	}
}
