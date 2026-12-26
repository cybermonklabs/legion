//go:build natslive

package gcp_test

import (
	"context"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

type reconnectForcing struct {
	t         *testing.T
	mode      string
	armed     atomic.Bool
	answers   atomic.Int64
	entries   atomic.Int64
	accepts   atomic.Int64
	fired     atomic.Bool
	switched  func() bool
	released  chan struct{}
	release   func()
	routeOnce sync.Once
	logMu     sync.Mutex
	failures  []string
}

func newReconnectForcing(t *testing.T) *reconnectForcing {
	mode := ""
	if t.Name() == "TestClusteredNatsHubWebsocketReconnectViaConfiguredName" {
		mode = os.Getenv("I8088_RECONNECT_CONTROL")
		switch mode {
		case "", "A-initial", "A-reconnect", "Route", "O":
		default:
			t.Fatalf("unknown reconnect control %q", mode)
		}
	}
	released := make(chan struct{})
	f := &reconnectForcing{t: t, mode: mode, released: released, release: sync.OnceFunc(func() { close(released) })}
	t.Cleanup(f.release)
	t.Cleanup(func() {
		if f.mode != "" && !f.fired.Load() {
			t.Errorf("reconnect control %s reached none of its forcing actions", f.mode)
		}
		f.logMu.Lock()
		defer f.logMu.Unlock()
		for _, failure := range f.failures {
			t.Logf("reconnect-forcing mode=%s %s", f.mode, failure)
		}
	})
	return f
}

func (f *reconnectForcing) event(format string, args ...any) {
	f.logMu.Lock()
	defer f.logMu.Unlock()
	f.t.Logf("reconnect-forcing mode=%s at=%s %s", f.mode, time.Now().UTC().Format(time.RFC3339Nano), fmt.Sprintf(format, args...))
}

func (f *reconnectForcing) failure(phase string, err error) {
	if f.mode == "" {
		return
	}
	f.logMu.Lock()
	defer f.logMu.Unlock()
	f.failures = append(f.failures, fmt.Sprintf("at=%s client-error phase=%s error=%v", time.Now().UTC().Format(time.RFC3339Nano), phase, err))
}

func (f *reconnectForcing) arm() {
	if f.mode == "A-reconnect" {
		f.armed.Store(true)
		f.event("armed-before-target-switch")
	}
}

func (f *reconnectForcing) introspection(next func(context.Context, string) (oauthwire.Introspection, error)) func(context.Context, string) (oauthwire.Introspection, error) {
	return func(ctx context.Context, token string) (oauthwire.Introspection, error) {
		answer, err := next(ctx, token)
		if token != "reconnect-session-token" || !answer.Active || err != nil {
			return answer, err
		}
		if f.mode != "A-initial" && (f.mode != "A-reconnect" || !f.armed.Load()) {
			return answer, err
		}
		n := f.answers.Add(1)
		if (f.mode == "A-initial" && n > 1) || (f.mode == "A-reconnect" && n > 2) {
			return answer, err
		}
		f.fired.Store(true)
		f.event("normal-answer-held invocation=%d context=%v", n, ctx.Err())
		timer := time.NewTimer(2500 * time.Millisecond)
		defer timer.Stop()
		select {
		case <-timer.C:
			f.event("normal-answer-released invocation=%d full-delay=true context=%v", n, ctx.Err())
		case <-f.released:
			f.event("normal-answer-released invocation=%d full-delay=false context=%v", n, ctx.Err())
		}
		return answer, err
	}
}

func (f *reconnectForcing) watch(server *natsserver.Server) {
	if f.mode != "" {
		server.SetLogger(f, true, f.mode == "Route")
	}
}

func (*reconnectForcing) Noticef(string, ...any) {}
func (*reconnectForcing) Warnf(string, ...any)   {}
func (*reconnectForcing) Fatalf(string, ...any)  {}
func (*reconnectForcing) Errorf(string, ...any)  {}

func (f *reconnectForcing) Debugf(format string, args ...any) {
	line := fmt.Sprintf(format, args...)
	if strings.HasPrefix(line, "Authorization callout response not received in time on account ") {
		f.event("hub-refusal reason=%q", line)
	}
}

func (f *reconnectForcing) Tracef(format string, args ...any) {
	line := fmt.Sprintf(format, args...)
	_, incoming, ok := strings.Cut(line, "<<- ")
	if !ok {
		return
	}
	fields := strings.Fields(strings.Trim(incoming, "[]"))
	if len(fields) != 5 || fields[0] != "RS+" || fields[1] != "$G" || fields[2] != "$SYS.REQ.USER.AUTH" || fields[3] != "envoy-auth" {
		return
	}
	weight, err := strconv.Atoi(fields[4])
	if err != nil || weight < 1 {
		return
	}
	f.routeOnce.Do(func() {
		f.fired.Store(true)
		f.event("queue-interest-held before-insertion=true line=%q", line)
		timer := time.NewTimer(2500 * time.Millisecond)
		defer timer.Stop()
		select {
		case <-timer.C:
			f.event("queue-interest-released full-delay=true")
		case <-f.released:
			f.event("queue-interest-released full-delay=false")
		}
	})
}

func (f *reconnectForcing) bindRoute(target *atomic.Value, initial string) {
	f.switched = func() bool { return target.Load().(string) != initial }
}

func (f *reconnectForcing) dialEntry(address string) int64 {
	if f == nil || f.mode == "" {
		return 0
	}
	f.event("client-dial-before-observer address=%q", address)
	if f.mode != "O" || f.switched == nil || !f.switched() {
		return 0
	}
	n := f.entries.Add(1)
	f.event("dial-entry=%d before-observer=true address=%q", n, address)
	return n
}

func (f *reconnectForcing) dialed(entry int64, conn net.Conn) {
	if entry != 0 {
		f.event("dial-socket entry=%d local=%q remote=%q", entry, conn.LocalAddr().String(), conn.RemoteAddr().String())
	}
}

func (f *reconnectForcing) accept(conn net.Conn) bool {
	if f.mode != "O" || f.switched == nil || !f.switched() {
		return false
	}
	f.fired.Store(true)
	n := f.accepts.Add(1)
	if n > 16 {
		f.event("accept=%d allowed=true local=%q remote=%q", n, conn.LocalAddr().String(), conn.RemoteAddr().String())
		return false
	}
	f.event("accept=%d closed-before-backend=true local=%q remote=%q", n, conn.LocalAddr().String(), conn.RemoteAddr().String())
	_ = conn.Close()
	if n == 16 {
		f.event("transport-refusals-ended next-accept-allowed=true")
	}
	return true
}
