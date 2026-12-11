package daemon

import (
	"bytes"
	"errors"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestProfilerStartsOnlyAfterProjectHold(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	addresses := make(chan string, 1)
	first := fakeRuntime(fake.NewRuntime(), &built{})
	first.profilerListen = func(network, _ string) (net.Listener, error) {
		listener, err := net.Listen(network, "127.0.0.1:0")
		if err == nil {
			addresses <- listener.Addr().String()
		}
		return listener, err
	}
	startDaemon(t, cfg, first)
	addr := testwait.Receive(t, "first profiler address", addresses)
	client := &http.Client{Transport: &http.Transport{Proxy: nil}, Timeout: time.Second}
	response, err := client.Get("http://" + addr + "/debug/pprof/")
	if err != nil {
		t.Fatalf("first profiler did not bind: %v", err)
	}
	if err := response.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("first profiler returned %d", response.StatusCode)
	}
	second := secondOf(t, cfg)
	_, portText, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	second.ProfilerPort, err = strconv.Atoi(portText)
	if err != nil {
		t.Fatal(err)
	}
	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.projectLockWait = holdTries(2)
	var output bytes.Buffer
	boot := startBoot(t, second, o, bufferedLogger(&output))
	if err := testwait.Receive(t, "second daemon's refusal", boot.answers); !errors.Is(err, store.ErrProjectHeld) {
		t.Fatalf("second daemon error = %v, want project held", err)
	}
	if strings.Contains(output.String(), "profiler: cannot listen") {
		t.Fatalf("second daemon tried the profiler before its project hold: %s", output.String())
	}
}

type closeObservedListener struct {
	net.Listener
	closed *atomic.Bool
}

func (l *closeObservedListener) Close() error {
	err := l.Listener.Close()
	l.closed.Store(true)
	return err
}

func TestProfilerStopsBeforeProjectHoldRelease(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	var bound, closed atomic.Bool
	releaseResult := make(chan bool, 1)
	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.profilerListen = func(network, _ string) (net.Listener, error) {
		listener, err := net.Listen(network, "127.0.0.1:0")
		if err != nil {
			return nil, err
		}
		bound.Store(true)
		return &closeObservedListener{Listener: listener, closed: &closed}, nil
	}
	o.holdStep = func(step string) {
		if step != "release" {
			return
		}
		releaseResult <- bound.Load() && closed.Load()
	}
	listen := o.listen
	listeners := make(chan net.Listener, 1)
	o.listen = func(network, address string) (net.Listener, error) {
		listener, err := listen(network, address)
		if err == nil {
			listeners <- listener
		}
		return listener, err
	}
	first := startBoot(t, cfg, o, quietLogger())
	if err := testwait.Receive(t, "the first daemon", first.answers); !errors.Is(err, errServed) {
		t.Fatalf("first daemon = %v, want serving", err)
	}
	apiListener := testwait.Receive(t, "API listener", listeners)
	// The injected listener has bound before the API begins serving.
	if err := apiListener.Close(); err != nil {
		t.Fatal(err)
	}
	if !testwait.Receive(t, "profiler state at project hold release", releaseResult) {
		t.Fatal("profiler did not bind and close before the project hold was released")
	}
}

func TestDaemonServesWithDefaultProfilerCollision(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	cfg.WorkerStreamPort = 12345
	cfg.ProfilerPort = cfg.WorkerStreamPort
	var called atomic.Bool
	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.streamListen = func(network, _ string) (net.Listener, error) {
		return net.Listen(network, "127.0.0.1:0")
	}
	o.profilerListen = func(network, address string) (net.Listener, error) {
		called.Store(true)
		return nil, errors.New("profiler listener must not be called")
	}
	var logs bytes.Buffer
	boot := startBoot(t, cfg, o, bufferedLogger(&logs))
	if err := testwait.Receive(t, "the serving daemon", boot.answers); !errors.Is(err, errServed) {
		t.Fatalf("daemon = %v, want serving", err)
	}
	if called.Load() {
		t.Fatal("profiler listener was called despite the port collision")
	}
	if err := boot.stop(t); err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(logs.String(), "profiler: cannot listen"); got != 1 {
		t.Fatalf("got %d profiler errors, want one: %s", got, logs.String())
	}
	if got := strings.Count(logs.String(), "level=ERROR"); got != 1 {
		t.Fatalf("got %d total errors, want one: %s", got, logs.String())
	}
}
