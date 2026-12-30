package intake

import (
	"context"
	"encoding/json"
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
	"github.com/sjawhar/legion/daemon/internal/natsauth"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testnkeys"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func publishStored(t *testing.T, js jetstream.JetStream, stream jetstream.Stream, subject string, data []byte) time.Time {
	t.Helper()
	sent := publish(t, js, subject, data)
	stored, err := stream.GetMsg(t.Context(), sent.Sequence)
	if err != nil {
		t.Fatalf("read the stored message at %d: %v", sent.Sequence, err)
	}
	return stored.Time
}

func TestConsumerLagCountsWhatWaitsAndCallsAConsumerStalledWhenNoneIsHandledFor60Seconds(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	pool := migratedPool(t)
	createWrites(t, pool)
	js, stream := testJetStream(t)
	clock := clocktest.New(time.Now())
	spec := consumerSpec(&lockedBuffer{})
	spec.Clock = clock
	spec.NakDelay = time.Millisecond
	wake, dispatch := wakeConsumerName(spec.Project), dispatchConsumerName(spec.Project)
	consumers, err := OpenConsumers(ctx, js, testpg.ForProject(pool), spec)
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	var stored []time.Time
	for number := 1; number <= 3; number++ {
		stored = append(stored, publishStored(t, js, stream, legionWakeSubject, nativeWakeEnvelope(t, fmt.Sprintf("wake-%d", number))))
	}
	awaitWaiting(t, stream, wake, 3)

	lags := consumers.Lag(ctx)
	kept := keptConsumerName(spec.Project)
	if names := lagNames(lags); !slices.Equal(names, []string{dispatch, wake, kept}) {
		t.Fatalf("Lag names %q, want the Dispatch, listener wake and stored notice consumers", names)
	}
	for _, name := range []string{dispatch, kept} {
		if lag := lagNamed(t, lags, name); lag.Waiting != 0 || !lag.OldestAt.IsZero() || lag.Stalled || lag.Unavailable != "" {
			t.Errorf("%s = %+v, want nothing waiting and nothing unavailable", lag.Name, lag)
		}
	}
	got := lagNamed(t, lags, wake)
	if got.Waiting != 3 || !got.OldestAt.Equal(stored[0]) || got.OldestAge != clock.Now().Sub(stored[0]) || got.Stalled || !got.LastHandledAt.IsZero() || got.Unavailable != "" {
		t.Fatalf("wake consumer before any is handled = %+v, want 3 waiting, the oldest stored at %s and %s old, not stalled, none handled",
			got, stored[0], clock.Now().Sub(stored[0]))
	}

	clock.Advance(consumerStallAfter - time.Second)
	if got := lagNamed(t, consumers.Lag(ctx), wake); got.Stalled {
		t.Fatalf("wake consumer 59 seconds after it opened = %+v, want not stalled yet", got)
	}
	clock.Advance(2 * time.Second)
	if got := lagNamed(t, consumers.Lag(ctx), wake); !got.Stalled || got.Waiting != 3 {
		t.Fatalf("wake consumer 61 seconds after it opened with none handled = %+v, want 3 waiting and stalled", got)
	}

	var naks atomic.Int32
	stop := runConsumers(t, consumers, handlerFunc(func(ctx context.Context, tx pgx.Tx, fact Fact) (Result, error) {
		delivered, ok := fact.(ListenerWake)
		if !ok {
			return Result{}, fmt.Errorf("unexpected fact %T", fact)
		}
		if delivered.Session == "wake-2" {
			naks.Add(1)
			return Result{}, errors.New("wake-2 cannot be applied")
		}
		_, err := tx.Exec(ctx, `insert into intake_test_writes (handler) values ($1)`, delivered.Session)
		return Result{}, err
	}))
	defer stop()
	handledAt := clock.Now()
	testwait.Eventually(t, "wake-1 and wake-3 acknowledged and wake-2 naked twice", func() bool {
		return slices.Equal(writeHandlers(t, pool), []string{"wake-1", "wake-3"}) && naks.Load() >= 2 && lagNamed(t, consumers.Lag(ctx), wake).Waiting == 1
	})
	got = lagNamed(t, consumers.Lag(ctx), wake)
	if got.Waiting != 1 || !got.OldestAt.Equal(stored[1]) || !got.LastHandledAt.Equal(handledAt) || got.Stalled || got.Unavailable != "" {
		t.Fatalf("wake consumer after two acknowledgements = %+v, want wake-2 waiting, oldest at its %s, last handled at %s, not stalled", got, stored[1], handledAt)
	}

	clock.Advance(consumerStallAfter + time.Second)
	nakedBefore := naks.Load()
	testwait.Eventually(t, "wake-2 naked again after the clock moved", func() bool { return naks.Load() > nakedBefore })
	if got := lagNamed(t, consumers.Lag(ctx), wake); !got.Stalled || got.Waiting != 1 || !got.LastHandledAt.Equal(handledAt) {
		t.Fatalf("wake consumer 61 seconds after its last acknowledgement, naking since = %+v, want stalled, last handled at %s", got, handledAt)
	}

	publish(t, js, "notifications.dispatch.issue.CAPTURE-208.issue.updated", []byte(`{`))
	testwait.Eventually(t, "the poison message terminated and counted as handled", func() bool {
		lag := lagNamed(t, consumers.Lag(ctx), dispatch)
		return lag.Waiting == 0 && lag.LastHandledAt.Equal(clock.Now())
	})
}

func TestConsumerLagNamesWhatNATSDidNotAnswer(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	served, stream := testJetStream(t)
	standIn := &lagStandIn{JetStream: served}
	clock := clocktest.New(time.Now())
	spec := consumerSpec(&lockedBuffer{})
	spec.Clock = clock
	wake := wakeConsumerName(spec.Project)
	consumers, err := OpenConsumers(ctx, standIn, testpg.ForProject(migratedPool(t)), spec)
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	publishStored(t, served, stream, legionWakeSubject, nativeWakeEnvelope(t, "wake-1"))
	awaitWaiting(t, stream, wake, 1)
	clock.Advance(consumerStallAfter + time.Second)

	t.Run("the consumer's info refused", func(t *testing.T) {
		refused := errors.New("nats: permissions violation")
		names := consumers.names
		consumers.names = refusedInfo{names, refused}
		defer func() { consumers.names = names }()
		lags := consumers.Lag(ctx)
		if names := lagNames(lags); !slices.Equal(names, []string{dispatchConsumerName(spec.Project), wake, keptConsumerName(spec.Project)}) {
			t.Fatalf("Lag = %+v, want the Dispatch, listener wake and stored notice consumers", lags)
		}
		for _, lag := range lags {
			if lag.Waiting != 0 || lag.Stalled || !lag.OldestAt.IsZero() || lag.Unavailable != "read the consumer's info: "+refused.Error() {
				t.Errorf("%s = %+v, want nothing known and the refusal named", lag.Name, lag)
			}
		}
	})

	t.Run("the oldest waiting message refused", func(t *testing.T) {
		refused := errors.New("nats: permissions violation")
		standIn.getMsg = func(context.Context) (*jetstream.RawStreamMsg, error) { return nil, refused }
		lags := consumers.Lag(ctx)
		got := lagNamed(t, lags, wake)
		if got.Waiting != 1 || !got.Stalled || !got.OldestAt.IsZero() || got.Unavailable != "read the oldest waiting message: "+refused.Error() {
			t.Fatalf("wake consumer = %+v, want 1 waiting and stalled kept, the oldest unknown and the refusal named", got)
		}
		if dispatch := lagNamed(t, lags, dispatchConsumerName(spec.Project)); dispatch.Unavailable != "" {
			t.Errorf("Dispatch consumer, nothing waiting = %+v, want no message read and nothing unavailable", dispatch)
		}
	})

	t.Run("the oldest waiting message never answered", func(t *testing.T) {
		standIn.getMsg = func(ctx context.Context) (*jetstream.RawStreamMsg, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		started := clock.Now()
		lags := answerOnceArmed(t, clock, "Lag",
			fmt.Sprintf("the wake consumer's read armed at the oldest message's %s bound inside the consumer's %s", consumerOldestBound, consumerLagBound),
			[]time.Time{started.Add(consumerOldestBound), started.Add(consumerLagBound)},
			func() []ConsumerLag { return consumers.Lag(ctx) })
		got := lagNamed(t, lags, wake)
		if got.Waiting != 1 || !got.Stalled || !got.OldestAt.IsZero() || got.Unavailable != "read the oldest waiting message: "+context.DeadlineExceeded.Error() {
			t.Fatalf("wake consumer = %+v, want 1 waiting and stalled kept, the oldest unknown and the deadline named", got)
		}
	})

	standIn.getMsg = nil
	streamName := stream.CachedInfo().Config.Name
	if err := served.DeleteConsumer(ctx, streamName, wake); err != nil {
		t.Fatalf("delete the wake durable: %v", err)
	}
	if lag := lagNamed(t, consumers.Lag(ctx), wake); !strings.Contains(lag.Unavailable, jetstream.ErrConsumerNotFound.Error()) {
		t.Errorf("wake lag after deleting its durable = %+v, want consumer not found", lag)
	}
	if err := served.DeleteStream(ctx, streamName); err != nil {
		t.Fatalf("delete the stream: %v", err)
	}
	dispatch := dispatchConsumerName(spec.Project)
	if lag := lagNamed(t, consumers.Lag(ctx), dispatch); !strings.Contains(lag.Unavailable, jetstream.ErrStreamNotFound.Error()) {
		t.Errorf("Dispatch lag after deleting its stream = %+v, want stream not found", lag)
	}
}

func TestConsumerLagCountsEveryConsumerWhileNATSRefusesTheOldestMessageRead(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	daemonSeed, daemonPublic := testnkeys.User(t)
	adminSeed, adminPublic := testnkeys.User(t)
	_, uri := testnats.StartNkeyAuthorizedUsersInProcess(t,
		testnats.NkeyUser{Public: daemonPublic, Permissions: `{ publish: { deny: ["$JS.API.STREAM.MSG.GET.>"] } }`},
		testnats.NkeyUser{Public: adminPublic})
	admin := jetStreamAs(t, uri, adminSeed, "admin")
	stream, err := admin.CreateStream(ctx, jetstream.StreamConfig{Name: notificationStream, Subjects: []string{"notifications.>"}})
	if err != nil {
		t.Fatalf("create the notification stream: %v", err)
	}
	clock := clocktest.New(time.Now())
	spec := consumerSpec(&lockedBuffer{})
	spec.Clock = clock
	consumers, err := OpenConsumers(ctx, jetStreamAs(t, uri, daemonSeed, "the daemon's user"), testpg.ForProject(migratedPool(t)), spec)
	if err != nil {
		t.Fatalf("OpenConsumers as the daemon's user: %v", err)
	}
	publish(t, admin, "notifications.dispatch.issue.CAPTURE-3.issue.updated", capturedIssueUpdatedEnvelope(t))
	for number := 1; number <= 3; number++ {
		publish(t, admin, legionWakeSubject, nativeWakeEnvelope(t, fmt.Sprintf("wake-%d", number)))
	}
	notice := expiredKeptNotice()
	publishKeptNotice(t, admin, keptNoticeOn(t, notice, spec.Project), notice.id, []byte(notice.body))
	awaitWaiting(t, stream, dispatchConsumerName(spec.Project), 1)
	awaitWaiting(t, stream, wakeConsumerName(spec.Project), 3)
	awaitWaiting(t, stream, keptConsumerName(spec.Project), 1)
	clock.Advance(consumerStallAfter + time.Second)

	started := clock.Now()
	oldest, whole := started.Add(consumerOldestBound), started.Add(consumerLagBound)
	lags := answerOnceArmed(t, clock, "Lag",
		fmt.Sprintf("every consumer's read armed at once at the oldest message's %s bound inside the consumer's %s", consumerOldestBound, consumerLagBound),
		[]time.Time{oldest, oldest, oldest, whole, whole, whole},
		func() []ConsumerLag { return consumers.Lag(ctx) })
	refused := "read the oldest waiting message: " + context.DeadlineExceeded.Error()
	want := []ConsumerLag{
		{Name: dispatchConsumerName(spec.Project), Waiting: 1, Stalled: true, Unavailable: refused},
		{Name: wakeConsumerName(spec.Project), Waiting: 3, Stalled: true, Unavailable: refused},
		{Name: keptConsumerName(spec.Project), Waiting: 1, Stalled: true, Unavailable: refused},
	}
	if !slices.Equal(lags, want) {
		t.Fatalf("Lag with the stored-message get refused =\n%+v\nwant\n%+v", lags, want)
	}
}

func answersPending(t *testing.T, consumers *Consumers, pending uint64, counting bool) {
	t.Helper()
	fixed, ok := consumers.names.(*fixedNaming)
	if !ok {
		t.Fatalf("the consumers read their info through %T, want the fixed names", consumers.names)
	}
	ctx, conn := testwait.Context(t), fixed.js.Conn()
	prefix := fmt.Sprintf("answers.%d.%t", pending, counting)
	answered, err := conn.Subscribe(prefix+".CONSUMER.INFO.>", func(request *nats.Msg) {
		answer, err := conn.RequestWithContext(ctx, "$JS.API"+strings.TrimPrefix(request.Subject, prefix), request.Data)
		if err != nil {
			t.Errorf("read the info that %s answers: %v", request.Subject, err)
			return
		}
		fields := map[string]any{}
		if err := json.Unmarshal(answer.Data, &fields); err != nil {
			t.Errorf("decode the info that %s answers: %v", request.Subject, err)
			return
		}
		fields["num_pending"] = pending
		if counting {
			fields["counting"] = true
		}
		data, err := json.Marshal(fields)
		if err != nil {
			t.Errorf("encode the info that %s answers: %v", request.Subject, err)
			return
		}
		if err := request.Respond(data); err != nil {
			t.Errorf("answer %s: %v", request.Subject, err)
		}
	})
	if err != nil {
		t.Fatalf("answer the consumer reads under %s: %v", prefix, err)
	}
	t.Cleanup(func() { _ = answered.Unsubscribe() })
	js, err := jetstream.NewWithAPIPrefix(conn, prefix)
	if err != nil {
		t.Fatalf("open JetStream under %s: %v", prefix, err)
	}
	reading := &fixedNaming{js: js, stream: fixed.stream, pool: fixed.pool, spec: fixed.spec, remade: fixed.remade}
	consumers.names = reading
	t.Cleanup(func() { consumers.names = fixed })
}

func TestTheLagIsUnknownWhileNATSCountsWhatWaits(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		pending  uint64
		counting bool
		want     ConsumerLag
	}{
		{name: "still counting", pending: 5, counting: true,
			want: ConsumerLag{Unavailable: "the number of waiting messages is not known yet: NATS is still counting them"}},
		{name: "still counting with nothing waiting", counting: true},
		{name: "counted", pending: 5, want: ConsumerLag{Waiting: 5, Unavailable: OldestNotHeld}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			js, _ := testJetStream(t)
			spec := consumerSpec(&lockedBuffer{})
			consumers := openLagConsumers(t, js, migratedPool(t), spec)
			answersPending(t, consumers, tc.pending, tc.counting)
			tc.want.Name = wakeConsumerName(spec.Project)
			if lag := lagNamed(t, consumers.Lag(ctx), tc.want.Name); lag != tc.want {
				t.Errorf("Lag = %+v, want %+v", lag, tc.want)
			}
		})
	}
}

func jetStreamAs(t *testing.T, uri, seed, who string) jetstream.JetStream {
	t.Helper()
	conn, err := natsauth.Connect([]string{uri}, seed, t.Name()+" "+who)
	if err != nil {
		t.Fatalf("connect to NATS: %v", err)
	}
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	return js
}

func answerOnceArmed[T any](t *testing.T, clock *clocktest.Fake, name, armed string, want []time.Time, call func() T) T {
	t.Helper()
	answered := make(chan T, 1)
	go func() { answered <- call() }()
	var early T
	answeredEarly := false
	testwait.Until(t, fmt.Sprintf("%s, %v", armed, want), func() ([]time.Time, bool) {
		select {
		case early = <-answered:
			answeredEarly = true
			return nil, true
		default:
		}
		got := clock.Armed()
		return got, slices.Equal(got, want)
	})
	if answeredEarly {
		t.Fatalf("%s answered %+v before %s, %v", name, early, armed, want)
	}
	clock.Set(want[0])
	return testwait.Receive(t, fmt.Sprintf("%s's answer once the clock reached %v, the earliest deadline of %s", name, want[0], armed), answered)
}

type refusedInfo struct {
	consumerNaming
	refused error
}

func (r refusedInfo) info(context.Context, string) (*jetstream.ConsumerInfo, error) {
	return nil, r.refused
}

type lagStandIn struct {
	jetstream.JetStream
	getMsg    func(context.Context) (*jetstream.RawStreamMsg, error)
	uncounted bool
}

func (s *lagStandIn) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	stream, err := s.JetStream.Stream(ctx, name)
	if err != nil {
		return nil, err
	}
	return lagStandInStream{Stream: stream, standIn: s}, nil
}

type lagStandInStream struct {
	jetstream.Stream
	standIn *lagStandIn
}

func (s lagStandInStream) Consumer(ctx context.Context, name string) (jetstream.Consumer, error) {
	consumer, err := s.Stream.Consumer(ctx, name)
	if err != nil || !s.standIn.uncounted {
		return consumer, err
	}
	return uncountedConsumer{Consumer: consumer}, nil
}

type uncountedConsumer struct {
	jetstream.Consumer
}

func (c uncountedConsumer) CachedInfo() *jetstream.ConsumerInfo {
	info := *c.Consumer.CachedInfo()
	info.NumPending, info.NumAckPending = 0, 0
	return &info
}

func (s lagStandInStream) GetMsg(ctx context.Context, seq uint64, opts ...jetstream.GetMsgOpt) (*jetstream.RawStreamMsg, error) {
	if s.standIn.getMsg != nil {
		return s.standIn.getMsg(ctx)
	}
	return s.Stream.GetMsg(ctx, seq, opts...)
}

func awaitWaiting(t *testing.T, stream jetstream.Stream, name string, n uint64) {
	t.Helper()
	requests, cancel := context.WithTimeout(context.Background(), testwait.Remaining(t))
	defer cancel()
	consumer, err := stream.Consumer(requests, name)
	if err != nil {
		t.Fatalf("read the %s consumer: %v", name, err)
	}
	var waiting uint64
	if testwait.Holds(testwait.Remaining(t), testwait.Poll, func() bool {
		count, err := ConsumerWaiting(requests, consumer)
		if requests.Err() != nil {
			return false
		}
		if err != nil {
			t.Fatal(err)
		}
		if waiting = count; waiting > n {
			t.Fatalf("the server counts %d messages waiting for %s, more than the %d the row published", waiting, name, n)
		}
		return waiting == n
	}) {
		return
	}
	t.Fatalf("the server counts %d message(s) waiting for %s at the row's hang guard, want %d", waiting, name, n)
}

func ConsumerWaiting(requests context.Context, consumer jetstream.Consumer) (uint64, error) {
	info, err := consumer.Info(requests)
	if err != nil {
		return 0, fmt.Errorf("read the %s consumer's info: %w", consumer.CachedInfo().Name, err)
	}
	return info.NumPending + uint64(info.NumAckPending), nil
}

func lagNames(lags []ConsumerLag) []string {
	names := make([]string, len(lags))
	for i, lag := range lags {
		names[i] = lag.Name
	}
	return names
}

func lagNamed(t *testing.T, lags []ConsumerLag, name string) ConsumerLag {
	t.Helper()
	for _, lag := range lags {
		if lag.Name == name {
			return lag
		}
	}
	t.Fatalf("Lag = %+v names no consumer %s", lags, name)
	return ConsumerLag{}
}
