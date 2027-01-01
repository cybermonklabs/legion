package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestMain(m *testing.M) { os.Exit(cmdtest.Run(func() int { return mergewindowtest.Main(m) })) }

func servedAddress(t *testing.T, process *cmdtest.Process) string {
	t.Helper()
	var address string
	testwait.Until(t, "the worker's listening address", func() (string, bool) {
		for line := range strings.SplitSeq(process.Output.String(), "\n") {
			var entry struct{ Message, Address string }
			if json.Unmarshal([]byte(line), &entry) == nil && entry.Message == "merge window: the worker serves" {
				address = entry.Address
				return line, true
			}
		}
		return process.Output.String(), false
	})
	return address
}

func TestWorkerReportsThePortItActuallyServes(t *testing.T) {
	binary := cmdtest.Build(t, "merge-window")
	cmd := exec.Command(binary)
	cmd.Env = []string{"MERGE_WINDOW_LISTEN=127.0.0.1:0", "MERGE_WINDOW_GIT_DIR=" + t.TempDir(), "MERGE_WINDOW_PARALLEL=1"}
	process := cmdtest.Start(t, "conflict worker", cmd)
	address := servedAddress(t, process)
	_, port, err := net.SplitHostPort(address)
	if err != nil || port == "0" || port == "" {
		t.Fatalf("worker reported %q, want its bound nonzero port: %v", address, err)
	}
	response, err := http.Get("http://" + address + "/livez")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, response.Body)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("worker /livez: %s", response.Status)
	}
	process.Terminate(t)
	process.WaitExit(t, "SIGTERM")
}

// TestTheWorkersGitReachesAnHTTPSOriginThroughItsRelay: the worker's git reaches an https origin
// through the relay, which logs a line for each connection to the origin that it gives up.
func TestTheWorkersGitReachesAnHTTPSOriginThroughItsRelay(t *testing.T) {
	t.Parallel()
	origin, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = origin.Close() })
	go func() {
		for {
			conn, err := origin.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()
	cmd := exec.Command(cmdtest.Build(t, "merge-window"))
	cmd.Env = []string{"MERGE_WINDOW_LISTEN=127.0.0.1:0", "MERGE_WINDOW_GIT_DIR=" + t.TempDir(), "MERGE_WINDOW_PARALLEL=1",
		"MERGE_WINDOW_ORIGIN=https://" + origin.Addr().String(), "PATH=" + os.Getenv("PATH")}
	process := cmdtest.Start(t, "conflict worker", cmd)
	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	const base, head = "1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222"
	res, err := conflicts.NewClient("http://"+servedAddress(t, process), &http.Client{Transport: transport}).
		Conflicts(testwait.Context(t), conflicts.Request{Repo: "o/r", Base: base, Questions: []conflicts.Question{{Head: head, Protected: base}}})
	if err != nil || len(res.Answers) != 1 || res.Answers[0].Verdict != conflicts.VerdictError {
		t.Fatalf("a question to an origin that closes each connection: %+v (%v), want an error answer", res.Answers, err)
	}
	relayLines := []string{"merge window: the relay could not open a connection to the origin",
		"merge window: the origin left a new connection without an answer", "merge window: the origin closed a new connection without an answer"}
	testwait.Until(t, "a line of the worker's relay", func() (string, bool) {
		for line := range strings.SplitSeq(process.Output.String(), "\n") {
			var entry struct{ Message string }
			if json.Unmarshal([]byte(line), &entry) == nil && slices.Contains(relayLines, entry.Message) {
				return line, true
			}
		}
		return process.Output.String(), false
	})
}

// TestTheWorkerStopsWhenItsRelayStops: every fetch of a worker whose relay has stopped fails, so the
// worker stops with the relay's error, as it does with its own server's.
func TestTheWorkerStopsWhenItsRelayStops(t *testing.T) {
	t.Parallel()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	relayStopped := make(chan error, 1)
	relayStopped <- errors.New("the relay to the origin github.com:443 stopped: accept: the listener broke")
	served := make(chan error, 1)
	go func() {
		served <- serve(ctx, &http.Server{Handler: http.NotFoundHandler(), ReadHeaderTimeout: time.Second}, listener, relayStopped)
	}()
	err, returned := testwait.Within(served, 10*time.Second)
	if !returned || err == nil || !strings.Contains(err.Error(), "the relay to the origin github.com:443 stopped") {
		t.Fatalf("serve returned %v (%t) within 10s of its relay's stop, want the relay's error", err, returned)
	}
}

// TestTheWorkerEndsItsMaintenancePassWhenItStops: no interrupt from a terminal reaches the git of a
// maintenance pass, whose process group is its own, so serve ends the pass when the worker stops and
// waits for it, here a pass whose git waits for the lock of the repository's packed refs.
func TestTheWorkerEndsItsMaintenancePassWhenItStops(t *testing.T) {
	t.Parallel()
	o := mergewindowtest.NewOrigin(t)
	base := o.SHA("main")
	gitDir := t.TempDir()
	handler := conflicts.NewHandler(gitDir, o.URL(), 1)
	t.Cleanup(func() {
		conflicts.EndMaintenance(handler)
		conflicts.WaitMaintenance(handler)
	})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	t.Cleanup(stop)
	served := make(chan error, 1)
	go func() {
		served <- serve(ctx, &http.Server{Handler: handler, ReadHeaderTimeout: time.Second}, listener, nil)
	}()
	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	client := conflicts.NewClient("http://"+listener.Addr().String(), &http.Client{Transport: transport})
	forward := func() {
		t.Helper()
		r, err := client.ForwardMerges(testwait.Context(t), conflicts.ForwardMergeRequest{Repo: "o/r", Base: base, Pairs: []conflicts.ForwardMergePair{{From: base, To: base}}})
		if err != nil {
			t.Fatal(err)
		}
		if r.Answers[0].Error != "" {
			t.Fatalf("pair %s: %s", base, r.Answers[0].Error)
		}
	}
	forward()
	repository := filepath.Join(gitDir, "o", "r")
	o.Git(t, repository, "config", "--file", filepath.Join(repository, "config"), "core.packedRefsTimeout", "-1")
	if err := os.WriteFile(filepath.Join(repository, "packed-refs.lock"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := conflicts.MaintainAfter(handler, "o/r", 1); err != nil {
		t.Fatal(err)
	}
	forward()
	stop()
	if err, returned := testwait.Within(served, 20*time.Second); !returned || err != nil {
		t.Fatalf("serve returned %v (%t) within 20s of the worker's stop, want nil", err, returned)
	}
	if st, ok := conflicts.Stats(handler, "o/r"); !ok || len(st.Maintenance) != 1 || st.Maintenance[0].Error == "" {
		t.Fatalf("maintenance stats = %+v (ok=%v) once serve returned, want 1 pass that the worker's stop ended", st.Maintenance, ok)
	}
}

// A plain-http origin carries each request's fetch token in the clear, so the worker refuses one
// whose host is not loopback before it listens.
func TestWorkerRefusesAPlainHTTPOriginOffLoopback(t *testing.T) {
	t.Setenv("MERGE_WINDOW_LISTEN", "127.0.0.1:0")
	t.Setenv("MERGE_WINDOW_GIT_DIR", t.TempDir())
	for _, origin := range []string{"http://github.com", "http://10.0.0.7:8080"} {
		t.Setenv("MERGE_WINDOW_ORIGIN", origin)
		if err := run(); err == nil || !strings.Contains(err.Error(), "loopback") {
			t.Fatalf("origin %s: %v, want a refusal naming loopback", origin, err)
		}
	}
}

// TestWorkerRefusesAnOriginThatDoesNotParseBeforeItListens: git fails each fetch from an origin that
// does not parse while the worker's /livez answers, so the worker refuses such an origin at its start.
func TestWorkerRefusesAnOriginThatDoesNotParseBeforeItListens(t *testing.T) {
	t.Setenv("MERGE_WINDOW_LISTEN", "no-port")
	t.Setenv("MERGE_WINDOW_GIT_DIR", t.TempDir())
	for _, origin := range []string{"https://github.com:bad", "https://github.com\n"} {
		t.Setenv("MERGE_WINDOW_ORIGIN", origin)
		if err := run(); err == nil || !strings.Contains(err.Error(), "the origin does not parse") {
			t.Errorf("origin %q: %v, want a refusal of the origin, which comes before the listen address's", origin, err)
		}
	}
}

func TestWorkerRefusesASubBatchCountThatIsNotAPositiveInteger(t *testing.T) {
	t.Setenv("MERGE_WINDOW_LISTEN", "no-port")
	t.Setenv("MERGE_WINDOW_GIT_DIR", t.TempDir())
	t.Setenv("MERGE_WINDOW_PARALLEL", "1")
	t.Setenv("MERGE_WINDOW_ORIGIN", "https://github.com")
	for _, value := range []string{"0", "-1", "x", "1.5", " 2"} {
		t.Setenv("MERGE_WINDOW_SUB_BATCHES", value)
		if err := run(); err == nil || !strings.Contains(err.Error(), "MERGE_WINDOW_SUB_BATCHES must be a positive integer") {
			t.Errorf("MERGE_WINDOW_SUB_BATCHES=%q: %v, want a refusal naming the setting", value, err)
		}
	}
	t.Setenv("MERGE_WINDOW_SUB_BATCHES", "2")
	if err := run(); err == nil || !strings.Contains(err.Error(), "no-port") {
		t.Errorf("MERGE_WINDOW_SUB_BATCHES=2: %v, want it taken and the listen address refused", err)
	}
}

func TestWorkerRefusesAGitDirectoryWithAColonBeforeItListens(t *testing.T) {
	t.Setenv("MERGE_WINDOW_LISTEN", "no-port")
	within := filepath.Join(t.TempDir(), "a:b")
	if err := os.Mkdir(within, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(within)
	for _, gitDir := range []string{filepath.Join(t.TempDir(), "git:dir"), "clones"} {
		t.Setenv("MERGE_WINDOW_GIT_DIR", gitDir)
		if err := run(); err == nil || !strings.Contains(err.Error(), "MERGE_WINDOW_GIT_DIR") || !strings.Contains(err.Error(), "colon") {
			t.Errorf("git directory %s in %s: %v, want a refusal naming MERGE_WINDOW_GIT_DIR and the colon", gitDir, within, err)
		}
	}
	t.Setenv("MERGE_WINDOW_GIT_DIR", t.TempDir())
	if err := run(); err == nil || !strings.Contains(err.Error(), "no-port") {
		t.Errorf("a git directory with no colon: %v, want the refusal of the listen address, which comes after it", err)
	}
}
