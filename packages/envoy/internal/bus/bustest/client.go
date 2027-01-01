package bustest

import (
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Logger is a logger over a buffer the test owns, printed when the test fails, for a bus client the
// test opens: the client writes its close lines after Close returns, and a later test that swaps
// the process's default logger to read every record would read them.
// A client writes "envoy nats disconnected" and "envoy nats connection closed" after Close returns,
// to its own logger (bus.WithLogger) or, with none, to the process's default logger as it stands
// when the lines land. So in a package whose tests swap the default logger to read every record
// (logtest.SetDefault), each client a test opens takes a logger of the test's own. Client,
// HeldClient, ProvisionURL and ProvisionStream give their clients one; a client the test opens
// through package bus (bus.Connect, bus.Dial and each other constructor that takes bus.WithLogger),
// or that a command it runs in-process opens, takes Logger(t). Dispatch's tests reach the same
// names through envoybustest: envoybustest.Logger(t) and envoybustest.WithLogger.
func Logger(t testing.TB) *slog.Logger {
	t.Helper()
	lines := &logtest.Buffer{}
	t.Cleanup(func() {
		if t.Failed() && lines.Len() > 0 {
			t.Logf("the test's NATS client lines:\n%s", lines.String())
		}
	})
	return slog.New(slog.NewTextHandler(lines, nil))
}

func HeldClient(t testing.TB, uri string, options ...bus.ConnectOption) *bus.Client {
	t.Helper()
	return Client(t, uri, Held(t, options...)...)
}

func Client(t testing.TB, uri string, options ...bus.ConnectOption) *bus.Client {
	t.Helper()
	client := started(t, uri, append([]bus.ConnectOption{bus.WithName(t.Name())}, options...))
	t.Cleanup(func() { Close(t, client) })
	testnats.AwaitJetStream(t, client.Connection())
	return client
}

func started(t testing.TB, uri string, options []bus.ConnectOption) *bus.Client {
	t.Helper()
	options = append([]bus.ConnectOption{bus.WithLogger(Logger(t))}, options...)
	type start struct {
		client *bus.Client
		err    error
	}
	var (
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

func Held(t testing.TB, options ...bus.ConnectOption) []bus.ConnectOption {
	return Answered(t, append([]bus.ConnectOption{bus.WithClock(MovedAtTheGiveUp(t, clocktest.New(time.Now()))),
		bus.WithJetStreamDefaultTimeout(AnsweredWait(t))}, options...)...)
}

func AnsweredOnTheWallClock(t testing.TB, options ...bus.ConnectOption) []bus.ConnectOption {
	end, bounded := testwait.GiveUpAt(t)
	if !bounded {
		return Answered(t, options...)
	}
	return Answered(t, append([]bus.ConnectOption{bus.WithBucketReadTimeout(time.Until(end))}, options...)...)
}

func Answered(t testing.TB, options ...bus.ConnectOption) []bus.ConnectOption {
	end, bounded := testwait.GiveUpAt(t)
	if !bounded {
		return options
	}
	left := time.Until(end)
	return append([]bus.ConnectOption{bus.WithStartHangGuard(left), bus.WithRequestWait(left)}, options...)
}

func AnsweredWait(t testing.TB) time.Duration {
	end, bounded := testwait.GiveUpAt(t)
	if !bounded {
		return 0
	}
	return time.Until(end)
}

func MovedAtTheGiveUp(t testing.TB, fake *clocktest.Fake) *clocktest.Fake {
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
