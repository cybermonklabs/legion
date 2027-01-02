package cmdtest

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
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

func Main(m *testing.M) int { return Run(func() int { return testwait.Run(m) }) }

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

func Build(t testing.TB, name string, tags ...string) string {
	t.Helper()
	return BuildCommand(t, Command{Name: name, Flags: tagFlags(tags)})
}

func BuildStamped(t testing.TB, name, commit string, tags ...string) string {
	t.Helper()
	return BuildCommand(t, StampedCommand(name, commit, tags...))
}

func StampedCommand(name, commit string, tags ...string) Command {
	return Command{Name: name, Flags: append(tagFlags(tags), "-ldflags", "-X main.buildCommit="+commit)}
}

func tagFlags(tags []string) []string {
	if len(tags) == 0 {
		return nil
	}
	return []string{"-tags", strings.Join(tags, ",")}
}

type Command struct {
	Name   string
	Dir    string
	Target string
	Flags  []string
	Env    []string

	goCommand string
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

// A caller that starts a process for each test can build the commands once and name them in
// ENVOY_TEST_SHARED_BINARIES, a list of {name, dir, target, flags, env, unread, path} with absolute
// paths. Its flags are the stamped flags that BuildCommand builds with, which it compares exactly:
// the two lines that packages/envoy/scripts/nats-server-stamp.sh prints for the caller's -ldflags
// values (-buildvcs=false, and one -ldflags that adds the NATS version stamp to them), then the
// caller's other flags. The caller runs `go build -buildvcs=false -o <path> <flags> <target>` in dir, with PWD set
// to dir and with the PATH that its tests will have: go test puts $GOROOT/bin first, and only the
// go of the first directory counts as the same. Nothing compares such a program with its sources,
// or with the files that the environment points to, such as the toolchain and the file of
// `go env -w`. So the caller builds it anew before each run, and changes none of those while the
// tests run.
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

// NextReleaseVariable names the packages/envoy directory of a checkout of a later release. A test that
// upgrades its programs in place, over the same database and servers, starts the later release's
// programs from that checkout (NextRelease), and this checkout's again where it is unset.
const NextReleaseVariable = "ENVOY_TEST_NEXT_RELEASE"

// NextRelease is the program that replaces current in an upgrade: c built in the directory pkg of the
// checkout NextReleaseVariable names, or current where it names none.
func NextRelease(t testing.TB, current string, c Command, pkg string) string {
	t.Helper()
	root := os.Getenv(NextReleaseVariable)
	if root == "" {
		return current
	}
	c.Name, c.Dir, c.Target = c.Name+"-next-release", filepath.Join(root, pkg), ""
	return BuildCommand(t, c)
}

func StartBuild(c Command) func() {
	if _, configured, _ := prebuiltCommand(c); configured {
		return func() {}
	}
	c, overlay, binary, err := buildEntry(c)
	if err != nil {
		fmt.Fprintf(os.Stderr, "cmdtest: early build %s not started: %v\n", c.Name, err)
		return func() {}
	}
	c.Flags = slices.Clone(c.Flags)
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
	c.Env = append(buildEnv(c.Env), "PWD="+c.Dir)
	goCommand, err := exec.LookPath("go")
	if err != nil {
		return c, "", nil, err
	}
	c.goCommand = goCommand
	overlay := os.Getenv("ENVOY_TEST_GO_OVERLAY")
	parts := append([]string{c.Name, c.Dir, c.Target, overlay, c.goCommand, strconv.Itoa(len(c.Flags))}, c.Flags...)
	key := strings.Join(append(parts, c.Env...), "\x00")
	entry, _ := built.LoadOrStore(key, &builtBinary{})
	return c, overlay, entry.(*builtBinary), nil
}

func buildEnv(env []string) []string {
	return slices.DeleteFunc(slices.Clone(env), func(entry string) bool {
		return strings.HasPrefix(entry, "DISPATCH_") || strings.HasPrefix(entry, "ENVOY_") || strings.HasPrefix(entry, "CMD_DISPATCH_") ||
			strings.HasPrefix(entry, "PWD=")
	})
}

const sharedBinariesEnv = "ENVOY_TEST_SHARED_BINARIES"

type sharedBinary struct {
	Name   string            `json:"name"`
	Dir    string            `json:"dir"`
	Target string            `json:"target"`
	Flags  []string          `json:"flags"`
	Env    map[string]string `json:"env"`
	Unread []string          `json:"unread"`
	Path   string            `json:"path"`
}

func (b sharedBinary) builtWith(goCommand string, env []string) bool {
	if first, _, _ := strings.Cut(b.Env["PATH"], string(filepath.ListSeparator)); filepath.Join(first, "go") != goCommand {
		return false
	}
	theirs, ours := maps.Clone(b.Env), make(map[string]string, len(env))
	for _, entry := range env {
		name, value, _ := strings.Cut(entry, "=")
		ours[name] = value
	}
	for _, name := range b.Unread {
		delete(theirs, name)
		delete(ours, name)
	}
	return maps.Equal(theirs, ours)
}

func sharedPath(c Command, overlay string) (string, error) {
	raw, set := os.LookupEnv(sharedBinariesEnv)
	if !set || overlay != "" {
		return "", nil
	}
	var binaries []sharedBinary
	if err := json.Unmarshal([]byte(raw), &binaries); err != nil {
		return "", fmt.Errorf("parse %s: %w", sharedBinariesEnv, err)
	}
	path := ""
	for _, binary := range binaries {
		if binary.Flags == nil || binary.Env == nil {
			return "", fmt.Errorf("%s names %q without its flags or its environment", sharedBinariesEnv, binary.Name)
		}
		if binary.Name != c.Name || binary.Dir != c.Dir || cmp.Or(binary.Target, ".") != cmp.Or(c.Target, ".") ||
			!slices.Equal(binary.Flags, c.Flags) || !binary.builtWith(c.goCommand, c.Env) {
			continue
		}
		if path != "" {
			return "", fmt.Errorf("%s names %q with flags %q more than once", sharedBinariesEnv, c.Name, c.Flags)
		}
		if info, err := os.Stat(binary.Path); err != nil || !info.Mode().IsRegular() || !filepath.IsAbs(binary.Path) {
			return "", fmt.Errorf("%s names %q for %q, which is no file with an absolute path", sharedBinariesEnv, binary.Path, c.Name)
		}
		path = binary.Path
	}
	return path, nil
}

func runBuild(c Command, overlay string, niced bool) (string, string) {
	var err error
	if c.Flags, err = stampedFlags(c.Flags); err != nil {
		return "", err.Error()
	}
	if path, err := sharedPath(c, overlay); err != nil {
		return "", err.Error()
	} else if path != "" {
		return path, ""
	}
	buildCount.Lock()
	buildCount.n++
	dir := filepath.Join(builds, strconv.Itoa(buildCount.n))
	buildCount.Unlock()
	if err := os.Mkdir(dir, 0o755); err != nil {
		return "", err.Error()
	}
	binary := filepath.Join(dir, c.Name)
	args := []string{"build", "-o", binary}
	if overlay != "" {
		args = append(args, "-overlay", overlay)
	}
	args = append(args, c.Flags...)
	target := c.Target
	if target == "" {
		target = "."
	}
	args = append(args, target)
	name := c.goCommand
	if niced {
		if nice, err := exec.LookPath("nice"); err == nil {
			name, args = nice, append([]string{"-n", "19", c.goCommand}, args...)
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
	_, err = testgo.Output(cmd)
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

const stampHelper = "packages/envoy/scripts/nats-server-stamp.sh"

func stampedFlags(flags []string) ([]string, error) {
	var linker, rest []string
	for i := 0; i < len(flags); i++ {
		if value, joined := strings.CutPrefix(flags[i], "-ldflags="); joined {
			linker = append(linker, value)
		} else if flags[i] == "-ldflags" && i+1 < len(flags) {
			i++
			linker = append(linker, flags[i])
		} else {
			rest = append(rest, flags[i])
		}
	}
	dir, err := testcheckout.Find()
	if err != nil {
		return nil, err
	}
	helper := ""
	for at := dir; helper == ""; {
		if _, err := os.Stat(filepath.Join(at, stampHelper)); err == nil {
			helper = filepath.Join(at, stampHelper)
		} else if parent := filepath.Dir(at); parent != at {
			at = parent
		} else {
			return nil, fmt.Errorf("no %s above %s, so the build cannot take the stamp rule's flags", stampHelper, dir)
		}
	}
	var stderr bytes.Buffer
	cmd := exec.Command("bash", append([]string{helper}, linker...)...)
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("%s: %w: %s", stampHelper, err, strings.TrimSpace(stderr.String()))
	}
	return append(strings.Split(strings.TrimSpace(string(out)), "\n"), rest...), nil
}

type Process struct {
	Cmd      *exec.Cmd
	Output   *LockedBuffer
	Exited   <-chan struct{}
	name     string
	exitedAt time.Time
}

// ExitedAt is when the process's Wait returned, read as it returned rather than when a test got
// round to receiving from Exited. Read it only after Exited is closed.
func (p *Process) ExitedAt() time.Time { return p.exitedAt }

func Start(t testing.TB, name string, cmd *exec.Cmd) *Process {
	t.Helper()
	return StartThen(t, name, cmd, nil)
}

func StartThen(t testing.TB, name string, cmd *exec.Cmd, afterExit func()) *Process {
	t.Helper()
	exited := make(chan struct{})
	process := &Process{Cmd: cmd, Output: &LockedBuffer{}, Exited: exited, name: name}
	cmd.Stdout, cmd.Stderr = process.Output, process.Output
	// A deadline on cmd is the moment at which WaitExit gives up and asks the process for its stacks,
	// and a kill at that moment loses them. The end of the test ends the process.
	cmd.Cancel = nil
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
		process.exitedAt = time.Now()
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
		if exitedWithin(exited, stopWait()) {
			return
		}
		secondKill := "a second kill of it"
		if kill() {
			secondKill += " and of the process group it leads"
		}
		if exitedWithin(exited, secondKillWait) {
			return
		}
		t.Errorf("%s (pid %d, %s) was still not reported exited %s after the test's end killed it and %s after %s: a child it left may hold its output, which its wait reads to the end, or afterExit has not returned; every goroutine:\n%s",
			name, cmd.Process.Pid, cmd, stopWait(), secondKillWait, secondKill, strings.Join(goroutinetest.Traces(), "\n\n"))
	})
	return process
}

func stopWait() time.Duration { return testwait.CleanupShare() }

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

func CloseExtraFiles(cmd *exec.Cmd) {
	for _, file := range cmd.ExtraFiles {
		_ = file.Close()
	}
}

func (p *Process) Terminate(t testing.TB) time.Time {
	t.Helper()
	signalled := time.Now()
	if err := p.Cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("SIGTERM %s: %v", p.name, err)
	}
	return signalled
}

func (p *Process) WaitExit(t testing.TB, after string) {
	t.Helper()
	exited := false
	defer func() {
		if !exited {
			output := p.Output.String()
			t.Logf("%s, which did not exit after %s, wrote:\n%s\nand answers SIGQUIT with:\n%s", p.name, after, output[max(0, len(output)-giveUpLimit):], p.stacks(len(output)))
		}
	}()
	testwait.Receive(t, fmt.Sprintf("%s to exit after %s", p.name, after), p.Exited)
	exited = true
}

const giveUpLimit = 128 << 10

func (p *Process) stacks(written int) string {
	if err := p.Cmd.Process.Signal(syscall.SIGQUIT); err != nil {
		return err.Error()
	}
	end := "it still runs, so the end of this may be missing"
	if exitedWithin(p.Exited, stopWait()) {
		end = p.Cmd.ProcessState.String()
	}
	stacks := p.Output.String()[written:]
	return fmt.Sprintf("%s\n(%s)", stacks[:min(len(stacks), giveUpLimit)], end)
}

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

type HeldPort struct {
	Port int
	Addr string
	file *os.File
}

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

func (h *HeldPort) Pass(cmd *exec.Cmd, envName string) {
	if cmd.Env == nil {
		cmd.Env = os.Environ()
	}
	cmd.Env = append(cmd.Env, envName+"="+strconv.Itoa(3+len(cmd.ExtraFiles)))
	cmd.ExtraFiles = append(cmd.ExtraFiles, h.file)
}

type LockedBuffer = logtest.Buffer
