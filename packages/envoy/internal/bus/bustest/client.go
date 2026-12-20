package bustest

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// HeldClient is a client (Client) of the server at uri whose calls the test needs answered, on
// Held's options and then options: its own timers run on a clock nothing moves before the test's
// give-up, and its requests and its start wait to that give-up. It is the client a test opens a
// bus handle on (bus.EnsureKeyValue, bus.WrapKeyValue, bus.OpenKeyValue), a registry or a
// watcher's Rewatch: each deadline the bus arms itself for a bucket call on a connection
// (bus.RequestTimeout) runs on the clock of the client that owns that connection, and on the wall
// clock for one no client owns, which a raw testnats.Connect connection is; and each request whose
// context names no deadline on a jetstream handle the bus opens on the connection, a write's
// acknowledgement among them, waits the owning client's default timeout
// (bus.WithJetStreamDefaultTimeout), and the owning client's request wait where it set none, which
// a connection no client owns waits too (bus.RequestTimeout), except on a
// handle opened with a wait of its own (bus.OpenKeyValueWaiting, the known-session store's serve
// wait), which waits that wait instead.
func HeldClient(t testing.TB, uri string, options ...bus.ConnectOption) *bus.Client {
	t.Helper()
	return Client(t, uri, Held(t, options...)...)
}

// Client is a client (bus.Connect) of the server at uri, named after the test, on options, closed
// when the test ends (Close). It returns once a start of the client has connected (started) and
// JetStream answers an account info on the client's connection, the readiness testnats.Connect
// waits for: a relay, or a server whose JetStream is still starting, can complete the client's
// handshake before JetStream answers. A test that ends what runs on the connection, as a lost
// connection would, closes the client (Close), not the connection: the client dials another
// connection in place of one closed under it, and its Close stops it first.
func Client(t testing.TB, uri string, options ...bus.ConnectOption) *bus.Client {
	t.Helper()
	client := started(t, uri, append([]bus.ConnectOption{bus.WithName(t.Name())}, options...))
	t.Cleanup(func() { Close(t, client) })
	testnats.AwaitJetStream(t, client.Connection())
	return client
}

// started is the client of the first start (bus.Connect) of the server at uri on options that
// connects: a start that fails is made again, until the shared wait gives up (testwait.Until), as
// testnats.Connect dials again until then. uri may be a cluster's members joined by commas
// (testnats.Cluster.URL), as testnats.Connect takes it: the start is given each member's URL
// apart, since the bus reads a comma-joined list as one URL that names no machine and refuses it
// as remote. A start dials up to ten times, a second apart, each dial and its handshake under the
// bus's own connect timeout (bus's connectTries, connectRetryWait and connectTimeout), and then
// ends with the last dial's error, which a loaded machine or a server still starting can cause:
// those are the bus's bounds, not the test's, so no start's end fails the test. Each start runs on
// a goroutine of its own, and the wait reads its end without waiting on it, so the wait gives up
// at its moment while a start still dials, naming the error of the last start that ended, and a
// client that start returns after the give-up is closed. One start runs at a time, each
// bus.Connect on options as they are, so the client returned is the one a start that connected at
// once returns. It does not connect in the background (bus.WithConnectInBackground): that client
// counts its first connection as a connection event its reconnect hooks run for, and keeps
// retrying a refused credential for as long as its connection lives.
func started(t testing.TB, uri string, options []bus.ConnectOption) *bus.Client {
	t.Helper()
	type start struct {
		client *bus.Client
		err    error
	}
	var (
		// dialling receives the end of the start under way, and is nil while none is.
		dialling chan start
		client   *bus.Client
		failed   error
	)
	defer func() {
		if client == nil && dialling != nil {
			late := dialling
			go func() {
				if ended := <-late; ended.client != nil {
					ended.client.Close()
				}
			}()
		}
	}()
	testwait.Until(t, fmt.Sprintf("a start of a bus client of the server at %s to connect", uri), func() (string, bool) {
		if dialling == nil {
			dialling = make(chan start, 1)
			go func(ended chan<- start) {
				connected, err := bus.Connect(strings.Split(uri, ","), options...)
				ended <- start{client: connected, err: err}
			}(dialling)
		}
		select {
		case ended := <-dialling:
			dialling = nil
			if ended.err == nil {
				client = ended.client
				return "connected", true
			}
			failed = ended.err
		default:
		}
		if failed == nil {
			return "the first start still dialling", false
		}
		return fmt.Sprintf("the last start that ended failed: %v", failed), false
	})
	return client
}

// Held is Answered with the client's own clock (bus.WithClock) a fake that nothing moves before the
// test's give-up (MovedAtTheGiveUp), and the default timeout of each jetstream handle the bus opens
// on the client's connection (bus.WithJetStreamDefaultTimeout) the time left to that give-up
// (AnsweredWait), put before options. The bus arms its own bounds on that clock: the RequestTimeout
// deadline of each bucket call on the client's connection, a start's read limits and hang guard,
// and every other timer bus.WithClock names, so none of them ends a call the test needs answered
// however slowly the machine runs. The default timeout is the bound nats.go itself gives a request
// on such a handle whose context names no deadline, a write's acknowledgement or a read of a key,
// on the wall clock, which no clock of the client's reaches: the client's request wait, which
// Answered sets to the same give-up, without it. A handle opened with a wait of its own (bus.OpenKeyValueWaiting, the
// known-session store's serve wait) waits that wait instead, which wins over this one. Under
// -timeout 0 it keeps the client's request wait, as Answered keeps the bus's own waits. A client whose server
// the test stops and starts, or a cluster's, whose start must read again a read a changing group
// left unanswered, keeps the wall clock instead (AnsweredOnTheWallClock).
func Held(t testing.TB, options ...bus.ConnectOption) []bus.ConnectOption {
	return Answered(t, append([]bus.ConnectOption{bus.WithClock(MovedAtTheGiveUp(t, clocktest.New(time.Now()))),
		bus.WithJetStreamDefaultTimeout(AnsweredWait(t))}, options...)...)
}

// AnsweredOnTheWallClock is Answered with the bound the bus arms itself, on the wall clock, for each
// bucket read on the client's connection whose caller holds no deadline of its own
// (bus.WithBucketReadTimeout) the time left to the test's give-up too, put before options: the
// form bus.WithBucketReadTimeout's doc names for a test's client that keeps the real clock, as one
// whose server the test stops and starts must. Under -timeout 0 it is Answered's.
func AnsweredOnTheWallClock(t testing.TB, options ...bus.ConnectOption) []bus.ConnectOption {
	end, bounded := testwait.GiveUpAt(t)
	if !bounded {
		return Answered(t, options...)
	}
	return Answered(t, append([]bus.ConnectOption{bus.WithBucketReadTimeout(time.Until(end))}, options...)...)
}

// Answered is internal/bus's answered (clock_options_test.go), which a test outside package bus
// cannot reach: options with a request wait (bus.WithRequestWait) and a start's hang guard
// (bus.WithStartHangGuard), each of the time left to the test's give-up (testwait.GiveUpAt), and a
// start deadline (bus.WithStartDeadline) at the give-up, put first, for a client whose JetStream
// requests and start the test needs answered. The start then tries until the give-up, where its
// ten tries could end it earlier on a slow handshake, or later over a pool. The bus's own
// wait, RequestTimeout's ten seconds, and its start's 36 s guard are margins a loaded runner can
// pass: a request answered after them would end as one nobody answered and fail the test on a
// timeout of no one's making. The time left to the give-up is past every guard of the test, so a
// request left unanswered ends at the shared give-up, where the test's own wait fails naming what
// it waited for. The span is read once, here. Under -timeout 0, whose waits have no end, it puts
// none of them first and the client keeps the bus's wait and guard, and its start's ten tries. An
// option in options wins over it: the bus applies the options in order, each over what the ones
// before it set.
func Answered(t testing.TB, options ...bus.ConnectOption) []bus.ConnectOption {
	end, bounded := testwait.GiveUpAt(t)
	if !bounded {
		return options
	}
	left := time.Until(end)
	return append([]bus.ConnectOption{bus.WithStartHangGuard(left), bus.WithRequestWait(left), bus.WithStartDeadline(end)}, options...)
}

// AnsweredWait is the span Answered gives a client's request wait, the time left to the test's
// give-up, read once, here, and 0 under -timeout 0, whose waits have no end. It is the request wait
// of a call of this module's own on that client's connection that opens its own JetStream context
// and takes 0 as no wait of the test's: a watcher's Rewatch (kvwatch.WithRequestWait).
func AnsweredWait(t testing.TB) time.Duration {
	end, bounded := testwait.GiveUpAt(t)
	if !bounded {
		return 0
	}
	return time.Until(end)
}

// MovedAtTheGiveUp is internal/bus's movedAtTheGiveUp (clock_options_test.go), which a test outside
// package bus cannot reach: fake, for a client whose own clock (bus.WithClock) the test holds,
// moved once the test's give-up (testwait.GiveUpAt) has come. A function on the real clock runs
// then: it reads what is armed on fake, a reading that moves nothing, first fails the test, naming
// the move and those deadlines, and only then moves fake, on a goroutine of its own (StartMove), to
// the last of those deadlines, so every bound armed on it fires; with nothing armed it fails the
// test all the same, saying so, and moves nothing. A fake fires no timer by itself, so without the
// move a start's hang guard armed on it would never fire. The clock stays exactly as the test holds
// it until the give-up, so the verdict of a test that ends before then does not change, and a test
// still running then fails. The failure comes before the move so that nothing the move makes happen
// can turn into a pass: the test's own waits (testwait) give up at the same moment and read their
// condition once more, and a bound that the move fires must not be read as the answer the test
// waited for. The moment is read once, here, and a cleanup stops the function, so a test that ends
// before it is neither failed nor moved by it: the function runs under a lock it shares with the
// cleanup and does nothing once the cleanup has run, so it never calls t after the test has ended,
// and it fails the test with Errorf, since it runs off the test goroutine. Nobody joins the move: a
// timer's function that never returns holds only the move's own goroutine. Under -timeout 0 it arms
// nothing.
func MovedAtTheGiveUp(t testing.TB, fake *clocktest.Fake) *clocktest.Fake {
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
		t.Errorf("the test's give-up passed with the client's clock still held: MovedAtTheGiveUp moves that clock past every bound armed on it, so a call that waits on one, such as a start's hang guard, ends with that bound's error and not at the test binary's -timeout, and nothing the move makes happen is an answer this test waited for; %s", past)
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
