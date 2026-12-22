package daemon

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestOmittedProfilerPortLeavesAnotherDaemonsAPIPortAvailable(t *testing.T) {
	t.Parallel()
	// The daemon fixture holds the API socket until a caller takes it. The
	// profiler and the API use that same socket if the old default returns.
	const host = "127.0.0.1"
	apiPort := holdPortOn(t, host)
	apiAddress := net.JoinHostPort(host, strconv.Itoa(apiPort))
	path := filepath.Join(t.TempDir(), "legion.yaml")
	yaml := fmt.Sprintf(`project: DEMO
state_dir: ./state
port: %d
postgres_dsn: postgres://legion@127.0.0.1:5432/legion
dispatch_url: http://127.0.0.1:8080
dispatch_token_file: ./dispatch-token
projects:
  DEMO: {}
gates:
  design: root-issues
github_apps:
  implement: {app_id: "1", private_key: implement-test-key}
  review: {app_id: "2", private_key: review-test-key}
nats_urls: [nats://127.0.0.1:4222]
`, apiPort-2)
	if err := os.WriteFile(path, []byte(yaml), 0o600); err != nil {
		t.Fatalf("write legion.yaml: %v", err)
	}
	cfg, err := config.Load(path, func(string) string { return "" })
	if err != nil {
		t.Fatalf("load legion.yaml: %v", err)
	}
	_, stop := startConfiguredProfiler(t.Context(), cfg.ProfilerPort, cfg.WorkerStreamPort, quietLogger(),
		func(network, address string) (net.Listener, error) {
			if address != apiAddress {
				t.Errorf("profiler tried to listen on %s %s with profiler_port omitted", network, address)
			}
			return heldListen(network, address)
		})
	defer stop()

	api, err := heldListen("tcp", apiAddress)
	if err != nil {
		t.Fatalf("profiler took the other daemon's API socket at %s: %v", apiAddress, err)
	}
	defer api.Close()
}

func TestProfilerStartsOnlyAfterProjectHold(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	cfg.ProfilerPort = holdPortOn(t, "127.0.0.1")
	addresses := make(chan string, 1)
	first := fakeRuntime(fake.NewRuntime(), &built{})
	first.profilerListen = func(network, address string) (net.Listener, error) {
		listener, err := heldListen(network, address)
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
	cfg.ProfilerPort = holdPortOn(t, "127.0.0.1")
	var bound, closed atomic.Bool
	releaseResult := make(chan bool, 1)
	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.profilerListen = func(network, address string) (net.Listener, error) {
		listener, err := heldListen(network, address)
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

func TestDaemonServesWithProfilerWorkerPortCollision(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	cfg.WorkerStreamPort = 12345
	cfg.ProfilerPort = cfg.WorkerStreamPort
	var called atomic.Bool
	o := fakeRuntime(fake.NewRuntime(), &built{})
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
