package cmdtest

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fixtureenv"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenfd"
)

const (
	// heldPortChildEnv makes this test binary run heldPortChild instead of its tests.
	heldPortChildEnv = "CMDTEST_HELD_PORT_CHILD"
	// heldPortFD is the variable Pass names the child's inherited socket in.
	heldPortFD = "CMDTEST_LISTEN_FD"
	// buildChildEnv makes this test binary's TestMain run its tests under Main ("main") or without
	// it ("plain"): the processes the build rows (build_test.go) start, whose TestBuildChild builds
	// hello.
	buildChildEnv = "CMDTEST_BUILD_CHILD"
	// leaderChildEnv makes TestAGroupLeaderEndsWithTheTestProcessThatStartedIt's copy of this test
	// binary start the leader and write its pid to the file the variable names.
	leaderChildEnv = "CMDTEST_LEADER_CHILD"
)

// TestMain runs this binary as the held-port child where heldPortChildEnv is set, and runs the
// tests otherwise. Only TestMain makes that child of a copy a test starts: in a build of these
// tests without it, such a copy runs the tests, each of which starts copies that run them again.
// heldPortChildCopy refuses to start a copy in such a process (heldPortChildCopyRefusal), and
// TestACopyStartedAsTheHeldPortChildRunsAsTheChild fails in such a build by name.
func TestMain(m *testing.M) {
	if os.Getenv(heldPortChildEnv) == "1" {
		os.Exit(heldPortChild())
	}
	if os.Getenv(buildChildEnv) == "main" {
		os.Exit(Main(m))
	}
	os.Exit(testwait.Run(m))
}

// heldPortChildCopy is the path of this test binary, which a test runs as the held-port child with
// heldPortChildEnv=1 in the copy's environment. It fails t where heldPortChildCopyRefusal refuses.
func heldPortChildCopy(t *testing.T) string {
	t.Helper()
	if err := heldPortChildCopyRefusal(); err != nil {
		t.Fatal(err)
	}
	return os.Args[0]
}

// heldPortChildCopyRefusal is why this process may start no copy of this test binary, nil when it
// may. A process that has heldPortChildEnv=1 was started as the held-port child, and TestMain runs
// such a process as the child, so one that runs the tests runs in a build without TestMain, and a
// copy started there would run the tests again.
func heldPortChildCopyRefusal() error {
	if os.Getenv(heldPortChildEnv) == "1" {
		return fmt.Errorf("this process has %s=1, so a test started it as the held-port child, but it runs the tests: this build of the tests has no TestMain that runs the child, and a copy started here would run the tests again", heldPortChildEnv)
	}
	return nil
}

// heldPortChildCopyRefusal, which heldPortChildCopy asks before any copy starts, refuses a process
// that has heldPortChildEnv=1 and no other. While TestMain is in the build no copy reaches it, so
// this test is what holds the refusal.
func TestAProcessStartedAsTheHeldPortChildStartsNoCopy(t *testing.T) {
	// Not parallel: it unsets heldPortChildEnv (fixtureenv.Unset, through t.Setenv).
	fixtureenv.Unset(t, heldPortChildEnv)
	if err := heldPortChildCopyRefusal(); err != nil {
		t.Fatalf("with %s unset: %v, want no refusal", heldPortChildEnv, err)
	}
	t.Setenv(heldPortChildEnv, "1")
	if err := heldPortChildCopyRefusal(); err == nil || !strings.Contains(err.Error(), heldPortChildEnv+"=1") {
		t.Fatalf("with %s=1: %v, want a refusal that names it", heldPortChildEnv, err)
	}
}

// A copy started with heldPortChildEnv=1 runs as the held-port child: it waits for a line on its
// standard input, and given none says so and exits 1. The child does not read -h. In a build
// without TestMain, the testing package reads -h before any test runs, prints its own flag usage
// and exits 0, so this test fails there by name and its copy starts no copy of its own.
func TestACopyStartedAsTheHeldPortChildRunsAsTheChild(t *testing.T) {
	t.Parallel()
	cmd := exec.Command(heldPortChildCopy(t), "-h")
	cmd.Env = append(os.Environ(), heldPortChildEnv+"=1")
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if want := "held-port child: wait for the line to serve: EOF\n"; !errors.As(err, &exit) || exit.ExitCode() != 1 || string(out) != want {
		t.Fatalf("a copy started as the held-port child with -h and no input: %v, printed %q, want exit 1 and %q", err, out, want)
	}
}

// heldPortChild is the process TestHeldPortStaysHeldUntilItsProcessServes starts. It waits for a
// line on standard input, then serves one connection on the socket it inherited, answering its own
// pid, and exits once the test closes that connection, so the test is the one to close first.
func heldPortChild() int {
	fail := func(format string, args ...any) int {
		fmt.Fprintf(os.Stderr, "held-port child: "+format+"\n", args...)
		return 1
	}
	if _, err := bufio.NewReader(os.Stdin).ReadString('\n'); err != nil {
		return fail("wait for the line to serve: %v", err)
	}
	socket, err := listenfd.Inspect(heldPortFD, os.Getenv(heldPortFD))
	if err != nil {
		return fail("%v", err)
	}
	listener, err := listenfd.Adopt(socket)
	if err != nil {
		return fail("%v", err)
	}
	defer listener.Close()
	conn, err := listener.Accept()
	if err != nil {
		return fail("accept: %v", err)
	}
	defer conn.Close()
	if _, err := fmt.Fprintf(conn, "%d\n", os.Getpid()); err != nil {
		return fail("answer: %v", err)
	}
	if _, err := io.Copy(io.Discard, conn); err != nil {
		return fail("wait for the test to close the connection: %v", err)
	}
	return 0
}

// A held port stays bound from HoldPort until the process it was passed to serves on it, with only
// that process holding it once Start returns: another program's bind in the meantime is refused,
// the process serves on the socket, and nothing holds the socket once it exits.
func TestHeldPortStaysHeldUntilItsProcessServes(t *testing.T) {
	t.Parallel()
	held := HoldPort(t)
	// The socket's inode names it whoever holds a descriptor of it, which a port does not: once the
	// socket is closed, another program may bind the port and listen there.
	var stat syscall.Stat_t
	if err := syscall.Fstat(int(held.file.Fd()), &stat); err != nil {
		t.Fatalf("read the held socket's inode: %v", err)
	}
	inode := strconv.FormatUint(stat.Ino, 10)
	cmd := exec.Command(heldPortChildCopy(t))
	cmd.Env = append(os.Environ(), heldPortChildEnv+"=1")
	held.Pass(cmd, heldPortFD)
	serve, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	child := Start(t, "the held-port child", cmd)

	// The child is waiting for its line and has not served, so only its inherited copy can hold the
	// port.
	competitor, err := net.Listen("tcp", held.Addr)
	if err == nil {
		_ = competitor.Close()
		t.Fatalf("another listener bound %s after Start, before the child served; want address already in use", held.Addr)
	}
	if !errors.Is(err, syscall.EADDRINUSE) {
		t.Fatalf("another listener's bind of %s before the child served: %v; want address already in use", held.Addr, err)
	}
	if !SocketListens(t, inode) {
		t.Fatalf("/proc/net/tcp lists no listening socket of inode %s while the child holds it, so it cannot say when nothing does", inode)
	}

	if _, err := io.WriteString(serve, "serve\n"); err != nil {
		t.Fatalf("tell the child to serve: %v\n%s", err, child.Output.String())
	}
	_ = serve.Close()
	conn, err := net.Dial("tcp", held.Addr)
	if err != nil {
		t.Fatalf("dial %s: %v\n%s", held.Addr, err, child.Output.String())
	}
	if deadline, bounded := testwait.Context(t).Deadline(); bounded {
		if err := conn.SetDeadline(deadline); err != nil {
			t.Fatal(err)
		}
	}
	answer, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		_ = conn.Close()
		t.Fatalf("read the answer on %s: %v\n%s", held.Addr, err, child.Output.String())
	}
	if got, want := strings.TrimSpace(answer), strconv.Itoa(cmd.Process.Pid); got != want {
		_ = conn.Close()
		t.Fatalf("%s answered pid %q; want the child's %s", held.Addr, got, want)
	}
	_ = conn.Close()
	child.WaitExit(t, "the test closed its connection")
	if code := cmd.ProcessState.ExitCode(); code != 0 {
		t.Fatalf("the child exited %d:\n%s", code, child.Output.String())
	}

	// The test's cleanup has not run yet, so no listening socket of the inode now shows Start closed
	// the test's copy, and the child released its own on exit.
	if SocketListens(t, inode) {
		t.Fatalf("a socket of inode %s still listens after the child exited: the test's copy or the child's was left open", inode)
	}
}

// StartThen runs afterExit once the process has exited and before it closes Exited, so a test
// that waits on Exited sees what afterExit did. afterExit here holds until the row lets it go, and
// the row reads Exited while it holds: an Exited closed before afterExit returned is closed then.
func TestStartThenRunsAfterExitBeforeExited(t *testing.T) {
	t.Parallel()
	// -test.run=^$ makes this test binary run no test and exit 0.
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	var runs int
	entered := make(chan bool, 1)
	release := make(chan struct{})
	child := StartThen(t, "the exiting child", cmd, func() {
		entered <- cmd.ProcessState != nil
		<-release
		runs++
	})
	// Registered after StartThen's own cleanup, so it runs first: a row that fails while afterExit
	// holds lets it go before that cleanup waits for Exited.
	letGo := sync.OnceFunc(func() { close(release) })
	t.Cleanup(letGo)
	if exitedFirst := testwait.Receive(t, "afterExit to start once the child exited", entered); !exitedFirst {
		t.Fatalf("afterExit ran before the process's exit was recorded (Cmd.ProcessState was nil)")
	}
	select {
	case <-child.Exited:
		t.Fatalf("Exited closed while afterExit was still running")
	default:
	}
	letGo()
	child.WaitExit(t, "its start")
	if runs != 1 {
		t.Fatalf("afterExit had run %d times when Exited closed; want 1", runs)
	}
}

// cleanupRecorder is t with each Cleanup kept for the row to run itself and each Errorf recorded
// rather than failing t, so a row reads what a test's end did and how long it took.
type cleanupRecorder struct {
	testing.TB
	cleanups []func()
	errors   []string
}

func (r *cleanupRecorder) Cleanup(f func()) { r.cleanups = append(r.cleanups, f) }

func (r *cleanupRecorder) Errorf(format string, args ...any) {
	r.errors = append(r.errors, fmt.Sprintf(format, args...))
}

// end runs the kept cleanups, the last one registered first, as a test's end does.
func (r *cleanupRecorder) end() {
	for i := len(r.cleanups) - 1; i >= 0; i-- {
		r.cleanups[i]()
	}
}

// The end of a test that sees no exit of its process after its kill does not wait for good: after
// stopWait, a second kill and secondKillWait more, it fails the test naming the process's pid and
// command, with every goroutine's stack, and returns. Here the process is a shell that exits at
// once and leaves a sleep holding its output, so the process's wait, which reads that output to its
// end, returns only when the sleep ends. The sleep is in no group the process leads, so neither
// kill reaches it.
func TestATestsEndThatSeesNoExitFailsNamingTheProcess(t *testing.T) {
	t.Parallel()
	pidFile := filepath.Join(t.TempDir(), "holder.pid")
	const name = "the shell whose child holds its output"
	cmd := exec.Command("sh", "-c", `sleep 600 & echo $! >"$1"`, "sh", pidFile)
	recorder := &cleanupRecorder{TB: t}
	process := StartThen(recorder, name, cmd, nil)
	holder := testwait.Until(t, "the shell to write its sleep's pid", func() (int, bool) {
		b, err := os.ReadFile(pidFile)
		if err != nil || !strings.HasSuffix(string(b), "\n") {
			return 0, false
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
		return pid, err == nil && pid > 0
	})
	// No sleep outlives this test, whatever the row finds.
	t.Cleanup(func() { _ = syscall.Kill(holder, syscall.SIGKILL) })
	began := time.Now()
	recorder.end()
	if took := time.Since(began); took < stopWait+secondKillWait {
		t.Errorf("the test's end returned after %s, before its waits of %s and %s had passed", took, stopWait, secondKillWait)
	}
	if len(recorder.errors) != 1 {
		t.Fatalf("the test's end recorded %d failures, want 1: %q", len(recorder.errors), recorder.errors)
	}
	failure := recorder.errors[0]
	for _, want := range []string{fmt.Sprintf("%s (pid %d, %s)", name, cmd.Process.Pid, cmd), "goroutine ", "os/exec.(*Cmd).Wait("} {
		if !strings.Contains(failure, want) {
			t.Errorf("the failure does not say %q:\n%s", want, failure)
		}
	}
	if said, _, _ := strings.Cut(failure, "every goroutine:"); strings.Contains(said, "process group") {
		t.Errorf("the failure says a process group was killed, but the shell leads none: %s", said)
	}
	select {
	case <-process.Exited:
		t.Fatal("Exited closed while the sleep still held the shell's output")
	default:
	}
	if err := syscall.Kill(holder, syscall.SIGKILL); err != nil {
		t.Fatalf("kill the sleep %d holding the shell's output: %v", holder, err)
	}
	testwait.Receive(t, "Exited once the sleep holding the shell's output was killed", process.Exited)
}

// waitGiveUpChildEnv tells a copy of this test binary that it runs a row's child (runFailingChild):
// the copy runs only the row -test.run names, so the variable selects that row's child part alone.
const waitGiveUpChildEnv = "CMDTEST_WAIT_GIVE_UP_CHILD"

// waitGiveUpGuard is the -timeout of a row's child (testwait.RunChild): a hang guard only, which a
// child whose wait never gives up, or never notes its process's exit, runs into, and never what
// decides the row. A child's whole run, its start and its process's start included, measured 0.018
// to 0.03 s (the three rows in an issue pod of 2 CPUs); two minutes is over four thousand times
// that, and a setup a loaded machine holds up to the child's give-up still reaches its step.
const waitGiveUpGuard = 2 * time.Minute

// runFailingChild runs test, the row's own top-level test, as a child of t with env set, requires the
// child to fail, and returns what it wrote.
func runFailingChild(t *testing.T, test string, env ...string) string {
	t.Helper()
	stdout, stderr, err := testwait.RunChild(t, os.Args[0], waitGiveUpGuard, "^"+test+"$", env...)
	text := stdout + stderr
	if err == nil {
		t.Fatalf("the child was meant to fail its row; it passed:\n%s", text)
	}
	return text
}

// requireWaitGivesUp runs test's child (runFailingChild) and requires it to fail by name: its wait
// gives up at the shared wait's give-up, which the child takes as a step of its own once its process
// has started (testwait.SetUpDone), writing "testwait: <test>: gave up waiting for <what>", and its
// test fails, with no panic.
func requireWaitGivesUp(t *testing.T, test, what string) {
	t.Helper()
	text := runFailingChild(t, test, waitGiveUpChildEnv+"=1")
	if strings.Contains(text, "panic:") {
		t.Fatalf("the child panicked rather than failing its row by name:\n%s", text)
	}
	for _, want := range []string{"testwait: " + test + ": gave up waiting for " + what + " ", "--- FAIL: " + test + " ("} {
		if !strings.Contains(text, want) {
			t.Errorf("the child's output does not say %q:\n%s", want, text)
		}
	}
}

// WaitExit waits for the process to exit through the shared wait, with no bound of its own: a
// process that never exits fails the test at the shared wait's give-up, naming the process and
// what it waited after.
func TestWaitExitGivesUpAtTheSharedWaitNamingTheProcess(t *testing.T) {
	t.Parallel()
	if os.Getenv(waitGiveUpChildEnv) == "1" {
		process := Start(t, "the sleeping child", exec.Command("sleep", "3600"))
		testwait.SetUpDone(t)
		process.WaitExit(t, "its start")
		return
	}
	requireWaitGivesUp(t, "TestWaitExitGivesUpAtTheSharedWaitNamingTheProcess", "the sleeping child to exit after its start")
}

// WaitForOutput waits for each line through the shared wait, with no bound of its own: a process
// that never logs the line, and never exits, fails the test at the shared wait's give-up, naming
// the process and the line.
func TestWaitForOutputGivesUpAtTheSharedWaitNamingTheLine(t *testing.T) {
	t.Parallel()
	if os.Getenv(waitGiveUpChildEnv) == "1" {
		process := Start(t, "the sleeping child", exec.Command("sleep", "3600"))
		testwait.SetUpDone(t)
		process.WaitForOutput(t, "ready")
		return
	}
	requireWaitGivesUp(t, "TestWaitForOutputGivesUpAtTheSharedWaitNamingTheLine", `the sleeping child to log "ready"`)
}

// WaitForOutput's failure for a process that exits before it logs the line names the caller's
// line, as a failure of a helper marked t.Helper does, so a test that waits on one process twice
// can tell which wait failed. The read inside testwait.Until only notes the exit; a t.Fatalf inside
// it would name cmdtest.go. The row runs itself again as a child of its own (runFailingChild), the
// run whose failure it reads: there, with waitGiveUpChildEnv set, it waits for a line from a
// process that exits at once and never logs it.
func TestWaitForOutputFailsAtItsCallersLineWhenTheProcessExitsFirst(t *testing.T) {
	t.Parallel()
	if os.Getenv(waitGiveUpChildEnv) == "1" {
		exiting := Start(t, "the exiting child", exec.Command("true"))
		exiting.WaitForOutput(t, "a line it never logs")
		return
	}
	text := runFailingChild(t, "TestWaitForOutputFailsAtItsCallersLineWhenTheProcessExitsFirst", waitGiveUpChildEnv+"=1")
	want := regexp.MustCompile(`(?m)^\s+cmdtest_test\.go:\d+: the exiting child exited before it logged "a line it never logs":`)
	if !want.MatchString(text) {
		t.Fatalf("the child's failure names no line of cmdtest_test.go, its caller's file; its output:\n%s", text)
	}
}

// A process that leads a process group of its own ends at its test's end with what it started that
// is still in that group. A merge-window worker's git push whose request was cancelled is killed
// alone (exec.CommandContext), and the git receive-pack it started keeps writing into the test's
// origin while t.TempDir removes it ("unlinkat .../r.git: directory not empty", broad run
// 20261218T221335Z-1cffec897e3f-396b); the kill of the worker alone at the test's end leaves it
// running too. Here the leader is a shell whose child, the writer, keeps appending to a file in the
// leader's test's own directory: the kill of the shell alone leaves the writer running. The writer's
// output goes to /dev/null, as receive-pack's goes to its push and not to the worker's output, so
// the wait for the leader's output ends once the leader has exited.
func TestATestsEndKillsWhatIsLeftInTheProcessGroupItsProcessLeads(t *testing.T) {
	t.Parallel()
	pidFile := filepath.Join(t.TempDir(), "writer.pid")
	var writer int
	t.Run("leader", func(t *testing.T) {
		dir := t.TempDir()
		cmd := exec.Command("sh", "-c", `while :; do date >>"$1/log"; sleep 0.01; done >/dev/null 2>&1 & echo $! >"$2"; wait`, "sh", dir, pidFile)
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		Start(t, "the group leader", cmd)
		writer = testwait.Until(t, "the group leader to write its writer's pid", func() (int, bool) {
			b, err := os.ReadFile(pidFile)
			if err != nil || !strings.HasSuffix(string(b), "\n") {
				return 0, false
			}
			pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
			return pid, err == nil && pid > 0
		})
	})
	// No writer outlives this test, whatever the row finds.
	t.Cleanup(func() { _ = syscall.Kill(writer, syscall.SIGKILL) })
	testwait.Until(t, fmt.Sprintf("the writer %d its group leader started to end with the leader's test", writer), func() (string, bool) {
		return processEnded(writer)
	})
}

// A process that leads a process group of its own and exits by itself takes with it what it
// started that is still in that group, as it does at its test's end: here the leader is a shell
// that starts the writer and exits at once, before the test ends.
func TestAGroupLeaderThatExitsTakesWhatIsLeftInItsGroup(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	pidFile := filepath.Join(t.TempDir(), "writer.pid")
	cmd := exec.Command("sh", "-c", `while :; do date >>"$1/log"; sleep 0.01; done >/dev/null 2>&1 & echo $! >"$2"`, "sh", dir, pidFile)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	leader := Start(t, "the group leader", cmd)
	leader.WaitExit(t, "it started the writer")
	b, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	writer, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatalf("the writer's pid file holds %q: %v", b, err)
	}
	// No writer outlives this test, whatever the row finds.
	t.Cleanup(func() { _ = syscall.Kill(writer, syscall.SIGKILL) })
	testwait.Until(t, fmt.Sprintf("the writer %d to end with its group leader, which exited", writer), func() (string, bool) {
		return processEnded(writer)
	})
}

// A process that leads a process group of its own does not get the signal a terminal sends its
// test process's group, a Ctrl-C, and a test process that a signal or a -timeout panic ends runs
// none of its cleanups. So the leader ends with the test process that started it: here a copy of
// this test binary starts the leader and is then killed, with SIGKILL, which no process can catch.
func TestAGroupLeaderEndsWithTheTestProcessThatStartedIt(t *testing.T) {
	t.Parallel()
	if file := os.Getenv(leaderChildEnv); file != "" {
		cmd := exec.Command("sleep", "3600")
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		leader := Start(t, "the group leader", cmd)
		if err := os.WriteFile(file, []byte(strconv.Itoa(leader.Cmd.Process.Pid)+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		select {} // until the row kills this copy
	}
	pidFile := filepath.Join(t.TempDir(), "leader.pid")
	child := exec.Command(os.Args[0], "-test.run=^TestAGroupLeaderEndsWithTheTestProcessThatStartedIt$", "-test.timeout=2m")
	child.Env = append(os.Environ(), leaderChildEnv+"="+pidFile)
	copyOfTests := Start(t, "the copy of this test binary", child)
	leader := testwait.Until(t, "the copy to write its leader's pid", func() (int, bool) {
		b, err := os.ReadFile(pidFile)
		if err != nil || !strings.HasSuffix(string(b), "\n") {
			return 0, false
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
		return pid, err == nil && pid > 0
	})
	// No leader outlives this test, whatever the row finds.
	t.Cleanup(func() { _ = syscall.Kill(leader, syscall.SIGKILL) })
	if err := copyOfTests.Cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	copyOfTests.WaitExit(t, "SIGKILL")
	testwait.Until(t, fmt.Sprintf("the leader %d to end with the copy that started it", leader), func() (string, bool) {
		return processEnded(leader)
	})
}

// processEnded says whether the process pid has ended: no process has its pid, or it is a zombie
// that has not been waited for yet, as an orphan is until its new parent waits for it.
func processEnded(pid int) (string, bool) {
	if err := syscall.Kill(pid, 0); err != nil {
		return fmt.Sprintf("signal 0 to %d: %v", pid, err), true
	}
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return fmt.Sprintf("%d takes signal 0, and its state is unread: %v", pid, err), false
	}
	// The state follows the command name's closing parenthesis and a space.
	text := string(stat)
	if i := strings.LastIndexByte(text, ')'); i >= 0 && i+2 < len(text) && text[i+2] == 'Z' {
		return fmt.Sprintf("%d is a zombie", pid), true
	}
	return fmt.Sprintf("%d runs: %s", pid, text), false
}
