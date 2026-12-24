package bus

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

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const natsGosDefaultTimeout = 5 * time.Second

func TestWithJetStreamDefaultTimeoutSetsTheDefaultOfEachHandlesJetStream(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	for _, row := range []struct {
		name    string
		unowned bool
	}{
		{name: "without the option"},
		{name: "on a connection no client owns", unowned: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var (
				conn *nats.Conn
				js   nats.JetStreamContext
				wait func() time.Duration
			)
			if row.unowned {
				wait = func() time.Duration { return RequestTimeout }
				conn = testnats.Connect(t, uri)
				t.Cleanup(conn.Close)
				var err error
				if js, err = conn.JetStream(testnats.MaxWait(t)); err != nil {
					t.Fatalf("open the legacy jetstream context: %v", err)
				}
			} else {
				client, err := Connect([]string{uri}, answered(t, WithName(t.Name()))...)
				if err != nil {
					t.Fatalf("connect: %v", err)
				}
				t.Cleanup(func() { closeClient(t, client) })
				conn, js = client.Connection(), client.JS()
				wait = client.jetStreamWait
			}
			bucket := "jetstream_default_" + strings.NewReplacer(" ", "_").Replace(row.name)
			// answered's request wait ends at the give-up, so the handle takes what is left as it opens.
			before := wait()
			kv, err := EnsureKeyValue(testwait.Context(t), conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
			after := wait()
			if err != nil {
				t.Fatalf("open the bucket: %v", err)
			}
			if before == natsGosDefaultTimeout {
				t.Fatalf("control: the row's expected bound is nats.go's own %s, which the bus no longer leaves on a handle", natsGosDefaultTimeout)
			}
			if got := kv.Streams().Options().DefaultTimeout; got > before || got < after {
				t.Fatalf("the handle's jetstream default timeout = %s, want the client's request wait as the handle opened: %s read before the open, %s after it", got, before, after)
			}
		})
	}
}

func TestWithReconnectWaitSetsEachConnectionsReconnectWait(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	for _, row := range []struct {
		name    string
		options []DialOption
		want    time.Duration
	}{
		{name: "without the option", want: time.Second},
		{name: "with 0", options: []DialOption{WithReconnectWait(0)}, want: time.Second},
		{name: "with 50ms", options: []DialOption{WithReconnectWait(50 * time.Millisecond)}, want: 50 * time.Millisecond},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			options := answered(t, WithName(t.Name()))
			for _, option := range row.options {
				options = append(options, option)
			}
			client, err := Connect([]string{uri}, options...)
			if err != nil {
				t.Fatalf("connect: %v", err)
			}
			t.Cleanup(func() { closeClient(t, client) })
			first := client.Connection()
			if got := first.Opts.ReconnectWait; got != row.want {
				t.Fatalf("the client's first connection waits %s between reconnect attempts, want %s", got, row.want)
			}
			first.Close()
			replacement := testwait.Until(t, "the client to dial a connection in place of the one the row closed", func() (*nats.Conn, bool) {
				conn := client.Connection()
				return conn, conn != first && conn != nil && conn.IsConnected()
			})
			if got := replacement.Opts.ReconnectWait; got != row.want {
				t.Fatalf("the client's replacement connection waits %s between reconnect attempts, want %s", got, row.want)
			}
			dialled, err := Dial(t.Name(), []string{uri}, lookupOf(nil), append([]DialOption{startDeadline(t)}, row.options...)...)
			if err != nil {
				t.Fatalf("dial: %v", err)
			}
			t.Cleanup(dialled.Close)
			if got := dialled.Opts.ReconnectWait; got != row.want {
				t.Fatalf("Dial's connection waits %s between reconnect attempts, want %s", got, row.want)
			}
		})
	}
}

func TestWithRequestWaitSetsTheWaitOfAClientsJetStreamRequests(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	for _, row := range []struct {
		name                                  string
		options                               []ConnectOption
		jetStream, confirmed, streamRead, set time.Duration
	}{
		{name: "without the option", jetStream: 10 * time.Second, confirmed: 10 * time.Second, streamRead: 5 * time.Second},
		{name: "with 0", options: []ConnectOption{WithRequestWait(0)}, jetStream: 10 * time.Second, confirmed: 10 * time.Second, streamRead: 5 * time.Second},
		{name: "with 50ms", options: []ConnectOption{WithRequestWait(50 * time.Millisecond)}, jetStream: 50 * time.Millisecond, confirmed: 50 * time.Millisecond, streamRead: 50 * time.Millisecond, set: 50 * time.Millisecond},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			client, err := Connect([]string{uri}, append([]ConnectOption{startDeadline(t), WithName(t.Name())}, row.options...)...)
			if err != nil {
				t.Fatalf("connect: %v", err)
			}
			t.Cleanup(func() { closeClient(t, client) })
			if got := client.jetStreamWait(); got != row.jetStream {
				t.Fatalf("the client's JetStream requests wait %s for an answer, want %s", got, row.jetStream)
			}
			if got := client.confirmedWait(); got != row.confirmed {
				t.Fatalf("the client's requests with no deadline of their own wait %s for an answer, want %s", got, row.confirmed)
			}
			if got := client.streamReadWait(); got != row.streamRead {
				t.Fatalf("the client's shared stream reads wait %s for an answer, want %s", got, row.streamRead)
			}
			if got := client.RequestWait(); got != row.set {
				t.Fatalf("the client's RequestWait is %s, want %s", got, row.set)
			}
		})
	}
	for _, waits := range []struct {
		name   string
		client *Client
	}{{"a zero-value client", &Client{}}, {"a connection no client owns", clientOwning(nil)}} {
		if got := waits.client.jetStreamWait(); got != 10*time.Second {
			t.Fatalf("%s's JetStream requests wait %s for an answer, want 10s", waits.name, got)
		}
		if got := waits.client.confirmedWait(); got != 10*time.Second {
			t.Fatalf("%s's requests with no deadline of their own wait %s for an answer, want 10s", waits.name, got)
		}
		if got := waits.client.streamReadWait(); got != 5*time.Second {
			t.Fatalf("%s's shared stream reads wait %s for an answer, want 5s", waits.name, got)
		}
	}
	if got := (&Client{}).RequestWait(); got != 0 {
		t.Fatalf("a zero-value client's RequestWait is %s, want 0", got)
	}
	if got := (*Client)(nil).RequestWait(); got != 0 {
		t.Fatalf("a nil client's RequestWait is %s, want 0", got)
	}
}

func TestAStartsReadLimitRunsOnItsClientsClock(t *testing.T) {
	t.Parallel()
	start := time.Now()
	fake := clocktest.New(start)
	js := newStuckJetStream(t)
	cfg := parseConnectOptions[ConnectOption](nil).streamConfig()
	client := &Client{clock: fake, logger: captureLogs().logger, streamConfig: &cfg}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	ensured := make(chan error, 1)
	go func() { ensured <- client.ensureStream(ctx, js, heldNoConsumer, true, atStart) }()

	testwait.Receive(t, "the ensure's first read of the stream", js.sent)
	first := start.Add(firstReadLimit)
	standJustBefore(t, fake, first, "the first read's limit")
	requireNothingYet(t, js.sent, "a second read of the stream")
	fake.Set(first)
	testwait.Receive(t, "the ensure's second read of the stream, once the first read's limit passed", js.sent)
	fake.AwaitArmedAt(t, "the second read's limit, twice the first's", first.Add(2*firstReadLimit))
	cancel()
	if err := testwait.Receive(t, "the ensure to end once the row cancelled it", ensured); err == nil {
		t.Fatal("an ensure whose every read went unanswered succeeded")
	}
}

func TestAStartsHangGuardRunsOnItsClientsClock(t *testing.T) {
	t.Parallel()
	const stepGuard = 50 * time.Second
	for _, row := range []struct {
		name  string
		guard time.Duration
		step  func(t *testing.T, fake *clocktest.Fake, js *stuckJetStream) *running[struct{}]
	}{
		{name: "the stream's ensure", guard: startHangGuard, step: func(t *testing.T, fake *clocktest.Fake, js *stuckJetStream) *running[struct{}] {
			cfg := parseConnectOptions[ConnectOption](nil).streamConfig()
			client := &Client{clock: fake, logger: captureLogs().logger, streamConfig: &cfg}
			return runCall(func() (struct{}, error) {
				return struct{}{}, client.ensureStream(t.Context(), js, heldNoConsumer, true, atStart)
			})
		}},
		{name: "EnsureKeyValue", guard: startHangGuard, step: func(t *testing.T, fake *clocktest.Fake, js *stuckJetStream) *running[struct{}] {
			client := sharedServerClient(t, WithClock(fake), WithLogger(captureLogs().logger), WithStartHangGuard(startHangGuard))
			return runCall(func() (struct{}, error) {
				_, err := EnsureKeyValue(t.Context(), client.Connection(), js, &nats.KeyValueConfig{Bucket: "clocked"})
				return struct{}{}, err
			})
		}},
		{name: "SetKeyValueMaxAge", guard: startHangGuard, step: func(t *testing.T, fake *clocktest.Fake, js *stuckJetStream) *running[struct{}] {
			client := sharedServerClient(t, WithClock(fake), WithLogger(captureLogs().logger), WithStartHangGuard(startHangGuard))
			return runCall(func() (struct{}, error) {
				_, err := SetKeyValueMaxAge(t.Context(), client.Connection(), js, "clocked", time.Hour)
				return struct{}{}, err
			})
		}},
		{name: "a keeper pass's step", guard: stepGuard, step: func(t *testing.T, fake *clocktest.Fake, js *stuckJetStream) *running[struct{}] {
			logs := captureLogs()
			client, err := ConnectOwningStream([]string{testnats.URL(t)}, answered(t, WithName(t.Name()), WithClock(fake), WithKeepClock(clocktest.New(fake.Now())), withKeeperStepGuard(stepGuard), WithLogger(logs.logger))...)
			if err != nil {
				t.Fatalf("connect owning the stream: %v", err)
			}
			t.Cleanup(func() { closeClient(t, client) })
			client.mu.Lock()
			client.js = js
			client.mu.Unlock()
			cfg := parseConnectOptions[ConnectOption](nil).streamConfig()
			return runCall(func() (struct{}, error) {
				client.keepPass(&cfg, nil)
				records := logs.recordsWithMsg(t, "envoy nats keeper could not restore the stream")
				if len(records) != 1 {
					return struct{}{}, fmt.Errorf("the pass logged %d failures to restore the stream, want 1", len(records))
				}
				return struct{}{}, errors.New(fmt.Sprint(records[0]["error"]))
			})
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			start := time.Now()
			fake := clocktest.New(start)
			js := newStuckJetStream(t)
			ended := row.step(t, fake, js)
			testwait.Receive(t, "the step's first read", js.sent)
			endsOnlyAt(t, fake, start.Add(row.guard), "the step's hang guard", ended.done)
			_, err := ended.await(t, "the step that its hang guard ended")
			if !strings.Contains(fmt.Sprint(err), errHangGuard.Error()) {
				t.Fatalf("the step ended with %v, want its hang guard (%v)", err, errHangGuard)
			}
		})
	}
}

func TestABucketCallsRequestTimeoutRunsOnItsClientsClock(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		freezes bool
		call    func(t *testing.T, conn *nats.Conn, server *testnats.Server) func() error
	}{
		{name: "ReadStreamState", call: func(t *testing.T, conn *nats.Conn, _ *testnats.Server) func() error {
			kv := NewKeyValue(namedBucket{name: "clocked"}, nil, newStuckStreams(conn))
			return func() error {
				_, err := kv.ReadStreamState(context.Background())
				return err
			}
		}},
		{name: "the largest value's read", call: func(t *testing.T, conn *nats.Conn, _ *testnats.Server) func() error {
			streams := newStuckStreams(conn)
			kv := NewKeyValue(namedBucket{name: "clocked"}, nil, streams)
			formatted := make(chan error, 1)
			go func() {
				formatted <- kv.tooLarge("key", 1, &nats.APIError{ErrorCode: jsStreamMessageExceedsMaximum})
			}()
			readCtx := testwait.Receive(t, "the largest value's read to receive its request context", streams.started)
			if _, ok := readCtx.Deadline(); !ok {
				t.Fatal("the largest value's read received no deadline")
			}
			return func() error {
				err := testwait.Receive(t, "the largest value's diagnostic to return", formatted)
				if !errors.Is(err, ErrTooLarge) {
					return fmt.Errorf("the refusal is not ErrTooLarge: %w", err)
				}
				return readCtx.Err()
			}
		}},
		{name: "GetFromLeader", freezes: true, call: func(t *testing.T, conn *nats.Conn, server *testnats.Server) func() error {
			streams, err := jetstream.New(conn)
			if err != nil {
				t.Fatalf("open the jetstream context: %v", err)
			}
			kv := NewKeyValue(namedBucket{name: "clocked"}, nil, streams)
			t.Cleanup(server.FreezeReplies(t))
			return func() error {
				_, err := kv.GetFromLeader(context.Background(), "key")
				return err
			}
		}},
		{name: "StoredKeys", freezes: true, call: func(t *testing.T, conn *nats.Conn, server *testnats.Server) func() error {
			streams, err := jetstream.New(conn)
			if err != nil {
				t.Fatalf("open the jetstream context: %v", err)
			}
			kv := NewKeyValue(namedBucket{name: "clocked"}, nil, streams)
			t.Cleanup(server.FreezeReplies(t))
			return func() error {
				_, err := kv.StoredKeys(context.Background(), ">", 0)
				return err
			}
		}},
		{name: "HeldEntries", freezes: true, call: func(t *testing.T, conn *nats.Conn, server *testnats.Server) func() error {
			kv := NewKeyValue(namedBucket{name: "clocked"}, nil, answeredStateStreams{conn: conn})
			t.Cleanup(server.FreezeReplies(t))
			return func() error {
				_, _, err := kv.HeldEntries(context.Background(), ">")
				return err
			}
		}},
		{name: "WrapKeyValue", freezes: true, call: func(t *testing.T, conn *nats.Conn, server *testnats.Server) func() error {
			t.Cleanup(server.FreezeReplies(t))
			return func() error {
				_, err := WrapKeyValue(conn, namedBucket{name: "clocked"})
				return err
			}
		}},
	} {
		for _, bound := range []struct {
			name    string
			options []ConnectOption
			ends    time.Duration
		}{
			{name: "RequestTimeout", ends: RequestTimeout},
			{name: "WithBucketReadTimeout(0)", options: []ConnectOption{WithBucketReadTimeout(0)}, ends: RequestTimeout},
			{name: "WithBucketReadTimeout(1m)", options: []ConnectOption{WithBucketReadTimeout(time.Minute)}, ends: time.Minute},
		} {
			t.Run(row.name+" on "+bound.name, func(t *testing.T) {
				t.Parallel()
				start := time.Now()
				fake := clocktest.New(start)
				var (
					client *Client
					server *testnats.Server
				)
				options := append([]ConnectOption{WithClock(fake)}, bound.options...)
				if row.freezes {
					client, server = ownServerClient(t, options...)
				} else {
					client = sharedServerClient(t, options...)
				}
				lifeOf(client.Connection())
				fake.AwaitArmedAt(t, "the connection's life check", start.Add(lifeCheckEvery))
				now := start.Add(time.Second)
				fake.Set(now)
				call := row.call(t, client.Connection(), server)
				ended := runCall(func() (struct{}, error) { return struct{}{}, call() })
				endsOnlyAt(t, fake, now.Add(bound.ends), "the call's "+bound.name, ended.done)
				_, err := ended.await(t, "the call that its "+bound.name+" ended")
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("the call ended with %v, want its deadline passed", err)
				}
			})
		}
	}
}

func TestAPublishsBoundRunsOnItsClientsClock(t *testing.T) {
	t.Parallel()
	item := contracts.Envelope{EventID: "evt-clock-options", Topic: "notifications.role.clock-options"}
	for _, row := range []struct {
		name    string
		bounds  int
		publish func(client *Client) error
	}{
		{name: "PublishCoreContext", bounds: 1, publish: func(client *Client) error {
			return client.PublishCoreContext(context.Background(), item.Topic, item)
		}},
		{name: "PublishReportingDuplicate", bounds: 2, publish: func(client *Client) error {
			_, err := client.PublishReportingDuplicate(item)
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			start := time.Now()
			fake := clocktest.New(start)
			client, server := ownServerClient(t, WithClock(fake))
			if !client.UsesCoreTransport(item.Topic) {
				t.Fatalf("control: %s does not travel over core NATS", item.Topic)
			}
			cutUntilDisconnected(t, client, server)
			ended := runCall(func() (struct{}, error) { return struct{}{}, row.publish(client) })
			end := start.Add(publishBound)
			fake.AwaitArmedCountAt(t, "the publish's bound", end, row.bounds)
			endsOnlyAt(t, fake, end, "the publish's bound", ended.done)
			_, err := ended.await(t, "the publish that its bound ended")
			if !errors.Is(err, ErrReconnecting) || !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("the publish ended with %v, want ErrReconnecting with its deadline passed", err)
			}
		})
	}
}

func TestARecoverysBackOffRunsOnItsClientsClock(t *testing.T) {
	t.Parallel()
	start := time.Now()
	fake := clocktest.New(start)
	client := sharedServerClient(t, WithClock(fake), WithLogger(captureLogs().logger))
	runs := make(chan int32, 4)
	var count atomic.Int32
	client.AddReconnectHook(func(context.Context, *nats.Conn) error {
		n := count.Add(1)
		runs <- n
		if n == 1 {
			return errors.New("the row's first run of the hooks fails")
		}
		return nil
	})
	markHooksDue(client)
	recovered := make(chan struct{})
	go func() {
		client.recover()
		close(recovered)
	}()
	testwait.Receive(t, "the recovery's first run of the hooks", runs)
	end := start.Add(recoveryFirstBackoff)
	standJustBefore(t, fake, end, "the recovery's first back-off")
	requireNothingYet(t, runs, "a second run of the hooks")
	fake.Set(end)
	testwait.Receive(t, "the recovery's second run of the hooks, once its back-off ended", runs)
	testwait.Receive(t, "the recovery to end once its second attempt succeeded", recovered)
}

func TestASendsRecheckOfAReconnectingConnectionRunsOnItsClientsClock(t *testing.T) {
	t.Parallel()
	start := time.Now()
	fake := clocktest.New(start)
	passes := make(chan struct{}, 8)
	client, server := ownServerClient(t, WithClock(fake), WithReconnectWaitTick(func() { passes <- struct{}{} }))
	cutUntilDisconnected(t, client, server)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	waited := runCall(func() (struct{}, error) { return struct{}{}, client.ensureConnWithContext(ctx) })
	testwait.Receive(t, "the send's first pass of its wait for the reconnect", passes)
	end := start.Add(reconnectRecheck)
	standJustBefore(t, fake, end, "the wait's recheck")
	requireNothingYet(t, passes, "a second pass of the wait")
	fake.Set(end)
	testwait.Receive(t, "the wait's second pass, once its recheck ended", passes)
	cancel()
	if _, err := waited.await(t, "the wait to end once the row cancelled it"); !errors.Is(err, ErrReconnecting) {
		t.Fatalf("the wait ended with %v, want ErrReconnecting", err)
	}
}

func TestABucketCallsRecheckOfAReconnectingConnectionRunsOnItsClientsClock(t *testing.T) {
	t.Parallel()
	start := time.Now()
	fake := clocktest.New(start)
	client, server := ownServerClient(t, WithClock(fake))
	cutUntilDisconnected(t, client, server)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	called := runCall(func() (struct{}, error) {
		_, _, err := Bounded(ctx, client.Connection(), func() (struct{}, error) { return struct{}{}, nil })
		return struct{}{}, err
	})
	first := start.Add(reconnectRecheck)
	next := first.Add(reconnectRecheck)
	standJustBefore(t, fake, first, "the call's recheck")
	if armed := fake.Armed(); slices.ContainsFunc(armed, next.Equal) {
		t.Fatalf("the call armed its next recheck before the first one ended (armed: %v)", armed)
	}
	requireNothingYet(t, called.done, "the call")
	fake.Set(first)
	fake.AwaitArmedAt(t, "the call's next recheck, once its first one ended", next)
	cancel()
	if _, err := called.await(t, "the call to end once the row cancelled it"); !errors.Is(err, ErrReconnecting) {
		t.Fatalf("the call ended with %v, want ErrReconnecting", err)
	}
}

func TestAConnectionsLifeCheckRunsOnItsClientsClock(t *testing.T) {
	t.Parallel()
	start := time.Now()
	fake := clocktest.New(start)
	t.Cleanup(func() { fake.Advance(2 * lifeCheckEvery) })
	client := sharedServerClient(t, WithClock(fake))
	life := lifeOf(client.Connection())
	checked := make(chan struct{}, 4)
	hook := func() { checked <- struct{}{} }
	life.checkRead.Store(&hook)
	end := start.Add(lifeCheckEvery)
	standJustBefore(t, fake, end, "the life check's first period")
	requireNothingYet(t, checked, "a check of the connection's life")
	fake.Set(end)
	testwait.Receive(t, "the life check once its first period ended", checked)
	fake.AwaitArmedAt(t, "the life check's next period, armed once its check returned", end.Add(lifeCheckEvery))
}

func TestAShortRequestWaitGivesUpAnUnansweredRequestWithNatsGosTimeout(t *testing.T) {
	t.Parallel()
	client, server := ownServerClient(t, WithRequestWait(50*time.Millisecond))
	t.Cleanup(server.FreezeReplies(t))
	answered := runCall(func() (struct{}, error) {
		_, err := client.JS().StreamInfo(Stream)
		return struct{}{}, err
	})
	_, err := answered.await(t, "the client's unanswered read of the stream to give up")
	if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrReconnecting) {
		t.Fatalf("the unanswered read ended with %v, want nats.go's timeout of its MaxWait", err)
	}
}

func ownServerClient(t *testing.T, options ...ConnectOption) (*Client, *testnats.Server) {
	t.Helper()
	server, uri := testnats.Start(t)
	return serverClient(t, uri, options...), server
}

func sharedServerClient(t *testing.T, options ...ConnectOption) *Client {
	t.Helper()
	return serverClient(t, testnats.URL(t), options...)
}

func serverClient(t *testing.T, uri string, options ...ConnectOption) *Client {
	t.Helper()
	client, err := Connect([]string{uri}, answered(t, append([]ConnectOption{WithName(t.Name())}, options...)...)...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { closeClient(t, client) })
	return client
}

func answered(t *testing.T, options ...ConnectOption) []ConnectOption {
	end, bounded := testwait.GiveUpAt(t)
	if !bounded {
		return options
	}
	giveUp := clock.DeadlineAt(end, bounded)
	return append([]ConnectOption{WithStartHangGuardUntil(giveUp), WithRequestWaitUntil(giveUp), WithStartDeadline(giveUp)}, options...)
}

// answeredFailingDials is answered without its start deadline, for a start whose every dial the
// row expects to fail: such a start keeps its connectTries tries and ends after the last with that
// dial's error (connectTrying), where under the start deadline it would try until the give-up and
// end with context.DeadlineExceeded. A start whose dial the row needs connected, one that fails at
// a later step among them, takes answered.
func answeredFailingDials(t *testing.T, options ...ConnectOption) []ConnectOption {
	end, bounded := testwait.GiveUpAt(t)
	if !bounded {
		return options
	}
	giveUp := clock.DeadlineAt(end, bounded)
	return append([]ConnectOption{WithStartHangGuardUntil(giveUp), WithRequestWaitUntil(giveUp)}, options...)
}

// startDeadline is WithStartDeadline at the test's give-up (testwait.GiveUpAt), the start deadline
// answered puts first, for a start the row needs connected whose other options it leaves alone: a
// Dial, which takes no ConnectOption, and a client whose requests keep the bus's own waits. Under
// -timeout 0, where answered puts none first, it names no end, and the start tries until it
// connects.
func startDeadline(t testing.TB) DialOption {
	return WithStartDeadline(clock.DeadlineAt(testwait.GiveUpAt(t)))
}

// answeredOnTheWallClock is answered with the bound the bus arms itself, on the client's clock, for
// each bucket read on the client's connection whose caller holds no deadline of its own ending at
// the test's give-up too (WithBucketReadTimeoutUntil), put first, as
// bustest.AnsweredOnTheWallClock gives it outside the package: a client that keeps the real clock
// would otherwise end such a read at RequestTimeout's ten seconds, a margin a loaded runner can
// pass. Under -timeout 0 it is answered's.
func answeredOnTheWallClock(t *testing.T, options ...ConnectOption) []ConnectOption {
	end, bounded := testwait.GiveUpAt(t)
	if !bounded {
		return answered(t, options...)
	}
	return answered(t, append([]ConnectOption{WithBucketReadTimeoutUntil(clock.DeadlineAt(end, bounded))}, options...)...)
}

// acknowledgementsUntilTheGiveUp is the client's acknowledgement clock
// (WithPublishAcknowledgementClock) a fake that nothing moves before the test's give-up
// (movedAtTheGiveUp), for a client whose stored publishes the row needs acknowledged: each stored
// publish's bound (publishBound) and each wait for a stream acknowledgement in a publish window run
// on that clock, and their spans on the wall clock, publishBound's five seconds among them, are
// margins a loaded runner can pass, which would end a publish acknowledged after them as one
// nobody answered. A publish left unanswered ends at the give-up, where the row fails naming the
// move. Under -timeout 0 nothing moves the fake.
func acknowledgementsUntilTheGiveUp(t testing.TB) ConnectOption {
	return WithPublishAcknowledgementClock(movedAtTheGiveUp(t, clocktest.New(time.Now())))
}

func movedAtTheGiveUp(t testing.TB, fake *clocktest.Fake) *clocktest.Fake {
	end, bounded := testwait.GiveUpAt(t)
	if !bounded {
		return fake
	}
	var mu sync.Mutex
	done := false
	move := time.AfterFunc(time.Until(end), func() {
		mu.Lock()
		defer mu.Unlock()
		if done {
			return
		}
		armed := fake.Armed()
		past := "none is armed on it now, so it moves nothing"
		if len(armed) > 0 {
			past = fmt.Sprintf("the deadlines armed on it now: %v", armed)
		}
		t.Errorf("the test's give-up passed with the client's clock still held: movedAtTheGiveUp moves that clock past every bound armed on it, so a call that waits on one, such as a start's hang guard, ends with that bound's error and not at the test binary's -timeout, and nothing the move makes happen is an answer this test waited for; %s", past)
		if len(armed) == 0 {
			return
		}
		target := armed[len(armed)-1]
		fake.StartMove("the move of the client's clock at the test's give-up", target)
	})
	t.Cleanup(func() {
		move.Stop()
		mu.Lock()
		defer mu.Unlock()
		done = true
	})
	return fake
}

func cutUntilDisconnected(t *testing.T, client *Client, server *testnats.Server) {
	t.Helper()
	disconnected := make(chan struct{}, 1)
	client.AddDisconnectHook(func() {
		select {
		case disconnected <- struct{}{}:
		default:
		}
	})
	server.Stop(t)
	testwait.Receive(t, "the client's disconnect hook once its server stopped", disconnected)
}

func standJustBefore(t *testing.T, fake *clocktest.Fake, end time.Time, what string) {
	t.Helper()
	fake.AwaitArmedAt(t, what, end)
	fake.Set(end.Add(-time.Nanosecond))
	requireArmed(t, fake, end, what)
}

func requireArmed(t *testing.T, fake *clocktest.Fake, end time.Time, what string) {
	t.Helper()
	if armed := fake.Armed(); !slices.ContainsFunc(armed, end.Equal) {
		t.Fatalf("%s: nothing due at %s is pending on the fake at %s (armed: %v)", what, end, fake.Now(), armed)
	}
}

func requireNothingYet[T any](t *testing.T, ch <-chan T, what string) {
	t.Helper()
	select {
	case got := <-ch:
		t.Fatalf("%s came before the fake reached the deadline that lets it: %v", what, got)
	default:
	}
}

func endsOnlyAt[T any](t *testing.T, fake *clocktest.Fake, end time.Time, what string, ended <-chan T) T {
	t.Helper()
	standJustBefore(t, fake, end, what)
	requireNothingYet(t, ended, "the end of "+what)
	fake.Set(end)
	return testwait.Receive(t, what+" to end once the fake reached it", ended)
}

type stuckJetStream struct {
	nats.JetStreamContext
	sent     chan string
	released chan struct{}
}

func newStuckJetStream(t *testing.T) *stuckJetStream {
	js := &stuckJetStream{sent: make(chan string, 64), released: make(chan struct{})}
	t.Cleanup(func() { close(js.released) })
	return js
}

func (js *stuckJetStream) stuck(call string) {
	select {
	case js.sent <- call:
	default:
	}
	<-js.released
}

func (js *stuckJetStream) StreamInfo(stream string, _ ...nats.JSOpt) (*nats.StreamInfo, error) {
	js.stuck("STREAM.INFO " + stream)
	return nil, errors.New("the row ended")
}

func (js *stuckJetStream) KeyValue(bucket string) (nats.KeyValue, error) {
	js.stuck("KV " + bucket)
	return nil, errors.New("the row ended")
}

type stuckStreams struct {
	jetstream.JetStream
	conn    *nats.Conn
	started chan context.Context
}

func newStuckStreams(conn *nats.Conn) *stuckStreams {
	return &stuckStreams{conn: conn, started: make(chan context.Context, 1)}
}

func (s *stuckStreams) Conn() *nats.Conn { return s.conn }

func (s *stuckStreams) Stream(ctx context.Context, _ string) (jetstream.Stream, error) {
	s.started <- ctx
	<-ctx.Done()
	return nil, ctx.Err()
}

type answeredStateStreams struct {
	jetstream.JetStream
	conn *nats.Conn
}

func (s answeredStateStreams) Conn() *nats.Conn { return s.conn }

func (s answeredStateStreams) Stream(_ context.Context, name string) (jetstream.Stream, error) {
	return cachedStateStream{name: name}, nil
}

type cachedStateStream struct {
	jetstream.Stream
	name string
}

func (s cachedStateStream) CachedInfo() *jetstream.StreamInfo {
	return &jetstream.StreamInfo{Config: jetstream.StreamConfig{Name: s.name}}
}

type namedBucket struct {
	nats.KeyValue
	name string
}

func (b namedBucket) Bucket() string { return b.name }

// readsUntilTheGiveUp is ctx with a run of reads (withReadLimit) whose read limits run on a fake
// that nothing moves before the test's give-up (movedAtTheGiveUp), for a row that holds a read's
// reply until the drop of the connection reaches the client. On the wall clock, once a read of the
// run is answered, each later read's limit is at most RequestTimeout's ten seconds
// (readLimit.answered), whatever first limit the row gave (firstReadLimitKey), so a held read
// would end there, before the drop it waits for. Under -timeout 0 nothing moves the fake.
func readsUntilTheGiveUp(t testing.TB, ctx context.Context) context.Context {
	return startReads(ctx, movedAtTheGiveUp(t, clocktest.New(time.Now())))
}
