package cmdtest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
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

type Process struct {
	Cmd    *exec.Cmd
	Output *LockedBuffer
	Exited <-chan struct{}
	name   string
}

func Start(t testing.TB, name string, cmd *exec.Cmd) *Process {
	t.Helper()
	return StartThen(t, name, cmd, nil)
}

func StartThen(t testing.TB, name string, cmd *exec.Cmd, afterExit func()) *Process {
	t.Helper()
	exited := make(chan struct{})
	process := &Process{Cmd: cmd, Output: &LockedBuffer{}, Exited: exited, name: name}
	sink, diagnosticFile := diagnostic9444Output(t, process.Output)
	diagnostic9444Environment(cmd, diagnosticFile)
	cmd.Stdout, cmd.Stderr = sink, sink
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
		diagnostic9444Phase(t, "childStart before")
		err := cmd.Start()
		diagnostic9444Phase(t, "childStart after")
		if err == nil {
			diagnostic9444Child("started", cmd, diagnosticFile)
			if diagnosticFile != nil {
				diagnostic9444Live.Store(cmd.Process, Diagnostic9444Child{Process: cmd.Process, Exited: exited, Test: t.Name(), ID: diagnostic9444ID(diagnosticFile)})
			}
		}
		CloseExtraFiles(cmd)
		started <- err
		if err != nil {
			diagnostic9444Close(diagnosticFile)
			diagnostic9444Child("start_error", cmd, diagnosticFile)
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
		diagnostic9444Live.Delete(cmd.Process)
		diagnostic9444Close(diagnosticFile)
		diagnostic9444Child("exited", cmd, diagnosticFile)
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

type diagnostic9444Writer struct {
	sync.Mutex
	output     io.Writer
	file       *os.File
	receipts   *os.File
	id         string
	test       string
	shard      string
	outputsDir string
	giveUp     time.Time
	expected   int64
	written    int64
	failure    string
}

var diagnostic9444Live sync.Map

// Diagnostic9444Child identifies a direct child without rediscovering a process by PID.
type Diagnostic9444Child struct {
	Process *os.Process
	Exited  <-chan struct{}
	Test    string
	ID      string
}

// Diagnostic9444Children returns a point-in-time list of direct, not-yet-waited children.
func Diagnostic9444Children() []Diagnostic9444Child {
	var children []Diagnostic9444Child
	diagnostic9444Live.Range(func(_, child any) bool {
		children = append(children, child.(Diagnostic9444Child))
		return true
	})
	return children
}

func diagnostic9444ID(w *diagnostic9444Writer) string {
	if w == nil {
		return ""
	}
	return w.id
}

func (w *diagnostic9444Writer) Write(body []byte) (int, error) {
	w.Lock()
	defer w.Unlock()
	w.expected += int64(len(body))
	if w.file != nil {
		n, err := w.file.Write(body)
		w.written += int64(n)
		if err != nil || n != len(body) {
			if !strings.Contains(w.failure, "capture write failed") {
				w.failure += "capture write failed or short; "
				_, _ = fmt.Fprintln(os.Stderr, "DIAGNOSTIC9444_CAPTURE_ERROR: child output write failed or short")
			}
		}
	}
	return w.output.Write(body)
}

func diagnostic9444Output(t testing.TB, output io.Writer) (io.Writer, *diagnostic9444Writer) {
	const directory = "/work/diag/observations"
	if info, err := os.Stat(directory); err != nil || !info.IsDir() {
		if Diagnostic9444Phase != nil {
			_, _ = fmt.Fprintln(os.Stderr, "DIAGNOSTIC9444_CAPTURE_ERROR: enabled child capture directory unavailable")
		}
		return output, nil
	}
	file, err := os.CreateTemp(directory, fmt.Sprintf("cmdtest-parent-%d-*.log", os.Getpid()))
	w := &diagnostic9444Writer{output: output, file: file, test: t.Name(), shard: os.Getenv("TEST_SHARD_INDEX"), outputsDir: os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")}
	w.giveUp, _ = testwait.GiveUpAt(t)
	if err != nil {
		w.failure += "capture open failed; "
		_, _ = fmt.Fprintln(os.Stderr, "DIAGNOSTIC9444_CAPTURE_ERROR: child output open failed")
	}
	receipts, receiptErr := os.CreateTemp(directory, fmt.Sprintf("cmdtest-receipts-%d-*.jsonl", os.Getpid()))
	w.receipts = receipts
	if receiptErr != nil {
		w.failure += "capture receipt open failed; "
		_, _ = fmt.Fprintln(os.Stderr, "DIAGNOSTIC9444_CAPTURE_ERROR: child receipt open failed")
	} else {
		w.id = strings.TrimSuffix(filepath.Base(receipts.Name()), ".jsonl")
	}
	return w, w
}

// Diagnostic9444Command captures an existing command without changing its waits or exit handling.
func Diagnostic9444Command(t testing.TB, cmd *exec.Cmd) (started, finished func()) {
	_, capture := diagnostic9444Output(t, io.Discard)
	if capture == nil {
		return func() {}, func() {}
	}
	diagnostic9444Environment(cmd, capture)
	stdout, stderr := cmd.Stdout, cmd.Stderr
	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}
	cmd.Stdout = io.MultiWriter(capture, stdout)
	cmd.Stderr = io.MultiWriter(capture, stderr)
	exited := make(chan struct{})
	return func() {
			diagnostic9444Child("started", cmd, capture)
			diagnostic9444Live.Store(cmd.Process, Diagnostic9444Child{Process: cmd.Process, Exited: exited, Test: t.Name(), ID: capture.id})
		}, func() {
			diagnostic9444Close(capture)
			event := "start_error"
			if cmd.Process != nil {
				event = "exited"
				diagnostic9444Live.Delete(cmd.Process)
			}
			diagnostic9444Child(event, cmd, capture)
			close(exited)
		}
}

// Diagnostic9444CombinedOutput preserves CombinedOutput's result while recording complete bytes.
func Diagnostic9444CombinedOutput(t testing.TB, cmd *exec.Cmd) ([]byte, error) {
	if info, err := os.Stat("/work/diag/observations"); err != nil || !info.IsDir() {
		if Diagnostic9444Phase != nil {
			_, _ = fmt.Fprintln(os.Stderr, "DIAGNOSTIC9444_CAPTURE_ERROR: enabled combined capture directory unavailable")
		}
		return cmd.CombinedOutput()
	}
	if cmd.Stdout != nil {
		return nil, fmt.Errorf("exec: Stdout already set")
	}
	if cmd.Stderr != nil {
		return nil, fmt.Errorf("exec: Stderr already set")
	}
	var output diagnostic9444Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	started, finished := Diagnostic9444Command(t, cmd)
	cmd.Stderr = cmd.Stdout
	defer finished()
	diagnostic9444Phase(t, "childStart before")
	err := cmd.Start()
	diagnostic9444Phase(t, "childStart after")
	if err == nil {
		started()
		err = cmd.Wait()
	}
	return output.Bytes(), err
}

type diagnostic9444Buffer struct {
	sync.Mutex
	bytes.Buffer
}

func (b *diagnostic9444Buffer) Write(body []byte) (int, error) {
	b.Lock()
	defer b.Unlock()
	return b.Buffer.Write(body)
}

func diagnostic9444Environment(cmd *exec.Cmd, w *diagnostic9444Writer) {
	if w == nil {
		return
	}
	if cmd.Env == nil {
		cmd.Env = cmd.Environ()
	} else {
		cmd.Env = slices.Clone(cmd.Env)
	}
	cmd.Env = append(cmd.Env,
		"ENVOY_DIAGNOSTIC9444_ID="+w.id,
		"ENVOY_DIAGNOSTIC9444_TEST="+w.test,
		"ENVOY_DIAGNOSTIC9444_SHARD="+w.shard,
		"ENVOY_DIAGNOSTIC9444_OUTPUTS_DIR="+w.outputsDir)
	if !w.giveUp.IsZero() {
		cmd.Env = append(cmd.Env, "ENVOY_DIAGNOSTIC9444_GIVE_UP_AT="+w.giveUp.UTC().Format(time.RFC3339Nano))
	}
}

func diagnostic9444Close(w *diagnostic9444Writer) {
	if w == nil {
		return
	}
	w.Lock()
	defer w.Unlock()
	if w.file != nil {
		if err := w.file.Close(); err != nil {
			w.failure += "capture close failed; "
			_, _ = fmt.Fprintln(os.Stderr, "DIAGNOSTIC9444_CAPTURE_ERROR: child output close failed")
		}
	}
}

func diagnostic9444Child(event string, cmd *exec.Cmd, w *diagnostic9444Writer) {
	if w == nil {
		return
	}
	w.Lock()
	defer w.Unlock()
	fields := map[string]any{
		"event": "cmdtest_child_" + event, "at": time.Now().UTC().Format(time.RFC3339Nano),
		"parent_pid": os.Getpid(), "executable": cmd.Path, "test": w.test, "shard": w.shard,
		"outputs_dir": w.outputsDir, "capture_id": w.id,
		"capture_expected": w.expected, "capture_written": w.written, "capture_error": w.failure,
	}
	if cmd.Process != nil {
		fields["pid"] = cmd.Process.Pid
	}
	if !w.giveUp.IsZero() {
		fields["give_up_at"] = w.giveUp.UTC().Format(time.RFC3339Nano)
		fields["remaining_ns"] = time.Until(w.giveUp).Nanoseconds()
	}
	if w.file != nil {
		fields["output"] = filepath.Base(w.file.Name())
	}
	if info, err := os.Stat(cmd.Path); err == nil {
		fields["executable_bytes"] = info.Size()
		fields["executable_mtime"] = info.ModTime().UTC().Format(time.RFC3339Nano)
	}
	if cmd.ProcessState != nil {
		fields["exit_code"] = cmd.ProcessState.ExitCode()
	}
	diagnostic9444Receipt(w, fields)
	if (event == "exited" || event == "start_error") && w.receipts != nil {
		if err := w.receipts.Close(); err != nil {
			_, _ = fmt.Fprintln(os.Stderr, "DIAGNOSTIC9444_CAPTURE_ERROR: child receipt close failed")
		}
	}
}

func diagnostic9444Receipt(w *diagnostic9444Writer, fields map[string]any) {
	if w.receipts == nil {
		return
	}
	body, err := json.Marshal(fields)
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "DIAGNOSTIC9444_CAPTURE_ERROR: child receipt encoding failed")
		return
	}
	n, err := w.receipts.Write(append(body, '\n'))
	if err != nil || n != len(body)+1 {
		_, _ = fmt.Fprintln(os.Stderr, "DIAGNOSTIC9444_CAPTURE_ERROR: child receipt write failed or short")
	}
}

// Diagnostic9444Phase observes an existing harness boundary without changing its result.
var Diagnostic9444Phase func(testing.TB, string)

func diagnostic9444Phase(t testing.TB, phase string) {
	if Diagnostic9444Phase != nil {
		Diagnostic9444Phase(t, phase)
	}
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
	diagnostic9444Phase(t, "shutdown signal before")
	defer diagnostic9444Phase(t, "shutdown signal after")
	signalled := time.Now()
	if err := p.Cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("SIGTERM %s: %v", p.name, err)
	}
	return signalled
}

func (p *Process) WaitExit(t testing.TB, after string) {
	t.Helper()
	diagnostic9444Phase(t, "child exit wait before")
	defer diagnostic9444Phase(t, "child exit wait after")
	testwait.UntilChanged(t, fmt.Sprintf("%s to exit after %s", p.name, after), func() (*LockedBuffer, bool, <-chan struct{}) {
		select {
		case <-p.Exited:
			return p.Output, true, nil
		default:
			return p.Output, false, p.Exited
		}
	})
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
