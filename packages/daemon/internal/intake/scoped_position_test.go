package intake

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/daemon/internal/testnats"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/testnatscallout"
)

//nolint:paralleltest // its second read opens a probe under the name of the first and waits for that one to expire inside scopedProbeReadBound, 2 s, a wall-clock bound the load of tests beside it can cross.
func TestAScopedDispatchPositionIsHeldByTheFirstOpenMessageOfItsLanes(t *testing.T) {
	ctx := testwait.Context(t)
	spec := consumerSpec(&lockedBuffer{})
	spec.Scoped = true
	rankSubject, rankEvent := capturedProjectEnvelope(t)
	var envelope envoyEnvelope
	if err := json.Unmarshal(rankEvent, &envelope); err != nil {
		t.Fatal(err)
	}
	spec.ReadDispatchProjectEvent = func(context.Context, string, int64) (json.RawMessage, bool, error) {
		return json.RawMessage(envelope.Payload), true, nil
	}
	hub := testnatscallout.Start(t, "daemon/-/*="+daemonGrantAccount, readDaemonGrantToken,
		testnatscallout.DaemonProjects(daemonGrantAccount, spec.Project))
	js, err := jetstream.New(hub.Admin(t))
	if err != nil {
		t.Fatal(err)
	}
	stream, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: notificationStream, Subjects: []string{"notifications.>", "private.*.notifications.>"}})
	if err != nil {
		t.Fatal(err)
	}
	consumers := openIntake(t, js, migratedPool(t), spec)
	if err := consumers.SetRankProjects(ctx, []string{"ACME"}); err != nil {
		t.Fatal(err)
	}
	var fixed atomic.Bool
	failed := make(chan struct{}, 1)
	runConsumers(t, consumers, handlerFunc(func(_ context.Context, _ pgx.Tx, fact Fact) (Result, error) {
		if _, rank := fact.(ProjectUpdated); rank && !fixed.Load() {
			select {
			case failed <- struct{}{}:
			default:
			}
			return Result{}, errors.New("the rank event keeps failing")
		}
		return Result{}, nil
	}))
	target := func(want *jetstream.PubAck) RecoveryBarrier {
		t.Helper()
		got, err := consumers.DispatchTarget(ctx)
		if err != nil || got.sequence != int64(want.Sequence) {
			t.Fatalf("the target = %s, %v; want %d", got, err, want.Sequence)
		}
		return got
	}
	reached := func(target RecoveryBarrier) (bool, DispatchConsumerPosition) {
		t.Helper()
		position, err := consumers.DispatchPosition(ctx, target)
		if err != nil {
			t.Fatal(err)
		}
		return position.Reached(target), position
	}

	issue := publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", capturedIssueUpdatedEnvelope(t))
	assertAcknowledgedThrough(t, stream, dispatchConsumerName(spec.Project), issue)
	first := target(issue)
	rank := publish(t, js, rankSubject, rankEvent)
	testwait.Receive(t, "the rank event to fail", failed)
	if done, position := reached(first); !done {
		t.Errorf("the failing rank event %d holds the target %s before it: %+v", rank.Sequence, first, position)
	}
	if lag := lagNamed(t, consumers.Lag(ctx), "legion-go-CAPTURE-project"); lag.Waiting != 1 || lag.OldestAt.IsZero() || lag.Unavailable != "" {
		t.Errorf("the lag with the rank event held = %+v, want its age", lag)
	}

	later := publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.created", capturedIssueCreatedEnvelope(t))
	assertAcknowledgedThrough(t, stream, dispatchConsumerName(spec.Project), later)
	second := target(later)
	if done, position := reached(second); done {
		t.Errorf("the target %s is reached while the rank event %d before it is open: %+v", second, rank.Sequence, position)
	}
	fixed.Store(true)
	testwait.Eventually(t, "the target is reached once the rank event is handled", func() bool {
		done, _ := reached(second)
		return done
	})
}

//nolint:paralleltest // its second read opens a probe under the name of the first and waits for that one to expire inside scopedProbeReadBound, 2 s, a wall-clock bound the load of tests beside it can cross.
func TestAScopedDispatchPositionIsHeldByAnEventThatTheServerHasNotCounted(t *testing.T) {
	ctx := testwait.Context(t)
	served := testnats.JetStream(t)
	stream := testnats.CreateStream(t, served, jetstream.StreamConfig{Name: notificationStream, Subjects: []string{"notifications.>", "private.*.notifications.>"}})
	standIn := &lagStandIn{JetStream: served}
	spec := consumerSpec(&lockedBuffer{})
	spec.Scoped = true
	consumers := openIntake(t, standIn, migratedPool(t), spec)
	lane, err := stream.Consumer(ctx, dispatchConsumerName(spec.Project))
	if err != nil {
		t.Fatal(err)
	}
	issue := publish(t, served, "notifications.dispatch.issue.CAPTURE-3.issue.updated", []byte(`{}`))
	message, err := lane.Next(jetstream.FetchContext(ctx))
	if err != nil {
		t.Fatal(err)
	}
	if err := message.DoubleAck(ctx); err != nil {
		t.Fatal(err)
	}
	rank := publish(t, served, "notifications.dispatch.project.CAPTURE.project.updated", []byte(`{}`))
	standIn.uncounted = true
	for name, read := range map[string]func(context.Context, RecoveryBarrier) (DispatchConsumerPosition, error){
		"DispatchPosition": consumers.DispatchPosition, "ReconcilePosition": consumers.ReconcilePosition,
	} {
		position, err := read(ctx, barrierNow(t, consumers, rank.Sequence))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if position.Idle || position.AckFloorStream != 0 || !position.Reached(BarrierAt(position.Source, int64(issue.Sequence))) || position.Reached(BarrierAt(position.Source, int64(rank.Sequence))) {
			t.Errorf("%s = %+v with an uncounted rank event after the issue event; want coverage through %d but short of %d, with the lanes that acknowledged nothing at zero",
				name, position, issue.Sequence, rank.Sequence)
		}
	}
}

var scopedDispatchSubjects = map[consumernames.DaemonConsumerKind]string{
	consumernames.DaemonDispatch:        "notifications.dispatch.issue.CAPTURE-3.issue.updated",
	consumernames.DaemonProject:         "notifications.dispatch.project.CAPTURE.project.updated",
	consumernames.DaemonProjectAccess:   "notifications.dispatch.project.CAPTURE.project.access_changed",
	consumernames.DaemonPrivateDispatch: "private.CAPTURE.notifications.dispatch.issue.CAPTURE-3.issue.updated",
	consumernames.DaemonPrivateProject:  "private.CAPTURE.notifications.dispatch.project.CAPTURE.project.updated",
}

func openAcknowledgedScopedLanes(t *testing.T, spec ConsumerSpec, order ...consumernames.DaemonConsumerKind) (*Consumers, jetstream.JetStream) {
	t.Helper()
	ctx := testwait.Context(t)
	js := testnats.JetStream(t)
	stream := testnats.CreateStream(t, js, jetstream.StreamConfig{Name: notificationStream, Subjects: []string{"notifications.>", "private.*.notifications.>"}})
	consumers := openIntake(t, js, migratedPool(t), spec)
	t.Cleanup(consumers.Close)
	for i, kind := range order {
		sent := publish(t, js, scopedDispatchSubjects[kind], []byte(`{}`))
		name := consumernames.DaemonConsumerName(spec.Project, kind)
		consumer, err := stream.Consumer(ctx, name)
		if err != nil {
			t.Fatal(err)
		}
		message, err := consumer.Next(jetstream.FetchContext(ctx))
		if err != nil {
			t.Fatal(err)
		}
		if err := message.DoubleAck(ctx); err != nil {
			t.Fatal(err)
		}
		if floor := consumerInfo(t, stream, name).AckFloor.Stream; floor != uint64(i+1) || sent.Sequence != floor {
			t.Fatalf("%s acknowledged through %d after event %d, want %d", name, floor, sent.Sequence, i+1)
		}
	}
	return consumers, js
}

type laneInfo struct {
	jetstream.JetStream
	lane string
	read func(context.Context) (jetstream.Consumer, error)
}

func (l laneInfo) Consumer(ctx context.Context, stream, name string) (jetstream.Consumer, error) {
	if name != l.lane {
		return l.JetStream.Consumer(ctx, stream, name)
	}
	return l.read(ctx)
}

type endedReads struct {
	Clock
	ended chan<- struct{}
}

func (e endedReads) WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	read, cancel := e.Clock.WithTimeout(ctx, d)
	return read, func() {
		cancel()
		if d == scopedProbeReadBound {
			e.ended <- struct{}{}
		}
	}
}

//nolint:paralleltest // its second read opens a probe under the name of the first and waits for that one to expire inside scopedProbeReadBound, 2 s, a wall-clock bound the load of tests beside it can cross.
func TestAScopedDispatchPositionKeepsActualAcknowledgementsApartFromCoverage(t *testing.T) {
	for _, tc := range []struct {
		name  string
		order []consumernames.DaemonConsumerKind
	}{
		{name: "the idle lane has the lowest ack floor", order: []consumernames.DaemonConsumerKind{consumernames.DaemonDispatch, consumernames.DaemonProject}},
		{name: "the busy lane has the lowest ack floor", order: []consumernames.DaemonConsumerKind{consumernames.DaemonProject, consumernames.DaemonDispatch}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := testwait.Context(t)
			spec := consumerSpec(&lockedBuffer{})
			spec.Scoped = true
			ended := make(chan struct{}, 16)
			spec.Clock = endedReads{Clock: spec.Clock, ended: ended}
			order := append(slices.Clone(tc.order), consumernames.DaemonProjectAccess, consumernames.DaemonPrivateDispatch, consumernames.DaemonPrivateProject)
			consumers, js := openAcknowledgedScopedLanes(t, spec, order...)
			const target = int64(5)

			rank := consumernames.DaemonConsumerName(spec.Project, consumernames.DaemonProject)
			release := make(chan struct{})
			consumers.js = laneInfo{JetStream: js, lane: rank, read: func(ctx context.Context) (jetstream.Consumer, error) {
				select {
				case <-release:
					return js.Consumer(ctx, notificationStream, rank)
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}}
			type answer struct {
				position DispatchConsumerPosition
				err      error
			}
			answers := make(chan answer, 1)
			go func() {
				position, err := consumers.DispatchPosition(ctx, NoBarrier())
				answers <- answer{position: position, err: err}
			}()
			for range len(scopedDispatchSubjects) - 1 {
				testwait.Receive(t, "a read of a lane beside the delayed rank lane", ended)
			}
			open := publish(t, js, scopedDispatchSubjects[consumernames.DaemonDispatch], []byte(`{}`))
			later := publish(t, js, scopedDispatchSubjects[consumernames.DaemonProject], []byte(`{}`))
			close(release)
			got := testwait.Receive(t, "the delayed Dispatch position", answers)
			if got.err != nil || got.position.Idle || got.position.AckFloorStream != 1 || !got.position.Reached(BarrierAt(got.position.Source, target)) || got.position.Reached(BarrierAt(got.position.Source, int64(later.Sequence))) {
				t.Fatalf("position = %+v, %v; want actual ack floor 1, coverage through target %d, and event %d still open", got.position, got.err, target, later.Sequence)
			}

			position, err := consumers.DispatchPosition(ctx, NoBarrier())
			if err != nil || position.Idle || position.AckFloorStream != 1 || !position.Reached(BarrierAt(position.Source, target)) || position.Reached(BarrierAt(position.Source, int64(open.Sequence))) {
				t.Fatalf("position with two busy lanes = %+v, %v; want actual ack floor 1 and coverage through %d, short of the first open event %d", position, err, target, open.Sequence)
			}
		})
	}
}

//nolint:paralleltest // its second read opens probes under the names of the first and waits for them to expire inside scopedProbeReadBound, 2 s, a wall-clock bound the load of tests beside it can cross.
func TestAScopedDispatchPositionTakesAnUnreadLaneAtItsActualAckFloor(t *testing.T) {
	ctx := testwait.Context(t)
	spec := consumerSpec(&lockedBuffer{})
	spec.Scoped = true
	consumers, js := openAcknowledgedScopedLanes(t, spec, consumernames.DaemonDispatch, consumernames.DaemonProjectAccess, consumernames.DaemonProject, consumernames.DaemonPrivateDispatch, consumernames.DaemonPrivateProject)
	rank := consumernames.DaemonConsumerName(spec.Project, consumernames.DaemonProject)
	consumers.js = laneInfo{JetStream: js, lane: rank, read: func(ctx context.Context) (jetstream.Consumer, error) {
		consumer, err := js.Consumer(ctx, notificationStream, rank)
		if err != nil {
			return nil, err
		}
		unread := *consumer.CachedInfo()
		unread.Config.FilterSubject = ""
		return infoConsumer{info: &unread}, nil
	}}
	check := func(state string) {
		t.Helper()
		for _, read := range []struct {
			name     string
			position func(context.Context, RecoveryBarrier) (DispatchConsumerPosition, error)
		}{{name: "DispatchPosition", position: consumers.DispatchPosition}, {name: "ReconcilePosition", position: consumers.ReconcilePosition}} {
			position, err := read.position(ctx, NoBarrier())
			if err != nil || position.Idle || position.AckFloorStream != 1 || !position.Reached(BarrierAt(position.Source, 3)) || position.Reached(BarrierAt(position.Source, 4)) {
				t.Fatalf("%s with the rank lane %s = %+v, %v; want actual ack floor 1 and coverage only through its ack floor 3", read.name, state, position, err)
			}
		}
	}
	check("not confirmed idle")
	publish(t, js, scopedDispatchSubjects[consumernames.DaemonProject], []byte(`{}`))
	stream, err := js.Stream(ctx, notificationStream)
	if err != nil {
		t.Fatal(err)
	}
	awaitWaiting(t, stream, rank, 1)
	check("busy with an unread first open event")
}
