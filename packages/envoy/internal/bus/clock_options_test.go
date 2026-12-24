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

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// The rows of this file hold WithReconnectWait and WithRequestWait to the values each option sets,
// and the jetstream handles of a client built without WithJetStreamDefaultTimeout to its request
// wait. For each timer WithClock moves, a client given a clocktest.Fake arms that timer on the
// fake, and the wait the timer ends is still pending, read off the fake
// (requireArmed) and off what the wait would do next, while the fake stands just before the timer's
// deadline; it ends once the fake reaches it. Each wait for a fact is testwait's or the fake's
// (AwaitArmedAt), so a timer that is not on the fake fails its row naming the deadline the row
// waited to see armed. WithDialClock's one timer, the wait between a connect's tries, is held so in
// connect_trailing_wait_test.go.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// The rows of this file hold the per-client options a test sets on a client of this package
// (WithClock, WithDialClock, WithReconnectWait, WithRequestWait, withConnectedVersion) to what each
// option says: a client built without the option, or with its zero value, reads the bus's own
// clock, duration or read, and one built with it reads what it set. Then, for each timer WithClock
// moves, a client given a clocktest.Fake arms that timer on the fake, and the wait the timer ends is
// still pending, read off the fake (requireArmed) and off what the wait would do next, while the
// fake stands just before the timer's deadline; it ends once the fake reaches it. Each wait for a
// fact is testwait's or the fake's (AwaitArmedAt), so a timer that is not on the fake fails its row
// naming the deadline the row waited to see armed. WithDialClock's one timer, the wait between a
// connect's tries, is held so in connect_trailing_wait_test.go.
=======
// The rows of this file hold the per-client options a test sets on a client of this package
// (WithClock, WithDialClock, WithReconnectWait, WithRequestWait) to what each
// option says: a client built without the option, or with its zero value, reads the bus's own
// clock, duration or read, and one built with it reads what it set. Then, for each timer WithClock
// moves, a client given a clocktest.Fake arms that timer on the fake, and the wait the timer ends is
// still pending, read off the fake (requireArmed) and off what the wait would do next, while the
// fake stands just before the timer's deadline; it ends once the fake reaches it. Each wait for a
// fact is testwait's or the fake's (AwaitArmedAt), so a timer that is not on the fake fails its row
// naming the deadline the row waited to see armed. WithDialClock's one timer, the wait between a
// connect's tries, is held so in connect_trailing_wait_test.go.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551

// natsGosDefaultTimeout is nats.go's own default timeout of a jetstream handle opened with no
// option (jetstream.New's defaultAPITimeout, nats.go v1.55.0 jetstream.go:481), which nats.go
// does not export: the bound it would give a request on the handle whose context names no
// deadline, and which the bus replaces with the client's request wait (jetStreamOptions).
const natsGosDefaultTimeout = 5 * time.Second

// A client built without WithJetStreamDefaultTimeout, and a connection no client owns, give their
// handles the client's request wait instead of nats.go's own default. The row reads the timeout
// off the handle's jetstream context without waiting out the bound.
func TestWithJetStreamDefaultTimeoutSetsTheDefaultOfEachHandlesJetStream(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	for _, row := range []struct {
		name string
		// unowned opens the handle on a connection no client owns.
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
				want time.Duration
			)
			if row.unowned {
				want = RequestTimeout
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
				want = client.jetStreamWait()
			}
			bucket := "jetstream_default_" + strings.NewReplacer(" ", "_").Replace(row.name)
			kv, err := EnsureKeyValue(testwait.Context(t), conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
			if err != nil {
				t.Fatalf("open the bucket: %v", err)
			}
			if want == natsGosDefaultTimeout {
				t.Fatalf("control: the row's expected bound is nats.go's own %s, which the bus no longer leaves on a handle", natsGosDefaultTimeout)
			}
			if got := kv.Streams().Options().DefaultTimeout; got != want {
				t.Fatalf("the handle's jetstream default timeout = %s, want %s", got, want)
			}
		})
	}
}

// WithReconnectWait sets nats.go's ReconnectWait on every connection of a client: the first, and
// the one it dials in place of a closed one; and on Dial's connection. A client built without it, or
// with 0, keeps the bus's second. The row reads what nats.go holds on each connection.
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
			dialled, err := Dial(t.Name(), []string{uri}, lookupOf(nil), row.options...)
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

// WithRequestWait sets the wait of the JetStream requests nats.go runs for a client, in place of the
// bus's ten seconds at each such request, and waits of the bus's own code, in place of their
// constants. The row reads jetStreamWait, the wait the client's call sites (jetStreamOn,
// newStreamMessageReads, newestMarker) give to nats.MaxWait; no test reads the
// MaxWait nats.go holds, which nats.go keeps unexported. It reads confirmedWait, the bound of a
// requestConfirmed whose ctx has no deadline, and streamReadWait, the bound of the stream read
// SessionConsumers shares (sendStreamRead). A client built without the option, or with 0, answers
// the bus's ten seconds, ten seconds and five seconds, and so do a zero-value client and a
// connection no client owns. RequestWait, the read a caller outside the package makes, answers the
// option's own wait: 0 for each client that set none, a zero-value client and a nil one.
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
			client, err := Connect([]string{uri}, append([]ConnectOption{WithName(t.Name())}, row.options...)...)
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

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// A start's read of the stream that the server leaves unanswered is read again once its read limit
// passes on the client's clock: the stream's ensure, on a client given a fake, arms firstReadLimit
// on the fake for its first read, sends no second read while the fake stands just before that limit,
// and sends one once the fake reaches it, under a limit twice as long. The JetStream context answers
// no read.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// withConnectedVersion sets the read of the connected server's version a client's stream ensure and
// keeper decide by: a client built without it, or with nil, reads through
// natsversion.ConnectedVersion, and one built with a read of the row's own reads through that one.
func TestWithConnectedVersionSetsAClientsVersionRead(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	const own = "v0.0.0-the-rows-own"
	var reads atomic.Int32
	read := func(context.Context, *nats.Conn) (string, error) {
		reads.Add(1)
		return own, nil
	}
	isDefault := func(read func(context.Context, *nats.Conn) (string, error)) bool {
		return reflect.ValueOf(read).Pointer() == reflect.ValueOf(natsversion.ConnectedVersion).Pointer()
	}
	for _, row := range []struct {
		name    string
		options []ConnectOption
		own     bool
	}{
		{name: "without the option"},
		{name: "with nil", options: []ConnectOption{withConnectedVersion(nil)}},
		{name: "with a read of the row's own", options: []ConnectOption{withConnectedVersion(read)}, own: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			client, err := Connect([]string{uri}, append(answered(t, WithName(t.Name())), row.options...)...)
			if err != nil {
				t.Fatalf("connect: %v", err)
			}
			t.Cleanup(func() { closeClient(t, client) })
			if !row.own {
				if !isDefault(client.versionRead()) {
					t.Fatal("the client reads the server's version through a read other than natsversion.ConnectedVersion")
				}
				return
			}
			before := reads.Load()
			version, err := client.versionRead()(t.Context(), client.Connection())
			if version != own || err != nil || reads.Load() != before+1 {
				t.Fatalf("the client's version read answered %q (%v), %d reads of the row's own, want %q from one read of the row's own", version, err, reads.Load()-before, own)
			}
		})
	}
	if !isDefault((&Client{}).versionRead()) {
		t.Fatal("a zero-value client reads the server's version through a read other than natsversion.ConnectedVersion")
	}
}

// A start's read of the stream that the server leaves unanswered is read again once its read limit
// passes on the client's clock: the stream's ensure, on a client given a fake, arms firstReadLimit
// on the fake for its first read, sends no second read while the fake stands just before that limit,
// and sends one once the fake reaches it, under a limit twice as long. The JetStream context answers
// no read.
=======
// A start's read that the server leaves unanswered is read again once its read limit passes on the
// client's clock: a start's open of a bucket (OpenKeyValueAtStart), on a client given a fake, arms
// firstReadLimit on the fake for its first lookup, sends no second lookup while the fake stands
// just before that limit, and sends one once the fake reaches it, under a limit twice as long. The
// JetStream context answers no read.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
func TestAStartsReadLimitRunsOnItsClientsClock(t *testing.T) {
	t.Parallel()
	start := time.Now()
	fake := clocktest.New(start)
	js := newStuckJetStream(t)
	client := sharedServerClient(t, WithClock(fake), WithLogger(captureLogs().logger), WithStartHangGuard(startHangGuard))
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	opened := make(chan error, 1)
	go func() {
		_, err := OpenKeyValueAtStart(ctx, client.Connection(), js, "clocked")
		opened <- err
	}()

	testwait.Receive(t, "the open's first lookup of the bucket", js.sent)
	first := start.Add(firstReadLimit)
	standJustBefore(t, fake, first, "the first lookup's limit")
	requireNothingYet(t, js.sent, "a second lookup of the bucket")
	fake.Set(first)
	testwait.Receive(t, "the open's second lookup of the bucket, once the first lookup's limit passed", js.sent)
	fake.AwaitArmedAt(t, "the second lookup's limit, twice the first's", first.Add(2*firstReadLimit))
	cancel()
	if err := testwait.Receive(t, "the open to end once the row cancelled it", opened); err == nil {
		t.Fatal("an open whose every lookup went unanswered succeeded")
	}
}

// The hang guard of a start's waits on the cluster runs on the clock of the client whose connection
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// the waits are on, at every place it is armed: the stream's ensure, EnsureKeyValue and
// SetKeyValueMaxAge, which find the client through the connection, and each step of the keeper's
// passes, whose guard here is the row's own (withKeeperStepGuard) so its deadline is the only one
// due then. Each step is made on a JetStream context that answers no read; it is still waiting while
// the fake stands just before the guard's end, and ends with errHangGuard once the fake reaches it.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// the waits are on, at every place it is armed: the stream's ensure, EnsureKeyValue,
// SetKeyValueMaxAge, and the operator's opens of a copied bucket (CreateCopiedBucket,
// CreateMissingCopiedBucket), which find the client through the connection, and each step of the
// keeper's passes, whose guard here is the row's own (withKeeperStepGuard) so its deadline is the
// only one due then. Each step is made on a JetStream context that answers no read; it is still
// waiting while the fake stands just before the guard's end, and ends with errHangGuard once the
// fake reaches it.
=======
// the waits are on: a start's open of a bucket (OpenKeyValueAtStart) finds the client through the
// connection. The step is made on a JetStream context that answers no read; it is still waiting
// while the fake stands just before the guard's end, and ends with errHangGuard once the fake
// reaches it.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
func TestAStartsHangGuardRunsOnItsClientsClock(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		guard time.Duration
		// step starts the step on js, on a client whose clock is fake, on a goroutine of its own.
		step func(t *testing.T, fake *clocktest.Fake, js *stuckJetStream) *running[struct{}]
	}{
		{name: "OpenKeyValueAtStart", guard: startHangGuard, step: func(t *testing.T, fake *clocktest.Fake, js *stuckJetStream) *running[struct{}] {
			// The row asserts the bus's own guard (startHangGuard), so it sets that over answered's.
			client := sharedServerClient(t, WithClock(fake), WithLogger(captureLogs().logger), WithStartHangGuard(startHangGuard))
			return runCall(func() (struct{}, error) {
				_, err := OpenKeyValueAtStart(t.Context(), client.Connection(), js, "clocked")
				return struct{}{}, err
			})
		}},
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
		{name: "SetKeyValueMaxAge", guard: startHangGuard, step: func(t *testing.T, fake *clocktest.Fake, js *stuckJetStream) *running[struct{}] {
			// The row asserts the bus's own guard (startHangGuard), so it sets that over answered's.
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
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
		{name: "SetKeyValueMaxAge", guard: startHangGuard, step: func(t *testing.T, fake *clocktest.Fake, js *stuckJetStream) *running[struct{}] {
			// The row asserts the bus's own guard (startHangGuard), so it sets that over answered's.
			client := sharedServerClient(t, WithClock(fake), WithLogger(captureLogs().logger), WithStartHangGuard(startHangGuard))
			return runCall(func() (struct{}, error) {
				_, err := SetKeyValueMaxAge(t.Context(), client.Connection(), js, "clocked", time.Hour)
				return struct{}{}, err
			})
		}},
		{name: "CreateCopiedBucket", guard: startHangGuard, step: func(t *testing.T, fake *clocktest.Fake, js *stuckJetStream) *running[struct{}] {
			client := sharedServerClient(t, WithClock(fake), WithLogger(captureLogs().logger), WithStartHangGuard(startHangGuard))
			return runCall(func() (struct{}, error) {
				_, err := CreateCopiedBucket(t.Context(), client.Connection(), js, SessionBucket, 1)
				return struct{}{}, err
			})
		}},
		{name: "CreateMissingCopiedBucket", guard: startHangGuard, step: func(t *testing.T, fake *clocktest.Fake, js *stuckJetStream) *running[struct{}] {
			client := sharedServerClient(t, WithClock(fake), WithLogger(captureLogs().logger), WithStartHangGuard(startHangGuard))
			return runCall(func() (struct{}, error) {
				_, err := CreateMissingCopiedBucket(t.Context(), client.Connection(), js, SessionBucket, 1)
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
=======
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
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

// The deadline the bus arms from RequestTimeout for a bucket call made on a client's connection runs
// on that client's clock, reached through the connection (the handle's owner, clientOwning): the
// read of a bucket's stream (ReadStreamState), the read of its largest value behind an ErrTooLarge,
// the leader's read of a key (GetFromLeader), the listing of a bucket's keys and entries
// (StoredKeys, HeldEntries) and the open of a handle's jetstream side (WrapKeyValue). Each call's
// request goes unanswered, from a stream context that answers nothing or a server whose replies
// the row holds (FreezeReplies); it is still waiting while the fake stands just before
// RequestTimeout, and ends with context.DeadlineExceeded once the fake reaches it. A client that
// set WithBucketReadTimeout arms its bound in RequestTimeout's place for each of the six, so with
// a bound of a minute each call is still waiting at RequestTimeout and ends at the minute; a bound
// of zero keeps RequestTimeout.
func TestABucketCallsRequestTimeoutRunsOnItsClientsClock(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// freezes is whether the row holds its server's replies (FreezeReplies), which makes the
		// server one of the row's own; every other row's client is on an account of its own on the
		// package's shared server, and server is nil.
		freezes bool
		// call returns the bucket call, on conn, the connection of a client whose clock is the
		// row's fake, whose request goes unanswered.
		call func(t *testing.T, conn *nats.Conn, server *testnats.Server) func() error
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
			// The diagnostic can stop waiting before Stream returns. Let the read start
			// before the row moves the clock, then read the context's own deadline error.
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
				// Every request the client watches starts its connection's life check (lifeOf),
				// whose ticker runs every lifeCheckEvery on the client's clock, the fake: its first
				// tick is due at start+lifeCheckEvery, the moment RequestTimeout's deadline would be
				// due at, so a wait for a timer due then could take the tick for the call's own and
				// move the fake before the call armed it. The row starts the check itself, waits for
				// that tick, and moves the fake on a second before the call, so the call's deadline
				// is armed at now+bound.ends, apart from every tick.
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

// The bound of a publish that names no deadline (PublishReportingDuplicate, which Publish calls),
// and of a core publish (PublishCoreContext), runs on the client's clock: a core publish while the
// client reconnects waits for the reconnect, still waiting while the fake stands just before
// publishBound, and ends with ErrReconnecting and context.DeadlineExceeded once the fake reaches it.
// PublishReportingDuplicate arms its own bound beside the one PublishCoreContext arms under it, so
// two are due then.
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

// The back-off between two attempts of a recovery runs on the client's clock: a recovery whose
// first run of the reconnect hooks fails arms its first back-off on the fake, makes no second
// attempt while the fake stands just before that back-off's end, and makes it once the fake reaches
// it.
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

// The re-read of a connection a send waits for runs on the client's clock (reconnectRecheck): a
// send's wait for a reconnect (ensureConnWithContext) arms its recheck on the fake, makes no second
// pass while the fake stands just before the recheck's end, and makes one once the fake reaches it.
// The pass is read off the wait's own tick (WithReconnectWaitTick), and the row waits for the
// client's disconnect hook first, so the disconnect's own event wakes no pass.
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

// The re-read of a connection a bucket call waits for runs on the clock of the client that owns the
// connection (clockOwning): a call on a reconnecting connection (Bounded, awaitConnected) arms its
// recheck on the fake, arms no next one while the fake stands just before the recheck's end, and
// arms the next one once the fake reaches it, the connection still reconnecting.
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

// Drain's deadline is read off the client's clock, and both timers that end it run there: the end
// of the deliveries' share of the timeout (drainHookReserve) and the end of the drain itself. A
// delivery held in its handler keeps the deliveries draining, and a handler of a subscription the
// client does not hold, held too, keeps the connection's own drain; each is still waiting while the
// fake stands just before its end, and Drain answers context.DeadlineExceeded once the fake reaches
// it. Each subtest flushes its client's connection after the subscribe, so the server holds the
// subscription before a second connection publishes the message to it: a publish the server takes
// first is dropped, and the row would wait to its give-up. Both flushes wait to the test's
// give-up (testnats.Context), not nats.go's ten seconds.
func TestADrainsDeadlineRunsOnItsClientsClock(t *testing.T) {
	t.Parallel()
	const timeout = 10 * time.Second
	for _, row := range []struct {
		name string
		// subscribe subscribes handler on client to subject, as the delivery or the subscription the
		// row holds.
		subscribe func(client *Client, subject string, handler nats.MsgHandler) error
		end       time.Duration
	}{
		{name: "the deliveries' share", end: timeout - drainHookReserve, subscribe: func(client *Client, subject string, handler nats.MsgHandler) error {
			_, err := client.SubscribeCore(subject, handler)
			return err
		}},
		{name: "the connection's drain", end: timeout, subscribe: func(client *Client, subject string, handler nats.MsgHandler) error {
			_, err := client.Connection().Subscribe(subject, handler)
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			start := time.Now()
			fake := clocktest.New(start)
			client := sharedServerClient(t, WithClock(fake))
			held := make(chan struct{}, 1)
			release := make(chan struct{})
			t.Cleanup(func() { close(release) })
			subject := "notifications.role.clock-drain"
			if err := row.subscribe(client, subject, func(*nats.Msg) {
				held <- struct{}{}
				<-release
			}); err != nil {
				t.Fatalf("subscribe: %v", err)
			}
			if err := client.Connection().FlushWithContext(testnats.Context(t)); err != nil {
				t.Fatalf("flush the client's connection, so the server holds the subscription: %v", err)
			}
			sender := testnats.Connect(t, testnats.URL(t))
			if err := sender.Publish(subject, []byte("{}")); err != nil {
				t.Fatalf("publish: %v", err)
			}
			if err := sender.FlushWithContext(testnats.Context(t)); err != nil {
				t.Fatalf("flush: %v", err)
			}
			testwait.Receive(t, "the message to reach the handler the row holds", held)
			// Every request the client watches starts its connection's life check (lifeOf), whose
			// ticker runs every lifeCheckEvery on the client's clock, the fake: its first tick is due
			// at start+lifeCheckEvery, the moment the drain's own end is due at, so a wait for a
			// timer due then could take the tick for the drain's and move the fake before the drain
			// read its deadline off it. The row starts the check itself, waits for that tick, and
			// moves the fake on a second before the drain, so the drain's ends are armed at
			// now+row.end, apart from every tick.
			lifeOf(client.Connection())
			fake.AwaitArmedAt(t, "the connection's life check", start.Add(lifeCheckEvery))
			now := start.Add(time.Second)
			fake.Set(now)
			drained := runCall(func() (struct{}, error) { return struct{}{}, client.Drain(timeout) })
			endsOnlyAt(t, fake, now.Add(row.end), "the drain's "+row.name, drained.done)
			if _, err := drained.await(t, "the drain that its "+row.name+" ended"); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("the drain ended with %v, want its deadline passed", err)
			}
		})
	}
}

// A connection's life check runs on the clock of the client that owns the connection
// (lifeCheckEvery): following the connection arms the check's first period on the fake, the check
// does not run while the fake stands just before that period's end, and runs once the fake reaches
// it, arming the next period once it has returned. The check is read off its own hook (checkRead).
func TestAConnectionsLifeCheckRunsOnItsClientsClock(t *testing.T) {
	t.Parallel()
	start := time.Now()
	fake := clocktest.New(start)
	// Once the client has closed, a last period ends the check, which then finds the connection
	// closed and stops following it.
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

// A client given a short WithRequestWait gives up a JetStream request the server never answers with
// nats.go's own timeout error: the end of the MaxWait nats.go bounds the request by, which it
// answers as its context's context.DeadlineExceeded (getJSContextOpts), the bus adding nothing of
// its own on a connection that stays connected. The row holds the server's replies (FreezeReplies),
// reads the stream through the client's JetStream context, and waits for the error; it reads no
// duration.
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

// ownServerClient is a client (serverClient) of a server of the row's own, for a row that stops its
// server or holds its replies.
func ownServerClient(t *testing.T, options ...ConnectOption) (*Client, *testnats.Server) {
	t.Helper()
	server, uri := testnats.Start(t)
	return serverClient(t, uri, options...), server
}

// sharedServerClient is a client (serverClient) of an account of the row's own on the package's
// shared server (testnats.URL), for a row that never stops, freezes or relays its server.
func sharedServerClient(t *testing.T, options ...ConnectOption) *Client {
	t.Helper()
	return serverClient(t, testnats.URL(t), options...)
}

// serverClient is a client (Connect) of the server at uri, named after the row and closed when it
// ends, with options, whose JetStream requests wait to the test's give-up (answered) unless options
// set a wait of their own.
func serverClient(t *testing.T, uri string, options ...ConnectOption) *Client {
	t.Helper()
	client, err := Connect([]string{uri}, answered(t, append([]ConnectOption{WithName(t.Name())}, options...)...)...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { closeClient(t, client) })
	return client
}

// answered is options with a request wait (WithRequestWait) and a start's hang guard
// (WithStartHangGuard), each of the time left to the test's give-up (testwait.GiveUpAt), put
// first, for a client whose JetStream requests and start the row needs answered. The bus's own
// wait, RequestTimeout's ten seconds, which a client that sets none takes (jetStreamWait), is a
// margin a loaded runner can pass: a request answered after it would end as one nobody answered
// and fail the row on a timeout of no one's making. The bus's own guard, startHangGuard's 36 s,
// which a client that sets none takes (ownStartGuard), is such a margin too: a step of a start
// that waits on the cluster and is answered after it would fail the row the same way. The time left
// to the give-up is past every guard of the row, so a request left unanswered ends at the shared
// give-up, where the row's own wait fails naming what it waited for, and a start whose server never
// answers ends there too, with the guard's error naming what it waited for, on the real clock or on
// a fake that movedAtTheGiveUp wraps: on a fake or held client clock (WithClock) the guard fires
// only when that clock moves, so such a client also takes movedAtTheGiveUp, and other rows of the
// package that pass a raw fake still run such a start to the binary's -timeout. The span is read
// once, here: nats.go gives it to every request of the client, and each step a start makes on the
// client's connection, or its keeper's passes make, arms it on the client's clock (WithClock) as
// the step begins, so a request or a step made later can run past the give-up by that much, where
// the test binary's -timeout still ends it. Under -timeout 0, whose waits have no end, it puts
// neither first and the client keeps the bus's wait and guard. An option the row names in options
// wins over it, a WithRequestWait of its own among them, such as the short wait of a client whose
// requests the row expects to go unanswered, or the WithStartHangGuard(startHangGuard) of a row
// that asserts the bus's own guard: parseConnectOptions applies the options in order, each over
// what the ones before it set.
func answered(t *testing.T, options ...ConnectOption) []ConnectOption {
	end, bounded := testwait.GiveUpAt(t)
	if !bounded {
		return options
	}
	left := time.Until(end)
	return append([]ConnectOption{WithStartHangGuard(left), WithRequestWait(left)}, options...)
}

// movedAtTheGiveUp is fake, for a client whose own clock (WithClock) a row holds or moves itself,
// moved once the test's give-up (testwait.GiveUpAt) has come. A function on the real clock runs
// then: it reads what is armed on fake, a reading that moves nothing, first fails the test, naming
// the move and those deadlines, and only then moves fake, on a goroutine of its own (StartMove),
// to the last of those deadlines, so every bound armed on it fires; with nothing armed it fails
// the test all the same, saying so, and moves nothing. A fake fires no timer by itself, so without
// the move a start's hang guard armed on it, the time left to the give-up that answered gives it,
// would never fire. The clock stays exactly as the row holds it until the give-up, so the verdict
// of a row that ends before then does not change, and a row still running then fails. The failure
// comes before the move so that nothing the move makes happen can turn into a pass: a row's own
// waits (testwait) give up at the same moment and read their condition once more, and a bound that
// the move fires must not be read as the answer the row waited for. The move only ends a call that
// would otherwise hold the test until the binary's -timeout, such as a start whose server never
// answers, which then ends with the guard's error naming what it waited for. The moment is read
// once, here, and a cleanup stops the function, so a row that ends before it is neither failed nor
// moved by it: the function runs under a lock it shares with the cleanup and does nothing once the
// cleanup has run, so it never calls t after the row has ended, and it fails the test with Errorf,
// since it runs off the test goroutine. Nobody joins the move: a timer's function that never
// returns holds only the move's own goroutine. Under -timeout 0, whose waits have no end, it arms
// nothing.
func movedAtTheGiveUp(t testing.TB, fake *clocktest.Fake) *clocktest.Fake {
	end, bounded := testwait.GiveUpAt(t)
	if !bounded {
		return fake
	}
	// mu orders the function against the cleanup, and done is whether the cleanup has run.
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

// cutUntilDisconnected stops server and waits until client's disconnect hook has run, so the
// disconnect's connection event is behind the row before it waits on the reconnect.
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

// standJustBefore waits until a timer due at end is armed on fake, moves fake to just before end and
// requires that timer still pending there.
func standJustBefore(t *testing.T, fake *clocktest.Fake, end time.Time, what string) {
	t.Helper()
	fake.AwaitArmedAt(t, what, end)
	fake.Set(end.Add(-time.Nanosecond))
	requireArmed(t, fake, end, what)
}

// requireArmed fails t unless a timer due at end is pending on fake, read at once: the wait it ends
// has not ended.
func requireArmed(t *testing.T, fake *clocktest.Fake, end time.Time, what string) {
	t.Helper()
	if armed := fake.Armed(); !slices.ContainsFunc(armed, end.Equal) {
		t.Fatalf("%s: nothing due at %s is pending on the fake at %s (armed: %v)", what, end, fake.Now(), armed)
	}
}

// requireNothingYet fails t when ch holds a value, read at once: what would send it has not.
func requireNothingYet[T any](t *testing.T, ch <-chan T, what string) {
	t.Helper()
	select {
	case got := <-ch:
		t.Fatalf("%s came before the fake reached the deadline that lets it: %v", what, got)
	default:
	}
}

// endsOnlyAt stands fake just before end, where the wait the row watches must still be pending (a
// timer due at end armed, and nothing on ended), then moves fake to end and returns what ended then
// received.
func endsOnlyAt[T any](t *testing.T, fake *clocktest.Fake, end time.Time, what string, ended <-chan T) T {
	t.Helper()
	standJustBefore(t, fake, end, what)
	requireNothingYet(t, ended, "the end of "+what)
	fake.Set(end)
	return testwait.Receive(t, what+" to end once the fake reached it", ended)
}

// stuckJetStream is a JetStream context that answers no bucket lookup and no read of a stream: each
// such call reports itself on sent and returns only once the row ends, so a start's waits on it end
// only at a read limit or a hang guard of the start's own.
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

// stuckStreams is a jetstream context on conn that answers no read of a stream: it reports the
// read's context on started and returns its error once that context ends.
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

// answeredStateStreams is a jetstream context on conn that answers Stream at once with an empty
// cached state so ReadStreamState returns and releases its own deadline, leaving the bound
// HeldEntries arms itself (RequestTimeout, or WithBucketReadTimeout's) as the one deadline on the
// StoredKeys request that follows over conn.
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

// namedBucket is a legacy bucket handle that names its bucket and does nothing else.
type namedBucket struct {
	nats.KeyValue
	name string
}

func (b namedBucket) Bucket() string { return b.name }
