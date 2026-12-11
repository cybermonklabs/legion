package daemon

import (
	"bytes"
	"errors"
	"net"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestProfilerStartsOnlyAfterProjectHold(t *testing.T) {
	t.Parallel()
	available, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := available.Addr().(*net.TCPAddr).Port
	if err := available.Close(); err != nil {
		t.Fatal(err)
	}
	cfg := testConfig(t)
	cfg.ProfilerPort = port
	startDaemon(t, cfg, fakeRuntime(fake.NewRuntime(), &built{}))
	client := &http.Client{Transport: &http.Transport{Proxy: nil}, Timeout: time.Second}
	response, err := client.Get("http://127.0.0.1:" + strconv.Itoa(port) + "/debug/pprof/")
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

func TestProfilerStopsBeforeProjectHoldRelease(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	profilerAddress := make(chan string, 1)
	releaseResult := make(chan error, 1)
	continueRelease := make(chan struct{})
	defer close(continueRelease)
	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.profilerListen = func(network, _ string) (net.Listener, error) {
		listener, err := net.Listen(network, "127.0.0.1:0")
		if err == nil {
			profilerAddress <- listener.Addr().String()
		}
		return listener, err
	}
	o.holdStep = func(step string) {
		if step != "release" {
			return
		}
		listener, err := net.Listen("tcp4", <-profilerAddress)
		releaseResult <- err
		if err == nil {
			defer func() { _ = listener.Close() }()
		}
		<-continueRelease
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
	if err := testwait.Receive(t, "profiler port at project hold release", releaseResult); err != nil {
		t.Fatalf("profiler port still held at project hold release: %v", err)
	}
}

func TestDaemonServesWithDefaultProfilerCollision(t *testing.T) {
	t.Parallel()
	available, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := available.Addr().(*net.TCPAddr).Port
	if err := available.Close(); err != nil {
		t.Fatal(err)
	}
	cfg := testConfig(t)
	cfg.WorkerStreamPort = port
	cfg.ProfilerPort = port
	var logs bytes.Buffer
	boot := startBoot(t, cfg, fakeRuntime(fake.NewRuntime(), &built{}), bufferedLogger(&logs))
	if err := testwait.Receive(t, "the serving daemon", boot.answers); !errors.Is(err, errServed) {
		t.Fatalf("daemon = %v, want serving", err)
	}
	probe, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		t.Fatalf("the profiler occupied the disabled port: %v", err)
	}
	if err := probe.Close(); err != nil {
		t.Fatal(err)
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
