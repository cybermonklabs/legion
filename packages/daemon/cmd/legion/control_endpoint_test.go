package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/app/legiontest"
	"github.com/sjawhar/legion/daemon/internal/control"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/registry"
	"github.com/sjawhar/legion/daemon/internal/statelock"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestAReusedProcessIDIsNeverSignalled(t *testing.T) {
	// Not parallel: the registry home is process-wide.
	path := legiontest.LegionState(t)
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
	child.Env = append(unshardedTestChildEnv(child), "CONTROL_PID_CHILD="+dir)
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
	code := stopLegion(legiontest.LegionConfig(t, "LEGION", 13370), &out, &stderr)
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
	path := legiontest.LegionState(t)
	pid := runningLegion(t)
	start, err := registry.ProcessStart(pid)
	if err != nil {
		t.Fatal(err)
	}
	claim(t, path, registry.Entry{Team: "LEGION", PID: pid})
	var out, stderr bytes.Buffer
	code := stopLegion(legiontest.LegionConfig(t, "LEGION", 13370), &out, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "previous release") || !strings.Contains(stderr.String(), "supervisor") || !strings.Contains(stderr.String(), "signals no process") {
		t.Fatalf("stop = %d, %q, %q", code, out.String(), stderr.String())
	}
	assertProcessStaysAlive(t, pid, start)
	assertRestartRefused(t, "LEGION", "previous release")
	assertProcessStaysAlive(t, pid, start)
	if _, found, err := registry.Find(path, "LEGION"); err != nil || !found {
		t.Fatalf("legacy entry found=%v err=%v", found, err)
	}
}

func TestAnUnreachableCurrentControlEndpointDoesNotSignal(t *testing.T) {
	// Not parallel: the registry home is process-wide.
	path := legiontest.LegionState(t)
	pid := runningLegion(t)
	start, err := registry.ProcessStart(pid)
	if err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(testtmp.Dir(t, control.SocketName), control.SocketName)
	claim(t, path, registry.Entry{Team: "LEGION", PID: pid, StateDir: filepath.Dir(socket), ProcessStart: start, Control: socket})
	var out, stderr bytes.Buffer
	code := stopLegion(legiontest.LegionConfig(t, "LEGION", 13370), &out, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), socket) || !strings.Contains(stderr.String(), "connect:") || !strings.Contains(stderr.String(), "signals no process") {
		t.Fatalf("stop = %d, %q", code, stderr.String())
	}
	assertProcessStaysAlive(t, pid, start)
	assertRestartRefused(t, "LEGION", socket)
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
	path := legiontest.LegionState(t)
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
	if os.Getenv("CONTROL_REPORT_DOWNGRADE") != "" {
		s.SetReportDowngrade(func(context.Context) error {
			if _, err := os.Stat(filepath.Join(dir, "reports-drained")); err != nil {
				return errors.New("there is still an accepted report")
			}
			return os.WriteFile(filepath.Join(dir, "report-admission-closed"), nil, 0600)
		}, func(context.Context) error {
			err := os.Remove(filepath.Join(dir, "report-admission-closed"))
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		})
	}
	<-done
	if err := os.WriteFile(filepath.Join(dir, "stopped"), []byte("endpoint"), 0600); err != nil {
		t.Fatal(err)
	}
	if os.Getenv("CONTROL_HOLD_STOP") != "" {
		if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
			t.Fatal(err)
		}
	}
}

func TestLegionStopAndRestartUseTheIdentityCheckedControlEndpoint(t *testing.T) {
	// Not parallel: the registry home is process-wide.
	path := legiontest.LegionState(t)
	dir := testtmp.Dir(t, control.SocketName)
	cmd := exec.Command(os.Args[0], "-test.run=^TestControlEndpointChild$")
	cmd.Env = append(unshardedTestChildEnv(cmd), "CONTROL_ENDPOINT_TEST_CHILD="+dir, "CONTROL_HOLD_STOP=1")
	release, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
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
	config := legiontest.LegionConfig(t, "OTHER", 13370)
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
	config = legiontest.LegionConfig(t, "LEGION", 13370)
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
	config = legiontest.LegionConfig(t, "LEGION", 13370)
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
	if err := release.Close(); err != nil {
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

func TestRestartWithoutLegiondLeavesDaemonRunning(t *testing.T) {
	// Not parallel: the registry home is process-wide.
	path := legiontest.LegionState(t)
	dir := testtmp.Dir(t, control.SocketName)
	binary := legionForForwardTest(t)
	child := exec.Command(os.Args[0], "-test.run=^TestControlEndpointChild$")
	child.Env = append(unshardedTestChildEnv(child), "CONTROL_ENDPOINT_TEST_CHILD="+dir)
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- child.Wait() }()
	t.Cleanup(func() { _ = child.Process.Kill() })
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	socket := filepath.Join(dir, control.SocketName)
	var id control.Identity
	for {
		var err error
		id, err = control.Ask(ctx, socket)
		if err == nil {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("child control endpoint: %v", err)
		case <-time.After(10 * time.Millisecond):
		}
	}
	entry := registry.Entry{Team: "LEGION", PID: child.Process.Pid, ProcessStart: id.ProcessStart, StateDir: dir, Control: socket, Revision: id.Revision, ConfigPath: legiontest.LegionConfig(t, "LEGION", 13370)}
	claim(t, path, entry)
	restart := exec.CommandContext(ctx, binary, "restart", "LEGION")
	restart.Env = append(os.Environ(), "PATH="+filepath.Dir(binary))
	out, err := restart.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "legiond") {
		t.Fatalf("restart = %v, %s", err, out)
	}
	select {
	case err := <-done:
		t.Fatalf("missing legiond stopped daemon: %v", err)
	default:
	}
	if _, err := control.Ask(ctx, socket); err != nil {
		t.Fatalf("daemon no longer answers: %v", err)
	}
}

func TestAControlSocketPathOverTheLimitIsRefusedBeforeTheStore(t *testing.T) {
	// Not parallel: the registry home is process-wide.
	legiontest.LegionState(t)
	dir := t.TempDir()
	config := legiontest.LegionConfig(t, "LEGION", 13370)
	state := filepath.Join(dir, strings.Repeat("a", 110))
	replaceLine(t, config, "state_dir: ", "state_dir: "+state)
	var stderr bytes.Buffer
	if code := runDaemon(t, context.Background(), []string{"legion", "start", "--config", config}, io.Discard, &stderr); code != 1 || !strings.Contains(stderr.String(), state) || !strings.Contains(stderr.String(), fmt.Sprintf("%d bytes", testtmp.MaxSocketPath)) {
		t.Fatalf("start = %d, stderr %q; want the socket path and limit", code, stderr.String())
	}
}

func testRestartStartsTheConfigurationAfterControlStop(t *testing.T) {
	// Not parallel: the registry home is process-wide.
	path := legiontest.LegionState(t)
	dir := testtmp.Dir(t, control.SocketName)
	cmd := exec.Command(os.Args[0], "-test.run=^TestControlEndpointChild$")
	cmd.Env = append(unshardedTestChildEnv(cmd), "CONTROL_ENDPOINT_TEST_CHILD="+dir, "CONTROL_HOLD_STOP=1")
	release, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	socket := filepath.Join(dir, control.SocketName)
	ctx, cancel := context.WithTimeout(context.Background(), testwait.Bounded(t, 90*time.Second, 30*time.Second))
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
	restart, marker := restartStandin(t, ctx, "LEGION", filepath.Join(dir, statelock.FileName))
	var stdout, stderr bytes.Buffer
	restart.Stdout, restart.Stderr = &stdout, &stderr
	if err := restart.Start(); err != nil {
		t.Fatal(err)
	}
	restarted := make(chan error, 1)
	go func() { restarted <- restart.Wait() }()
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
	case err := <-restarted:
		t.Fatalf("restart returned before process exit: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	if _, err := os.Stat(filepath.Join(dir, "sigterm")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("restart sent SIGTERM: %v", err)
	}
	if err := release.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-restarted; err != nil {
		t.Fatalf("restart: %v: %s", err, stderr.String())
	}
	if err := <-done; err != nil {
		t.Fatalf("child: %v", err)
	}
	data, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	var args []string
	if err := json.Unmarshal(data, &args); err != nil || !slices.Equal(args, []string{"start", "--config", config}) {
		t.Fatalf("restart argv = %s, %v", data, err)
	}
	if data, err := os.ReadFile(filepath.Join(dir, "stopped")); err != nil || string(data) != "endpoint" {
		t.Fatalf("stop marker %q: %v", data, err)
	}
}

func TestAStaleSocketOfACrashedDaemonIsReplacedOnlyUnderTheLock(t *testing.T) {
	// Not parallel: the registry home is process-wide.
	legiontest.LegionState(t)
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
	config := legiontest.LegionConfig(t, "SECOND", 13370)
	replaceLine(t, config, "state_dir: ", "state_dir: "+dir)
	var stderr bytes.Buffer
	if code := runDaemon(t, context.Background(), []string{"legion", "start", "--config", config}, io.Discard, &stderr); code != 1 || !strings.Contains(stderr.String(), "FIRST") {
		t.Fatalf("second start = %d: %s", code, stderr.String())
	}
	got, err := control.Ask(context.Background(), filepath.Join(dir, control.SocketName))
	if err != nil || got != id {
		t.Fatalf("first endpoint after second start = %+v, %v", got, err)
	}
}

func TestRestartForDowngradeStartsLegacyWriterOnlyAfterVerification(t *testing.T) {
	path := legiontest.LegionState(t)
	dir := testtmp.Dir(t, control.SocketName)
	child := exec.Command(os.Args[0], "-test.run=^TestControlEndpointChild$")
	child.Env = append(unshardedTestChildEnv(child), "CONTROL_ENDPOINT_TEST_CHILD="+dir, "CONTROL_REPORT_DOWNGRADE=1")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- child.Wait() }()
	t.Cleanup(func() { _ = child.Process.Kill() })
	ctx, cancel := context.WithTimeout(t.Context(), testwait.Bounded(t, 90*time.Second, 30*time.Second))
	defer cancel()
	socket := filepath.Join(dir, control.SocketName)
	var id control.Identity
	for {
		var err error
		id, err = control.Ask(ctx, socket)
		if err == nil {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("start the daemon's local control: %v", err)
		case <-time.After(10 * time.Millisecond):
		}
	}
	config := legiontest.LegionConfig(t, "LEGION", 13370)
	entry := registry.Entry{Team: "LEGION", PID: child.Process.Pid, ProcessStart: id.ProcessStart,
		StateDir: dir, Control: socket, Revision: id.Revision, ConfigPath: config}
	claim(t, path, entry)
	restart, marker := restartStandin(t, ctx, "LEGION", filepath.Join(dir, statelock.FileName))
	restart.Args = append(restart.Args, "--prepare-downgrade")
	out, err := restart.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "there is still an accepted report") {
		t.Fatalf("restart should report the drain refusal: %v, %q", err, out)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the earlier writer started while the drain was refused: %v", err)
	}
	if !registry.Alive(entry) {
		t.Fatal("the drain refusal stopped the current daemon")
	}
	if err := os.WriteFile(filepath.Join(dir, "reports-drained"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	prepare := exec.CommandContext(ctx, restart.Path, "prepare-downgrade", "--config", config)
	prepare.Env = restart.Env
	if out, err := prepare.CombinedOutput(); err != nil || !strings.Contains(string(out), "retirement verified") {
		t.Fatalf("standalone preparation after verification: %v, %q", err, out)
	}
	retry := exec.CommandContext(ctx, restart.Path, restart.Args[1:]...)
	retry.Env = restart.Env
	if out, err := retry.CombinedOutput(); err != nil {
		t.Fatalf("restart after verification: %v, %q", err, out)
	}
	if err := <-done; err != nil {
		t.Fatalf("the current daemon did not stop cleanly: %v", err)
	}
	data, err := os.ReadFile(marker)
	var args []string
	if err != nil || json.Unmarshal(data, &args) != nil || !slices.Equal(args, []string{"start", "--config", config}) {
		t.Fatalf("the earlier writer did not start with the registered configuration: %s, %v", data, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "report-admission-closed")); err != nil {
		t.Fatalf("the earlier writer lost the persistent admission mark: %v", err)
	}
	if err := registry.RemoveIf(path, entry); err != nil {
		t.Fatal(err)
	}
	current := exec.Command(os.Args[0], "-test.run=^TestControlEndpointChild$")
	current.Env = child.Env
	if err := current.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = current.Process.Kill(); _ = current.Wait() })
	started := false
	for !started {
		id, err = control.Ask(ctx, socket)
		started = err == nil && id.PID == current.Process.Pid
		if !started {
			select {
			case <-ctx.Done():
				t.Fatalf("restart the current daemon: %+v, %v", id, err)
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
	entry.PID, entry.ProcessStart = id.PID, id.ProcessStart
	claim(t, path, entry)
	if _, err := os.Stat(filepath.Join(dir, "report-admission-closed")); err != nil {
		t.Fatalf("boot reopened admission before an operator requested it: %v", err)
	}
	for range 2 {
		reopen := exec.CommandContext(ctx, restart.Path, "cancel-downgrade", "--config", config)
		reopen.Env = restart.Env
		if out, err := reopen.CombinedOutput(); err != nil || !strings.Contains(string(out), "report binding admission reopened") {
			t.Fatalf("reopen after upgrading again: %v, %s", err, out)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "report-admission-closed")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the operator's reopen left the admission mark: %v", err)
	}
	if !registry.Alive(entry) {
		t.Fatal("reopening stopped the current daemon")
	}
}
