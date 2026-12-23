package launcher

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/logtest"

	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
)

var redialStart = time.Date(2026, 12, 19, 15, 10, 20, 0, time.UTC)

type redialRig struct {
	t      *testing.T
	end    *daemonEnd
	clock  *clocktest.Fake
	stderr *logtest.Buffer
}

func newRedialRig(t *testing.T) *redialRig {
	t.Helper()
	token := ownToken("launcher-token")
	end := listenForLauncher(t, token)
	r := &redialRig{t: t, end: end, clock: clocktest.New(redialStart), stderr: &logtest.Buffer{}}
	managers, err := newManagers(Config{Connect: "tcp://" + end.Addr().String(), Token: token, Sandbox: "legion-legion-legion-208",
		Role: "tester", PodUID: "pod-1", PrivateDir: shortTempDir(t), Stderr: r.stderr, StopGrace: time.Second}, &pidGuard{})
	if err != nil {
		t.Fatal(err)
	}
	m := managers[0]
	m.clock = r.clock
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan struct{})
	go func() {
		defer close(served)
		end.codeReturned(m.serveUntil(ctx, end.Addr().String()))
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-served:
		case <-time.After(cleanupBound(t)):
			t.Errorf("serveUntil did not return after its context ended; the role's log:\n%s", r.stderr.String())
		}
	})
	return r
}

func (r *redialRig) refuse() {
	r.t.Helper()
	_ = acceptRole(r.t, r.end).conn.Close()
}

func (r *redialRig) pause() time.Duration {
	r.t.Helper()
	armed := r.clock.AwaitArmed(r.t, "serveUntil's pause before it dials again", 1)
	if len(armed) != 1 {
		r.t.Fatalf("serveUntil armed %v, want one pause", armed)
	}
	return armed[0].Sub(r.clock.Now())
}

func (r *redialRig) lines() []string {
	var lines []string
	for line := range strings.Lines(r.stderr.String()) {
		lines = append(lines, strings.TrimSuffix(line, "\n"))
	}
	return lines
}

func TestAConnectionAfterFailuresStartsThePausesAgainAtASecond(t *testing.T) {
	t.Parallel()
	r := newRedialRig(t)
	var pauses []time.Duration
	for range 3 {
		r.refuse()
		pause := r.pause()
		pauses = append(pauses, pause)
		r.clock.Advance(pause)
	}
	if want := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}; !slices.Equal(pauses, want) {
		t.Errorf("serveUntil paused %v after three refusals, want %v", pauses, want)
	}
	conn := acceptRole(t, r.end)
	conn.acknowledge()
	_ = conn.conn.Close()
	if pause := r.pause(); pause != time.Second {
		t.Errorf("serveUntil paused %s after the accepted connection ended, want 1s", pause)
	}
	r.clock.Advance(time.Second)
	r.refuse()
	if pause := r.pause(); pause != 2*time.Second {
		t.Errorf("serveUntil paused %s after the first refusal since the accepted connection, want 2s", pause)
	}
}
