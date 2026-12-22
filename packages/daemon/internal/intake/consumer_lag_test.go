package intake

//ci:reads packages/contracts/fixtures/role-notices/daemon.json TestConsumerLagCountsEveryConsumerWhileNATSRefusesTheOldestMessageRead publishes one of the notices internal/bus's TestWriteTheKeptDaemonNoticeFixture writes (keptNoticeCases)

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/natsauth"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testnkeys"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A consumer the daemon is not running counts every message published to it as waiting, the
// oldest at the first one's stream time; it is stalled once 60 seconds pass with messages waiting
// and none handled since it opened, and not once it acknowledges one, until 60 more seconds pass
// with none handled — a message it keeps naking is not progress. A poison message it terminates is
// handled. Lag reads the four durables, the stored notices' last, each consumer with nothing
// published to it waiting for nothing.
func TestConsumerLagCountsWhatWaitsAndCallsAConsumerStalledWhenNoneIsHandledFor60Seconds(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	pool := migratedPool(t)
	createWrites(t, pool)
	js, stream := testJetStream(t)
	clock := clocktest.New(time.Now())
	spec := consumerSpec(&lockedBuffer{})
	spec.Clock = clock
	github, dispatch := githubConsumerName(spec.Project), dispatchConsumerName(spec.Project)
	consumers, err := OpenConsumers(ctx, js, testpg.ForProject(pool), spec)
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	var stored []time.Time
	for number := 1; number <= 3; number++ {
		stored = append(stored, publishStored(t, js, stream, fmt.Sprintf("notifications.github.sjawhar.legion.pr.%d", number), pullRequestOpenedEnvelope(t, number)))
	}
	awaitWaiting(t, stream, github, 3)

	lags := consumers.Lag(ctx)
	if names := lagNames(lags); !slices.Equal(names, []string{dispatch, github, WakeConsumerName(spec.Project), keptConsumerName(spec.Project)}) {
		t.Fatalf("Lag names %q, want the Dispatch, GitHub, listener-wake and stored-notice consumers", names)
	}
	for _, lag := range []ConsumerLag{lagNamed(t, lags, dispatch), lagNamed(t, lags, WakeConsumerName(spec.Project)), lagNamed(t, lags, keptConsumerName(spec.Project))} {
		if lag.Waiting != 0 || !lag.OldestAt.IsZero() || lag.Stalled || lag.Unavailable != "" {
			t.Errorf("%s = %+v, want nothing waiting and nothing unavailable", lag.Name, lag)
		}
	}
	got := lagNamed(t, lags, github)
	if got.Waiting != 3 || !got.OldestAt.Equal(stored[0]) || got.OldestAge != clock.Now().Sub(stored[0]) || got.Stalled || !got.LastHandledAt.IsZero() || got.Unavailable != "" {
		t.Fatalf("GitHub consumer before any is handled = %+v, want 3 waiting, the oldest stored at %s and %s old, not stalled, none handled",
			got, stored[0], clock.Now().Sub(stored[0]))
	}

	clock.Advance(consumerStallAfter - time.Second)
	if got := lagNamed(t, consumers.Lag(ctx), github); got.Stalled {
		t.Fatalf("GitHub consumer 59 seconds after it opened = %+v, want not stalled yet", got)
	}
	clock.Advance(2 * time.Second)
	if got := lagNamed(t, consumers.Lag(ctx), github); !got.Stalled || got.Waiting != 3 {
		t.Fatalf("GitHub consumer 61 seconds after it opened with none handled = %+v, want 3 waiting and stalled", got)
	}

	// pr-2 fails every time it is applied, so it is naked again and again and keeps waiting.
	var naks atomic.Int32
	stop := runConsumers(t, consumers, handlerFunc(func(ctx context.Context, tx pgx.Tx, fact Fact) (Result, error) {
		opened, ok := fact.(PullRequestOpened)
		if !ok {
			return Result{}, fmt.Errorf("unexpected fact %T", fact)
		}
		if opened.Number == 2 {
			naks.Add(1)
			return Result{}, errors.New("pr-2 cannot be applied")
		}
		_, err := tx.Exec(ctx, `insert into intake_test_writes (handler) values ($1)`, fmt.Sprintf("pr-%d", opened.Number))
		return Result{}, err
	}))
	defer stop()
	handledAt := clock.Now()
	testwait.Eventually(t, "pr-1 and pr-3 acknowledged and pr-2 naked twice", func() bool {
		return slices.Equal(writeHandlers(t, pool), []string{"pr-1", "pr-3"}) && naks.Load() >= 2 && lagNamed(t, consumers.Lag(ctx), github).Waiting == 1
	})
	got = lagNamed(t, consumers.Lag(ctx), github)
	if got.Waiting != 1 || !got.OldestAt.Equal(stored[1]) || !got.LastHandledAt.Equal(handledAt) || got.Stalled || got.Unavailable != "" {
		t.Fatalf("GitHub consumer after two acknowledgements = %+v, want pr-2 waiting, oldest at its %s, last handled at %s, not stalled", got, stored[1], handledAt)
	}

	clock.Advance(consumerStallAfter + time.Second)
	nakedBefore := naks.Load()
	testwait.Eventually(t, "pr-2 naked again after the clock moved", func() bool { return naks.Load() > nakedBefore })
	if got := lagNamed(t, consumers.Lag(ctx), github); !got.Stalled || got.Waiting != 1 || !got.LastHandledAt.Equal(handledAt) {
		t.Fatalf("GitHub consumer 61 seconds after its last acknowledgement, naking since = %+v, want stalled, last handled at %s", got, handledAt)
	}

	publish(t, js, "notifications.dispatch.issue.CAPTURE-208.issue.updated", []byte(`{`))
	testwait.Eventually(t, "the poison message terminated and counted as handled", func() bool {
		lag := lagNamed(t, consumers.Lag(ctx), dispatch)
		return lag.Waiting == 0 && lag.LastHandledAt.Equal(clock.Now())
	})
}

// What NATS does not answer, or refuses, is named in the consumer's unavailable, and Lag still
// returns every consumer, the stored notices' durable among them: a CONSUMER.INFO that fails
// leaves waiting and stalled unknown; a STREAM.MSG.GET that fails or never answers leaves only the
// oldest unknown, the never-answered read cut at its own bound, before the consumer's. Both bounds
// run on the test's clock, so the test sees each armed and moves the clock past the read's alone.
func TestConsumerLagNamesWhatNATSDidNotAnswer(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	served, stream := testJetStream(t)
	standIn := &lagStandIn{JetStream: served}
	clock := clocktest.New(time.Now())
	spec := consumerSpec(&lockedBuffer{})
	spec.Clock = clock
	github := githubConsumerName(spec.Project)
	consumers, err := OpenConsumers(ctx, standIn, testpg.ForProject(migratedPool(t)), spec)
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	publishStored(t, served, stream, "notifications.github.sjawhar.legion.pr.1", pullRequestOpenedEnvelope(t, 1))
	awaitWaiting(t, stream, github, 1)
	clock.Advance(consumerStallAfter + time.Second)

	t.Run("the consumer's info refused", func(t *testing.T) {
		refused := errors.New("nats: permissions violation")
		standIn.info, standIn.getMsg = refused, nil
		defer func() { standIn.info = nil }()
		lags := consumers.Lag(ctx)
		if names := lagNames(lags); !slices.Equal(names, []string{dispatchConsumerName(spec.Project), github, WakeConsumerName(spec.Project), keptConsumerName(spec.Project)}) {
			t.Fatalf("Lag = %+v, want all four consumers", lags)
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
		got := lagNamed(t, lags, github)
		if got.Waiting != 1 || !got.Stalled || !got.OldestAt.IsZero() || got.Unavailable != "read the oldest waiting message: "+refused.Error() {
			t.Fatalf("GitHub consumer = %+v, want 1 waiting and stalled kept, the oldest unknown and the refusal named", got)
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
		// The GitHub consumer, the one with a message waiting, is inside its read of that message
		// while both its bounds are armed, and they are all that is armed once the Dispatch, wake
		// and stored-notice consumers, with nothing waiting, have returned and ended theirs. A read
		// context still pending is a Lag that has not answered, since lagOf ends it as it returns.
		lags := answerOnceArmed(t, clock, "Lag",
			fmt.Sprintf("the GitHub consumer's read armed at the oldest message's %s bound inside the consumer's %s", consumerOldestBound, consumerLagBound),
			[]time.Time{started.Add(consumerOldestBound), started.Add(consumerLagBound)},
			func() []ConsumerLag { return consumers.Lag(ctx) })
		got := lagNamed(t, lags, github)
		if got.Waiting != 1 || !got.Stalled || !got.OldestAt.IsZero() || got.Unavailable != "read the oldest waiting message: "+context.DeadlineExceeded.Error() {
			t.Fatalf("GitHub consumer = %+v, want 1 waiting and stalled kept, the oldest unknown and the deadline named", got)
		}
	})
}

// The oldest waiting message is read on many filters of a consumer at once (firstStoredAfter), so
// a filter whose read does not answer costs nothing while another filter answers with the message
// right after the ack floor, the first any filter can give: the GitHub consumer's oldest is known
// and nothing is unavailable, though the first read of a filter that holds nothing waits out
// consumerOldestBound. Read one filter after another, the read of the consumer's first filter,
// which holds nothing, spent the whole bound and the oldest was unavailable.
//
//nolint:paralleltest // its reading holds only while the answering filter's read beats consumerOldestBound, 1 s, a wall-clock bound the load of tests beside it can cross.
func TestConsumerLagKnowsTheOldestWhileAFilterThatHoldsNothingDoesNotAnswer(t *testing.T) {
	ctx := context.Background()
	served, stream := testJetStream(t)
	standIn := &lagStandIn{JetStream: served}
	spec := consumerSpec(&lockedBuffer{})
	github := githubConsumerName(spec.Project)
	consumers, err := OpenConsumers(ctx, standIn, testpg.ForProject(migratedPool(t)), spec)
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	stored := publishStored(t, served, stream, "notifications.github.sjawhar.legion.pr.1", pullRequestOpenedEnvelope(t, 1))
	awaitWaiting(t, stream, github, 1)
	info, err := stream.Consumer(ctx, github)
	if err != nil {
		t.Fatalf("read the GitHub consumer: %v", err)
	}
	if filters := info.CachedInfo().Config.FilterSubjects; len(filters) < 2 || filtersTake(filters[:1], "notifications.github.sjawhar.legion.pr.1") {
		t.Fatalf("control: the GitHub consumer's filters are %q, want several, the first not the pull request's, so a read of one filter after another reads one that holds nothing first", filters)
	}
	standIn.slowFirstNone = true
	got := lagNamed(t, consumers.Lag(ctx), github)
	if got.Unavailable != "" || !got.OldestAt.Equal(stored) {
		t.Fatalf("GitHub consumer with one filter that holds nothing not answering = %+v, want the oldest at %s and nothing unavailable", got, stored)
	}
}

// A NATS server refuses a publish its user lacks with an asynchronous -ERR alone and never answers
// the request, so a stored-message get (STREAM.MSG.GET, which a deployment's daemon user lacks
// until its envoy-infra release grants it) waits out its bound. Every consumer is read at the
// same time, each within a bound of its own: the Dispatch, GitHub, wake and stored-notice
// consumers each have messages waiting, so each one's get waits consumerOldestBound out inside its
// own consumerLagBound while the others' infos answer all the same. Each consumer whose oldest
// message could not be read keeps its waiting count and stalled flag and names that read, and Lag
// as a whole answers once the clock passes consumerOldestBound, inside one consumerLagBound.
func TestConsumerLagCountsEveryConsumerWhileNATSRefusesTheOldestMessageRead(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	daemonSeed, daemonPublic := testnkeys.User(t)
	adminSeed, adminPublic := testnkeys.User(t)
	// The in-process server (the linked v2.15.4) refuses the stored-message get by the user's deny
	// permission as Release would: what the row reads is the refusal, not the release.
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
		publish(t, admin, fmt.Sprintf("notifications.github.sjawhar.legion.pr.%d", number), pullRequestOpenedEnvelope(t, number))
	}
	publish(t, admin, legionWakeSubject, envelopeJSON(t, "wake-1", "envoy",
		fmt.Sprintf(`{"kind":"listener_ready","at":%d}`, clock.Now().UnixMilli())))
	notice := keptNoticeNamed(t, "expired")
	publishKeptNotice(t, admin, keptNoticeOn(t, notice, spec.Project), notice.NatsMsgID, []byte(notice.Body))
	awaitWaiting(t, stream, dispatchConsumerName(spec.Project), 1)
	awaitWaiting(t, stream, githubConsumerName(spec.Project), 3)
	awaitWaiting(t, stream, WakeConsumerName(spec.Project), 1)
	awaitWaiting(t, stream, keptConsumerName(spec.Project), 1)
	clock.Advance(consumerStallAfter + time.Second)

	started := clock.Now()
	// All four consumers are inside their reads of the oldest message at once when all eight bounds
	// are armed together: a Lag that read them one after another would never hold four reads.
	oldest, whole := started.Add(consumerOldestBound), started.Add(consumerLagBound)
	lags := answerOnceArmed(t, clock, "Lag",
		fmt.Sprintf("every consumer's read armed at once at the oldest message's %s bound inside the consumer's %s", consumerOldestBound, consumerLagBound),
		[]time.Time{oldest, oldest, oldest, oldest, whole, whole, whole, whole},
		func() []ConsumerLag { return consumers.Lag(ctx) })
	refused := "read the oldest waiting message: " + context.DeadlineExceeded.Error()
	want := []ConsumerLag{
		{Name: dispatchConsumerName(spec.Project), Waiting: 1, Stalled: true, Unavailable: refused},
		{Name: githubConsumerName(spec.Project), Waiting: 3, Stalled: true, Unavailable: refused},
		{Name: WakeConsumerName(spec.Project), Waiting: 1, Stalled: true, Unavailable: refused},
		{Name: keptConsumerName(spec.Project), Waiting: 1, Stalled: true, Unavailable: refused},
	}
	if !slices.Equal(lags, want) {
		t.Fatalf("Lag with the stored-message get refused =\n%+v\nwant\n%+v", lags, want)
	}
}

// jetStreamAs is a JetStream client of the server at uri, connected as the nkey user seed is the
// seed of and named for who it is on that server, closed when t ends.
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

// answerOnceArmed runs call on a goroutine of its own, waits until the deadlines pending on clock
// are want, earliest first as Armed reads them, moves clock to the earliest of them, and returns
// call's answer; name names the call and armed says what want is, in each failure. An answer that
// comes before want is armed fails t at once with that answer: a call that answers without arming
// its bounds on clock would otherwise hold the wait until testwait.Until gives up, and the failure
// would name the arm rather than what the call answered.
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

// lagStandIn is the test's NATS server whose notification stream refuses or never answers what a
// test says: every CONSUMER.INFO fails with info when it is set, and every STREAM.MSG.GET is
// getMsg's answer when it is set; with slowFirstNone set, the first STREAM.MSG.GET the server
// answers with no message waits for its context's end instead, and answers that end, as a read
// that does not answer does, and every later one is the server's answer; with uncounted set, every
// consumer's info counts nothing pending and nothing awaiting an ack, as nats-server's does
// between storing a message and counting it (DispatchPosition); everything else is the real
// server's. The test sets them only while no consumer runs, so nothing reads them concurrently.
type lagStandIn struct {
	jetstream.JetStream
	info          error
	getMsg        func(context.Context) (*jetstream.RawStreamMsg, error)
	slowFirstNone bool
	// slowed is set by the read slowFirstNone holds up, so it holds up that one alone.
	slowed    atomic.Bool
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
	if s.standIn.info != nil {
		return nil, s.standIn.info
	}
	consumer, err := s.Stream.Consumer(ctx, name)
	if err != nil || !s.standIn.uncounted {
		return consumer, err
	}
	return uncountedConsumer{Consumer: consumer}, nil
}

// uncountedConsumer is a consumer handle whose info counts nothing pending and nothing awaiting an
// ack, whatever the server counted (lagStandIn's uncounted).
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
	message, err := s.Stream.GetMsg(ctx, seq, opts...)
	if s.standIn.slowFirstNone && errors.Is(err, jetstream.ErrMsgNotFound) && s.standIn.slowed.CompareAndSwap(false, true) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return message, err
}

// publishStored publishes data on subject and is the time the stream stored it at.
func publishStored(t *testing.T, js jetstream.JetStream, stream jetstream.Stream, subject string, data []byte) time.Time {
	t.Helper()
	ctx := testwait.Context(t)
	ack, err := js.Publish(ctx, subject, data)
	if err != nil {
		t.Fatalf("publish %s: %v", subject, err)
	}
	message, err := stream.GetMsg(ctx, ack.Sequence)
	if err != nil {
		t.Fatalf("read message %d back: %v", ack.Sequence, err)
	}
	return message.Time
}

// awaitWaiting waits until the server counts n messages waiting for the consumer named name, read
// as Lag reads it: NumPending and NumAckPending of the consumer's CONSUMER.INFO. A publish's ack
// says the stream stored the message, and the server counts it for each consumer only afterwards,
// in a goroutine of its own (drain_test.go's wait for its backlog says how), so a Lag read the
// moment the publish returns can find nothing waiting yet: merge-group run 44087318326 and run
// 45387283087 read the wake consumer Waiting 0. The wait, and each read in it, is bounded by the
// row's hang guard alone (testwait.Remaining). Its failure names the last count read.
// testwait.Holds asks once more after the guard, when requests has already ended, so a read the
// guard's end cuts off ends the wait, not the test. A count past n is a message from outside the
// row, and fails at once, and so does a read that fails before the guard.
// internal/daemon's nats_permissions_test.go holds a copy of it, which that package's tests need
// and cannot import: keep the two in step.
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

// ConsumerWaiting is consumer's waiting messages, counted as Lag counts them (ConsumerLag's
// Waiting: JetStream's NumPending plus NumAckPending), from one CONSUMER.INFO that requests
// bounds; the row bounds it by its own deadline. Lag's own read bounds that request by
// consumerLagBound, two seconds, and its oldest-message read by consumerOldestBound, one second.
// Those bounds stay in the daemon: they keep its state route from waiting on a NATS server that
// does not answer, which is that route's contract and not a row's subject; read through them, a
// NATS server the machine held 2.1 s failed the drain row. It is the one count of this package's
// tests: awaitWaiting's, and the drain row's (drain_test.go, of package intake_test, which is why
// it is exported).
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
