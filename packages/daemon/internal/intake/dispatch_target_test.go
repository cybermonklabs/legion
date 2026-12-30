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

const anotherRepositorysSubject = "notifications.github.elsewhere.other.pr.1"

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
			for name, read := range map[string]func(context.Context, int64) (DispatchConsumerPosition, error){
				"DispatchPosition": consumers.DispatchPosition, "ReconcilePosition": consumers.ReconcilePosition,
			} {
				position, err := read(ctx, target)
				if err != nil {
					t.Fatalf("%s: %v", name, err)
				}
				if got := position.Reached(target); got != tc.want || position.Idle {
					t.Errorf("%s = %+v: reached the target %d = %t, want %t from a busy consumer", name, position, target, got, tc.want)
				}
			}
		})
	}
}

func TestTheDispatchTargetFollowsTheFiltersOfTheRunningConsumer(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	js, _ := testJetStream(t)
	consumers := openLagConsumers(t, js, migratedPool(t), specRedeliveringOnlyWhatIsNaked())
	target := func() int64 {
		t.Helper()
		got, err := consumers.DispatchTarget(ctx)
		if err != nil {
			t.Fatalf("DispatchTarget: %v", err)
		}
		return got
	}
	publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", []byte(`{}`))
	publish(t, js, projectEventSubject("ACME", projectRankEventTypes[0]), []byte(`{}`))
	if got := target(); got != 1 {
		t.Fatalf("DispatchTarget = %d before the consumer reads ACME, want 1", got)
	}
	if err := consumers.SetRankProjects(ctx, []string{"ACME"}); err != nil {
		t.Fatal(err)
	}
	if got := target(); got != 2 {
		t.Fatalf("DispatchTarget = %d once the consumer reads ACME, want 2", got)
	}
}

func TestADispatchTargetThatIsNotReadIsTheStreamsLastMessage(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	js, _ := testJetStream(t)
	consumers := openLagConsumers(t, js, migratedPool(t), consumerSpec(&lockedBuffer{}))
	issue := publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", []byte(`{}`))
	foreign := publish(t, js, anotherRepositorysSubject, []byte(`{}`))
	if target, err := consumers.DispatchTarget(ctx); err != nil || target != int64(issue.Sequence) {
		t.Fatalf("control: DispatchTarget = %d, %v, want the issue sequence %d", target, err, issue.Sequence)
	}
	consumers.names = refusedInfo{consumers.names, nats.ErrNoResponders}
	if target, err := consumers.DispatchTarget(ctx); err != nil || target != int64(foreign.Sequence) {
		t.Errorf("DispatchTarget = %d, %v with consumer info unavailable, want the stream's last message, %d", target, err, foreign.Sequence)
	}
	stopped, stop := context.WithCancel(ctx)
	stop()
	if target, err := consumers.DispatchTarget(stopped); target != 0 || !errors.Is(err, context.Canceled) {
		t.Errorf("DispatchTarget = %d, %v at the daemon's stop, want it canceled", target, err)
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
	spec := consumerSpec(&lockedBuffer{})
	consumers := openLagConsumers(t, js, migratedPool(t), spec)
	rank, issue, foreign := []byte(`{"of":"the ranks"}`), []byte(`{"of":"an issue"}`), []byte(`{"of":"somebody else"}`)
	issueSent := publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", issue)
	rankSent := publish(t, js, projectEventSubject(spec.Project, projectRankEventTypes[0]), rank)
	foreignSent := publish(t, js, anotherRepositorysSubject, foreign)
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
		if position, err := consumers.DispatchPosition(ctx, target); err != nil || position.Reached(target) {
			t.Fatalf("%s: DispatchPosition = %+v, %v, want target %d still held", state.name, position, err, target)
		}
	}
}

func TestADispatchTargetWithoutAReadableStreamTailReturnsAnError(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	js, _ := testJetStream(t)
	consumers := openLagConsumers(t, js, migratedPool(t), consumerSpec(&lockedBuffer{}))
	publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", []byte(`{}`))
	consumers.names = refusedInfo{consumers.names, nats.ErrNoResponders}
	cut := &cutOnStream{JetStream: js, cut: cancel}
	consumers.js = cut
	if target, err := consumers.DispatchTarget(ctx); !cut.done || target != 0 || !errors.Is(err, context.Canceled) {
		t.Errorf("DispatchTarget = %d, %v with the fallback stream read canceled = %t, want no target and cancellation", target, err, cut.done)
	}
}

func TestADispatchTargetIsReadWhileNATSCountsWhatWaits(t *testing.T) {
	t.Parallel()
	for _, counting := range []bool{true, false} {
		t.Run(fmt.Sprintf("counting %t", counting), func(t *testing.T) {
			t.Parallel()
			js, _ := testJetStream(t)
			consumers := openLagConsumers(t, js, migratedPool(t), consumerSpec(&lockedBuffer{}))
			want := int64(publish(t, js, anotherRepositorysSubject, []byte(`{}`)).Sequence)
			if counting {
				want = 0
			}
			answersPending(t, consumers, 3, counting)
			if target, err := consumers.DispatchTarget(testwait.Context(t)); err != nil || target != want {
				t.Errorf("DispatchTarget = %d, %v with no Dispatch event stored and 3 answered as waiting, want %d", target, err, want)
			}
		})
	}
}

type unansweredInfo struct{ consumerNaming }

func (unansweredInfo) info(ctx context.Context, _ string) (*jetstream.ConsumerInfo, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestADispatchTargetWithoutTheConsumersInfoIsTheStreamsLastMessage(t *testing.T) {
	t.Parallel()
	ctx, clock := testwait.Context(t), clocktest.New(time.Now())
	js, _ := testJetStream(t)
	logs := &lockedBuffer{}
	spec := consumerSpec(logs)
	spec.Clock = clock
	consumers := openLagConsumers(t, js, migratedPool(t), spec)
	publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", []byte(`{}`))
	publish(t, js, anotherRepositorysSubject, []byte(`{}`))
	consumers.names = unansweredInfo{consumers.names}
	type answer struct {
		target int64
		err    error
	}
	got := answerOnceArmed(t, clock, "DispatchTarget", fmt.Sprintf("the read of the consumer's info armed at the bound of %s", dispatchTargetBound),
		[]time.Time{clock.Now().Add(dispatchTargetBound)}, func() answer {
			target, err := consumers.DispatchTarget(ctx)
			return answer{target, err}
		})
	if got.err != nil || got.target != 2 {
		t.Errorf("DispatchTarget = %d, %v while the consumer's info gets no answer, want the stream's last message, 2", got.target, got.err)
	}
	if want := "where the Dispatch consumer's stored messages end is not known, so a reconcile waits for the stream's last message"; !strings.Contains(logs.String(), want) {
		t.Errorf("the log does not say %q:\n%s", want, logs)
	}
}

func TestADispatchTargetBeforeAWaitingEventIsTheStreamsLastMessage(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	js, stream := testJetStream(t)
	spec := consumerSpec(&lockedBuffer{})
	consumers := openLagConsumers(t, js, migratedPool(t), spec)
	names := consumers.names
	empty := dispatchTargetFilter{consumerNaming: names, filter: projectEventSubject(spec.Project, projectRankEventTypes[0])}
	publish(t, js, anotherRepositorysSubject, []byte(`{}`))
	consumers.names = empty
	if target, err := consumers.DispatchTarget(ctx); err != nil || target != 0 {
		t.Fatalf("control: DispatchTarget = %d, %v with an empty probe and no pending Dispatch work, want zero", target, err)
	}
	consumers.names = names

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
	consumers.names = empty
	if target, err := consumers.DispatchTarget(ctx); err != nil || target != int64(foreign.Sequence) {
		t.Errorf("DispatchTarget = %d, %v with an empty probe and one message waiting, want the stream's last message, %d", target, err, foreign.Sequence)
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
	handled, err := durable.Next()
	if err != nil {
		t.Fatal(err)
	}
	if err := handled.DoubleAck(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := durable.Next(); err != nil {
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
}

//nolint:paralleltest // The fake-clock deadline must be reached before the probe's wall-clock limit.
func TestTheReadsOfADispatchTargetHaveOneBound(t *testing.T) {
	ctx, clock := testwait.Context(t), clocktest.New(time.Now())
	daemonSeed, daemonPublic := testnkeys.User(t)
	adminSeed, adminPublic := testnkeys.User(t)
	spec := consumerSpec(&lockedBuffer{})
	spec.Clock = clock
	name := dispatchConsumerName(spec.Project)
	subject := sharedLeaderProbeSubject(name)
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
	if last, err := new(scopedReads).lastStoredOnFilters(ctx, admin, info, true); err != nil || last != issue.Sequence {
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
	streamReads := &dispatchTargetStreamReads{JetStream: delayed}
	consumers.js = streamReads
	out := read(ctx)
	if got := clock.Armed(); !slices.Equal(got, []time.Time{deadline}) {
		t.Fatalf("DispatchTarget armed deadlines %v, want only %s", got, deadline)
	}
	select {
	case got := <-out:
		t.Fatalf("DispatchTarget returned %+v before its read bound", got)
	default:
	}
	if calls := streamReads.calls.Load(); calls != 0 {
		t.Fatalf("DispatchTarget started %d stream reads before its read bound, want zero", calls)
	}
	clock.Set(deadline)
	got := testwait.Receive(t, "DispatchTarget to fall back at the read bound", out)
	if got.err != nil || got.target != int64(foreign.Sequence) {
		t.Fatalf("DispatchTarget = %d, %v after a slow fallback, want the stream's last message, %d", got.target, got.err, foreign.Sequence)
	}
	if calls := streamReads.calls.Load(); calls != 1 {
		t.Fatalf("DispatchTarget started %d stream reads at the read bound, want exactly one fallback", calls)
	}

	stopped, stop := context.WithCancel(ctx)
	defer stop()
	out = read(stopped)
	stop()
	got = testwait.Receive(t, "DispatchTarget to return on cancel", out)
	if got.target != 0 || !errors.Is(got.err, context.Canceled) {
		t.Fatalf("DispatchTarget = %d, %v on cancel, want no target and cancellation", got.target, got.err)
	}
	if calls := streamReads.calls.Load(); calls != 1 {
		t.Fatalf("DispatchTarget started %d stream reads across the timeout and cancellation, want only the timeout's fallback", calls)
	}
}

type dispatchTargetStreamReads struct {
	jetstream.JetStream
	calls atomic.Int32
}

func (s *dispatchTargetStreamReads) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	s.calls.Add(1)
	return s.JetStream.Stream(ctx, name)
}
