package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/control"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/registry"
	"github.com/sjawhar/legion/daemon/internal/statelock"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestAReusedProcessIDIsNeverSignalled(t *testing.T) {
	// Not parallel: the registry home is process-wide.
	path := legionState(t)
	dir := t.TempDir()
	binary := filepath.Join(dir, "legiond")
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Link(executable, binary); err != nil {
		data, err := os.ReadFile(executable)
		if err != nil {
			t.Fatal(err)
		}
		if err := execfile.Write(binary, data, 0700); err != nil {
			t.Fatal(err)
		}
	}
	child := exec.Command(binary, "-test.run=^TestReusedPIDChild$")
	child.Env = append(os.Environ(), "CONTROL_PID_CHILD="+dir)
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = child.Process.Kill(); _ = child.Wait() })
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for {
		if _, err := os.Stat(filepath.Join(dir, "ready")); err == nil {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("child did not become ready")
		case <-time.After(10 * time.Millisecond):
		}
	}
	pid := child.Process.Pid
	realStart, err := registry.ProcessStart(pid)
	if err != nil {
		t.Fatal(err)
	}
	claim(t, path, registry.Entry{Team: "LEGION", PID: pid, StateDir: dir, ProcessStart: "linux:wrong:1", Control: filepath.Join(dir, "no.sock")})
	var out, stderr bytes.Buffer
	code := stopLegion(legionConfig(t, "LEGION", 13370), &out, &stderr)
	if code != 0 || !strings.Contains(out.String(), "not running") {
		t.Fatalf("stop = %d, %q, %q", code, out.String(), stderr.String())
	}
	if !registry.Alive(registry.Entry{PID: pid, ProcessStart: realStart}) {
		t.Fatal("unrelated process exited")
	}
	if _, found, err := registry.Find(path, "LEGION"); err != nil || found {
		t.Fatalf("entry after stop: found=%v err=%v", found, err)
	}
	if testwait.Holds(testwait.Bounded(t, 200*time.Millisecond, 30*time.Second), testwait.Poll, func() bool {
		_, err := os.Stat(filepath.Join(dir, "sigterm"))
		return err == nil
	}) {
		t.Fatal("child recorded SIGTERM")
	}
}

func TestReusedPIDChild(t *testing.T) {
	t.Parallel()
	dir := os.Getenv("CONTROL_PID_CHILD")
	if dir == "" {
		return
	}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGTERM)
	defer signal.Stop(signals)
	if err := os.WriteFile(filepath.Join(dir, "ready"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	<-signals
	if err := os.WriteFile(filepath.Join(dir, "sigterm"), nil, 0600); err != nil {
		t.Fatal(err)
	}
}

// kept for one release: registry-legacy-process-identity
func TestAnEntryOfThePreviousReleaseIsReportedAndNeverSignalled(t *testing.T) {
	// Not parallel: the registry home is process-wide.
	path := legionState(t)
	pid := runningLegion(t)
	start, err := registry.ProcessStart(pid)
	if err != nil {
		t.Fatal(err)
	}
	claim(t, path, registry.Entry{Team: "LEGION", PID: pid})
	var out, stderr bytes.Buffer
	code := stopLegion(legionConfig(t, "LEGION", 13370), &out, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "previous release") || !strings.Contains(stderr.String(), "supervisor") || !strings.Contains(stderr.String(), "signals no process") {
		t.Fatalf("stop = %d, %q, %q", code, out.String(), stderr.String())
	}
	assertProcessStaysAlive(t, pid, start)
	started := observeRestartStart(t)
	stderr.Reset()
	if code := runRestart(context.Background(), "LEGION", &stderr); code != 1 || !strings.Contains(stderr.String(), "previous release") {
		t.Fatalf("legacy restart = %d, %q", code, stderr.String())
	}
	if *started {
		t.Fatal("legacy restart started a replacement")
	}
	assertProcessStaysAlive(t, pid, start)
	if _, found, err := registry.Find(path, "LEGION"); err != nil || !found {
		t.Fatalf("legacy entry found=%v err=%v", found, err)
	}
}

func TestAnUnreachableCurrentControlEndpointDoesNotSignal(t *testing.T) {
	// Not parallel: the registry home is process-wide.
	path := legionState(t)
	pid := runningLegion(t)
	start, err := registry.ProcessStart(pid)
	if err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(testtmp.Dir(t, control.SocketName), control.SocketName)
	claim(t, path, registry.Entry{Team: "LEGION", PID: pid, StateDir: filepath.Dir(socket), ProcessStart: start, Control: socket})
	var out, stderr bytes.Buffer
	code := stopLegion(legionConfig(t, "LEGION", 13370), &out, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), socket) || !strings.Contains(stderr.String(), "connect:") || !strings.Contains(stderr.String(), "signals no process") {
		t.Fatalf("stop = %d, %q", code, stderr.String())
	}
	assertProcessStaysAlive(t, pid, start)
	started := observeRestartStart(t)
	stderr.Reset()
	if code := runRestart(context.Background(), "LEGION", &stderr); code != 1 || !strings.Contains(stderr.String(), socket) || *started {
		t.Fatalf("unreachable restart = %d, started=%v, %q", code, *started, stderr.String())
	}
	assertProcessStaysAlive(t, pid, start)
}

func assertProcessStaysAlive(t *testing.T, pid int, start string) {
	t.Helper()
	if testwait.Holds(testwait.Bounded(t, 200*time.Millisecond, 30*time.Second), testwait.Poll, func() bool {
		return !registry.Alive(registry.Entry{PID: pid, ProcessStart: start})
	}) {
		t.Fatal("process exited")
	}
}

func TestStopRegisteredRemovesTheEntryWhenTheProcessIsGone(t *testing.T) {
	// Not parallel: the registry home is process-wide.
	path := legionState(t)
	process := exec.Command("/bin/true")
	if err := process.Run(); err != nil {
		t.Fatal(err)
	}
	dir := testtmp.Dir(t, control.SocketName)
	entry := registry.Entry{Team: "LEGION", PID: process.Process.Pid, StateDir: dir,
		ProcessStart: "old-start", Control: filepath.Join(dir, control.SocketName)}
	claim(t, path, entry)
	if gone, err := stopRegistered(context.Background(), entry); err != nil || !gone {
		t.Fatalf("stopRegistered gone=%v: %v", gone, err)
	}
	if _, found, err := registry.Find(path, entry.Team); err != nil || found {
		t.Fatalf("gone entry still present=%v: %v", found, err)
	}
}

func observeRestartStart(t *testing.T) *bool {
	t.Helper()
	old := startRestartedDaemon
	t.Cleanup(func() { startRestartedDaemon = old })
	started := new(bool)
	startRestartedDaemon = func(context.Context, string, io.Writer) int { *started = true; return 0 }
	return started
}

func TestControlEndpointChild(t *testing.T) {
	t.Parallel()
	dir := os.Getenv("CONTROL_ENDPOINT_TEST_CHILD")
	if dir == "" {
		return
	}
	terms := make(chan os.Signal, 1)
	signal.Notify(terms, syscall.SIGTERM)
	defer signal.Stop(terms)
	go func() {
		<-terms
		_ = os.WriteFile(filepath.Join(dir, "sigterm"), nil, 0600)
	}()
	start, err := registry.ProcessStart(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	lock, err := statelock.Acquire(dir, statelock.Holder{PID: os.Getpid(), ProcessStart: start, Project: "LEGION"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Release() }()
	id := control.Identity{Project: "LEGION", PID: os.Getpid(), ProcessStart: start, StateDir: dir, Revision: "child-revision"}
	done := make(chan struct{})
	s, err := control.Listen(dir, id, func() { close(done) })
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	<-done
	if err := os.WriteFile(filepath.Join(dir, "stopped"), []byte("endpoint"), 0600); err != nil {
		t.Fatal(err)
	}
	if os.Getenv("CONTROL_HOLD_STOP") != "" {
		for {
			if _, err := os.Stat(filepath.Join(dir, "release")); err == nil {
				break
			}
			time.Sleep(time.Millisecond)
		}
	}
}

func TestLegionStopAndRestartUseTheIdentityCheckedControlEndpoint(t *testing.T) {
	// Not parallel: the registry home is process-wide.
	path := legionState(t)
	dir := testtmp.Dir(t, control.SocketName)
	cmd := exec.Command(os.Args[0], "-test.run=^TestControlEndpointChild$")
	cmd.Env = append(os.Environ(), "CONTROL_ENDPOINT_TEST_CHILD="+dir, "CONTROL_HOLD_STOP=1")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	socket := filepath.Join(dir, control.SocketName)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var id control.Identity
	for {
		var err error
		id, err = control.Ask(ctx, socket)
		if err == nil {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("child socket: %v", err)
		case <-time.After(10 * time.Millisecond):
		}
	}
	entry := registry.Entry{Team: "OTHER", PID: cmd.Process.Pid, ProcessStart: id.ProcessStart, StateDir: dir, Control: socket, Revision: id.Revision}
	claim(t, path, entry)
	var out, stderr bytes.Buffer
	config := legionConfig(t, "OTHER", 13370)
	if code := stopLegion(config, &out, &stderr); code != 1 || !strings.Contains(stderr.String(), "mismatch") {
		t.Fatalf("mismatch: %d %q", code, stderr.String())
	}
	if err := syscall.Kill(cmd.Process.Pid, 0); err != nil {
		t.Fatalf("mismatch stopped child: %v", err)
	}
	if err := registry.RemoveIf(path, entry); err != nil {
		t.Fatal(err)
	}
	entry.Team = "LEGION"
	entry.Revision = "wrong-revision"
	claim(t, path, entry)
	out.Reset()
	stderr.Reset()
	config = legionConfig(t, "LEGION", 13370)
	if code := stopLegion(config, &out, &stderr); code != 1 || !strings.Contains(stderr.String(), "mismatch") {
		t.Fatalf("revision mismatch: %d %q", code, stderr.String())
	}
	if err := syscall.Kill(cmd.Process.Pid, 0); err != nil {
		t.Fatalf("revision mismatch stopped child: %v", err)
	}
	if found, ok, err := registry.Find(path, "LEGION"); err != nil || !ok || found.Revision != entry.Revision {
		t.Fatalf("revision mismatch entry = %+v, %v, %v", found, ok, err)
	}
	if err := registry.RemoveIf(path, entry); err != nil {
		t.Fatal(err)
	}
	entry.Revision = id.Revision
	claim(t, path, entry)
	out.Reset()
	stderr.Reset()
	config = legionConfig(t, "LEGION", 13370)
	stopped := make(chan int, 1)
	go func() { stopped <- stopLegion(config, &out, &stderr) }()
	for {
		if _, err := os.Stat(filepath.Join(dir, "stopped")); err == nil {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("child did not receive stop")
		case <-time.After(time.Millisecond):
		}
	}
	select {
	case code := <-stopped:
		t.Fatalf("stop returned %d while child was still running", code)
	case <-time.After(50 * time.Millisecond):
	}
	if _, err := os.Stat(filepath.Join(dir, "sigterm")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("child received SIGTERM: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "release"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if code := <-stopped; code != 0 {
		t.Fatalf("stop: %d %q", code, stderr.String())
	}
	if err := <-done; err != nil {
		t.Fatalf("child exit: %v", err)
	}
	t.Run("restart", testRestartStartsTheConfigurationAfterControlStop)
}

func TestAControlSocketPathOverTheLimitIsRefusedBeforeTheStore(t *testing.T) {
	// Not parallel: the registry home is process-wide.
	legionState(t)
	dir := t.TempDir()
	config := legionConfig(t, "LEGION", 13370)
	state := filepath.Join(dir, strings.Repeat("a", 110))
	replaceLine(t, config, "state_dir: ", "state_dir: "+state)
	var stderr bytes.Buffer
	if code := start(context.Background(), config, &stderr); code != 1 || !strings.Contains(stderr.String(), state) || !strings.Contains(stderr.String(), fmt.Sprintf("%d bytes", testtmp.MaxSocketPath)) {
		t.Fatalf("start = %d, stderr %q; want the socket path and limit", code, stderr.String())
	}
}

func testRestartStartsTheConfigurationAfterControlStop(t *testing.T) {
	// Not parallel: the registry home and start hook are process-wide.
	path := legionState(t)
	dir := testtmp.Dir(t, control.SocketName)
	cmd := exec.Command(os.Args[0], "-test.run=^TestControlEndpointChild$")
	cmd.Env = append(os.Environ(), "CONTROL_ENDPOINT_TEST_CHILD="+dir, "CONTROL_HOLD_STOP=1")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	socket := filepath.Join(dir, control.SocketName)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var id control.Identity
	for {
		var err error
		id, err = control.Ask(ctx, socket)
		if err == nil {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("child socket: %v", err)
		case <-time.After(10 * time.Millisecond):
		}
	}
	config := filepath.Join(dir, "the-recorded-config.yaml")
	entry := registry.Entry{Team: "LEGION", PID: cmd.Process.Pid, ProcessStart: id.ProcessStart, StateDir: dir, Control: socket, Revision: id.Revision, ConfigPath: config}
	claim(t, path, entry)
	old := startRestartedDaemon
	t.Cleanup(func() { startRestartedDaemon = old })
	var started string
	startRestartedDaemon = func(_ context.Context, path string, _ io.Writer) int {
		if registry.Alive(entry) {
			t.Error("replacement started while the previous process was alive")
			return 1
		}
		lock, err := statelock.Acquire(dir, statelock.Holder{PID: os.Getpid(), Project: "NEXT"})
		if err != nil {
			t.Errorf("replacement started before state lock was released: %v", err)
			return 1
		}
		if err := lock.Release(); err != nil {
			t.Error(err)
			return 1
		}
		started = path
		return 0
	}
	var stdout, stderr bytes.Buffer
	restarted := make(chan int, 1)
	go func() { restarted <- run(ctx, []string{"legion", "restart", "LEGION"}, &stdout, &stderr) }()
	for {
		if _, err := os.Stat(filepath.Join(dir, "stopped")); err == nil {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("restart did not reach control endpoint")
		case <-time.After(time.Millisecond):
		}
	}
	select {
	case code := <-restarted:
		t.Fatalf("restart returned %d before process exit", code)
	case <-time.After(50 * time.Millisecond):
	}
	if _, err := os.Stat(filepath.Join(dir, "sigterm")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("restart sent SIGTERM: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "release"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if code := <-restarted; code != 0 {
		t.Fatalf("restart = %d: %s", code, stderr.String())
	}
	if err := <-done; err != nil {
		t.Fatalf("child: %v", err)
	}
	if started != config {
		t.Fatalf("restart started %q, want %q", started, config)
	}
	if data, err := os.ReadFile(filepath.Join(dir, "stopped")); err != nil || string(data) != "endpoint" {
		t.Fatalf("stop marker %q: %v", data, err)
	}
}

func TestAStaleSocketOfACrashedDaemonIsReplacedOnlyUnderTheLock(t *testing.T) {
	// Not parallel: the registry home is process-wide.
	legionState(t)
	dir := testtmp.Dir(t, control.SocketName)
	lock, err := statelock.Acquire(dir, statelock.Holder{PID: os.Getpid(), Project: "FIRST"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Release() }()
	id := control.Identity{Project: "FIRST", PID: os.Getpid(), StateDir: dir}
	server, err := control.Listen(dir, id, func() {})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = server.Close() }()
	config := legionConfig(t, "SECOND", 13370)
	replaceLine(t, config, "state_dir: ", "state_dir: "+dir)
	var stderr bytes.Buffer
	if code := start(context.Background(), config, &stderr); code != 1 || !strings.Contains(stderr.String(), "FIRST") {
		t.Fatalf("second start = %d: %s", code, stderr.String())
	}
	got, err := control.Ask(context.Background(), filepath.Join(dir, control.SocketName))
	if err != nil || got != id {
		t.Fatalf("first endpoint after second start = %+v, %v", got, err)
	}
}

func TestASecondDaemonOnOneStateDirectoryIsRefused(t *testing.T) {
	// Not parallel: the registry home is process-wide.
	legions := legionState(t)
	dsn := testpg.Clone(t, "state_lock")
	plantBrokenSidecars(t, legions)
	_, natsURL := testnats.StartInProcess(t)
	dir := testtmp.Dir(t, control.SocketName)
	home := t.TempDir()
	plugins := filepath.Join(home, ".omp", "plugins", "node_modules", "@sjawhar")
	for _, plugin := range []string{"pi-legion", "pi-envoy"} {
		p := filepath.Join(plugins, plugin)
		if err := os.MkdirAll(p, 0700); err != nil {
			t.Fatal(err)
		}
		manifest := fmt.Sprintf(`{"name":"@sjawhar/%s","version":"1.0.0","legion":{"daemonApiVersion":%d}}`, plugin, api.DaemonAPIVersion())
		if err := os.WriteFile(filepath.Join(p, "package.json"), []byte(manifest), 0600); err != nil {
			t.Fatal(err)
		}
	}
	omp := filepath.Join(home, "omp")
	script := "#!/bin/sh\nif [ \"$1\" = models ]; then\n" +
		"echo LEGION_PLUGIN_LOADED=yes >&2\n" +
		"echo \"LEGION_PLUGIN_LOADED_FROM=file://$HOME/.omp/plugins/node_modules/@sjawhar/pi-legion/dist/legion.js\" >&2\n" +
		"echo LEGION_PLUGIN_ENVOY_INTERFACE=1 >&2\n" +
		"echo LEGION_ENVOY_INTERFACE=1 >&2\n" +
		"echo \"LEGION_ENVOY_LOADED_FROM=file://$HOME/.omp/plugins/node_modules/@sjawhar/pi-envoy/dist/envoy.js\" >&2\n" +
		"[ -z \"$LEGION_PROMPT_AGENTS\" ] || echo LEGION_PROMPT_AGENTS=resolved >&2\n" +
		"[ -z \"$LEGION_PROMPT_AGENTS\" ] || echo LEGION_AGENT_MODELS=resolved >&2\n" +
		"[ -z \"$LEGION_PROMPT_SKILLS\" ] || echo LEGION_PROMPT_SKILLS=resolved >&2\nexit 0\nfi\nexit 1\n"
	if err := execfile.Write(omp, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	token := filepath.Join(home, "operator-token")
	if err := os.WriteFile(token, []byte("operator-token\n"), 0600); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	fd, err := listener.(*net.TCPListener).File()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = fd.Close() }()
	defer func() { _ = listener.Close() }()
	config := filepath.Join(home, "first.yaml")
	body := fmt.Sprintf("project: FIRST\nport: %d\npostgres_dsn: %s\nstate_dir: %s\noperator_token_file: %s\nnats_urls: [%s]\n", port, dsn, dir, token, natsURL)
	if err := os.WriteFile(config, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	log, err := os.Create(filepath.Join(home, "daemon.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = log.Close() }()
	binary := buildLegion(t)
	cmd := exec.Command(binary, "start", "--config", config)
	cmd.Env = append(os.Environ(), "HOME="+home, "LEGION_OMP_PATH="+omp, "LEGION_LISTEN_FD=3")
	cmd.ExtraFiles = []*os.File{fd}
	cmd.Stderr = log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	health := fmt.Sprintf("http://127.0.0.1:%d/healthz", port)
	probe := &http.Client{Timeout: time.Second}
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, health, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := probe.Do(req)
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				break
			}
		}
		select {
		case err := <-done:
			data, _ := os.ReadFile(log.Name())
			t.Fatalf("first daemon exited before health: %v\n%s", err, data)
		case <-ctx.Done():
			data, _ := os.ReadFile(log.Name())
			t.Fatalf("first daemon did not become healthy: %v\n%s", ctx.Err(), data)
		case <-time.After(50 * time.Millisecond):
		}
	}
	for _, args := range [][]string{{"status", "FIRST"}, {"legions", "--json"}} {
		read := exec.CommandContext(ctx, binary, args...)
		read.Env = append(os.Environ(), "HOME="+home)
		output, err := read.CombinedOutput()
		if err != nil || !strings.Contains(string(output), "FIRST") {
			t.Fatalf("legion %v = %v, %s", args, err, output)
		}
		if args[0] == "status" && !strings.Contains(string(output), "healthy") {
			t.Fatalf("status did not report a healthy daemon: %s", output)
		}
		if args[0] == "legions" {
			var entries []map[string]any
			if err := json.Unmarshal(output, &entries); err != nil || len(entries) != 4 {
				t.Fatalf("legions did not enumerate the three broken entries and FIRST: %v, %s", err, output)
			}
		}
	}
	second := filepath.Join(home, "second.yaml")
	if err := os.WriteFile(second, []byte(strings.Replace(body, "project: FIRST", "project: SECOND", 1)), 0600); err != nil {
		t.Fatal(err)
	}
	otherState := t.TempDir()
	other := exec.CommandContext(ctx, binary, "start", "--config", second)
	other.Env = append(os.Environ(), "HOME="+home, "LEGION_OMP_PATH="+omp, "XDG_STATE_HOME="+otherState)
	output, err := other.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 || !strings.Contains(string(output), fmt.Sprintf("pid %d", cmd.Process.Pid)) || strings.Contains(string(output), "took its project's hold") {
		t.Fatalf("second daemon = %v, %s", err, output)
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err == nil {
		t.Fatal("crashed daemon exited successfully")
	}
	for _, name := range []string{statelock.FileName, control.SocketName} {
		if _, err := os.Lstat(filepath.Join(dir, name)); err != nil {
			t.Fatalf("crash left no %s: %v", name, err)
		}
	}
	replacement := exec.Command(binary, "start", "--config", second)
	replacement.Env = append(os.Environ(), "HOME="+home, "LEGION_OMP_PATH="+omp, "LEGION_LISTEN_FD=3")
	replacement.ExtraFiles = []*os.File{fd}
	replacement.Stderr = log
	if err := replacement.Start(); err != nil {
		t.Fatal(err)
	}
	replacementDone := make(chan error, 1)
	go func() { replacementDone <- replacement.Wait() }()
	t.Cleanup(func() { _ = replacement.Process.Kill() })
	for {
		id, err := control.Ask(ctx, filepath.Join(dir, control.SocketName))
		if err == nil && id.Project == "SECOND" && id.PID == replacement.Process.Pid {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, health, nil)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := probe.Do(req)
			if err == nil {
				_ = resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					break
				}
			}
		}
		select {
		case err := <-replacementDone:
			data, _ := os.ReadFile(log.Name())
			t.Fatalf("replacement exited before health: %v\n%s", err, data)
		case <-ctx.Done():
			data, _ := os.ReadFile(log.Name())
			t.Fatalf("replacement did not become healthy: %v\n%s", ctx.Err(), data)
		case <-time.After(50 * time.Millisecond):
		}
	}
	stop := exec.CommandContext(ctx, binary, "stop", "--config", second)
	stop.Env = append(os.Environ(), "HOME="+home)
	if output, err := stop.CombinedOutput(); err != nil || !strings.Contains(string(output), "stopped") {
		t.Fatalf("legion stop = %v, %s", err, output)
	}
	if err := <-replacementDone; err != nil {
		data, _ := os.ReadFile(log.Name())
		t.Fatalf("replacement stopped: %v\n%s", err, data)
	}
}

func plantBrokenSidecars(t *testing.T, registryPath string) {
	t.Helper()
	dirs := []string{t.TempDir(), t.TempDir(), t.TempDir()}
	for i, dir := range dirs {
		e := registry.Entry{Team: fmt.Sprintf("BROKEN%d", i), PID: -10 - i, StateDir: dir,
			StartedAt: time.Now().UTC(), ProcessStart: "unrelated", Control: filepath.Join(dir, "legiond.sock")}
		claim(t, registryPath, e)
	}
	paths := make([]string, len(dirs))
	for i, dir := range dirs {
		matches, err := filepath.Glob(filepath.Join(dir, ".legion-identity-*.json"))
		if err != nil || len(matches) != 1 {
			t.Fatalf("sidecars in %s = %v, %v", dir, matches, err)
		}
		paths[i] = matches[0]
	}
	if err := os.WriteFile(paths[0], nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(dirs[1], dirs[1]+"-old"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dirs[1] + "-old") })
	if err := os.WriteFile(dirs[1], []byte("file"), 0600); err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() == 0 {
		t.Log("root can read a mode-000 directory; the other sidecar cases still run")
		return
	}
	if err := os.Chmod(dirs[2], 0000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dirs[2], 0700) })
	if _, err := os.ReadFile(paths[2]); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("unreadable sidecar control: %v", err)
	}
}
