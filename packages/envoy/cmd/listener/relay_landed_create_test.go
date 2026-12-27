package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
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
	admin *natsgo.Conn
	run   *relayRun
	agent string
	pulls func() int
	lines *cmdtest.LockedBuffer
}

type landedRestart struct {
	start   bus.SessionConsumerStart
	pull    *bus.SessionPull
	outcome relayOutcome
}

// newLandedCreateRig is a relay of a session whose consumer has had its first two messages acked
// and has delivered the third, so that a restart creates the consumer again at the third. The
// relay has had no start, and gained the session from a binding that names no other holder.
func newLandedCreateRig(t *testing.T, mode consumernames.Mode) (*landedCreateRig, *jetstream.ConsumerInfo) {
	t.Helper()
	url := testnats.URL(t)
	r := &landedCreateRig{admin: testnats.Connect(t, url), stall: startSubjectStallRelay(t, url), agent: contracts.LegacyAgentSubject(landedCreateSession)}
	if mode == consumernames.ModeFresh {
		if _, err := consumernames.CreateSessionBucket(testwait.Context(t), r.admin, bus.ConnRequester{Conn: r.admin}, 1, consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 1}); err != nil {
			t.Fatalf("create the selection bucket: %v", err)
		}
	}
	named := bus.WithConsumerNames(mode)
	consumers := newSessionConsumerRigWithConnections(t, relayRigClient(t, url, named), url, r.stall.relayed, []bus.ConnectOption{named}, nil)
	r.outcomeRig = outcomeRigOver(relayRigOver(t, consumers, url, relayPauseFirst, relayPauseMax, nil))
	r.deps.consumers.consumerCounts = newSessionConsumerCounts(r.met)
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
}

func (r *landedCreateRig) restart(t *testing.T) landedRestart {
	t.Helper()
	start, pull, outcome := r.relays.restart(testwait.Context(t), r.run)
	if pull != nil {
		t.Cleanup(pull.Stop)
	}
	return landedRestart{start: start, pull: pull, outcome: outcome}
}

func (r *landedCreateRig) restartUnread(t *testing.T, answer []byte) landedRestart {
	t.Helper()
	refuse := refuseStreamReadAfterCreate(t, r.stall, r.deps.consumers.consumers, r.admin, answer)
	restarted := make(chan landedRestart, 1)
	go func() {
		start, pull, outcome := r.relays.restart(testwait.Context(t), r.run)
		restarted <- landedRestart{start: start, pull: pull, outcome: outcome}
	}()
	refuse()
	return testwait.Receive(t, "the restart to end", restarted)
}

func (r *landedCreateRig) requireRecreations(t *testing.T, what string, redelivering, others float64, records int) []map[string]any {
	t.Helper()
	want := map[string]float64{consumerRestartRedeliver: redelivering, metrics.Other: others}
	for reason, count := range want {
		if series := consumerRestartsMetric + `{reason="` + reason + `"}`; count > 0 {
			requireCounts(t, r.met, outcomeCounts{series: count})
		} else if got := seriesOf(t, string(r.met.Text()), consumerRestartsMetric)[`reason="`+reason+`"`]; got != 0 {
			t.Errorf("%s: %s reads %g, want 0", what, series, got)
		}
	}
	wrote := relayRecordsIn(r.lines.String(), relayEventConsumerRecreated, map[string]any{"session_id": landedCreateSession})
	if len(wrote) != records {
		t.Fatalf("%s: the relay wrote %d consumer_recreated records, want %d: %v", what, len(wrote), records, wrote)
	}
	return wrote
}

// requireReadings requires each recreation's record to name the run that created the consumer, the
// stream's last sequence it was made at, and the boundary the relay then had.
func (r *landedCreateRig) requireReadings(t *testing.T, wrote []map[string]any, boundary uint64, readings ...uint64) {
	t.Helper()
	for i, reading := range readings {
		if got := wrote[i]; got["run_id"] != r.run.id || got["last_seq"] != float64(reading) || got["boundary"] != float64(boundary) {
			t.Errorf("the record of recreation %d says run %v, last_seq %v and boundary %v; want %s, %d and %d", i+1, got["run_id"], got["last_seq"], got["boundary"], r.run.id, reading, boundary)
		}
	}
}

// loseCreatesAnswer has the next create make its consumer under a filter of none of the session's
// topics and fail, so that the restart adopts the consumer and must correct its filter.
func (r *landedCreateRig) loseCreatesAnswer(t *testing.T, config jetstream.ConsumerConfig) {
	t.Helper()
	js, err := jetstream.New(r.admin, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatal(err)
	}
	config.Metadata = maps.Clone(config.Metadata)
	maps.DeleteFunc(config.Metadata, func(key, _ string) bool { return strings.HasPrefix(key, "_nats.") })
	consumers := r.deps.consumers.consumers
	consumers.SetCreateFault(func(name string) error {
		consumers.SetCreateFault(nil)
		config.Name, config.Durable, config.OptStartSeq = name, name, 3
		config.FilterSubject, config.FilterSubjects = "", []string{contracts.LegacyAgentSubject("ses_landed_create_other")}
		if _, err := js.CreateConsumer(testwait.Context(t), bus.Stream, config); err != nil {
			t.Errorf("create the consumer whose answer is lost: %v", err)
		}
		return errors.New("the create's answer was lost")
	})
}

// leaveStartBelowFirst restarts the relay with no create sent, and purges the stream past the start
// that restart leaves pending, up to one message stored since.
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

// A create that lands gives the session a new consumer whether or not the restart can then confirm
// the stream it stands on. The restart counts it, invalidates the registration and checks the
// filter against the stored row, and starts no pull. The relay's next start writes the filter
// where it is still wrong, before it pulls, and has what the create decided: the facts of the
// consumer where that start keeps it, and those of its positions where that start is on the stream
// the create named.
func TestALandedCreateKeepsItsFactsForTheRelaysNextStart(t *testing.T) {
	t.Parallel()
	const (
		unreadable    = "the stream's read is not decodable"
		refused       = "the stream's read is refused"
		anotherStream = "the stream is made again before the create"
		nameless      = "the stream names no identity"
		anotherCreate = "the next start creates another consumer"
		ended         = "the relay ends before its next start"
		belowFirst    = "the consumer starts below the stream's first message"
		filterHeld    = "the session's row is not decodable after the create"
		uncorrected   = "the create's answer is lost, and its consumer cannot be given its filter"
		recovered     = "an earlier restart's create is recovered, and its consumer cannot be given its filter"
	)
	for _, mode := range []consumernames.Mode{consumernames.ModeFixed, consumernames.ModeFresh} {
		rows := []string{unreadable, refused, anotherStream, nameless, anotherCreate, ended, belowFirst, filterHeld}
		if mode == consumernames.ModeFresh {
			rows = append(rows, uncorrected, recovered)
		}
		for _, row := range rows {
			t.Run(fmt.Sprintf("names %s, %s", mode, row), func(t *testing.T) {
				t.Parallel()
				r, replaced := newLandedCreateRig(t, mode)
				consumers := r.deps.consumers.consumers
				planned := r.streamID(t)
				redelivering, others, records := 1.0, 0.0, 1
				addTopic := func() {
					if _, err := r.harness.registry.Upsert(store.Interest{SessionID: landedCreateSession}, []string{heldAdded}); err != nil {
						t.Errorf("store a newer row for the session: %v", err)
					}
				}
				r.deps.consumers.consumerCounts.foundNone(testwait.Context(t), landedCreateSession)
				requireCounts(t, r.met, outcomeCounts{sessionsWithoutConsumerMetric: 1})
				before := r.pulls()
				var failed landedRestart
				switch row {
				case unreadable:
					r.deps.consumers.afterStoredRowRead = addTopic
					failed = r.restartUnread(t, []byte("{"))
				case anotherStream, nameless:
					if row == nameless {
						r.nameStream(t, "")
					}
					consumers.SetCreateFault(func(string) error {
						consumers.SetCreateFault(nil)
						if row == anotherStream {
							recreateStream(t, r.harness.client, false)
							for range 5 {
								storeAs(t, r.relayRig, landedCreateSession, "later-")
							}
						}
						return nil
					})
					failed = r.restart(t)
				case belowFirst:
					redelivering, others = 0, 1
					r.leaveStartBelowFirst(t)
					failed = r.restartUnread(t, leaderlessStreamAnswer)
				case uncorrected, recovered:
					r.loseCreatesAnswer(t, replaced.Config)
					if row == recovered {
						redelivering, others = 0, 1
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
						r.requireRecreations(t, "after the restart whose create's answer was lost", 0, 0, 0)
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
					failed = r.restartUnread(t, leaderlessStreamAnswer)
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
				if row == unreadable || row == refused {
					if !slices.Contains(created.Config.FilterSubjects, heldAdded) {
						t.Errorf("the created consumer filters %q, want the topic stored since the restart's read, %s", created.Config.FilterSubjects, heldAdded)
					}
					requireConsumerStart(t, r.subscribe(t, consumerRegistration(landedCreateSession, "epoch-1")), created.Config.OptStartSeq, "the registration after the create landed")
				}
				r.requireRecreations(t, "after the create landed", redelivering, others, 0)
				requireCounts(t, r.met, outcomeCounts{sessionsWithoutConsumerMetric: 0})
				readings := []uint64{streamLastSeq(t, r.harness.client)}
				if row == anotherCreate {
					r.takeHeld(t, r.pullNow(t))
				}
				_, last := storeAs(t, r.relayRig, landedCreateSession, "since-")

				switch row {
				case anotherStream, uncorrected, recovered:
					readings[0] = last
				case nameless:
					readings[0] = last
					r.nameStream(t, planned)
				case filterHeld:
					r.subscribe(t, consumerRegistration(landedCreateSession, "epoch-1"))
				case anotherCreate:
					redelivering, records, readings = 2, 2, append(readings, last)
				case ended:
					r.relays.runExited(r.run, relayCancelNotOurs)
					r.requireReadings(t, r.requireRecreations(t, "after the relay ended", 1, 0, 1), 0, readings...)
					return
				}
				var filter []string
				r.relays.beforeStartRecord = func(observationPoint) { filter = r.info(t).Config.FilterSubjects }
				next := r.restart(t)
				if row != unreadable && row != refused && row != anotherCreate && !slices.Equal(filter, replaced.Config.FilterSubjects) {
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
				want := facts{priorCreated: replaced.Created.UTC().String(), priorSent: replaced.Delivered.Consumer, priorDelivered: replaced.Delivered.Stream}
				switch row {
				case anotherStream, nameless, uncorrected:
					want.priorDelivered = next.start.AckFloor
				case anotherCreate:
					want.priorCreated, want.priorSent = created.Created.UTC().String(), 1
				case belowFirst, recovered:
					want = facts{priorCreated: time.Time{}.String(), priorDelivered: next.start.AckFloor, gap: row == belowFirst}
				}
				if got := of(next.start); got != want {
					t.Errorf("the next start says %+v, want %+v", got, want)
				}
				wrote := r.requireRecreations(t, "after the next start", redelivering, others, records)
				r.requireReadings(t, wrote, last, readings...)
				if row != belowFirst && row != recovered {
					requireCounts(t, r.met, outcomeCounts{moveSeries(moveBinding): 1})
				}
			})
		}
	}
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
			rig.relays.relayStarted(rig.run, bus.SessionConsumerStart{CreatedAt: created, Created: true, StreamID: floorStream, LastSeq: 10})
			rig.relays.createLanded(rig.run, row.landed)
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
			rig.relays.relayStarted(next, last)
		}},
		{name: "the first run's own create, once the next run owns the relay", boundary: 80, records: 3, third: "run-first", end: func(rig *floorRig, next *relayRun, last bus.SessionConsumerStart) {
			if rig.run.relay.owner != next {
				t.Error("the plant did not take: the next run does not own the relay")
			}
			last.CreatedAt, last.Created, last.LastSeq = last.CreatedAt.Add(time.Minute), true, 80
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
				rig.relays.createLanded(rig.run, last)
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
