// Package cmdtest builds a command's binary and runs it as a process a test drives, for the tests
// of more than one command. It is an ordinary package rather than a _test.go file because every
// command is package main, and none can import another's test helpers.
//
// A package whose tests build a command runs them through Main (or Run), which makes the
// directory the binaries are written into and removes it once the tests end:
//
//	func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }
package cmdtest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/procgroup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testcheckout"
)

// builds is the directory Run made for this test process's binaries, empty outside Run.
var builds string

// processDirPrefix begins the name of each test process's directory of builds (builds), followed
// by its pid and a dash. The process holds a flock on its directory while it runs (makeProcessDir),
// and Run removes those of this user's directories whose lock no process holds and whose pid runs
// nowhere here: the ones go test's alarm leaves behind, since the alarm ends the process before
// Run can remove its own.
const processDirPrefix = "cmdtest-"

// Main runs the package's tests and then removes every binary they built. A package whose tests
// call BuildCommand, Build or BuildStamped uses it as its TestMain:
// func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }.
func Main(m *testing.M) int { return Run(m.Run) }

// Run is Main for a package whose tests also need another harness's Main, which runs m.Run
// itself: run runs the package's tests through that Main, and Run makes the directory before it
// and removes it after, as Main does:
// func TestMain(m *testing.M) { os.Exit(cmdtest.Run(func() int { return testnats.Main(m) })) }.
// Before the tests, it removes the directories of builds that this user's ended test processes
// left behind (removeBuildsOfEndedProcesses).
func Run(run func() int) int {
	removeBuildsOfEndedProcesses()
	dir, release, err := makeProcessDir()
	if err != nil {
		fmt.Fprintf(os.Stderr, "cmdtest: make the directory the tests' binaries go into: %v\n", err)
		return 1
	}
	builds = dir
	code := run()
	builds = ""
	err = os.RemoveAll(dir)
	release()
	if err != nil {
		fmt.Fprintf(os.Stderr, "cmdtest: remove the tests' binaries: %v\n", err)
		if code == 0 {
			code = 1
		}
	}
	return code
}

// Build builds the main package of the test's own directory (testcheckout.Dir), its own
// command's, into a binary named name, with the build tags tags when any are given (a test of two
// builds builds one binary with a tag and one without).
func Build(t testing.TB, name string, tags ...string) string {
	t.Helper()
	var flags []string
	if len(tags) > 0 {
		flags = []string{"-tags", strings.Join(tags, ",")}
	}
	return BuildCommand(t, Command{Name: name, Flags: flags})
}

// BuildStamped is Build with the binary stamped with commit as the image build stamps it:
// -ldflags "-X main.buildCommit=<commit>", the variable cmd/dispatch reports on /healthz and
// registers its process under. A test that needs processes serving different builds builds one
// binary per commit.
func BuildStamped(t testing.TB, name, commit string) string {
	t.Helper()
	return BuildCommand(t, StampedCommand(name, commit))
}

// StampedCommand returns the command BuildStamped builds, so it can also be started early.
func StampedCommand(name, commit string) Command {
	return Command{Name: name, Flags: []string{"-ldflags", "-X main.buildCommit=" + commit}}
}

// Command is a binary to build: Name is what the binary is called, Dir the directory go build
// runs in (the checkout's directory of the test's own package, testcheckout.Dir, when empty; a
// relative Dir is from it), Target what it builds ("." when empty), Flags the flags before the
// target, and Env the whole environment of the go command (the process's when nil).
type Command struct {
	Name   string
	Dir    string
	Target string
	Flags  []string
	Env    []string
}

// built is every binary this test process has built, by the build's key (buildEntry).
// go build relinks the whole binary into every -o path it is given, even with nothing to compile:
// 7 to 9 s for the broker on a loaded dev box, and cmd/cipherd's tests start brokers from 29
// buildBroker call sites and 66 startBroker calls, so each command is built once per test process
// and every test that asks for that same build is handed the same binary. Main removes them all
// once the package's tests end.
var built sync.Map

// builtBinary is one memoised build: once runs it and makes callers wait for its result.
// path is what it wrote, empty where it failed, and failure is why. mu guards asked, set once a
// test has asked for the build (BuildCommand), and stop, the cancel of the build's go command while
// it runs under nice (StartBuild's early build), which ask and StopUnaskedBuilds call.
type builtBinary struct {
	once    sync.Once
	path    string
	failure string
	mu      sync.Mutex
	asked   bool
	stop    context.CancelFunc
}

// ask records that a test waits for b's build, and stops the build's go command where it runs
// under nice -n 19, so that runBuild builds it again at the test's priority from what the stopped
// command left in the build cache. Beside busy processes at nice 0, a command at nice 19 gets
// about 1.4 % of each CPU they share (CFS weights 15 and 1024): cmd/dispatch's early build of its
// next schema version was still running after 18 minutes in a loaded build pod, past the test
// binary's deadline.
func (b *builtBinary) ask() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.asked = true
	if b.stop != nil {
		b.stop()
	}
}

// unaskedStopped is set once StopUnaskedBuilds has run: from then on a build no test has asked for
// runs no go command (attempt).
var unaskedStopped atomic.Bool

// errUnasked is the failure of a build StopUnaskedBuilds stopped or kept from starting.
var errUnasked = errors.New("stopped: no test asked for it before the tests ended")

// StopUnaskedBuilds stops each early build (StartBuild) that no test has asked for and that still
// runs under nice, and keeps any build no test has asked for from starting later; each fails with
// "stopped: no test asked for it before the tests ended". A TestMain that starts early builds calls
// it once its tests have ended and before it waits for those builds, so that wait is not on a niced
// build no test needs: one whose test failed before it asked, or never ran (-failfast). It sets
// unaskedStopped before it visits the builds, and attempt reads that under a build's lock, so a
// niced build is either visited with its stop set or never started.
func StopUnaskedBuilds() {
	unaskedStopped.Store(true)
	built.Range(func(_, entry any) bool {
		b := entry.(*builtBinary)
		b.mu.Lock()
		if !b.asked && b.stop != nil {
			b.stop()
		}
		b.mu.Unlock()
		return true
	})
}

// buildCount numbers the builds, so each is written into a directory of its own: two builds of
// one name with other flags or environments are two binaries.
var buildCount struct {
	sync.Mutex
	n int
}

// prebuiltFlag rejects JSON null instead of decoding it as an empty Go string.
type prebuiltFlag string

func (f *prebuiltFlag) UnmarshalJSON(raw []byte) error {
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return fmt.Errorf("a prebuilt flag must be a string")
	}
	return json.Unmarshal(raw, (*string)(f))
}

// prebuiltEntry is one command's declared binaries in ENVOY_TEST_BINARIES: the command's name and,
// for each set of build flags a test asks for, the runfile Bazel built with them.
type prebuiltEntry struct {
	Command  string `json:"command"`
	Binaries []struct {
		Flags []prebuiltFlag `json:"flags"`
		Path  string         `json:"path"`
	} `json:"binaries"`
}

// prebuiltEntries parses ENVOY_TEST_BINARIES: one command's entry, or a JSON array of entries
// that names each command at most once.
func prebuiltEntries(raw string) ([]prebuiltEntry, error) {
	text := bytes.TrimSpace([]byte(raw))
	var entries []prebuiltEntry
	if bytes.HasPrefix(text, []byte("[")) {
		if err := json.Unmarshal(text, &entries); err != nil {
			return nil, fmt.Errorf("parse ENVOY_TEST_BINARIES: %w", err)
		}
	} else {
		entries = make([]prebuiltEntry, 1)
		if err := json.Unmarshal(text, &entries[0]); err != nil {
			return nil, fmt.Errorf("parse ENVOY_TEST_BINARIES: %w", err)
		}
	}
	seen := make(map[string]bool, len(entries))
	for _, entry := range entries {
		if entry.Command == "" {
			return nil, fmt.Errorf("ENVOY_TEST_BINARIES has an entry that names no command")
		}
		if seen[entry.Command] {
			return nil, fmt.Errorf("ENVOY_TEST_BINARIES names command %q more than once", entry.Command)
		}
		seen[entry.Command] = true
	}
	return entries, nil
}

// prebuiltCommand resolves a declared command and its flag-to-runfile variants from
// ENVOY_TEST_BINARIES (prebuiltEntries), by the command's name. A configured manifest with no entry
// for the name, or no binary for its flags, is a failure, not permission to build from the host
// checkout. The entry stands for the command whatever its Dir and Target, which only say where the
// host go finds the package: the test target's BUILD file names the go_binary instead. An
// environment or an overlay changes how the package is built, which no declared binary records, so
// either is refused.
func prebuiltCommand(c Command) (string, bool, error) {
	raw, configured := os.LookupEnv("ENVOY_TEST_BINARIES")
	if !configured {
		return "", false, nil
	}
	if c.Env != nil || os.Getenv("ENVOY_TEST_GO_OVERLAY") != "" {
		return "", true, fmt.Errorf("declared binary for %q cannot use an explicit environment or overlay", c.Name)
	}
	entries, err := prebuiltEntries(raw)
	if err != nil {
		return "", true, err
	}
	at := slices.IndexFunc(entries, func(entry prebuiltEntry) bool { return entry.Command == c.Name })
	if at < 0 {
		return "", true, fmt.Errorf("no declared binaries for command %q", c.Name)
	}
	var path string
	found := false
	for _, binary := range entries[at].Binaries {
		if binary.Flags == nil {
			return "", true, fmt.Errorf("declared binary for %s has no flag list", c.Name)
		}
		if !slices.EqualFunc(binary.Flags, c.Flags, func(flag prebuiltFlag, requested string) bool {
			return string(flag) == requested
		}) {
			continue
		}
		if found {
			return "", true, fmt.Errorf("multiple declared binaries for %s with flags %q", c.Name, c.Flags)
		}
		path, found = binary.Path, true
	}
	if !found || !filepath.IsLocal(filepath.FromSlash(path)) {
		return "", true, fmt.Errorf("no declared binary for %s with flags %q", c.Name, c.Flags)
	}
	root := os.Getenv("TEST_SRCDIR")
	if root == "" {
		return "", true, fmt.Errorf("ENVOY_TEST_BINARIES requires TEST_SRCDIR")
	}
	return filepath.Join(root, filepath.FromSlash(path)), true, nil
}

// BuildCommand returns a declared binary when configured; otherwise it builds c once per
// command, flags, environment and ENVOY_TEST_GO_OVERLAY, and shares the result. A test that
// asks for a build StartBuild runs under nice stops it and builds it again at the test's own
// priority (builtBinary.ask).
func BuildCommand(t testing.TB, c Command) string {
	t.Helper()
	if path, configured, err := prebuiltCommand(c); configured {
		if err != nil {
			t.Fatal(err)
		}
		return path
	}
	c, overlay, binary, err := buildEntry(c)
	if err != nil {
		t.Fatalf("build %s: %v", c.Name, err)
	}
	binary.ask()
	binary.once.Do(func() { binary.path, binary.failure = runBuild(c, overlay, binary) })
	if binary.path == "" {
		t.Fatalf("build %s: %s", c.Name, binary.failure)
	}
	return binary.path
}

// StartBuild starts the memoised build of c in a goroutine unless it is already built or in
// flight. When it builds, it logs the start and end to stderr and runs the go command under
// nice -n 19 where nice is on the path, so the build can run beside serial tests, until a test
// asks for it: BuildCommand then stops the niced command and the build runs again without nice,
// as it runs from the start where a test asked first. BuildCommand and the returned function
// both wait for the result; the returned function does not ask, so the build stays niced while
// only it waits. A TestMain calls StopUnaskedBuilds once its tests have ended, then the returned
// function, before Main or Run removes the build directory. Outside those harnesses, StartBuild
// logs the refusal and returns a function that does nothing.
func StartBuild(c Command) func() {
	if _, configured, _ := prebuiltCommand(c); configured {
		// BuildCommand reports a missing or refused declared binary to the test that asks for it.
		return func() {}
	}
	copyEnv := c.Env != nil
	c, overlay, binary, err := buildEntry(c)
	if err != nil {
		fmt.Fprintf(os.Stderr, "cmdtest: early build %s not started: %v\n", c.Name, err)
		return func() {}
	}
	c.Flags = slices.Clone(c.Flags)
	if copyEnv {
		c.Env = slices.Clone(c.Env)
	}
	do := func() {
		binary.once.Do(func() {
			started := time.Now()
			fmt.Fprintf(os.Stderr, "cmdtest: early build %s started\n", c.Name)
			binary.path, binary.failure = runBuild(c, overlay, binary)
			if binary.path != "" {
				fmt.Fprintf(os.Stderr, "cmdtest: early build %s ended after %s: %s\n", c.Name, time.Since(started), binary.path)
			} else {
				line, _, _ := strings.Cut(binary.failure, "\n")
				fmt.Fprintf(os.Stderr, "cmdtest: early build %s ended after %s: failed: %s\n", c.Name, time.Since(started), line)
			}
		})
	}
	go do()
	return do
}

// buildEntry resolves the command and finds the memo entry for its exact build inputs.
func buildEntry(c Command) (Command, string, *builtBinary, error) {
	if builds == "" {
		return c, "", nil, fmt.Errorf("the package's TestMain does not run its tests through cmdtest.Main or cmdtest.Run, " +
			"which make the directory the binary is written into")
	}
	if !filepath.IsAbs(c.Dir) {
		// The checkout's directory of the test's own package, and a relative Dir from it: under Bazel
		// the working directory is the package's directory of the runfiles tree, which holds no module
		// (testcheckout), so filepath.Abs would name that one.
		source, err := testcheckout.Find()
		if err != nil {
			return c, "", nil, err
		}
		c.Dir = filepath.Join(source, c.Dir)
	}
	if c.Env == nil {
		c.Env = os.Environ()
	}
	overlay := os.Getenv("ENVOY_TEST_GO_OVERLAY")
	// The count of the flags stands between them and the environment, so a value that moves from
	// one of the two to the other is another key rather than the same one.
	parts := append([]string{c.Name, c.Dir, c.Target, overlay, strconv.Itoa(len(c.Flags))}, c.Flags...)
	key := strings.Join(append(parts, c.Env...), "\x00")
	entry, _ := built.LoadOrStore(key, &builtBinary{})
	return c, overlay, entry.(*builtBinary), nil
}

// runBuild is one go build of c, into a binary named c.Name under a directory of its own in
// builds. It returns the binary's path, or the empty path and why the build failed. It builds with
// -buildvcs=false, so the binary records no commit whether the checkout is clean, as CI's is, or
// changed, as a developer's often is: internal/buildversion names a connection's build from that
// record, and a test that reads a connection's name or a log line's name field would otherwise
// pass on one checkout and fail on the other. A test that needs a stamped build passes its
// -ldflags in Command.Flags, as BuildStamped does. Each go command ends at the moment a wait in
// TestMain gives up (testwait.MainGiveUpAt), and a build cut there fails as canceled. While no test
// has asked for entry's build (builtBinary.ask), as for StartBuild's early builds, it runs the go
// command under nice -n 19 where nice is on the path (attempt); where that command fails once a
// test has asked, whether the ask stopped it or it failed by itself, it builds again with go as
// is, as every other build runs, and where StopUnaskedBuilds stopped it or kept it from starting,
// it fails with that.
func runBuild(c Command, overlay string, entry *builtBinary) (string, string) {
	buildCount.Lock()
	buildCount.n++
	dir := filepath.Join(builds, strconv.Itoa(buildCount.n))
	buildCount.Unlock()
	if err := os.Mkdir(dir, 0o755); err != nil {
		return "", err.Error()
	}
	binary := filepath.Join(dir, c.Name)
	args := []string{"build", "-buildvcs=false", "-o", binary}
	if overlay != "" {
		args = append(args, "-overlay", overlay)
	}
	args = append(args, c.Flags...)
	target := c.Target
	if target == "" {
		target = "."
	}
	args = append(args, target)
	ctx := context.Background()
	if end, bounded := testwait.MainGiveUpAt(); bounded {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, end)
		defer cancel()
	}
	for {
		var out bytes.Buffer
		again, err := entry.attempt(ctx, c, dir, args, &out)
		switch {
		case err == nil:
			return binary, ""
		case ctx.Err() != nil:
			return "", fmt.Sprintf("build canceled: %v (go build in %s)\n%s", ctx.Err(), c.Dir, out.Bytes())
		case errors.Is(err, errUnasked):
			return "", err.Error()
		case !again:
			return "", fmt.Sprintf("%v (go build in %s)\n%s", err, c.Dir, out.Bytes())
		}
		fmt.Fprintf(os.Stderr, "cmdtest: early build %s ended under nice as a test asks for it: building it again without nice\n", c.Name)
	}
}

// attempt runs the go command of b's build once with args under ctx, its output into out, and
// answers its error, with again where the command ran under nice and failed once a test had asked
// for the build. The command runs through procgroup: in a process group of its own, which the end
// of its context kills whole, and with SIGKILL as its parent-death signal where the platform has
// one, so a test binary that is interrupted or killed takes the command with it. That signal
// follows the thread that started the command, so the goroutine keeps its OS thread from the start
// until the wait, after which it ends any compiler or linker left in the group. While no test has
// asked for the build and nice is on the path, the command runs under nice -n 19, b.stop being its
// context's cancel until the command has been waited for, and its GOTMPDIR is dir, the build's own
// directory, so the work directory a stopped go command leaves goes when Run removes builds. Once
// StopUnaskedBuilds has run, a build no test has asked for starts no command, and one it stopped
// answers errUnasked. b.mu is held from the choice to the start, so an ask either finds b.stop or
// keeps the command from being niced.
func (b *builtBinary) attempt(ctx context.Context, c Command, dir string, args []string, out *bytes.Buffer) (again bool, err error) {
	b.mu.Lock()
	if !b.asked && unaskedStopped.Load() {
		b.mu.Unlock()
		return false, errUnasked
	}
	nice := ""
	if !b.asked {
		nice, _ = exec.LookPath("nice")
	}
	if nice == "" {
		b.mu.Unlock()
		cmd := exec.CommandContext(ctx, "go", args...)
		cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = c.Dir, c.Env, out, out
		procgroup.Prepare(cmd)
		cmd.WaitDelay = testwait.CleanupShare
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		if err = cmd.Start(); err == nil {
			pid := cmd.Process.Pid
			err = cmd.Wait()
			procgroup.KillLeft(pid)
		}
		return false, err
	}
	stop, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(stop, nice, append([]string{"-n", "19", "go"}, args...)...)
	cmd.Dir, cmd.Stdout, cmd.Stderr = c.Dir, out, out
	cmd.Env = append(slices.Clip(c.Env), "GOTMPDIR="+dir)
	procgroup.Prepare(cmd)
	cmd.WaitDelay = testwait.CleanupShare
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err = cmd.Start(); err == nil {
		b.stop = cancel
		b.mu.Unlock()
		pid := cmd.Process.Pid
		err = cmd.Wait()
		procgroup.KillLeft(pid)
		b.mu.Lock()
		b.stop = nil
	}
	defer b.mu.Unlock()
	switch {
	case err == nil:
		return false, nil
	case b.asked:
		return true, err
	case stop.Err() != nil:
		return false, errUnasked
	}
	return false, err
}

// Process is a binary a test started, with its combined output.
type Process struct {
	Cmd    *exec.Cmd
	Output *LockedBuffer
	// Exited is closed once the process has exited, Cmd.ProcessState is set and the afterExit
	// StartThen was given has returned.
	Exited <-chan struct{}
	// name is what failures call the process.
	name string
}

// Start starts cmd, which failures call name, with its standard output and error captured in
// Output, and kills it when the test ends if it is still running. A process that leads a process
// group of its own (procgroup.Leads) ends with what is left in its group, such as a child a killed
// parent left writing into the test's directories, when it exits and at the test's end, and it ends
// with the test process however that ends (procgroup.EndWithParent). It closes every file in
// cmd.ExtraFiles once cmd.Start returns, whether the process started or not (CloseExtraFiles).
func Start(t testing.TB, name string, cmd *exec.Cmd) *Process {
	t.Helper()
	return StartThen(t, name, cmd, nil)
}

// StartThen is Start with afterExit, which runs once cmd.Wait has returned and before Exited is
// closed, in the goroutine that waits on the process. So whoever sees Exited closed sees what
// afterExit did. afterExit never runs for a process that did not start, and nil runs nothing.
func StartThen(t testing.TB, name string, cmd *exec.Cmd, afterExit func()) *Process {
	t.Helper()
	exited := make(chan struct{})
	process := &Process{Cmd: cmd, Output: &LockedBuffer{}, Exited: exited, name: name}
	cmd.Stdout, cmd.Stderr = process.Output, process.Output
	// A process that leads a group of its own (procgroup.Leads) ends with that group, whose id is
	// its pid, which names nothing else until the process is reaped. So the group is killed only
	// under mu while the leader is not released, and the waiter releases it under mu before its
	// wait reaps it: on Linux it first holds the exited leader unreaped (procgroup.HoldExit) and
	// kills the group then, which ends what the leader left in it. Where a wait cannot hold the
	// leader, the waiter releases it at once. The leader's parent-death signal follows the thread
	// that started it, so the waiter starts it and keeps that thread until it has reaped it.
	leads := procgroup.Leads(cmd)
	if leads {
		procgroup.EndWithParent(cmd)
	}
	var mu sync.Mutex
	released := !leads
	started := make(chan error, 1)
	go func() {
		if leads {
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
		}
		err := cmd.Start()
		CloseExtraFiles(cmd)
		started <- err
		if err != nil {
			return
		}
		if leads {
			held := procgroup.HoldExit(cmd.Process.Pid)
			mu.Lock()
			released = true
			if held {
				procgroup.Kill(cmd.Process.Pid)
			}
			mu.Unlock()
		}
		_ = cmd.Wait()
		if afterExit != nil {
			afterExit()
		}
		close(exited)
	}()
	if err := <-started; err != nil {
		t.Fatalf("start %s: %v", name, err)
	}
	t.Cleanup(func() {
		mu.Lock()
		if !released {
			procgroup.Kill(cmd.Process.Pid)
		}
		mu.Unlock()
		_ = cmd.Process.Kill()
		<-exited
	})
	return process
}

// CloseExtraFiles closes the test's copy of every file in cmd.ExtraFiles. Call it once cmd.Start
// returns, whether the process started or not: a started process holds its own copies from then
// on, so a socket a HeldPort passed it is released when it exits.
func CloseExtraFiles(cmd *exec.Cmd) {
	for _, file := range cmd.ExtraFiles {
		_ = file.Close()
	}
}

// Terminate sends the process SIGTERM, as a deploy stops it, and returns when it was sent.
func (p *Process) Terminate(t testing.TB) time.Time {
	t.Helper()
	signalled := time.Now()
	if err := p.Cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("SIGTERM %s: %v", p.name, err)
	}
	return signalled
}

// WaitExit waits through the shared wait for the process to exit, and fails the test with its
// output when it never does; after names what it was waiting on. Each ask reads only Exited: the
// reading is the output buffer itself, which only the failure copies.
func (p *Process) WaitExit(t testing.TB, after string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%s to exit after %s", p.name, after), func() (*LockedBuffer, bool) {
		select {
		case <-p.Exited:
			return p.Output, true
		default:
			return p.Output, false
		}
	})
}

// WaitForOutput waits through the shared wait for each of lines to appear in the process's
// output, and fails the test at once when the process exits before one has. That failure is
// WaitForOutput's own, so it names the caller's line, as a helper's failure does: the read inside
// the wait only notes the exit, since a t.Fatalf there would name this file instead.
func (p *Process) WaitForOutput(t testing.TB, lines ...string) {
	t.Helper()
	for _, line := range lines {
		exited := false
		read := testwait.Until(t, fmt.Sprintf("%s to log %q", p.name, line), func() (string, bool) {
			output := p.Output.String()
			if strings.Contains(output, line) {
				return "", true
			}
			select {
			case <-p.Exited:
				// Exited closes only once the output is whole, so this read is final.
				if output = p.Output.String(); strings.Contains(output, line) {
					return "", true
				}
				exited = true
				return output, true
			default:
			}
			return output, false
		})
		if exited {
			t.Fatalf("%s exited before it logged %q:\n%s", p.name, line, read)
		}
	}
}

// HeldPort is a loopback TCP port the kernel chose, held by a listening socket from the moment
// HoldPort returns until the process the test passes it to serves on it, so no other program can
// take the port in between.
type HeldPort struct {
	// Port is the port the kernel chose.
	Port int
	// Addr is the address the socket listens on, 127.0.0.1:Port.
	Addr string
	// file holds the listening socket until Start has handed it to the process.
	file *os.File
}

// HoldPort opens a listening socket on a loopback port the kernel chooses, for the test to hand to
// the process it starts with Pass. The test's copy closes once Start has started that process, or
// when the test ends.
func HoldPort(t testing.TB) *HeldPort {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("hold a loopback port: %v", err)
	}
	// The file is a descriptor of its own for the socket, so the socket stays listening once the
	// listener is closed.
	file, err := listener.(*net.TCPListener).File()
	_ = listener.Close()
	if err != nil {
		t.Fatalf("hold a loopback port: take the listening socket's descriptor: %v", err)
	}
	// A File closed twice closes its descriptor once, so this is safe after Start has closed it.
	t.Cleanup(func() { _ = file.Close() })
	addr := listener.Addr().(*net.TCPAddr)
	return &HeldPort{Port: addr.Port, Addr: addr.String(), file: file}
}

// Pass hands the held socket to cmd: it adds the socket to cmd.ExtraFiles and sets envName to the
// descriptor number the process inherits it as. It appends to cmd.Env, or to this process's
// environment when cmd.Env is nil, so call it after cmd.Env is assigned. Start then closes the
// test's copy.
func (h *HeldPort) Pass(cmd *exec.Cmd, envName string) {
	if cmd.Env == nil {
		cmd.Env = os.Environ()
	}
	// ExtraFiles entry i is descriptor 3+i in the process.
	cmd.Env = append(cmd.Env, envName+"="+strconv.Itoa(3+len(cmd.ExtraFiles)))
	cmd.ExtraFiles = append(cmd.ExtraFiles, h.file)
}

// SocketListens reports whether /proc/net/tcp lists a listening socket of inode, on any address:
// the inode names a socket whoever holds a descriptor of it, where its port is any program's to
// bind once the socket is closed. A line's fourth field is its state, 0A for LISTEN, and its
// tenth the socket's inode.
func SocketListens(t testing.TB, inode string) bool {
	t.Helper()
	table, err := os.ReadFile("/proc/net/tcp")
	if err != nil {
		t.Fatalf("read the listening sockets: %v", err)
	}
	for line := range strings.SplitSeq(string(table), "\n") {
		if fields := strings.Fields(line); len(fields) > 9 && fields[3] == "0A" && fields[9] == inode {
			return true
		}
	}
	return false
}

// LockedBuffer is a buffer a process's output, or a logger, writes from more than one goroutine
// while a test reads it. Its body is logtest.Buffer's.
type LockedBuffer = logtest.Buffer
