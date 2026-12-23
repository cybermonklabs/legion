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
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/procgroup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testcheckout"
	"github.com/sjawhar/envoy/testgo"
)

var builds string

const processDirPrefix = "cmdtest-"

// Main runs the package's tests and then removes every binary they built. A package whose tests
// call BuildCommand, Build or BuildStamped uses it as its TestMain:
// func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }.
func Main(m *testing.M) int { return Run(func() int { return testwait.Run(m) }) }

// Run is Main for a package whose tests also need another harness's Main, which runs the tests
// itself, through testwait.Run: run runs the package's tests through that Main, and Run makes the
// directory before it and removes it after, as Main does:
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
	return BuildCommand(t, Command{Name: name, Flags: tagFlags(tags)})
}

// BuildStamped is Build with the binary stamped with commit as the image build stamps it:
// -ldflags "-X main.buildCommit=<commit>", the variable cmd/dispatch reports on /healthz and
// registers its process under. A test that needs processes serving different builds builds one
// binary per commit.
func BuildStamped(t testing.TB, name, commit string, tags ...string) string {
	t.Helper()
	return BuildCommand(t, StampedCommand(name, commit, tags...))
}

// StampedCommand returns the command BuildStamped builds, so it can also be started early: the
// tags' flag, when any are given, then the stamp's.
func StampedCommand(name, commit string, tags ...string) Command {
	return Command{Name: name, Flags: append(tagFlags(tags), "-ldflags", "-X main.buildCommit="+commit)}
}

func tagFlags(tags []string) []string {
	if len(tags) == 0 {
		return nil
	}
	return []string{"-tags", strings.Join(tags, ",")}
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

var built sync.Map

type builtBinary struct {
	once    sync.Once
	path    string
	failure string
}

var buildCount struct {
	sync.Mutex
	n int
}

type prebuiltFlag string

func (f *prebuiltFlag) UnmarshalJSON(raw []byte) error {
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return fmt.Errorf("a prebuilt flag must be a string")
	}
	return json.Unmarshal(raw, (*string)(f))
}

type prebuiltEntry struct {
	Command  string `json:"command"`
	Binaries []struct {
		Flags []prebuiltFlag `json:"flags"`
		Path  string         `json:"path"`
	} `json:"binaries"`
}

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
// command, flags, environment and ENVOY_TEST_GO_OVERLAY, and shares the result.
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
	binary.once.Do(func() { binary.path, binary.failure = runBuild(c, overlay, false) })
	if binary.path == "" {
		t.Fatalf("build %s: %s", c.Name, binary.failure)
	}
	return binary.path
}

// StartBuild starts the memoised build of c in a goroutine unless it is already built or in
// flight. When it builds, it logs the start and end to stderr and runs the go command under
// nice -n 19 where nice is on the path, so the build can run beside serial tests. BuildCommand
// and the returned function both wait for the result; call the returned function before Main
// or Run removes the build directory. Outside those harnesses, StartBuild logs the refusal
// and returns a function that does nothing.
func StartBuild(c Command) func() {
	if _, configured, _ := prebuiltCommand(c); configured {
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
			binary.path, binary.failure = runBuild(c, overlay, true)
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

func buildEntry(c Command) (Command, string, *builtBinary, error) {
	if builds == "" {
		return c, "", nil, fmt.Errorf("the package's TestMain does not run its tests through cmdtest.Main or cmdtest.Run, " +
			"which make the directory the binary is written into")
	}
	if !filepath.IsAbs(c.Dir) {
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
	parts := append([]string{c.Name, c.Dir, c.Target, overlay, strconv.Itoa(len(c.Flags))}, c.Flags...)
	key := strings.Join(append(parts, c.Env...), "\x00")
	entry, _ := built.LoadOrStore(key, &builtBinary{})
	return c, overlay, entry.(*builtBinary), nil
}

func runBuild(c Command, overlay string, niced bool) (string, string) {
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
	name := "go"
	if niced {
		if nice, err := exec.LookPath("nice"); err == nil {
			name, args = nice, append([]string{"-n", "19", "go"}, args...)
		}
	}
	ctx := context.Background()
	if end, bounded := testwait.MainGiveUpAt(); bounded {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, end)
		defer cancel()
	}
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir, cmd.Env = c.Dir, c.Env
	procgroup.Prepare(cmd)
	cmd.WaitDelay = testwait.CleanupShare()
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	_, err := testgo.Output(cmd)
	if cmd.Process != nil {
		procgroup.KillLeft(cmd.Process.Pid)
	}
	if err != nil && ctx.Err() != nil {
		err = fmt.Errorf("build canceled: %w: %w", ctx.Err(), err)
	}
	if err != nil {
		return "", fmt.Sprintf("%v (go build in %s)", err, cmd.Dir)
	}
	return binary, ""
}

// Process is a binary a test started, with its combined output.
type Process struct {
	Cmd    *exec.Cmd
	Output *LockedBuffer
	Exited <-chan struct{}
	name   string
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
// The test's end waits for Exited after its kill for testwait.CleanupShare(), and after a second
// kill for secondKillWait, or that share where it is shorter, so both waits fit within testwait's
// margin; then it fails the test with Errorf, naming the process's pid and command, with every
// goroutine's stack, and returns while the process's wait goes on.
func StartThen(t testing.TB, name string, cmd *exec.Cmd, afterExit func()) *Process {
	t.Helper()
	exited := make(chan struct{})
	process := &Process{Cmd: cmd, Output: &LockedBuffer{}, Exited: exited, name: name}
	cmd.Stdout, cmd.Stderr = process.Output, process.Output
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
		process.Output.Notify()
	}()
	if err := <-started; err != nil {
		t.Fatalf("start %s: %v", name, err)
	}
	t.Cleanup(func() {
		kill := func() (group bool) {
			mu.Lock()
			if !released {
				procgroup.Kill(cmd.Process.Pid)
				group = true
			}
			mu.Unlock()
			_ = cmd.Process.Kill()
			return group
		}
		kill()
		share := testwait.CleanupShare()
		if exitedWithin(exited, share) {
			return
		}
		secondKill := "a second kill of it"
		if kill() {
			secondKill += " and of the process group it leads"
		}
		secondWait := min(secondKillWait, share)
		if exitedWithin(exited, secondWait) {
			return
		}
		t.Errorf("%s (pid %d, %s) was still not reported exited %s after the test's end killed it and %s after %s: a child it left may hold its output, which its wait reads to the end, or afterExit has not returned; every goroutine:\n%s",
			name, cmd.Process.Pid, cmd, share, secondWait, secondKill, strings.Join(goroutinetest.Traces(), "\n\n"))
	})
	return process
}

const secondKillWait = 2 * time.Second

func exitedWithin(exited <-chan struct{}, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-exited:
		return true
	case <-timer.C:
		return false
	}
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

// WaitExit waits for the process's exit signal through the shared wait. It reports the process
// output if that signal does not arrive before the shared wait's deadline.
func (p *Process) WaitExit(t testing.TB, after string) {
	t.Helper()
	testwait.UntilChanged(t, fmt.Sprintf("%s to exit after %s", p.name, after), func() (*LockedBuffer, bool, <-chan struct{}) {
		select {
		case <-p.Exited:
			return p.Output, true, nil
		default:
			return p.Output, false, p.Exited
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
		read := testwait.UntilChanged(t, fmt.Sprintf("%s to log %q", p.name, line), func() (string, bool, <-chan struct{}) {
			output, changed := p.Output.Snapshot()
			if strings.Contains(output, line) {
				return "", true, nil
			}
			select {
			case <-p.Exited:
				if output = p.Output.String(); strings.Contains(output, line) {
					return "", true, nil
				}
				exited = true
				return output, true, nil
			default:
			}
			return output, false, changed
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
	Port int
	Addr string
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
	file, err := listener.(*net.TCPListener).File()
	_ = listener.Close()
	if err != nil {
		t.Fatalf("hold a loopback port: take the listening socket's descriptor: %v", err)
	}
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
	cmd.Env = append(cmd.Env, envName+"="+strconv.Itoa(3+len(cmd.ExtraFiles)))
	cmd.ExtraFiles = append(cmd.ExtraFiles, h.file)
}

// LockedBuffer is a buffer a process's output, or a logger, writes from more than one goroutine
// while a test reads it. Its body is logtest.Buffer's.
type LockedBuffer = logtest.Buffer
