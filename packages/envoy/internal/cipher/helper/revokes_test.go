//go:build linux

package helper

import (
	"errors"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/cipheraddr"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func (s *Server) waitRevokes(t *testing.T) {
	t.Helper()
	s.revokesMu.Lock()
	var idle <-chan struct{} = s.revokesIdle
	inFlight := s.revokesInFlight
	s.revokesMu.Unlock()
	if inFlight > 0 {
		testwait.Receive(t, "the revokes the helper fired off to return", idle)
	}
}

type armedTransport struct {
	base    http.RoundTripper
	armed   atomic.Bool
	reached chan struct{}
	once    sync.Once
	release chan struct{}
}

func (a *armedTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if a.armed.Load() && r.Method == http.MethodDelete {
		a.once.Do(func() { close(a.reached) })
		<-a.release
		return nil, errors.New("the test's transport answers no revoke")
	}
	return a.base.RoundTrip(r)
}

func TestServeWaitsForTheRevokesItFiredOff(t *testing.T) {
	t.Parallel()
	f := newFakeBroker(t)
	held := &armedTransport{base: f.srv.Client().Transport, reached: make(chan struct{}), release: make(chan struct{})}
	var released sync.Once
	letGo := func() { released.Do(func() { close(held.release) }) }
	t.Cleanup(letGo)
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	r := serveBroker(t, &Broker{URL: cipheraddr.New(f.srv.URL), OperatorFile: operatorFile(t, "ada@example.com"),
		MachineFile: machineFilePath(t), HTTP: &http.Client{Transport: held}, Log: log, Clock: clocktest.New(time.Now())}, "", log)
	r.fake = f
	r.login(t)
	child := sleeper(t)
	r.callerPID.Store(int64(child.Process.Pid))
	if reg := r.call(t, Request{Op: "register", WaitSeconds: 5}); !reg.OK || reg.State != "enrolled" {
		t.Fatalf("register: %+v", reg)
	}

	held.armed.Store(true)
	if un := r.call(t, Request{Op: "unregister"}); !un.OK {
		t.Fatalf("unregister with its revoke's transport held: %+v", un)
	}
	testwait.Receive(t, "the revoke unregister fired off to reach the transport", held.reached)
	r.cancel()
	testwait.Until(t, "the stopped Serve to wait in awaitRevokes for the revoke it fired off", func() (string, bool) {
		select {
		case <-r.served:
			t.Fatal("Serve returned while the revoke it fired off was still in flight; a helper that exits then cuts the revoke off")
		default:
		}
		trace, state := goroutineState(r.serving.Load())
		return trace, state == "chan receive" && strings.Contains(trace, ".(*Server).awaitRevokes(")
	})
	letGo()
	testwait.Receive(t, "Serve to return once the revoke's request was let go", r.served)
}

func TestAStopEndsARevokeAnUnresponsiveBrokerHolds(t *testing.T) {
	t.Parallel()
	r := startRig(t, "")
	gate, open := testGate(t)
	t.Cleanup(open)
	child := sleeper(t)
	r.callerPID.Store(int64(child.Process.Pid))
	if reg := r.call(t, Request{Op: "register", WaitSeconds: 5}); !reg.OK || reg.State != "enrolled" {
		t.Fatalf("register: %+v", reg)
	}
	r.fake.mu.Lock()
	r.fake.revokeGate = gate
	r.fake.mu.Unlock()
	if un := r.call(t, Request{Op: "unregister"}); !un.OK {
		t.Fatalf("unregister with its revoke held: %+v", un)
	}
	reached := func() bool {
		r.fake.mu.Lock()
		defer r.fake.mu.Unlock()
		return r.fake.revokeAttempts == 1
	}
	waitUpTo(t, reached, "unregister answered, but its revoke never reached the broker")

	r.cancel()
	testwait.Receive(t, "Serve to return once its context ended, with the broker still holding the revoke's request", r.served)
}
