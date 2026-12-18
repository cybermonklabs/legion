package daemon

import (
	"bufio"
	"bytes"
	"context"
	wirebinary "encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/legion/daemon/internal/answer"
	"github.com/sjawhar/legion/daemon/internal/answerrunner"
	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/ghtool"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// answerProcessTest selects only TestAnswerRunnerProcess in a subprocess, without TestMain's
// database, NATS and environment fixtures.
const answerProcessTest = "-test.run=^TestAnswerRunnerProcess$"

// answerProcessVariable marks this test binary's run as the answer runner's or relay's helper
// child. TestMain reads it to skip the guard and the fixtures (fixtureenv's guard reads a
// helper-child marker only as an environment variable), and the helper removes it from its own
// environment before it serves, so a relayed command inherits nothing the fixture added.
const answerProcessVariable = "LEGION_TEST_ANSWER_PROCESS"

// TestAnswerRunnerProcess runs Serve or Relay in a dedicated process. The runner can reap orphans
// without interfering with other tests, and the relay can exit while its stdin is still open.
func TestAnswerRunnerProcess(t *testing.T) {
	// Not parallel: in helper mode it exits the whole process.
	if os.Getenv(answerProcessVariable) == "" {
		return
	}
	if len(os.Args) < 4 || os.Args[1] != answerProcessTest || os.Args[2] != "--" {
		t.Fatalf("%s is set, but the helper arguments are %q", answerProcessVariable, os.Args[1:])
	}
	if err := os.Unsetenv(answerProcessVariable); err != nil {
		t.Fatal(err)
	}
	mode, args := os.Args[3], os.Args[4:]
	if len(args) < 2 || args[0] != "--socket" {
		t.Fatalf("invalid helper arguments: %q", args)
	}
	switch mode {
	case "answer-runner":
		ctx, stop := signal.NotifyContext(t.Context(), syscall.SIGTERM)
		defer stop()
		if err := answerrunner.Serve(ctx, args[1], func(format string, values ...any) {
			fmt.Fprintf(os.Stderr, format+"\n", values...)
		}); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	case "answer-relay":
		if len(args) < 4 || args[2] != "--" {
			t.Fatalf("invalid relay arguments: %q", args)
		}
		ctx, stop := signal.NotifyContext(t.Context(), syscall.SIGTERM)
		code, err := answerrunner.Relay(ctx, args[1], args[3:], os.Stdin, os.Stdout, os.Stderr)
		stop()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
		}
		os.Exit(code)
	default:
		t.Fatalf("unexpected helper mode %q", mode)
	}
}

// runnerFixture starts the answer runner as a process and waits for a readiness reply. Its
// environment contains a sentinel that run commands must not inherit.
func runnerFixture(t *testing.T, socket string) int {
	t.Helper()
	cmd := exec.CommandContext(testwait.Context(t), os.Args[0], answerProcessTest, "--", "answer-runner", "--socket", socket)
	cmd.Env = []string{answerProcessVariable + "=1", "RUNNER_ONLY=sidecar", "GORACE=atexit_sleep_ms=0"}
	var logs testlog.Buffer
	cmd.Stderr = &logs
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	t.Cleanup(func() {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		if err := testwait.Receive(t, "runner exit", done); err != nil {
			t.Errorf("runner exit: %v\n%s", err, logs.String())
		}
	})
	testwait.Eventually(t, "runner readiness", func() bool {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		return answerrunner.Probe(ctx, socket) == nil
	})
	return cmd.Process.Pid
}

// relayFixture constructs an ordinary child process that uses the real Relay transport.
func relayFixture(t *testing.T, socket string, program ...string) *exec.Cmd {
	t.Helper()
	args := append([]string{answerProcessTest, "--", "answer-relay", "--socket", socket, "--"}, program...)
	cmd := exec.CommandContext(testwait.Context(t), os.Args[0], args...)
	cmd.Env = append(os.Environ(), answerProcessVariable+"=1")
	return cmd
}

// TestTheRelayCarriesStdinStdoutAndTheExitStatus checks that frames preserve all streams, the
// original arguments, the command's working directory and the relay's exact environment.
func TestTheRelayCarriesStdinStdoutAndTheExitStatus(t *testing.T) {
	t.Parallel()
	socket := testtmp.Socket(t, "runner.sock")
	runnerFixture(t, socket)
	dir := t.TempDir()
	input := strings.Repeat("\x00\xffline\n", 12000)
	cmd := relayFixture(t, socket, "/bin/sh", "-c", `
		[ -z "${RUNNER_ONLY+x}" ] && [ "$ANSWER_VALUE" = 'value with spaces' ] || exit 90
		printf '%s\n%s\n' "$PWD" "$1" >&2
		/bin/cat
		exit 29`, "omp", "--arg with spaces")
	cmd.Dir, cmd.Env, cmd.Stdin = dir, []string{answerProcessVariable + "=1", "ANSWER_VALUE=value with spaces"}, strings.NewReader(input)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); !procgroup.Ended(err).ExitedWith(29) {
		t.Fatalf("relay exit = %v, stderr %q; want 29", err, stderr.String())
	}
	if stdout.String() != input || stderr.String() != dir+"\n--arg with spaces\n" {
		t.Fatalf("relay stdout matches: %t, stderr: %q", stdout.String() == input, stderr.String())
	}
}

// TestTheRelayFailsWhenTheConnectionClosesBeforeAnExitStatus closes a real Unix connection
// after reading the first frame so the relay gets no exit status from its peer.
func TestTheRelayFailsWhenTheConnectionClosesBeforeAnExitStatus(t *testing.T) {
	t.Parallel()
	socket := testtmp.Socket(t, "runner.sock")
	listener := holdAnswerSocket(t, socket)
	peer := make(chan error, 1)
	go func() {
		conn, err := listener.AcceptUnix()
		if err == nil {
			defer conn.Close()
			// Drain the command request so its send completes before the peer disconnects.
			var header [5]byte
			if _, err = io.ReadFull(conn, header[:]); err == nil {
				_, err = io.CopyN(io.Discard, conn, int64(wirebinary.BigEndian.Uint32(header[1:])))
			}
		}
		peer <- err
	}()
	cmd := relayFixture(t, socket, "/bin/true")
	out, err := cmd.CombinedOutput()
	if peerErr := testwait.Receive(t, "peer reading the command frame", peer); peerErr != nil {
		t.Fatal(peerErr)
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() <= 0 || !strings.Contains(string(out), "before an exit status") {
		t.Fatalf("relay ended with %v and %q; want a nonzero exit before an exit status", err, out)
	}
}

// TestAStoppedRelayMakesTheRunnerStopTheCommandsProcessGroup checks that a disconnected relay
// triggers TERM, escalates for a descendant that ignores TERM, and leaves no group to reap.
func TestAStoppedRelayMakesTheRunnerStopTheCommandsProcessGroup(t *testing.T) {
	t.Parallel()
	socket := testtmp.Socket(t, "runner.sock")
	runnerFixture(t, socket)
	marker := filepath.Join(t.TempDir(), "term")
	cmd := relayFixture(t, socket, "/bin/sh", "-c", `
		trap 'echo term > "$1"' TERM
		/bin/sh -c 'trap "" TERM; echo "$1"; exec /bin/sleep 300' child "$$" &
		wait`, "omp", marker)
	cmd.Stdin = strings.NewReader(strings.Repeat("never read", 100000))
	var stderr testlog.Buffer
	cmd.Stderr = &stderr
	output, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	procgroup.Configure(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	line := make(chan string, 1)
	go func() {
		text, _ := bufio.NewReader(output).ReadString('\n')
		line <- text
	}()
	pid, err := strconv.Atoi(strings.TrimSpace(testwait.Receive(t, "command group started", line)))
	if err != nil || pid <= 1 {
		t.Fatalf("runner command did not report a valid group: %d, %v\n%s", pid, err, stderr.String())
	}
	t.Cleanup(func() { _ = syscall.Kill(-pid, syscall.SIGKILL) })
	if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	testwait.WithinPolling(t, 5*time.Second, testwait.Poll, "runner reaping the entire command group", func() bool {
		return errors.Is(syscall.Kill(-pid, 0), syscall.ESRCH)
	})
	if body, err := os.ReadFile(marker); err != nil || string(body) != "term\n" {
		t.Fatalf("TERM marker = %q, %v; want TERM before escalation", body, err)
	}
}

// TestTheRunnerRemovesAnOldSocketAndMakesItMode0600 plants an actual socket left behind after
// close. A successful readiness probe then proves the runner rebounds it rather than reusing it.
func TestTheRunnerRemovesAnOldSocketAndMakesItMode0600(t *testing.T) {
	t.Parallel()
	socket := testtmp.Socket(t, "runner.sock")
	old := holdAnswerSocket(t, socket)
	old.SetUnlinkOnClose(false)
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(socket, 0o666); err != nil {
		t.Fatal(err)
	}
	runnerFixture(t, socket)
	if info, err := os.Stat(socket); err != nil || info.Mode() != os.ModeSocket|0o600 {
		t.Fatalf("runner socket stat = %v, %v; want a socket with mode 0600", info, err)
	}
}

// holdAnswerSocket opens a listener that the caller controls, without running any runner code.
func holdAnswerSocket(t *testing.T, socket string) *net.UnixListener {
	t.Helper()
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	return listener
}

// relayExecutable forwards the starter's arguments to the real Relay helper process.
func relayExecutable(t *testing.T) string {
	t.Helper()
	return writeAnswerExecutable(t, t.TempDir(), "legion", fmt.Sprintf("export GORACE=atexit_sleep_ms=0 %s=1\nexec %s %s -- \"$@\"\n", answerProcessVariable, shellprefix.Literal(os.Args[0]), shellprefix.Literal(answerProcessTest)))
}

// writeAnswerExecutable writes a test child under dir, keeping process seams as real exec calls.
func writeAnswerExecutable(t *testing.T, dir, name, shell string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := testexec.WriteFile(path, []byte("#!/bin/sh\n"+shell), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestWithARunnerSocketTheEngineDirIsBesideItAndTheStarterIsTheRelay checks both the version read
// and an actual Engine.Answer process. The Oh My Pi fixture refuses any parent but the runner.
func TestWithARunnerSocketTheEngineDirIsBesideItAndTheStarterIsTheRelay(t *testing.T) {
	t.Parallel()
	socket := testtmp.Socket(t, "runner.sock")
	pid := runnerFixture(t, socket)
	state := t.TempDir()
	seen := filepath.Join(t.TempDir(), "omp-cwd")
	omp := writeAnswerExecutable(t, t.TempDir(), "omp", fmt.Sprintf(`
		[ "$PPID" = %d ] || exit 91
		if [ "$1" = --version ]; then echo %s; exit; fi
		pwd > %s
		exit 92`, pid, fixtureOMPVersion, shellprefix.Literal(seen)))
	cfg := config.Config{StateDir: state, Runtime: config.Runtime{Name: "kubernetes"}, Answers: answersConfig("unused", "")}
	cfg.Answers.RoutesFile, cfg.Answers.RunnerSocket = answerRoutesFile(t), socket
	w := workflowRuntime{log: quietLogger(), dispatch: dispatch.New("https://dispatch.example", dispatch.BearerTransport("test", nil))}
	w.checkAnswersHost(t.Context(), cfg, answerTestEnv(omp), os.LookupEnv, bootprobe.ImageReport{OmpVersion: fixtureOMPVersion}, answerLaunchOptions{legion: relayExecutable(t)})
	if w.answers == nil || w.answers.host.Release != fixtureOMPVersion {
		t.Fatalf("boot did not read the release from the runner: %+v", w.answers)
	}
	stop, err := w.attachAnswers(t.Context(), cfg, plan{}, &supervision{answerGate: &answerGate{}}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	dir := filepath.Join(filepath.Dir(socket), "engine")
	if _, err := os.Stat(filepath.Join(dir, "home", ".omp", "agent", "models.yml")); err != nil {
		t.Fatalf("engine configuration beside runner socket: %v", err)
	}
	if _, err := os.Stat(filepath.Join(state, "answers")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("engine should not use daemon state, stat: %v", err)
	}
	reply, err := w.answers.engine.Answer(t.Context(), answer.Request{
		Agent: answer.Agent{Session: "session", GHUsage: ghtool.Usage{Repository: ghrepo.MustParse("acme/widgets")}},
		Store: answer.Store{DSNFile: filepath.Join(state, "dsn"), SessionFile: "/sessions/--work--/2026-12-01T00-00-00-000Z_session.jsonl"}, GH: answer.GHTool{},
		Question: answer.Question{ID: "test", Text: "What changed?"},
	})
	if err != nil || reply.Kind != answer.NotAnswered || reply.Fault != answer.OmpFailed || !strings.Contains(reply.Detail, "exit status 92") {
		t.Fatalf("answer = %+v, %v; want an Oh My Pi fault reporting exit 92", reply, err)
	}
	if body, err := os.ReadFile(seen); err != nil || filepath.Dir(strings.TrimSpace(string(body))) != filepath.Join(dir, "work") {
		t.Fatalf("the runner did not read the engine's work directory: %q, %v", body, err)
	}
}

// answerTestEnv supplies the Oh My Pi invocation used by the host release check.
func answerTestEnv(omp string) func(string) string {
	return func(name string) string {
		if name == "LEGION_OMP_PATH" {
			return omp
		}
		return os.Getenv(name)
	}
}

// TestABootWaitsSixtySecondsForTheRunnerAndOffersNoLoopWhenItDoesNotAnswer holds a listening
// socket that sends no readiness reply. The boot check must wait and must not attach a loop.
func TestABootWaitsSixtySecondsForTheRunnerAndOffersNoLoopWhenItDoesNotAnswer(t *testing.T) {
	// Not parallel: it checks the lower wall-clock bound of an injected timeout.
	const budget = 75 * time.Millisecond
	socket := testtmp.Socket(t, "runner.sock")
	listener := holdAnswerSocket(t, socket)
	seen := make(chan error, 1)
	go func() {
		conn, err := listener.AcceptUnix()
		if err == nil {
			defer conn.Close()
			var header [1]byte
			_, err = conn.Read(header[:])
			if err == nil {
				seen <- nil
				// Drain the request and keep the connection open without replying.
				_, _ = io.Copy(io.Discard, conn)
				return
			}
		}
		seen <- err
	}()
	var logs testlog.Buffer
	w := workflowRuntime{log: slog.New(slog.NewJSONHandler(&logs, nil))}
	cfg := config.Config{Answers: &config.Answers{RunnerSocket: socket}}
	start := time.Now()
	w.checkAnswersHost(t.Context(), cfg, answerTestEnv(answerOMPFixture(t)), os.LookupEnv, bootprobe.ImageReport{}, answerLaunchOptions{runnerWait: budget})
	if err := testwait.Receive(t, "boot sending a readiness request", seen); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed < budget || elapsed > 3*time.Second || w.answers != nil {
		t.Fatalf("boot took %s, answers = %+v; want no loop after the %s wait", elapsed, w.answers, budget)
	}
	lines := loggedMessages(t, logs.String(), "answers: off")
	want := fmt.Sprintf("the answer runner did not answer at %s within %g s", socket, budget.Seconds())
	if len(lines) != 1 || lines[0]["why"] != want {
		t.Fatalf("boot log = %v; want one answers: off with why %q", lines, want)
	}
}
