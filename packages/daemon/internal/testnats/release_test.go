package testnats

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
)

// The package's data declares the three releases the daemon's tests start, each at a file of the
// test's runfiles: a release that bazel/tools or this package's x_defs leaves out fails here, at the
// start of the package's own tests, rather than at the first test elsewhere that asks for it.
func TestThePackageDeclaresEachReleaseItsTestsStart(t *testing.T) {
	want := []string{SkippingRelease, VMHubRelease, Release}
	if got := slices.Sorted(maps.Keys(declaredReleases(releaseBinaries))); !slices.Equal(got, want) {
		t.Fatalf("the package declares the releases %v (releaseBinaries %q), want %v", got, releaseBinaries, want)
	}
	for _, release := range want {
		if _, err := releaseBinary(release); err != nil {
			t.Errorf("%v", err)
		}
	}
}

// A release the test binary does not declare is refused, naming what it declares; so is every
// release where it declares none, as in a binary go build made, a declared file that is not in the
// runfiles, and a declared release where Bazel named no runfiles. The package looks for no
// nats-server anywhere else.
func TestAReleaseOutsideTheTestsRunfilesIsRefused(t *testing.T) {
	for _, tc := range []struct {
		name, binaries, release, want string
		noRunfiles                    bool
	}{
		{name: "a release not declared", binaries: releaseBinaries, release: "2.99.0", want: "which declares 2.10.29, 2.15.1, 2.15.3"},
		{name: "no release declared", binaries: "", release: Release, want: "which declares no release"},
		{name: "a declared file missing", binaries: Release + "=_main/bazel/tools/missing/nats-server", release: Release, want: "no such file or directory"},
		{name: "no runfiles named", binaries: releaseBinaries, release: Release, want: "neither RUNFILES_DIR nor TEST_SRCDIR is set", noRunfiles: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.noRunfiles {
				t.Setenv("RUNFILES_DIR", "")
				t.Setenv("TEST_SRCDIR", "")
			}
			binary, err := declaredBinary(tc.binaries, tc.release)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("declaredBinary(%q, %s) = %q, %v; want an error saying %q", tc.binaries, tc.release, binary, err, tc.want)
			}
		})
	}
}

// Each declared release runs as itself, its server reporting that release, and listens at a
// loopback address of its own: on Linux never 127.0.0.1, where a job's server or a client another
// test left behind would share it.
func TestEachDeclaredReleaseRunsAsItselfAtALoopbackAddressOfItsOwn(t *testing.T) {
	t.Parallel()
	for _, release := range []string{SkippingRelease, VMHubRelease, Release} {
		t.Run(release, func(t *testing.T) {
			t.Parallel()
			address := StartRelease(t, release)
			conn, err := nats.Connect(address, nats.Name(t.Name()), nats.Timeout(time.Second), nats.NoReconnect())
			if err != nil {
				t.Fatalf("connect to nats-server %s at %s: %v", release, address, err)
			}
			defer conn.Close()
			if got := conn.ConnectedServerVersion(); got != release {
				t.Errorf("the server started as nats-server %s reports %s", release, got)
			}
			parsed, err := url.Parse(address)
			if err != nil {
				t.Fatalf("the server's URL %q: %v", address, err)
			}
			ip := net.ParseIP(parsed.Hostname())
			if ip == nil || !ip.IsLoopback() || (runtime.GOOS == "linux" && ip.Equal(net.IPv4(127, 0, 0, 1))) {
				t.Errorf("nats-server %s listens at %s, want a loopback address of its own", release, address)
			}
		})
	}
}

// A binary declared as one release that runs another is refused at its start, naming the version
// it reports: here 2.15.3's binary started as 2.15.1. A start that trusted the declaration would
// hand a test a server of one release under the name of another.
func TestABinaryThatRunsAnotherReleaseIsRefused(t *testing.T) {
	t.Parallel()
	binary, err := releaseBinary(Release)
	if err != nil {
		t.Fatal(err)
	}
	server, err := startBinary(VMHubRelease, binary, t.TempDir(), false, "")
	if err == nil {
		t.Errorf("stop the server the start did not refuse: %v", server.stop())
		t.Fatalf("nats-server %s's binary started as %s, want the start refused", Release, VMHubRelease)
	}
	if want := fmt.Sprintf("reports version %q", Release); !strings.Contains(err.Error(), want) {
		t.Fatalf("the start refused with %q, want it to say %q", err, want)
	}
}

// A server StartNkeyAuthorizedUsers starts refuses a client with no credential with its
// authorization violation and admits its nkey user, and its log, which a test reads through Logs,
// holds the line the server logs when it is ready.
func TestAnNkeyServerAdmitsItsUserAlone(t *testing.T) {
	t.Parallel()
	user, err := nkeys.CreateUser()
	if err != nil {
		t.Fatalf("create an nkey user: %v", err)
	}
	public, err := user.PublicKey()
	if err != nil {
		t.Fatalf("read the nkey user's public key: %v", err)
	}
	server, address := StartNkeyAuthorizedUsers(t, Release, NkeyUser{Public: public})
	if conn, err := nats.Connect(address, nats.Timeout(time.Second), nats.NoReconnect()); err == nil {
		conn.Close()
		t.Fatalf("the server at %s admitted a client with no credential", address)
	} else if !errors.Is(err, nats.ErrAuthorization) {
		t.Fatalf("the server at %s refused a client with no credential with %v, not its authorization violation", address, err)
	}
	conn, err := nats.Connect(address, nats.Nkey(public, user.Sign), nats.Name(t.Name()), nats.Timeout(time.Second), nats.NoReconnect())
	if err != nil {
		t.Fatalf("the server at %s refused its own nkey user: %v", address, err)
	}
	conn.Close()
	logs, err := server.Logs()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logs, readyLine) {
		t.Errorf("the server's log holds no line containing %q:\n%s", readyLine, lastLines(logs))
	}
}

// childServerDirEnv names the directory where the child of
// TestAKilledTestBinaryLeavesNoServerRunning starts its server and writes that server's process id
// (runChildServer).
const childServerDirEnv = "TESTNATS_CHILD_SERVER_DIR"

// childServerUsage is all the child server prints when it is started with -h alone: the role
// TestMain gives it reads -h itself, so a copy that prints this ran as the child.
const childServerUsage = "testnats: the child server of TestAKilledTestBinaryLeavesNoServerRunning: it starts nats-server " +
	Release + " in $" + childServerDirEnv + ", writes the server's process id to pid there and waits to be killed\n"

// childServerCopy is a command that runs this test binary again as the child server, with dir as
// childServerDirEnv and args as its arguments. It fails t where childServerCopyRefusal refuses.
func childServerCopy(t *testing.T, dir string, args ...string) *exec.Cmd {
	t.Helper()
	if err := childServerCopyRefusal(); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self, args...)
	// The child runs no test, so it writes no test report: go test's wrapper under Bazel is off
	// in it, and it has no report file to write.
	cmd.Env = append(slices.DeleteFunc(os.Environ(), func(entry string) bool {
		return strings.HasPrefix(entry, "XML_OUTPUT_FILE=") || strings.HasPrefix(entry, "GO_TEST_WRAP=")
	}), childServerDirEnv+"="+dir, "GO_TEST_WRAP=0")
	return cmd
}

// childServerCopyRefusal is why this process may start no copy of this test binary as the child
// server, nil when it may. TestMain (nats_test.go) runs a process that has childServerDirEnv set as
// the child server, so one that runs the tests runs in a build without that TestMain, and a copy
// started there would run the tests again, each start starting more
// (docs/testing/a-go-test-that-starts-a-copy-of-its-own-test-binary.md).
func childServerCopyRefusal() error {
	if os.Getenv(childServerDirEnv) != "" {
		return fmt.Errorf("this process has %s set, so a test started it as the child server, but it runs the tests: this build of the tests has no TestMain that runs the child, and a copy started here would run the tests again", childServerDirEnv)
	}
	return nil
}

// childServerCopyRefusal, which childServerCopy asks before any copy starts, refuses a process that
// has childServerDirEnv set and no other. While TestMain is in the build no copy reaches it, so
// this test is what holds the refusal.
func TestAProcessStartedAsTheChildServerStartsNoCopy(t *testing.T) {
	// Not parallel: it sets an environment variable of the whole process (t.Setenv).
	t.Setenv(childServerDirEnv, "")
	if err := childServerCopyRefusal(); err != nil {
		t.Fatalf("with %s empty: %v, want no refusal", childServerDirEnv, err)
	}
	t.Setenv(childServerDirEnv, t.TempDir())
	if err := childServerCopyRefusal(); err == nil || !strings.Contains(err.Error(), childServerDirEnv) {
		t.Fatalf("with %s set: %v, want a refusal that names it", childServerDirEnv, err)
	}
}

// A copy started with childServerDirEnv set runs as the child server: on -h it prints
// childServerUsage and starts no server. In a build without TestMain, the testing package reads -h
// before any test runs, prints its own flag usage and exits, so this test fails there by name and
// its copy starts no copy of its own.
func TestACopyStartedAsTheChildServerRunsAsTheChild(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	out, err := childServerCopy(t, dir, "-h").CombinedOutput()
	if err != nil || string(out) != childServerUsage {
		t.Fatalf("a copy started as the child server with -h: %v, printed %q, want exit 0 and %q", err, out, childServerUsage)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("the copy started with -h left %v in its directory (%v), want nothing: it started a server", entries, err)
	}
}

// A nats-server outlives no test binary that started it, however that binary ends: a -timeout
// panic or Bazel's kill at the test's bound runs no cleanup, and a server left running would keep
// its address and its store. The test starts this binary again as a child that starts a server and
// waits, sees that server's process running, kills the child with SIGKILL, which runs nothing of
// the child's, and waits for that same process (its id and its start time) to end.
func TestAKilledTestBinaryLeavesNoServerRunning(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the releases are Linux binaries, and the kernel's parent-death signal is Linux's")
	}
	t.Parallel()
	dir := t.TempDir()
	var output bytes.Buffer
	child := childServerCopy(t, dir)
	child.Stdout, child.Stderr = &output, &output
	if err := child.Start(); err != nil {
		t.Fatalf("start this test binary again as the child: %v", err)
	}
	// exited is closed once the child has exited, and waited is what its Wait answered, so every
	// path below can see the exit without taking it from another.
	exited := make(chan struct{})
	var waited error
	go func() {
		waited = child.Wait()
		close(exited)
	}()
	endChild := func() {
		_ = child.Process.Kill()
		<-exited
	}
	pid, err := awaitChildServer(filepath.Join(dir, "pid"), exited, func() error { return waited })
	if err != nil {
		endChild()
		t.Fatalf("%v; the child's output:\n%s", err, output.String())
	}
	before, err := readProcess(pid)
	if err != nil {
		endChild()
		t.Fatal(err)
	}
	if !before.running() || before.command != "nats-server" {
		endChild()
		t.Fatalf("the child named process %d as its server, which is %+v, not a running nats-server: the check below could see nothing end", pid, before)
	}
	endChild()
	const bound = 10 * time.Second
	for deadline := time.Now().Add(bound); ; time.Sleep(50 * time.Millisecond) {
		now, err := readProcess(pid)
		if err != nil {
			t.Fatal(err)
		}
		if !now.running() || now.start != before.start {
			return
		}
		if time.Now().After(deadline) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			t.Fatalf("nats-server %d of the killed child still runs %s after the child ended: the kernel did not end it with the process that started it", pid, bound)
		}
	}
}

// awaitChildServer answers the process id the child wrote to pidFile once its server was ready,
// within the bound of a start and its readiness, and an error naming how the child exited when it
// exits first: exited is closed then, and waited answers its Wait.
func awaitChildServer(pidFile string, exited <-chan struct{}, waited func() error) (int, error) {
	deadline := time.Now().Add(startupTimeout + readinessTimeout)
	for {
		if text, err := os.ReadFile(pidFile); err == nil {
			pid, err := strconv.Atoi(string(text))
			if err != nil {
				return 0, fmt.Errorf("the child wrote %q as its server's process id: %w", text, err)
			}
			return pid, nil
		}
		select {
		case <-exited:
			return 0, fmt.Errorf("the child exited (%v) before it named its server", waited())
		case <-time.After(50 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			return 0, fmt.Errorf("the child named no server within %s", startupTimeout+readinessTimeout)
		}
	}
}

// process is what /proc says of one process: whether it exists, its state, its start time in
// clock ticks after boot, which tells it from a later process given the same id, and the base
// name of the program its command line starts with.
type process struct {
	exists       bool
	state, start string
	command      string
}

// running is whether the process exists and is no zombie its new parent has yet to reap, which
// runs nothing.
func (p process) running() bool { return p.exists && p.state != "Z" && p.state != "X" }

// readProcess reads process pid from /proc/<pid>/stat and /proc/<pid>/cmdline. A process that is
// gone is one that does not exist, not an error.
func readProcess(pid int) (process, error) {
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if errors.Is(err, os.ErrNotExist) {
		return process{}, nil
	}
	if err != nil {
		return process{}, err
	}
	// The fields after the command's name, which is in parentheses and can hold any byte, a
	// parenthesis among them: the state is stat's third field and the start time its 22nd.
	fields := strings.Fields(string(stat[bytes.LastIndexByte(stat, ')')+1:]))
	if len(fields) < 20 {
		return process{}, fmt.Errorf("/proc/%d/stat holds %d fields after the command, want 20 or more: %q", pid, len(fields), stat)
	}
	p := process{exists: true, state: fields[0], start: fields[19]}
	cmdline, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return process{}, err
	}
	if program, _, _ := bytes.Cut(cmdline, []byte{0}); len(program) > 0 {
		p.command = filepath.Base(string(program))
	}
	return p, nil
}

// runChildServer is TestMain in the child of TestAKilledTestBinaryLeavesNoServerRunning: it starts
// a server of Release in a directory under dir, writes the server's process id to dir/pid and
// sleeps until the parent kills it. It returns 1, naming the failure, when it cannot get that far.
// With -h alone as its arguments it prints childServerUsage and starts nothing.
func runChildServer(dir string, args []string) int {
	if slices.Equal(args, []string{"-h"}) {
		fmt.Print(childServerUsage)
		return 0
	}
	serverDir := filepath.Join(dir, "server")
	if err := os.Mkdir(serverDir, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "make the server's directory: %v\n", err)
		return 1
	}
	server, err := startRelease(Release, serverDir, false, "")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	written := filepath.Join(dir, "pid.new")
	if err := os.WriteFile(written, []byte(strconv.Itoa(server.cmd.Process.Pid)), 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "write the server's process id: %v\n", err)
		return 1
	}
	if err := os.Rename(written, filepath.Join(dir, "pid")); err != nil {
		fmt.Fprintf(os.Stderr, "name the server's process id: %v\n", err)
		return 1
	}
	time.Sleep(startupTimeout + readinessTimeout)
	fmt.Fprintln(os.Stderr, "the parent did not kill the child")
	return 1
}
