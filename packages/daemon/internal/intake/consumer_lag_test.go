package intake

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testnatscallout"

	"github.com/sjawhar/legion/daemon/internal/natsauth"
	"github.com/sjawhar/legion/daemon/internal/testnkeys"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A consumer the daemon is not running counts every message published to it as waiting; it is
// stalled once 60 seconds pass with messages waiting and none handled since it opened, and not once
// it acknowledges one, until 60 more seconds pass with none handled — a message it keeps naking is
// not progress. The oldest waiting message's age is read from the consumer's own info, the moment
// its ack floor last moved: unknown before the consumer has acknowledged anything, and the moment
// of the acknowledgement that moved it after. A poison message it terminates is handled.
func TestConsumerLagCountsWhatWaitsAndCallsAConsumerStalledWhenNoneIsHandledFor60Seconds(t *testing.T) {
	// Not parallel: its exact readings hold only while each consumer's info beats consumerLagBound, 2 s, a wall-clock bound the load of tests beside it can cross.
	ctx := context.Background()
	pool := migratedPool(t)
	createWrites(t, pool)
	js, stream := testJetStream(t)
	clock := &lagClock{now: time.Now()}
	spec := consumerSpec(&lockedBuffer{})
	spec.Now = clock.Now
	github, dispatch := githubConsumerName(spec.Project), dispatchConsumerName(spec.Project)
	consumers, err := OpenConsumers(ctx, js, pool, spec)
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	for number := 1; number <= 3; number++ {
		publish(t, js, fmt.Sprintf("notifications.github.sjawhar.legion.pr.%d", number), pullRequestOpenedEnvelope(t, number))
	}
	awaitWaiting(t, stream, github, 3)

	lags := consumers.Lag(ctx)
	if names := lagNames(lags); !slices.Equal(names, tableNames(spec.Project)) {
		t.Fatalf("Lag names %q, want the consumers of the table in table order, %q", names, tableNames(spec.Project))
	}
	for _, lag := range lags {
		if lag.Name == github {
			continue
		}
		if lag.Waiting != 0 || !lag.OldestAt.IsZero() || lag.Stalled || lag.Unavailable != "" {
			t.Errorf("%s = %+v, want nothing waiting and nothing unavailable", lag.Name, lag)
		}
	}
	got := lagNamed(t, lags, github)
	if got.Waiting != 3 || !got.OldestAt.IsZero() || got.Stalled || !got.LastHandledAt.IsZero() || got.Unavailable != "" {
		t.Fatalf("GitHub consumer before any is handled = %+v, want 3 waiting, the oldest's age unknown (the ack floor has never moved), not stalled, none handled", got)
	}

	clock.advance(consumerStallAfter - time.Second)
	if got := lagNamed(t, consumers.Lag(ctx), github); got.Stalled {
		t.Fatalf("GitHub consumer 59 seconds after it opened = %+v, want not stalled yet", got)
	}
	clock.advance(2 * time.Second)
	if got := lagNamed(t, consumers.Lag(ctx), github); !got.Stalled || got.Waiting != 3 {
		t.Fatalf("GitHub consumer 61 seconds after it opened with none handled = %+v, want 3 waiting and stalled", got)
	}

	// pr-2 fails every time it is applied, so it is naked again and again and keeps waiting.
	var naks atomic.Int32
	beforeRun := time.Now()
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
	afterAcks := time.Now()
	got = lagNamed(t, consumers.Lag(ctx), github)
	if got.Waiting != 1 || !got.LastHandledAt.Equal(handledAt) || got.Stalled || got.Unavailable != "" {
		t.Fatalf("GitHub consumer after two acknowledgements = %+v, want pr-2 waiting, last handled at %s, not stalled", got, handledAt)
	}
	if got.OldestAt.Before(beforeRun.Add(-time.Second)) || got.OldestAt.After(afterAcks.Add(time.Second)) || got.OldestAge != clock.Now().Sub(got.OldestAt) {
		t.Fatalf("GitHub consumer's oldest = %s (%s old), want the moment an acknowledgement moved its ack floor, between %s and %s, aged against the daemon's clock",
			got.OldestAt, got.OldestAge, beforeRun, afterAcks)
	}

	clock.advance(consumerStallAfter + time.Second)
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

// A CONSUMER.INFO that fails is named in each consumer's unavailable, and Lag still returns every
// consumer of the table, with waiting and stalled unknown.
func TestConsumerLagNamesWhatNATSDidNotAnswer(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	served, stream := testJetStream(t)
	standIn := &lagStandIn{JetStream: served}
	clock := &lagClock{now: time.Now()}
	spec := consumerSpec(&lockedBuffer{})
	spec.Now = clock.Now
	consumers, err := OpenConsumers(ctx, standIn, migratedPool(t), spec)
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	publish(t, served, "notifications.github.sjawhar.legion.pr.1", pullRequestOpenedEnvelope(t, 1))
	awaitWaiting(t, stream, githubConsumerName(spec.Project), 1)
	clock.advance(consumerStallAfter + time.Second)

	refused := errors.New("nats: permissions violation")
	standIn.info = refused
	lags := consumers.Lag(ctx)
	if names := lagNames(lags); !slices.Equal(names, tableNames(spec.Project)) {
		t.Fatalf("Lag names %q, want every consumer of the table, %q", names, tableNames(spec.Project))
	}
	for _, lag := range lags {
		if lag.Waiting != 0 || lag.Stalled || !lag.OldestAt.IsZero() || lag.Unavailable != "read the consumer's info: "+refused.Error() {
			t.Errorf("%s = %+v, want nothing known and the refusal named", lag.Name, lag)
		}
	}
}

// Every read OpenConsumers, Lag, the reconcile target and the position make goes through a
// consumer of the daemon's own, or a probe's create: under a static user of the hub holding the
// held grant (natsgrant.WithinProjects), which grants no call on the stream itself (no STREAM.*,
// no DIRECT.GET), the seven consumers of the table open in table order, and Lag answers every
// one's waiting count and stalled flag, nothing unavailable, the oldest waiting message's age
// unknown (zero) before the consumer's first acknowledgement and the moment its ack floor moved
// after it. The target and a reconcile's position answer too, and the server refuses the user
// nothing. The refusal is shown real on the same connection first: a stream info read is refused.
func TestConsumerLagReadsTheAckFloorAndNoStreamState(t *testing.T) {
	// Not parallel: its exact readings hold only while each consumer's info beats consumerLagBound, 2 s, a wall-clock bound the load of tests beside it can cross.
	ctx := context.Background()
	seed, public := testnkeys.User(t)
	grant := heldGrant(t)
	for _, entry := range grant.Publish {
		if strings.HasPrefix(entry, "$JS.API.STREAM.") || strings.HasPrefix(entry, "$JS.API.DIRECT.GET") {
			t.Fatalf("the held grant publishes %s, a call on the stream itself, so this test shows nothing about reads the daemon may not make", entry)
		}
	}
	rig := newHeldRig(t, testnatscallout.WithStaticUser(public, grant))
	conn, err := natsauth.Connect([]string{rig.hub.URL()}, seed, t.Name()+" static user",
		nats.CustomInboxPrefix(natsgrant.InboxPrefix(daemonGrantAccount)), natsauth.LogEvents(rig.spec.Logger))
	if err != nil {
		t.Fatalf("connect as the static user holding the held grant: %v", err)
	}
	t.Cleanup(conn.Close)
	daemon, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("open JetStream as the static user: %v", err)
	}
	refusedRead, cancel := context.WithTimeout(ctx, 2*time.Second)
	_, err = daemon.Stream(refusedRead, notificationStream)
	cancel()
	if err == nil {
		t.Fatal("the static user read the stream's info, so this test shows nothing about reads it may not make")
	}
	testwait.Eventually(t, "the server's refusal of the stream info read", func() bool {
		return strings.Contains(rig.refusals(), "$JS.API.STREAM.INFO."+notificationStream)
	})
	refusedBefore := rig.refusals()

	clock := &lagClock{now: time.Now()}
	spec := rig.spec
	spec.Now = clock.Now
	consumers, err := OpenConsumers(ctx, daemon, rig.pool, spec)
	if err != nil {
		t.Fatalf("OpenConsumers as a user refused every stream read: %v\n%s", err, rig.refusals())
	}
	dispatchSent := publish(t, rig.admin, "notifications.dispatch.issue.CAPTURE.CAPTURE-3.issue.updated", capturedIssueUpdatedEnvelope(t))
	for number := 1; number <= 3; number++ {
		publish(t, rig.admin, fmt.Sprintf("notifications.github.sjawhar.legion.pr.%d", number), pullRequestOpenedEnvelope(t, number))
	}
	publish(t, rig.admin, legionWakeSubject, envelopeJSON(t, "wake-1", "envoy",
		fmt.Sprintf(`{"kind":"listener_ready","at":%d}`, clock.Now().UnixMilli())))
	github := githubConsumerName(spec.Project)
	waiting := map[string]uint64{dispatchConsumerName(spec.Project): 1, github: 3, wakeConsumerName(spec.Project): 1}
	for name, n := range waiting {
		awaitWaiting(t, rig.stream, name, n)
	}
	clock.advance(consumerStallAfter + time.Second)

	var want []ConsumerLag
	for _, name := range tableNames(spec.Project) {
		lag := ConsumerLag{Name: name}
		if n, ok := waiting[name]; ok {
			lag.Waiting, lag.Stalled = n, true
		}
		want = append(want, lag)
	}
	if lags := consumers.Lag(ctx); !slices.Equal(lags, want) {
		t.Fatalf("Lag under a user refused every stream read =\n%+v\nwant\n%+v\n%s", lags, want, rig.refusals())
	}
	read, cancel := rowRead(t)()
	target, err := consumers.DispatchTarget(read)
	cancel()
	if err != nil || target != int64(dispatchSent.Sequence) {
		t.Fatalf("DispatchTarget under a user refused every stream read = %d, %v; want the Dispatch event's sequence %d\n%s", target, err, dispatchSent.Sequence, rig.refusals())
	}
	read, cancel = rowRead(t)()
	position, err := consumers.ReconcilePosition(read)
	cancel()
	if err != nil || position.Idle {
		t.Fatalf("ReconcilePosition with the Dispatch event waiting = %+v, %v; want a reading that is not idle\n%s", position, err, rig.refusals())
	}

	// pr-2 fails every time it is applied, so the GitHub consumer's floor stops below it.
	beforeRun := time.Now()
	stop := runConsumers(t, consumers, handlerFunc(func(ctx context.Context, tx pgx.Tx, fact Fact) (Result, error) {
		if opened, ok := fact.(PullRequestOpened); ok && opened.Number == 2 {
			return Result{}, errors.New("pr-2 cannot be applied")
		}
		return Result{}, nil
	}))
	defer stop()
	testwait.Eventually(t, "every event but pr-2 acknowledged", func() bool {
		for _, lag := range consumers.Lag(ctx) {
			if lag.Unavailable != "" || lag.Waiting != map[bool]uint64{true: 1}[lag.Name == github] {
				return false
			}
		}
		return true
	})
	afterAcks := time.Now()
	got := lagNamed(t, consumers.Lag(ctx), github)
	if got.Waiting != 1 || got.Unavailable != "" || got.OldestAt.Before(beforeRun.Add(-time.Second)) || got.OldestAt.After(afterAcks.Add(time.Second)) ||
		got.OldestAge != clock.Now().Sub(got.OldestAt) {
		t.Fatalf("GitHub consumer with pr-2 waiting = %+v, want the moment an acknowledgement moved its ack floor, between %s and %s, aged against the daemon's clock",
			got, beforeRun, afterAcks)
	}
	if refused := rig.refusals(); refused != refusedBefore {
		t.Fatalf("the server refused the static user a permission past the stream info read it was shown refused:\n%s", strings.TrimPrefix(refused, refusedBefore))
	}
}

// lagClock is a clock a test moves by hand (ConsumerSpec.Now).
type lagClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *lagClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *lagClock) advance(by time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(by)
}

// lagStandIn is the test's NATS server whose consumers' info reads fail with info when it is set,
// and, with uncounted set, count nothing pending and nothing awaiting an ack, as nats-server's do
// between storing a message and counting it (DispatchPosition); everything else is the real
// server's. The test sets them only while no consumer runs, so nothing reads them concurrently.
type lagStandIn struct {
	jetstream.JetStream
	info      error
	uncounted bool
}

func (s *lagStandIn) Consumer(ctx context.Context, stream, name string) (jetstream.Consumer, error) {
	if s.info != nil {
		return nil, s.info
	}
	consumer, err := s.JetStream.Consumer(ctx, stream, name)
	if err != nil || !s.uncounted {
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

// awaitWaiting waits until the server counts n messages waiting for the consumer named name, read
// as Lag reads it: NumPending and NumAckPending of the consumer's CONSUMER.INFO. A publish's ack
// says the stream stored the message, and the server counts it for each consumer only afterwards,
// in a goroutine of its own (drain_test.go's wait for its backlog says how), so a Lag read the
// moment the publish returns can find nothing waiting yet: merge-group run 44087318326 and run
// 45387283087 read the wake consumer Waiting 0. The wait, and each read in it, is bounded by the
// row's hang guard alone (testwait.Remaining), never by a span of its own; its failure names the
// last count read. A count past n is a message from outside the row, and fails at once, and so
// does a read that fails. internal/daemon's nats_permissions_test.go holds a copy of it, which
// that package's tests need and cannot import: keep the two in step.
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
// consumerLagBound, two seconds. That bound stays in the daemon: it keeps its state route from
// waiting on a NATS server that does not answer, which is that route's contract and not a row's
// subject; read through it, a NATS server the machine held 2.1 s failed the drain row. It is the
// one count of this package's tests: awaitWaiting's, and the drain row's (drain_test.go, of
// package intake_test, which is why it is exported).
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
