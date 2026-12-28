package intake

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"

	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testnkeys"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestABusyDispatchConsumerReachedItsTargetOnceItsOwnEventsOfThenAreHandled(t *testing.T) {
	t.Parallel()
	const later = 3
	for _, tc := range []struct {
		name    string
		foreign []uint64
		waiting []uint64
		restart bool
		dropped uint64
		target  int64
		want    bool
	}{
		{name: "a later event fails, and somebody else's message was last", foreign: []uint64{2}, waiting: []uint64{later}, target: 1, want: true},
		{name: "a later event fails, and an event of its own was last", foreign: []uint64{1}, waiting: []uint64{later}, target: 2, want: true},
		{name: "a later event fails, and none of its own was stored", foreign: []uint64{1, 2}, waiting: []uint64{later}, target: 0, want: true},
		{name: "the last event of its own fails, and somebody else's message was last", foreign: []uint64{2}, waiting: []uint64{1}, target: 1},
		{name: "the last event of its own fails", foreign: []uint64{1}, waiting: []uint64{2}, target: 2},
		{name: "an event before the last of its own fails", waiting: []uint64{1}, target: 2},
		{name: "an earlier process left an event open, and a later one fails", foreign: []uint64{2}, waiting: []uint64{1, later}, restart: true, target: 1},
		{name: "an earlier process left an event open, and the server drops a later one in hand", foreign: []uint64{2}, waiting: []uint64{1, later}, restart: true, dropped: later, target: 1},
		{name: "the server drops the open event before the target, and a later one fails", waiting: []uint64{1, later}, dropped: 1, target: 2, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			js, stream := testJetStream(t)
			pool, feed := migratedPool(t), newDispatchFeed()
			spec := specRedeliveringOnlyWhatIsNaked()
			spec.ReadDispatchEvent = feed.read
			durable := dispatchConsumerName(spec.Project)
			key := func(seq uint64) string { return fmt.Sprintf("CAPTURE-%d", seq) }
			var calls atomic.Int32
			handler := handlerFunc(func(_ context.Context, _ pgx.Tx, fact Fact) (Result, error) {
				defer calls.Add(1)
				issue, _ := fact.namedIssue()
				if slices.ContainsFunc(tc.waiting, func(seq uint64) bool { return key(seq) == issue }) {
					return Result{}, &RetryLater{After: time.Hour, Waiting: true, Err: errors.New("this event waits an hour")}
				}
				return Result{}, nil
			})
			consumers := openLagConsumers(t, js, pool, spec)
			stop := runConsumers(t, consumers, handler)
			defer func() { stop() }()
			handled, open := 0, 0
			settled := func(last uint64) {
				t.Helper()
				testwait.Eventually(t, fmt.Sprintf("each event through %d handled or waiting", last), func() bool {
					info := consumerInfo(t, stream, durable)
					return info.Delivered.Stream >= last && info.NumPending == 0 && info.NumAckPending == open && int(calls.Load()) == handled
				})
			}
			send := func(seq uint64) {
				t.Helper()
				if slices.Contains(tc.foreign, seq) {
					publish(t, js, anotherRepositorysSubject, []byte(`{}`))
					return
				}
				publishIssueEvent(t, js, feed, key(seq), int(seq))
				handled++
				if slices.Contains(tc.waiting, seq) {
					open++
				}
				settled(seq)
			}
			for seq := uint64(1); seq < later; seq++ {
				send(seq)
			}
			target, err := consumers.DispatchTarget(ctx)
			if err != nil {
				t.Fatalf("DispatchTarget: %v", err)
			}
			if target != tc.target {
				t.Errorf("DispatchTarget = %d, want %d, the last event of the consumer's own", target, tc.target)
			}
			if tc.restart {
				stop()
				consumers = openLagConsumers(t, js, pool, spec)
				stop = runConsumers(t, consumers, handler)
			}
			send(later)
			if tc.dropped != 0 {
				if err := stream.DeleteMsg(ctx, tc.dropped); err != nil {
					t.Fatalf("drop message %d: %v", tc.dropped, err)
				}
				open--
				settled(later)
			}
			if info := consumerInfo(t, stream, durable); info.NumPending+uint64(info.NumAckPending) == 0 {
				t.Fatalf("control: the Dispatch consumer is quiet at target %d, want open work", target)
			}
			position, err := consumers.DispatchPosition(ctx, target)
			if err != nil {
				t.Fatalf("DispatchPosition: %v", err)
			}
			if got := position.Reached(target); got != tc.want {
				t.Errorf("DispatchPosition = %+v: reached target %d = %t, want %t from a busy consumer", position, target, got, tc.want)
			}
		})
	}
}

func TestTheDispatchTargetFollowsTheFiltersOfTheRunningConsumer(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	js, stream := testJetStream(t)
	spec := specRedeliveringOnlyWhatIsNaked()
	consumers := openLagConsumers(t, js, migratedPool(t), spec)
	target := func() int64 {
		t.Helper()
		got, err := consumers.DispatchTarget(ctx)
		if err != nil {
			t.Fatalf("DispatchTarget: %v", err)
		}
		return got
	}
	issue := publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", capturedIssueUpdatedEnvelope(t))
	rank := publish(t, js, projectEventSubject("ACME", projectRankEventTypes[0]), []byte(`{}`))
	name := dispatchConsumerName(spec.Project)
	readGets := observePositionGets(t, js)
	readProbes := observePositionRequests(t, js, legacyPositionProbeSubject(name))
	if _, err := stream.GetMsg(ctx, issue.Sequence); err != nil || len(readGets()) != 1 {
		t.Fatalf("control: one successful stored-message GET for the issue at %d was not observed: %v", issue.Sequence, err)
	}
	if got := target(); got != int64(issue.Sequence) {
		t.Fatalf("DispatchTarget = %d before the consumer reads ACME, want %d", got, issue.Sequence)
	}
	probes := readProbes()
	if got := distinctLastProbes(t, probes, consumerInfo(t, stream, name).Config.FilterSubjects); got != 1 || len(probes) != 1 {
		t.Fatalf("DispatchTarget made %d distinct leader probes in %d requests, want one", got, len(probes))
	}
	if err := consumers.SetRankProjects(ctx, []string{"ACME"}); err != nil {
		t.Fatal(err)
	}
	if got := target(); got != int64(rank.Sequence) {
		t.Fatalf("DispatchTarget = %d once the consumer reads ACME, want %d", got, rank.Sequence)
	}
	if got := distinctLastProbes(t, readProbes(), consumerInfo(t, stream, name).Config.FilterSubjects); got != 1 {
		t.Fatalf("DispatchTarget after the filter change made %d distinct leader probes, want one", got)
	}
	if got := len(readGets()); got != 0 {
		t.Fatalf("DispatchTarget made %d stored-message GETs, want zero", got)
	}
}

const (
	targetFallback  = "so a reconcile waits for the stream's last message"
	readBoundPassed = "the read's bound passed"
)

func TestADispatchTargetThatIsNotReadIsTheStreamsLastMessage(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	js, _ := testJetStream(t)
	logs := &lockedBuffer{}
	masked := &lagStandIn{JetStream: js}
	consumers := openLagConsumers(t, masked, migratedPool(t), consumerSpec(logs))
	issue := publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", capturedIssueUpdatedEnvelope(t))
	foreign := publish(t, js, anotherRepositorysSubject, []byte(`{}`))
	if target, err := consumers.DispatchTarget(ctx); err != nil || target != int64(issue.Sequence) || strings.Contains(logs.String(), targetFallback) {
		t.Fatalf("control: DispatchTarget = %d, %v beside filters that are empty, want issue %d and no warning:\n%s", target, err, issue.Sequence, logs)
	}
	masked.info = nats.ErrNoResponders
	if target, err := consumers.DispatchTarget(ctx); err != nil || target != int64(foreign.Sequence) {
		t.Errorf("DispatchTarget = %d, %v with consumer info unavailable, want the stream's last message, %d", target, err, foreign.Sequence)
	}
	if text := logs.String(); !strings.Contains(text, targetFallback) || !strings.Contains(text, nats.ErrNoResponders.Error()) || strings.Contains(text, readBoundPassed) {
		t.Errorf("want a fallback warning that names the unavailable read:\n%s", text)
	}
}

func TestAnUnreadableDispatchMessageStillHoldsItsTarget(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	server, url := testnats.StartInProcess(t)
	conn, err := nats.Connect(url, nats.MaxReconnects(-1), nats.ReconnectWait(20*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	stream, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: notificationStream, Subjects: []string{"notifications.>"}, Storage: jetstream.FileStorage})
	if err != nil {
		t.Fatal(err)
	}
	logs := &lockedBuffer{}
	spec := consumerSpec(logs)
	consumers := openLagConsumers(t, js, migratedPool(t), spec)
	rank, issue, foreign := []byte(`{"of":"the ranks"}`), []byte(`{"of":"an issue"}`), []byte(`{"of":"somebody else"}`)
	issueSent := publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", issue)
	rankSent := publish(t, js, projectEventSubject(spec.Project, projectRankEventTypes[0]), rank)
	foreignSent := publish(t, js, anotherRepositorysSubject, foreign)
	checkPosition := func(target int64, reached bool) {
		t.Helper()
		if position, err := consumers.DispatchPosition(ctx, target); err != nil || position.Reached(target) != reached {
			t.Fatalf("DispatchPosition(%d) = %+v, %v, want reached %t", target, position, err, reached)
		}
	}
	for _, state := range []struct {
		name       string
		flipped    [][]byte
		unreadable []uint64
	}{
		{name: "every message can be read"},
		{name: "the issue is unreadable before the target", flipped: [][]byte{issue}, unreadable: []uint64{issueSent.Sequence}},
		{name: "even the target payload is unreadable", flipped: [][]byte{rank, foreign}, unreadable: []uint64{issueSent.Sequence, rankSent.Sequence, foreignSent.Sequence}},
		{name: "every message can be read again", flipped: [][]byte{issue, rank, foreign}},
	} {
		if len(state.flipped) > 0 {
			before := conn.Stats().Reconnects
			server.FlipStored(t, notificationStream, state.flipped...)
			testwait.Until(t, "the client to reconnect after the server's restart", func() (uint64, bool) {
				reconnects := conn.Stats().Reconnects
				return reconnects, reconnects > before && conn.IsConnected()
			})
		}
		for _, sent := range []*jetstream.PubAck{issueSent, rankSent, foreignSent} {
			_, err := stream.GetMsg(ctx, sent.Sequence)
			unreadable := slices.Contains(state.unreadable, sent.Sequence)
			if unreadable && !errors.Is(err, jetstream.ErrMsgNotFound) || !unreadable && err != nil {
				t.Fatalf("%s: store GET %d returned %v, want unreadable %t", state.name, sent.Sequence, err, unreadable)
			}
		}
		target, err := consumers.DispatchTarget(ctx)
		if err != nil || target != int64(rankSent.Sequence) {
			t.Fatalf("%s: DispatchTarget = %d, %v, want the last indexed Dispatch sequence %d", state.name, target, err, rankSent.Sequence)
		}
		checkPosition(target, false)
	}
	if strings.Contains(logs.String(), targetFallback) {
		t.Fatalf("the indexed target should be available throughout payload corruption:\n%s", logs)
	}
	durable, err := stream.Consumer(ctx, dispatchConsumerName(spec.Project))
	if err != nil {
		t.Fatal(err)
	}
	for _, sent := range []*jetstream.PubAck{issueSent, rankSent} {
		msg, err := durable.Next(jetstream.FetchContext(ctx))
		if err != nil {
			t.Fatal(err)
		}
		meta, err := msg.Metadata()
		if err != nil || meta.Sequence.Stream != sent.Sequence {
			t.Fatalf("delivery after repair = %+v, %v, want sequence %d", meta, err, sent.Sequence)
		}
		checkPosition(int64(rankSent.Sequence), false)
		if err := msg.DoubleAck(ctx); err != nil {
			t.Fatal(err)
		}
	}
	checkPosition(int64(rankSent.Sequence), true)
}

func TestADispatchTargetBeforeAWaitingEventIsTheStreamsLastMessage(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	js, stream := testJetStream(t)
	logs := &lockedBuffer{}
	spec := consumerSpec(logs)
	consumers := openLagConsumers(t, js, migratedPool(t), spec)
	issue := publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", capturedIssueUpdatedEnvelope(t))
	foreign := publish(t, js, anotherRepositorysSubject, []byte(`{}`))
	name := dispatchConsumerName(spec.Project)
	awaitWaiting(t, stream, name, 1)
	info := consumerInfo(t, stream, name)
	if info.NumPending != 1 || info.NumAckPending != 0 {
		t.Fatalf("control: Dispatch consumer = %+v, want one undelivered event", info)
	}
	if target, err := consumers.DispatchTarget(ctx); err != nil || target != int64(issue.Sequence) {
		t.Fatalf("control: DispatchTarget = %d, %v, want the waiting issue sequence %d", target, err, issue.Sequence)
	}
	filter := projectEventSubject(spec.Project, projectRankEventTypes[0])
	consumers.names = dispatchTargetFilter{consumerNaming: consumers.names, filter: filter}
	if target, err := consumers.DispatchTarget(ctx); err != nil || target != int64(foreign.Sequence) {
		t.Errorf("DispatchTarget = %d, %v with an empty probe and one message waiting for delivery, want the stream's last message, %d", target, err, foreign.Sequence)
	}
	if text := logs.String(); !strings.Contains(text, "1 wait for delivery after") {
		t.Fatalf("want the pending-delivery guard to reject the empty target:\n%s", text)
	}
}

type dispatchTargetFilter struct {
	consumerNaming
	filter string
}

func (n dispatchTargetFilter) info(ctx context.Context, name string) (*jetstream.ConsumerInfo, error) {
	info, err := n.consumerNaming.info(ctx, name)
	if err != nil {
		return nil, err
	}
	other := *info
	other.Config.FilterSubject = n.filter
	other.Config.FilterSubjects = nil
	return &other, nil
}

func TestADispatchTargetBeforeAnOpenEventIsTheStreamsLastMessage(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	js, stream := testJetStream(t)
	spec := specRedeliveringOnlyWhatIsNaked()
	logs := &lockedBuffer{}
	spec.Logger = consumerSpec(logs).Logger
	consumers := openLagConsumers(t, js, migratedPool(t), spec)
	if err := consumers.SetRankProjects(ctx, []string{"ACME"}); err != nil {
		t.Fatal(err)
	}
	publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", []byte(`{}`))
	publish(t, js, projectEventSubject("ACME", projectRankEventTypes[0]), []byte(`{}`))
	durable, err := stream.Consumer(ctx, dispatchConsumerName(spec.Project))
	if err != nil {
		t.Fatal(err)
	}
	handled, err := durable.Next(jetstream.FetchContext(ctx))
	if err != nil {
		t.Fatal(err)
	}
	if err := handled.DoubleAck(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := durable.Next(jetstream.FetchContext(ctx)); err != nil {
		t.Fatalf("take ACME's event and leave it open: %v", err)
	}
	if err := consumers.SetRankProjects(ctx, nil); err != nil {
		t.Fatal(err)
	}
	publish(t, js, anotherRepositorysSubject, []byte(`{}`))
	if info := consumerInfo(t, stream, dispatchConsumerName(spec.Project)); info.AckFloor.Stream != 1 || info.NumAckPending != 1 {
		t.Fatalf("UNKNOWN: the consumer has the ack floor %d and %d open, want 1 and the one of ACME", info.AckFloor.Stream, info.NumAckPending)
	}
	if target, err := consumers.DispatchTarget(ctx); err != nil || target != 3 {
		t.Errorf("DispatchTarget = %d, %v with an event open after the last one on the consumer's subjects, want the stream's last message, 3", target, err)
	}
	if text := logs.String(); !strings.Contains(text, "1 for their acknowledgement after") {
		t.Fatalf("want the acknowledgement guard to reject the old target:\n%s", text)
	}
}

//nolint:paralleltest // The fake-clock deadline must be reached before the probe's wall-clock limit.
func TestTheReadsOfADispatchTargetHaveOneBound(t *testing.T) {
	ctx, clock := testwait.Context(t), clocktest.New(time.Now())
	daemonSeed, daemonPublic := testnkeys.User(t)
	adminSeed, adminPublic := testnkeys.User(t)
	logs := &lockedBuffer{}
	spec := consumerSpec(logs)
	spec.Clock = clock
	name := dispatchConsumerName(spec.Project)
	subject := legacyPositionProbeSubject(name)
	_, uri := testnats.StartNkeyAuthorizedUsersInProcess(t,
		testnats.NkeyUser{Public: daemonPublic, Permissions: `{ publish: { deny: ["` + subject + `"] } }`},
		testnats.NkeyUser{Public: adminPublic})
	admin := jetStreamAs(t, uri, adminSeed, "admin")
	stream := testnats.CreateStream(t, admin, jetstream.StreamConfig{Name: notificationStream, Subjects: []string{"notifications.>"}})
	daemon := jetStreamAs(t, uri, daemonSeed, "daemon")
	refused := make(chan error, 2)
	daemon.Conn().SetErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
		if errors.Is(err, nats.ErrPermissionViolation) && strings.Contains(err.Error(), subject) {
			refused <- err
		}
	})
	consumers := openLagConsumers(t, daemon, migratedPool(t), spec)
	issue := publish(t, admin, "notifications.dispatch.issue.CAPTURE-3.issue.updated", capturedIssueUpdatedEnvelope(t))
	foreign := publish(t, admin, anotherRepositorysSubject, []byte(`{}`))
	info := consumerInfo(t, stream, name)
	if last, err := new(scopedReads).lastStored(ctx, admin, info); err != nil || last != issue.Sequence {
		t.Fatalf("control: the authorized leader probe = %d, %v, want issue %d", last, err, issue.Sequence)
	}
	type answer struct {
		target int64
		err    error
	}
	read := func(ctx context.Context) <-chan answer {
		t.Helper()
		out := make(chan answer, 1)
		go func() {
			target, err := consumers.DispatchTarget(ctx)
			out <- answer{target, err}
		}()
		testwait.Receive(t, "NATS to refuse the leader probe", refused)
		return out
	}
	deadline := clock.Now().Add(dispatchTargetBound)
	delayed := &cutOnStream{JetStream: daemon, cut: func() {
		clock.Set(deadline.Add(1500 * time.Millisecond))
	}}
	consumers.js = delayed
	out := read(ctx)
	if got := clock.Armed(); !slices.Equal(got, []time.Time{deadline}) {
		t.Fatalf("DispatchTarget armed deadlines %v, want only %s", got, deadline)
	}
	select {
	case got := <-out:
		t.Fatalf("DispatchTarget returned %+v before its read bound", got)
	default:
	}
	clock.Set(deadline)
	got := testwait.Receive(t, "DispatchTarget to fall back at the read bound", out)
	if got.err != nil || got.target != int64(foreign.Sequence) {
		t.Fatalf("DispatchTarget = %d, %v after a slow fallback, want the stream's last message, %d", got.target, got.err, foreign.Sequence)
	}
	if !delayed.done {
		t.Fatal("the fallback did not read the stream")
	}
	if text := logs.String(); strings.Count(text, targetFallback) != 1 || !strings.Contains(text, readBoundPassed) {
		t.Fatalf("want one warning that the read timed out and the reconcile uses the stream's last message:\n%s", text)
	}

	stopped, stop := context.WithCancel(ctx)
	defer stop()
	out = read(stopped)
	stop()
	got = testwait.Receive(t, "DispatchTarget to return on cancel", out)
	if got.target != 0 || !errors.Is(got.err, context.Canceled) || strings.Count(logs.String(), targetFallback) != 1 {
		t.Fatalf("DispatchTarget = %d, %v on cancel, want cancellation without another fallback:\n%s", got.target, got.err, logs)
	}
}
