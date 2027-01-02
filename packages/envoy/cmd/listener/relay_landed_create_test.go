package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/metrics"
	"github.com/cybermonklabs/legion/internal/testkit/cmdtest"
	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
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
		if _, err := consumernames.CreateSessionBucket(testwait.Context(t), r.admin, bustest.ConnRequester{Conn: r.admin}, 1, consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 1}); err != nil {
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
	pull, err := r.deps.consumers.consumers.Pull(testwait.Context(t), landedCreateSession, r.info(t).Name, nil)
	if err != nil {
		t.Fatalf("pull the session's consumer: %v", err)
	}
	return pull
}

func (r *landedCreateRig) takeHeld(t *testing.T, pull *bus.SessionPull) {
	t.Helper()
	r.takeUnanswered(t, pull)
	r.leavesRequest(t)
}

func (r *landedCreateRig) takeUnanswered(t *testing.T, pull *bus.SessionPull) {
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
