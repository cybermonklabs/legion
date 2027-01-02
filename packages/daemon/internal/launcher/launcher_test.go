package launcher

import (
	"bufio"
	"cmp"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/sessionproxy"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const launcherChildEnv = "LEGION_LAUNCHER_TEST_CHILD"

//nolint:paralleltest // a helper child, run in a process of its own; here it returns at once.
func TestLauncherChild(t *testing.T) {
	if os.Getenv(launcherChildEnv) != "1" {
		return
	}
	marker := os.Getenv("LEGION_LAUNCHER_MARKER")
	if marker == "" {
		os.Exit(2)
	}
	seen := "unreadable"
	if body, err := os.ReadFile(os.Getenv("ENVOY_TOKEN_FILE")); err == nil {
		seen = string(body)
	}
	socket := "unbound"
	if _, err := os.Stat(os.Getenv("LEGION_LAUNCHER_SOCKET")); err == nil {
		socket = "bound"
	}
	child := exec.Command("/bin/sh", "-c", "exec sleep 600")
	if err := child.Start(); err != nil {
		os.Exit(3)
	}
	if err := os.WriteFile(marker, []byte(strconv.Itoa(child.Process.Pid)+" "+socket+" "+seen), 0o600); err != nil {
		os.Exit(4)
	}
	_ = child.Wait()
	exitHelper(t)
}

type rig struct {
	t        *testing.T
	listener *daemonEnd
	ack      shimwire.LauncherHelloAck
	private  string
	cancel   context.CancelFunc
	result   chan error
	*roleConn
	stderr *lockedBuffer
	root   string
}

type roleConn struct {
	t        *testing.T
	conn     net.Conn
	reader   *bufio.Reader
	writer   *shimwire.Writer
	hello    shimwire.LauncherHello
	latest   shimwire.LauncherState
	ordered  *orderedReader
	rawTaken bool
}

type lockedBuffer = testlog.Buffer

func newRig(t *testing.T) *rig {
	t.Helper()
	return newSessionRig(t, Config{})
}

func shortTempDir(t *testing.T) string {
	t.Helper()
	return testtmp.Dir(t, filepath.Join(shimwire.GenerationDir(999), ompsessions.SocketName))
}

func newSessionRig(t *testing.T, cfg Config) *rig {
	t.Helper()
	return newSessionRigWith(t, cfg, shimwire.LauncherHelloAck{})
}

func newSessionRigWith(t *testing.T, cfg Config, ack shimwire.LauncherHelloAck) *rig {
	t.Helper()
	token := ownToken("launcher-token")
	listener := listenForLauncher(t, token)
	private := cmp.Or(cfg.PrivateDir, shortTempDir(t))
	ctx, cancel := context.WithCancel(context.Background())
	g := &rig{t: t, listener: listener, private: private, cancel: cancel, result: make(chan error, 1), stderr: &lockedBuffer{}, ack: ack}
	keepRigLog(t, g.stderr)
	cfg = launcherFor(t, cfg)
	cfg.Connect, cfg.Token, cfg.Sandbox = "tcp://"+listener.Addr().String(), token, "legion-legion-legion-208"
	cfg.Role, cfg.PodUID, cfg.PrivateDir, cfg.Stderr = "tester", "pod-1", g.private, g.stderr
	go func() {
		err := Run(ctx, cfg)
		listener.codeReturned(err)
		g.result <- err
		close(g.result)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-g.result:
			return
		default:
		}
		select {
		case <-g.result:
		case <-time.After(cleanupBound(t)):
			t.Error("the launcher did not leave after its context ended, before its testwait bound expired")
			if g.roleConn != nil && g.latest.Child != nil {
				killGroupLedBy(g.latest.Child.PID)
			}
		}
	})
	g.accept()
	return g
}

type fastRedialClock struct{}

func (fastRedialClock) Now() time.Time { return time.Now() }
func (fastRedialClock) After(time.Duration) <-chan time.Time {
	return time.After(10 * time.Millisecond)
}

var launcherSeams = struct {
	sync.Mutex
	of map[string][]func(*Config)
}{of: map[string][]func(*Config){}}

func withLauncher(t *testing.T, set func(*Config)) {
	t.Helper()
	name := t.Name()
	launcherSeams.Lock()
	defer launcherSeams.Unlock()
	if _, held := launcherSeams.of[name]; !held {
		t.Cleanup(func() {
			launcherSeams.Lock()
			defer launcherSeams.Unlock()
			delete(launcherSeams.of, name)
		})
	}
	launcherSeams.of[name] = append(launcherSeams.of[name], set)
}

func launcherFor(t *testing.T, cfg Config) Config {
	t.Helper()
	if cfg.redialClock == nil {
		cfg.redialClock = fastRedialClock{}
	}
	if cfg.runAgent == nil {
		cfg.runAgent = runAsAgent
	}
	var changes []func(*Config)
	launcherSeams.Lock()
	name := ""
	for _, part := range strings.Split(t.Name(), "/") {
		if name != "" {
			name += "/"
		}
		name += part
		changes = append(changes, launcherSeams.of[name]...)
	}
	launcherSeams.Unlock()
	for _, change := range changes {
		change(&cfg)
	}
	return cfg
}

func killGroupLedBy(pid int) {
	body, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return
	}
	end := strings.LastIndex(string(body), ") ")
	if end < 0 {
		return
	}
	fields := strings.Fields(string(body)[end+2:])
	if len(fields) < 3 || fields[1] != strconv.Itoa(os.Getpid()) || fields[2] != strconv.Itoa(pid) {
		return
	}
	_ = syscall.Kill(-pid, syscall.SIGKILL)
}

func (g *rig) accept() shimwire.LauncherState {
	g.t.Helper()
	hello := shimwire.LauncherHello{}
	if g.roleConn != nil {
		hello = g.hello
	}
	conn := acceptRole(g.t, g.listener)
	if conn.hello.Role != "tester" || conn.hello.PodUID != "pod-1" {
		g.t.Fatalf("hello = %#v", conn.hello)
	}
	if hello.LauncherID != "" && conn.hello.LauncherID != hello.LauncherID {
		g.t.Fatalf("reconnect hello is launcher %s, want %s again", conn.hello.LauncherID, hello.LauncherID)
	}
	g.roleConn = conn
	return conn.acknowledgeWith(g.ack)
}

func (g *roleConn) acknowledge() shimwire.LauncherState {
	g.t.Helper()
	return g.acknowledgeWith(shimwire.LauncherHelloAck{})
}

func (g *roleConn) acknowledgeWith(ack shimwire.LauncherHelloAck) shimwire.LauncherState {
	g.t.Helper()
	g.send(ack)
	state, ok := g.next().(shimwire.LauncherState)
	if !ok {
		g.t.Fatalf("after the acknowledgement: %#v, want the launcher's state", state)
	}
	return state
}

func (g *roleConn) next() shimwire.Frame {
	g.t.Helper()
	if g.ordered != nil {
		return g.nextInOrder()
	}
	type read struct {
		line []byte
		err  error
	}
	reads := make(chan read, 1)
	go func() {
		line, err := g.reader.ReadBytes('\n')
		reads <- read{line, err}
	}()
	got := testwait.Receive(g.t, "the launcher's next frame on the connection of role "+g.hello.Role, reads)
	if got.err != nil {
		g.t.Fatal(got.err)
	}
	frame, err := shimwire.Decode(got.line)
	if err != nil {
		g.t.Fatal(err)
	}
	if state, ok := frame.(shimwire.LauncherState); ok {
		g.latest = state
	}
	return frame
}

// send writes frame to the launcher. The command of a start that names no agent program becomes one (ofCommand).
func (g *roleConn) send(frame shimwire.Frame) {
	g.t.Helper()
	if start, ok := frame.(shimwire.LauncherStart); ok {
		frame = ofCommand(start, filepath.Join(filepath.Dir(g.t.TempDir()), "state", g.hello.Role))
	}
	if err := g.writer.WriteFrame(frame); err != nil {
		g.t.Fatal(err)
	}
}

func (g *roleConn) answer(command shimwire.Frame) shimwire.Frame {
	g.t.Helper()
	g.send(command)
	return g.reply()
}

func (g *roleConn) reply() shimwire.Frame {
	g.t.Helper()
	for {
		switch frame := g.next(); frame.(type) {
		case shimwire.LauncherState:
		default:
			return frame
		}
	}
}

func (g *roleConn) start(command shimwire.LauncherStart) shimwire.LauncherStartResult {
	g.t.Helper()
	result, ok := g.answer(command).(shimwire.LauncherStartResult)
	if !ok {
		g.t.Fatalf("start answer is %#v", result)
	}
	return result
}

func (g *roleConn) stop(generation uint64) {
	g.t.Helper()
	id := "stop-" + strconv.FormatUint(generation, 10)
	if got, ok := g.answer(shimwire.LauncherStop{ID: id, Generation: generation, GraceMs: 1000}).(shimwire.LauncherStopResult); !ok || !got.OK || got.ID != id {
		g.t.Fatalf("stop result = %#v", got)
	}
}

func (g *rig) generationDir(generation uint64) string {
	return generationDir(g.private, generation)
}

const (
	commandRoleType      = "a command of the test"
	newWorkspaceVariable = "LEGION_LAUNCHER_TEST_NEW_WORKSPACE"
)

// ofCommand gives start the order of an agent program, so that its command runs as one. The command speaks no ACP,
// so runAsAgent runs it. A start that has the whole order of an agent stays as it is.
func ofCommand(start shimwire.LauncherStart, state string) shimwire.LauncherStart {
	order := shimwire.LauncherAgentOrder{Program: shimwire.AgentProgramCodex}
	if start.Agent != nil {
		order = *start.Agent
	}
	if order.RoleType != "" {
		return start
	}
	order.Role, order.RoleType, order.Directory = cmp.Or(order.Role, "tester"), commandRoleType, cmp.Or(order.Directory, "/")
	start.Agent = &order
	if shimwire.EnvValue(start.Env, "XDG_STATE_HOME") == "" {
		start.Env = append(slices.Clone(start.Env), "XDG_STATE_HOME="+state)
	}
	return start
}

// startCommand starts the command of start in m as its agent program.
func startCommand(ctx context.Context, t *testing.T, m *manager, start shimwire.LauncherStart, mark startMark) shimwire.LauncherStartResult {
	t.Helper()
	if m.cfg.runAgent == nil {
		m.cfg.runAgent = runAsAgent
	}
	return m.start(ctx, ofCommand(start, filepath.Join(filepath.Dir(t.TempDir()), "state")), mark)
}

// runAsAgent is the runner of these tests. It runs the command of ofCommand to its end or to the end of its run, and
// each other program as the launcher does.
func runAsAgent(ctx context.Context, settings agentrun.Settings, program agentrun.Program, host agentrun.Host, daemon agentrun.Daemon, to agentrun.Dispatch) error {
	if settings.RoleType != commandRoleType {
		return agentrun.Run(ctx, settings, program, host, daemon, to)
	}
	process, err := host.Start(ctx, agentrun.Command{Argv: program.Command().Argv,
		Environment: append(slices.Clone(settings.Environment), newWorkspaceVariable+"="+strconv.FormatBool(!settings.NewWorkspace.IsZero()))})
	if err != nil {
		return err
	}
	if conversation := shimwire.EnvValue(settings.Environment, claudelaunch.SessionVariable); conversation != "" {
		daemon.Changed(agentrun.State{Conversation: conversation})
	}
	ended := make(chan struct{})
	go func() { _, _ = io.Copy(io.Discard, process) }()
	go func() {
		defer close(ended)
		_ = process.Wait()
	}()
	select {
	case <-ctx.Done():
	case <-ended:
	}
	end, done := context.WithTimeout(context.Background(), 10*time.Second)
	defer done()
	return errors.Join(process.End(end), process.Close())
}

func (g *rig) childStart(generation uint64, marker string, files map[string]string) shimwire.LauncherStart {
	g.t.Helper()
	self, err := os.Executable()
	if err != nil {
		g.t.Fatal(err)
	}
	dir := g.generationDir(generation)
	return shimwire.LauncherStart{
		ID: "start-" + strconv.FormatUint(generation, 10), Generation: generation,
		Argv: append([]string{self}, reentry(g.t, "TestLauncherChild")...),
		Env: []string{launcherChildEnv + "=1", "LEGION_LAUNCHER_MARKER=" + marker,
			"LEGION_WORKSPACE=" + filepath.Join(g.t.TempDir(), "workspace"),
			"ENVOY_TOKEN_FILE=" + filepath.Join(dir, "ENVOY_TOKEN"),
			"LEGION_LAUNCHER_SOCKET=" + filepath.Join(dir, ompsessions.SocketName)},
		Files: files,
	}
}

type observed struct {
	descendant int
	socket     string
	credential string
}

func published(t *testing.T, marker string) (int, string) {
	t.Helper()
	var pid int
	var rest string
	if !testwait.Holds(waitBound(t), testwait.Poll, func() bool {
		body, err := os.ReadFile(marker)
		if err != nil {
			return false
		}
		head, tail, _ := strings.Cut(string(body), " ")
		n, err := strconv.Atoi(head)
		if err != nil {
			return false
		}
		pid, rest = n, tail
		return true
	}) {
		msg := "the child never published its marker"
		if log, ok := rigLogs.Load(t); ok {
			msg += "; the launcher's log, which names how the child ended:\n" + log.(*lockedBuffer).String()
		}
		t.Fatal(msg)
	}
	return pid, rest
}

// rigLogs holds the launcher log of each running rig by its test, so a wait for a child's marker
// that gives up can say how the child ended.
var rigLogs sync.Map

func keepRigLog(t *testing.T, log *lockedBuffer) {
	rigLogs.Store(t, log)
	t.Cleanup(func() { rigLogs.Delete(t) })
}

func publishedAll(t *testing.T, marker string) observed {
	t.Helper()
	descendant, rest := published(t, marker)
	socket, credential, _ := strings.Cut(rest, " ")
	return observed{descendant: descendant, socket: socket, credential: credential}
}

func gone(t *testing.T, pid int) bool {
	return testwait.Holds(waitBound(t), testwait.Poll, func() bool {
		return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) || zombie(pid)
	})
}

func zombie(pid int) bool {
	body, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return false
	}
	_, after, ok := strings.Cut(string(body), ") ")
	return ok && strings.HasPrefix(after, "Z")
}

func TestAGenerationsCredentialsLiveExactlyAsLongAsItsChild(t *testing.T) {
	t.Parallel()
	withLauncher(t, func(cfg *Config) { cfg.redialClock = nil })
	g := newRig(t)
	marker := filepath.Join(t.TempDir(), "marker")
	files := map[string]string{"LEGION_BOOT_TOKEN": "boot-7", "ENVOY_TOKEN": "envoy-7"}
	if got := g.start(g.childStart(7, marker, files)); !got.OK || got.RunningGeneration != 7 {
		t.Fatalf("start result = %#v", got)
	}
	child := publishedAll(t, marker)
	descendant := child.descendant
	if child.credential != "envoy-7" {
		t.Fatalf("the child read %q through ENVOY_TOKEN_FILE, want its generation's credential", child.credential)
	}
	dir := filepath.Join(g.private, "g7")
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		t.Fatalf("generation directory %s: %v, %v", dir, info, err)
	}
	for name, want := range files {
		info, err := os.Lstat(filepath.Join(dir, name))
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
			t.Fatalf("%s: %v, %v; want an owner-only regular file", name, info, err)
		}
		if body, _ := os.ReadFile(filepath.Join(dir, name)); string(body) != want {
			t.Fatalf("%s holds the wrong bytes", name)
		}
	}

	_ = g.conn.Close()
	if state := g.accept(); state.Child == nil || state.Child.Generation != 7 {
		t.Fatalf("state after reconnect = %#v, want generation 7 still running", state)
	}
	if err := syscall.Kill(descendant, 0); err != nil {
		t.Fatalf("the reconnect stopped descendant %d: %v", descendant, err)
	}

	g.stop(7)
	if !gone(t, descendant) {
		t.Fatalf("the launcher left descendant %d running", descendant)
	}
	if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("generation 7's credentials outlived it: %v", err)
	}
}

func TestAPlantedPathCannotRedirectCredentials(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	workspace := t.TempDir()
	if err := os.Symlink(workspace, filepath.Join(g.private, "g8")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(g.private, "g3"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(g.private, "g3", "ENVOY_TOKEN"), []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "marker")
	if got := g.start(g.childStart(8, marker, map[string]string{"ENVOY_TOKEN": "envoy-8"})); !got.OK {
		t.Fatalf("start result = %#v", got)
	}
	published(t, marker)
	if entries, _ := os.ReadDir(workspace); len(entries) != 0 {
		t.Fatalf("a credential reached the planted link's target: %v", entries)
	}
	if info, err := os.Lstat(filepath.Join(g.private, "g8")); err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		t.Fatalf("g8 is %v (%v), want a fresh directory", info, err)
	}
	if _, err := os.Lstat(filepath.Join(g.private, "g3")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("an earlier generation's credentials survived: %v", err)
	}
	g.stop(8)
}

func TestWriteFilesRemovesAPlantedLinkWithoutFollowingIt(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("as root a 0555 directory does not stop the unlink, so the removal never opens the link")
	}
	g := newRig(t)
	workspace := t.TempDir()
	keep := filepath.Join(workspace, "keep")
	if err := os.WriteFile(keep, []byte("kept\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	planted := filepath.Join(g.private, "planted")
	if err := os.Mkdir(planted, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(planted, "link")
	if err := os.Symlink(workspace, link); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(planted, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(planted, 0o755) })
	marker := filepath.Join(t.TempDir(), "marker")
	got := g.start(g.childStart(8, marker, map[string]string{"ENVOY_TOKEN": "envoy-8"}))
	if got.OK || !strings.Contains(got.Error, "clear planted from the private directory") {
		t.Fatalf("start result = %#v, want the start refused naming planted, the entry it could not clear", got)
	}
	if body, err := os.ReadFile(keep); err != nil || string(body) != "kept\n" {
		t.Fatalf("%s, in the directory the planted link names, is %q (%v), want it kept", keep, body, err)
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the planted link is %v (%v), want it left as it was", info, err)
	}
}

func TestCredentialWriteFailureProvesTheGenerationStartedNoProcess(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	marker := filepath.Join(t.TempDir(), "marker")
	const generation = 8
	bad := g.childStart(generation, marker, map[string]string{strings.Repeat("x", 256): "value"})
	refused := g.start(bad)
	if refused.OK || refused.Disposition != shimwire.StartNotStarted || !strings.Contains(refused.Error, "write credential") {
		t.Fatalf("Start = %+v, want a credential write refusal that proves no process started", refused)
	}
	if g.latest.Child != nil || g.latest.LastExit != nil {
		t.Fatalf("launcher state = %+v, want no child or exit", g.latest)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the refused generation's marker exists or could not be checked: %v", err)
	}

	older := g.start(g.childStart(generation-1, marker, nil))
	if older.OK || !strings.Contains(older.Error, "older than generation") {
		t.Fatalf("the earlier generation's Start = %+v, want the scope to stay at generation %d", older, generation)
	}
	good := g.childStart(generation, marker, nil)
	good.ID += "-retry"
	if got := g.start(good); !got.OK || got.RunningGeneration != generation {
		t.Fatalf("retry Start = %+v, want generation %d running", got, generation)
	}
	published(t, marker)
	if got := g.start(bad); got.OK || got.Disposition != shimwire.StartMayHaveRun {
		t.Fatalf("replayed refusal = %+v after generation %d ran, want it to carry no absence proof", got, generation)
	}
	g.stop(generation)
}

func TestStartsAreIdempotentAndRefusedBeforeWriting(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	marker := filepath.Join(t.TempDir(), "marker")
	start := g.childStart(9, marker, map[string]string{"ENVOY_TOKEN": "envoy-9"})
	if got := g.start(start); !got.OK {
		t.Fatalf("start result = %#v", got)
	}
	published(t, marker)
	credential := filepath.Join(g.private, "g9", "ENVOY_TOKEN")
	if err := os.WriteFile(credential, []byte("touched"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := g.start(start); !got.OK || got.RunningGeneration != 9 {
		t.Fatalf("replay result = %#v, want the first answer", got)
	}
	if body, _ := os.ReadFile(credential); string(body) != "touched" {
		t.Fatal("a replayed start rewrote the running generation's credentials")
	}
	changed := start
	changed.Files = map[string]string{"ENVOY_TOKEN": "envoy-other"}
	if got := g.start(changed); got.OK || !strings.Contains(got.Error, "different payload") || strings.Contains(got.Error, "envoy-other") {
		t.Fatalf("changed replay result = %#v, want a refusal that names no credential", got)
	}
	if body, _ := os.ReadFile(credential); string(body) != "touched" {
		t.Fatal("a refused start wrote credentials")
	}
	g.stop(9)
	again := g.childStart(9, marker, map[string]string{"ENVOY_TOKEN": "envoy-9"})
	again.ID = "start-9-again"
	if got := g.start(again); got.OK || !strings.Contains(got.Error, "already exited") {
		t.Fatalf("restart of an exited generation = %#v", got)
	}
	if _, err := os.Lstat(filepath.Join(g.private, "g9")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a refused stale start wrote its directory: %v", err)
	}
}

func TestAStartReadAfterTheStopOfItsGenerationStartsNoChild(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	g.stop(4)
	for _, generation := range []uint64{4, 3} {
		marker := filepath.Join(t.TempDir(), "marker")
		got := g.start(g.childStart(generation, marker, map[string]string{"ENVOY_TOKEN": "envoy"}))
		if want := fmt.Sprintf("generation %d was stopped", generation); got.OK || got.Error != want {
			t.Fatalf("start of generation %d after the stop of generation 4 = %#v, want the refusal %q", generation, got, want)
		}
		if _, err := os.Lstat(g.generationDir(generation)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("the refused start of generation %d wrote its directory: %v", generation, err)
		}
	}
	marker := filepath.Join(t.TempDir(), "marker")
	if got := g.start(g.childStart(5, marker, map[string]string{"ENVOY_TOKEN": "envoy-5"})); !got.OK || got.RunningGeneration != 5 {
		t.Fatalf("start of generation 5 after the stop of generation 4 = %#v, want it running", got)
	}
	published(t, marker)
	g.stop(5)
}

func (g *rig) told(generation uint64, expansion string, env []string) string {
	g.t.Helper()
	told := filepath.Join(g.t.TempDir(), "told")
	command := shimwire.LauncherStart{
		ID: "start-" + strconv.FormatUint(generation, 10), Generation: generation,
		Argv: []string{"/bin/sh", "-c", `printf '%s' "` + expansion + `" > "$TOLD.tmp" && mv "$TOLD.tmp" "$TOLD"; exec sleep 600`},
		Env:  append([]string{"TOLD=" + told}, env...),
	}
	if got := g.start(command); !got.OK {
		g.t.Fatalf("start of generation %d = %#v", generation, got)
	}
	var said string
	if !testwait.Holds(waitBound(g.t), testwait.Poll, func() bool {
		body, err := os.ReadFile(told)
		if err != nil {
			return false
		}
		said = string(body)
		return true
	}) {
		g.t.Fatalf("generation %d's child never said what it was told", generation)
	}
	g.stop(generation)
	return said
}

func TestRoleLaunchKeepsPodGitConfiguration(t *testing.T) {
	// Not parallel: t.Setenv sets the pod git configuration the launcher's child inherits.
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "include.path")
	include := filepath.Join(t.TempDir(), "route")
	t.Setenv("GIT_CONFIG_VALUE_0", include)
	if err := os.WriteFile(include, []byte("[fixture]\n\tsetting = pod\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	g := newRig(t)
	got := g.told(1, `$(git config --get-all fixture.setting)`, []string{
		"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=fixture.setting", "GIT_CONFIG_VALUE_0=role",
	})
	if got != "pod\nrole" {
		t.Fatalf("role's git reads %q, want pod configuration followed by launch configuration", got)
	}
}

func newWorkspace(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".jj"), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func fleetSocketHint(roles []string) string {
	longest := ""
	for _, role := range roles {
		if len(role) > len(longest) {
			longest = role
		}
	}
	return filepath.Join("roles", longest, RolePrivateDir, shimwire.GenerationDir(999), agentSocketFile)
}

type fleet struct {
	t                           *testing.T
	listener                    *daemonEnd
	tokens                      map[string]string
	rolesDir, home, fixed, temp string
	cancel                      context.CancelFunc
	result                      chan error
	stderr                      *lockedBuffer
	conns                       map[string]*roleConn
}

func newFleet(t *testing.T, grace time.Duration, roles ...string) *fleet {
	t.Helper()
	return newFleetOf(t, Config{StopGrace: grace}, roles...)
}

func newFleetOf(t *testing.T, cfg Config, roles ...string) *fleet {
	t.Helper()
	f := newFleetDialedOf(t, cfg, roles...)
	for _, role := range roles {
		f.role(role).acknowledge()
	}
	return f
}

func newFleetDialed(t *testing.T, grace time.Duration, roles ...string) *fleet {
	t.Helper()
	return newFleetDialedOf(t, Config{StopGrace: grace}, roles...)
}

func newFleetDialedOf(t *testing.T, cfg Config, roles ...string) *fleet {
	t.Helper()
	scratch := namespaceScratch(t, fleetSocketHint(roles))
	f := &fleet{
		t: t, rolesDir: filepath.Join(scratch, "roles"), home: filepath.Join(scratch, "home"),
		fixed: filepath.Join(scratch, "fixed"), temp: filepath.Join(scratch, "role-tmp"), result: make(chan error, 1), stderr: &lockedBuffer{},
		conns: map[string]*roleConn{}, tokens: map[string]string{},
	}
	for _, dir := range []string{f.home, filepath.Join(scratch, "home-mounts")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	tokens := make([]string, 0, len(roles))
	written := make(map[string]string, len(roles))
	for _, role := range roles {
		f.tokens[role] = ownToken("launcher-token-" + role)
		tokens = append(tokens, f.tokens[role])
		written[role] = f.tokens[role] + "\n"
	}
	if err := layOutRoles(f.rolesDir, f.fixed, written); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(f.rolesDir, RoleHomesDir), 0o755); err != nil {
		t.Fatal(err)
	}
	useRoleLayout(t, f.home, filepath.Join(scratch, "home-mounts"), f.fixed, f.temp)
	listener := listenForLauncher(t, tokens...)
	f.listener = listener
	ctx, cancel := context.WithCancel(context.Background())
	f.cancel = cancel
	cfg.Connect, cfg.Sandbox, cfg.PodUID = "tcp://"+listener.Addr().String(), "legion-legion-legion-208", "pod-1"
	cfg = launcherFor(t, cfg)
	cfg.RolesDir, cfg.Roles, cfg.Stdout, cfg.Stderr = f.rolesDir, roles, f.stderr, f.stderr
	go func() {
		err := Run(ctx, cfg)
		listener.codeReturned(err)
		f.result <- err
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-f.result:
			return
		default:
		}
		select {
		case <-f.result:
		case <-time.After(cleanupBound(t)):
			t.Errorf("the launcher did not leave after its context ended, before its testwait bound expired; its log: %s", f.stderr.String())
		}
	})
	for range roles {
		conn := acceptRole(t, listener)
		if _, seen := f.conns[conn.hello.Role]; seen {
			t.Fatalf("role %s opened two connections", conn.hello.Role)
		}
		f.conns[conn.hello.Role] = conn
	}
	return f
}

func (f *fleet) stop() error {
	f.t.Helper()
	f.cancel()
	select {
	case err := <-f.result:
		f.result <- err
		return err
	case <-time.After(waitBound(f.t)):
		f.t.Fatalf("the launcher did not leave after its context ended, before its testwait bound expired; its log: %s", f.stderr.String())
		return nil
	}
}

func (f *fleet) role(name string) *roleConn {
	f.t.Helper()
	conn, ok := f.conns[name]
	if !ok {
		f.t.Fatalf("role %s never connected", name)
	}
	return conn
}

func (f *fleet) roleTmp(role, name string) string {
	return filepath.Join(f.temp, role, "tmp", name)
}

func (g *roleConn) awaitExit(generation uint64) shimwire.LauncherExit {
	g.t.Helper()
	for g.latest.LastExit == nil || g.latest.LastExit.Generation != generation {
		g.next()
	}
	return *g.latest.LastExit
}

func (f *fleet) waitForRoleFile(role string, generation uint64, path string) string {
	f.t.Helper()
	said, err := f.roleFileWithin(role, generation, path, waitBound(f.t))
	if err != nil {
		f.t.Fatalf("role %s: %v; the launcher's log: %s", role, err, f.stderr.String())
	}
	return said
}

func (f *fleet) roleFileWithin(role string, generation uint64, path string, bound time.Duration) (string, error) {
	f.t.Helper()
	return f.untilRole(role, generation, bound, path, func() (string, bool) {
		body, err := os.ReadFile(path)
		return string(body), err == nil && len(body) > 0
	})
}

func (f *fleet) untilRole(role string, generation uint64, bound time.Duration, marker string, read func() (string, bool)) (string, error) {
	f.t.Helper()
	states := f.role(role).inOrder()
	return awaitMarker(bound, marker, read, func() (shimwire.LauncherExit, bool) { return states.exitOf(generation) })
}

func (f *fleet) roleFile(path string) string {
	f.t.Helper()
	body, err := os.ReadFile(path)
	if err != nil || len(body) == 0 {
		f.t.Fatalf("%s holds %q (%v); the launcher's log: %s", path, body, err, f.stderr.String())
	}
	return string(body)
}

func TestAMultiRoleLauncherConnectsOncePerRoleWithThatRolesToken(t *testing.T) {
	t.Parallel()
	f := newFleet(t, 2*time.Second, "tester", "reviewer")
	for _, role := range []string{"tester", "reviewer"} {
		hello := f.role(role).hello
		if hello.Token != f.tokens[role] || hello.Sandbox != "legion-legion-legion-208" || hello.PodUID != "pod-1" {
			t.Fatalf("role %s hello = %#v, want its own token for this sandbox and pod", role, hello)
		}
	}
	if f.role("tester").hello.LauncherID == f.role("reviewer").hello.LauncherID {
		t.Fatal("the two roles claimed one launcher id; each role's connection is its own launcher")
	}

	first := f.role("tester").hello.LauncherID
	_ = f.role("tester").conn.Close()
	again := acceptRole(t, f.listener)
	if again.hello.Role != "tester" || again.hello.LauncherID != first || again.hello.Token != f.tokens["tester"] {
		t.Fatalf("the reconnect hello is %#v, want tester as launcher %s again", again.hello, first)
	}
	again.acknowledge()
	f.conns["tester"] = again
	f.role("reviewer").stop(1)
}

func TestTheLauncherHelloSaysItResumesBySession(t *testing.T) {
	t.Parallel()
	if hello := newRig(t).hello; !hello.ResumesBySession {
		t.Errorf("the single role's hello = %#v, want it to say it resumes a session by its id", hello)
	}
	f := newFleet(t, 2*time.Second, "tester", "reviewer")
	for _, role := range []string{"tester", "reviewer"} {
		if hello := f.role(role).hello; !hello.ResumesBySession {
			t.Errorf("role %s's hello = %#v, want it to say it resumes a session by its id", role, hello)
		}
	}
}

func TestTheLauncherHelloSaysItsGuardActsAgainAfterAGiveUp(t *testing.T) {
	t.Parallel()
	if hello := newRig(t).hello; !hello.ActsAfterGiveUp {
		t.Errorf("the single role's hello = %#v, want it to say its guard acts again after a give-up", hello)
	}
	f := newFleet(t, 2*time.Second, "tester", "reviewer")
	for _, role := range []string{"tester", "reviewer"} {
		if hello := f.role(role).hello; !hello.ActsAfterGiveUp {
			t.Errorf("role %s's hello = %#v, want it to say its guard acts again after a give-up", role, hello)
		}
	}
}

func TestTheLauncherHelloSaysThatItTakesAStartThroughACP(t *testing.T) {
	t.Parallel()
	if hello := newRig(t).hello; !hello.SendsReports || !hello.DispatchTaskStart {
		t.Errorf("the hello = %#v, want it to say that the launcher sends saved reports to Dispatch itself "+
			"and that its image has dispatch task start, or the daemon gives it no start through ACP", hello)
	}
}

func TestTheLauncherSaysInItsHelloWhatOfEnvoyItsImageCanRun(t *testing.T) {
	t.Parallel()
	all := map[string]os.FileMode{"envoy-agent": 0o755, "envoy": 0o755, "dispatch": 0o755}
	with := func(name string, mode os.FileMode) map[string]os.FileMode {
		files := maps.Clone(all)
		files[name] = mode
		return files
	}
	without := func(name string) map[string]os.FileMode {
		files := maps.Clone(all)
		delete(files, name)
		return files
	}
	for name, tc := range map[string]struct {
		files            map[string]os.FileMode
		exposed          bool
		program, command bool
	}{
		"the program and the two commands":                        {files: all, program: true, command: true},
		"no program":                                              {files: without("envoy-agent")},
		"a program that nobody can run":                           {files: with("envoy-agent", 0o644)},
		"no roles directory, so the agent could pass as a person": {files: all, exposed: true},
		"no command envoy, as in the image of an earlier release": {files: without("envoy"), program: true},
		"a command envoy that nobody can run":                     {files: with("envoy", 0o644), program: true},
		"no command dispatch":                                     {files: without("dispatch"), program: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			bin := t.TempDir()
			for file, mode := range tc.files {
				if err := os.WriteFile(filepath.Join(bin, file), nil, mode); err != nil {
					t.Fatal(err)
				}
			}
			m := agentManager(t)
			m.role, m.acknowledged = "implementer", make(chan struct{})
			m.cfg.EnvoyProgram, m.cfg.RolesDir = filepath.Join(bin, "envoy-agent"), t.TempDir()
			if tc.exposed {
				m.cfg.RolesDir = ""
			}
			daemon, launcher := net.Pipe()
			served := make(chan struct{})
			go func() {
				defer close(served)
				_, _ = m.serve(t.Context(), "test", func(context.Context, string) (net.Conn, error) { return launcher, nil })
			}()
			frame, err := readFrame(shimwire.NewReader(daemon))
			_ = daemon.Close()
			<-served
			hello, ok := frame.(shimwire.LauncherHello)
			if err != nil || !ok {
				t.Fatalf("the launcher said %#v and ended with %v, want its hello", frame, err)
			}
			if hello.EnvoyProgram != tc.program || hello.EnvoyCommand != tc.command {
				t.Errorf("the launcher says that it runs Envoy's program: %t, and that it has the commands too: %t; want %t and %t",
					hello.EnvoyProgram, hello.EnvoyCommand, tc.program, tc.command)
			}
		})
	}
}

func TestAStopOfOneRolesGenerationLeavesTheOtherRoleRunning(t *testing.T) {
	t.Parallel()
	requireRoleNamespaces(t)
	f := newFleet(t, 10*time.Second, "tester", "reviewer")
	const beating = `while :; do /bin/date +%s%N > /tmp/beat.tmp && /bin/mv /tmp/beat.tmp /tmp/beat; /bin/sleep 0.05; done`
	for i, role := range []string{"tester", "reviewer"} {
		f.role(role).readInOrder()
		got := f.role(role).start(shimwire.LauncherStart{
			ID: "start-" + role, Generation: uint64(i + 1), Argv: []string{"/bin/sh", "-c", beating},
		})
		if !got.OK {
			t.Fatalf("start of %s = %#v; the launcher's log: %s", role, got, f.stderr.String())
		}
		f.waitForRoleFile(role, uint64(i+1), f.roleTmp(role, "beat"))
	}

	f.role("tester").stop(1)
	stopped := f.roleFile(f.roleTmp("tester", "beat"))
	running := f.waitForRoleFile("reviewer", 2, f.roleTmp("reviewer", "beat"))
	beatAt := func(beat string) int64 {
		at, err := strconv.ParseInt(strings.TrimSpace(beat), 10, 64)
		if err != nil {
			t.Fatalf("a beat reads %q, which is no date +%%s%%N: %v", beat, err)
		}
		return at
	}
	since := beatAt(running)
	var beat string
	if _, err := f.untilRole("reviewer", 2, waitBound(t), "a beat half a second after "+strings.TrimSpace(running), func() (string, bool) {
		beat = f.roleFile(f.roleTmp("reviewer", "beat"))
		return beat, time.Duration(beatAt(beat)-since) >= 500*time.Millisecond
	}); err != nil {
		t.Fatalf("the tester's stop ended the reviewer's child too: its beat went from %s to %s and no further: %v", running, beat, err)
	}
	if again := f.roleFile(f.roleTmp("tester", "beat")); again != stopped {
		t.Fatalf("the tester's processes outlived its stop: its beat moved from %s to %s while the reviewer's beats went on for half a second", stopped, again)
	}
	f.role("reviewer").stop(2)
}

func TestCredentialReplayUpdatesOnlyTheRunningSlotsOwnFiles(t *testing.T) {
	t.Parallel()
	requireRoleNamespaces(t)
	f := newFleet(t, waitBound(t), "tester", "reviewer")
	for _, role := range []string{"tester", "reviewer"} {
		if err := os.WriteFile(filepath.Join(f.rolesDir, role, RoleGHDir, "hosts.yml"), []byte(role+"-first"), 0o400); err != nil {
			t.Fatal(err)
		}
		keys := filepath.Join(f.rolesDir, ".broker-keys", role)
		if err := os.MkdirAll(keys, 0o700); err != nil {
			t.Fatal(err)
		}
		for name, data := range map[string]string{"key.pem": role + "-key\n", "enrollment": role + "-enrollment"} {
			if err := os.WriteFile(filepath.Join(keys, name), []byte(data), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	siblingKeys := filepath.Join(f.rolesDir, ".broker-keys", "reviewer")
	siblingBefore := filesUnder(t, siblingKeys)
	siblingGH := filepath.Join(f.rolesDir, "reviewer", RoleGHDir)
	ghBefore := filesUnder(t, siblingGH)
	siblingProjection := filepath.Join(f.rolesDir, RoleCredentialsDir, "reviewer", RoleLauncherDir, LauncherTokenFile)
	if err := os.MkdirAll(filepath.Dir(siblingProjection), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(siblingProjection, []byte("reviewer-projected-token"), 0o400); err != nil {
		t.Fatal(err)
	}
	tester := f.role("tester")
	const probe = `
set -eu
read_files() {
  cat "$1" || return
  printf '\n'
  cat "$5" "$6" || return
  test ! -e "$2" && test ! -e "$3" && test ! -e "$4" && test ! -e "$7" && test ! -e "$8"
}
snapshot() {
  dest="$1"
  shift
  if ! read_files "$@" > "$dest.tmp"; then
    printf 'missing own files or visible sibling files' > "$dest.tmp"
  fi
  mv "$dest.tmp" "$dest"
}
set -- "$F1" "$F2" "$F3" "$F4" "$F5" "$F6" "$F7" "$F8"
snapshot /tmp/before "$@"
while [ ! -e /tmp/refresh ]; do /bin/sleep 0.01; done
snapshot /tmp/after "$@"
`
	start := shimwire.LauncherStart{ID: "start", Generation: 1, Argv: []string{"/bin/sh", "-c", probe, "probe"}}
	for i, path := range []string{
		filepath.Join(f.fixed, RoleGHDir, "hosts.yml"),
		filepath.Join(f.rolesDir, "reviewer", RoleGHDir, "hosts.yml"),
		filepath.Join(f.rolesDir, "reviewer", RoleLauncherDir, LauncherTokenFile),
		siblingProjection,
		filepath.Join(f.fixed, RoleAgentSecretsDir, "key.pem"),
		filepath.Join(f.fixed, RoleAgentSecretsDir, "enrollment"),
		filepath.Join(siblingKeys, "key.pem"),
		filepath.Join(siblingKeys, "enrollment"),
	} {
		start.Env = append(start.Env, fmt.Sprintf("F%d=%s", i+1, path))
	}
	tester.readInOrder()
	if got := tester.start(start); !got.OK {
		t.Fatalf("start tester: %v", got.Error)
	}
	if got := f.waitForRoleFile("tester", 1, f.roleTmp("tester", "before")); got != "tester-first\ntester-key\ntester-enrollment" {
		t.Fatalf("running tester read %q before refresh, want its first GitHub file, key and enrollment only", got)
	}
	tokenPath := filepath.Join(f.rolesDir, "tester", RoleLauncherDir, LauncherTokenFile)
	tokenBefore, err := os.Stat(tokenPath)
	if err != nil {
		t.Fatal(err)
	}
	refresh := shimwire.Raw{Type: shimwire.TypeLauncherRefreshGitHub, JSON: []byte(
		`{"type":"launcher_refresh_github","id":"refresh","role":"reviewer","gh":{"hosts.yml":"tester-second"}}`,
	)}
	if answer, ok := tester.answer(refresh).(shimwire.LauncherRefreshGitHubResult); !ok || !answer.OK || answer.ID != "refresh" {
		t.Fatalf("refresh answer %+v, want the tester's launcher to acknowledge the update", answer)
	}
	if after, err := os.Stat(tokenPath); err != nil || !os.SameFile(tokenBefore, after) || !tokenBefore.ModTime().Equal(after.ModTime()) {
		t.Errorf("the running slot's GitHub refresh rewrote its launcher token: %v", err)
	}
	if err := os.WriteFile(f.roleTmp("tester", "refresh"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if ghAfter := filesUnder(t, siblingGH); !maps.Equal(ghBefore, ghAfter) {
		t.Fatal("the tester's refresh changed the sibling's GitHub files")
	}
	if got := f.waitForRoleFile("tester", 1, f.roleTmp("tester", "after")); got != "tester-second\ntester-key\ntester-enrollment" {
		t.Fatalf("the same running tester read %q after refresh, want its new GitHub file and unchanged keys only", got)
	}
	if siblingAfter := filesUnder(t, siblingKeys); !maps.Equal(siblingBefore, siblingAfter) {
		t.Fatal("the sibling's broker key or enrollment changed after the tester refreshed")
	}
}

func TestARolesExitIsReportedWithTheShimsOwnStatus(t *testing.T) {
	t.Parallel()
	requireRoleNamespaces(t)
	f := newFleet(t, 10*time.Second, "tester", "reviewer")
	if got := f.role("tester").start(shimwire.LauncherStart{
		ID: "start-tester", Generation: 1, Argv: []string{"/bin/sh", "-c", "exit 9"},
	}); !got.OK {
		t.Fatalf("start = %#v; the launcher's log: %s", got, f.stderr.String())
	}
	if exit := f.role("tester").awaitExit(1); exit.Code != 9 || exit.Signal != "" {
		t.Fatalf("the tester's exit = %#v, want the shim's own code 9 and no signal; the launcher's log: %s", exit, f.stderr.String())
	}
	if got := f.role("reviewer").start(shimwire.LauncherStart{
		ID: "start-reviewer", Generation: 1, Argv: []string{"/bin/sh", "-c", "kill -9 $$"},
	}); !got.OK {
		t.Fatalf("start = %#v; the launcher's log: %s", got, f.stderr.String())
	}
	if exit := f.role("reviewer").awaitExit(1); exit.Signal != "killed" {
		t.Fatalf("the reviewer's exit = %#v, want the shim's own kill", exit)
	}
}

func TestTheContainersStopEndsEveryRoleWithinOneStopGrace(t *testing.T) {
	t.Parallel()
	requireRoleNamespaces(t)
	grace := waitBound(t)
	giveUp := time.Now().Add(grace)
	f := newFleet(t, grace, "tester", "reviewer")
	const handler = `trap 'printf termed > /tmp/termed; while [ ! -e /tmp/go ]; do /bin/sleep 0.01; done; printf done > /tmp/finished; exit 0' INT TERM
printf ready > /tmp/ready
while :; do /bin/sleep 600 & wait; done
`
	roles := []string{"tester", "reviewer"}
	t.Cleanup(func() {
		for _, role := range roles {
			_ = os.WriteFile(f.roleTmp(role, "go"), nil, 0o644)
		}
	})
	for i, role := range roles {
		f.role(role).readInOrder()
		got := f.role(role).start(shimwire.LauncherStart{
			ID: "start-" + role, Generation: uint64(i + 1), Argv: []string{"/bin/sh", "-c", handler},
			Env:   []string{ompsessions.StorageVariable + "=" + ompsessions.SQLStorage, ompsessions.DSNFileVariable + "=" + filepath.Join(t.TempDir(), "dsn")},
			Agent: &shimwire.LauncherAgentOrder{Program: shimwire.AgentProgramOhMyPi, Executable: "/bin/sh"},
		})
		if !got.OK {
			t.Fatalf("start of %s = %#v; the launcher's log: %s", role, got, f.stderr.String())
		}
		f.waitForRoleFile(role, uint64(i+1), f.roleTmp(role, "ready"))
	}

	f.cancel()
	stopped := time.Now()
	left := giveUp.Sub(stopped)
	var missing []string
	if !testwait.Holds(left, testwait.Poll, func() bool {
		missing = missing[:0]
		for _, role := range roles {
			if _, err := os.Stat(f.roleTmp(role, "termed")); err != nil {
				missing = append(missing, role)
			}
		}
		return len(missing) == 0
	}) {
		cause := fmt.Sprintf("the launcher stops the roles one after another or sends no SIGTERM, unless the %s the start of the fleet and its roles left of the give-up was too short for both handlers to write their markers", left.Round(time.Millisecond))
		if left <= 0 {
			cause = "the start of the fleet and its roles took the whole give-up, so the case looked once, just after the container's stop"
		}
		t.Fatalf("no termed marker from %s %s after the container's stop, when the case gave up (one stop grace is %s): %s; the launcher's log: %s",
			strings.Join(missing, " or "), time.Since(stopped).Round(time.Millisecond), grace.Round(time.Millisecond), cause, f.stderr.String())
	}
	for _, role := range roles {
		if err := os.WriteFile(f.roleTmp(role, "go"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	leave := time.Until(giveUp)
	var err error
	select {
	case err = <-f.result:
		f.result <- err
	case <-time.After(leave):
		cause := fmt.Sprintf("it waits on something past its roles, unless %s was too short for its roles to finish and for it to leave", leave.Round(time.Millisecond))
		if leave <= 0 {
			cause = "the start and the wait for both handlers took the whole give-up, so the case gave it no time to leave"
		}
		t.Fatalf("the launcher had not left %s after the case let both roles finish their handlers, when the case gave up (one stop grace is %s): %s; its log: %s",
			max(leave, 0).Round(time.Millisecond), grace.Round(time.Millisecond), cause, f.stderr.String())
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("the launcher returned %v, want its context's end", err)
	}
	for _, role := range roles {
		if body, readErr := os.ReadFile(f.roleTmp(role, "finished")); readErr != nil || string(body) != "done" {
			t.Fatalf("role %s was cut short at the container's stop: %q, %v: the roles are stopped one after another, not together, or not each given the whole grace; the launcher's log: %s",
				role, body, readErr, f.stderr.String())
		}
	}
}

func TestTheContainersLogKeepsEveryLineWholeAcrossGenerations(t *testing.T) {
	t.Parallel()
	out := &lockedBuffer{}
	log := &roleLog{stdout: out, stderr: out}
	_, own := log.writers("tester")
	first, _ := log.writers("tester")
	_, _ = first.Write([]byte("downloading 42%"))
	_, _ = fmt.Fprintf(own, "launcher: daemon connection: EOF; reconnecting\n")
	_, _ = first.Write([]byte("\rdownloading 99%\nfatal"))
	first.(*prefixWriter).flush()
	second, _ := log.writers("tester")
	_, _ = second.Write([]byte("ready\n"))
	second.(*prefixWriter).flush()
	log.linef("launcher: reap orphans: list role namespace processes: permission denied")

	want := "tester: launcher: daemon connection: EOF; reconnecting\n" +
		"tester: downloading 42%\rdownloading 99%\n" +
		"tester: fatal\n" +
		"tester: ready\n" +
		"launcher: reap orphans: list role namespace processes: permission denied\n"
	if got := out.String(); got != want {
		t.Fatalf("the container's log is\n%q\nwant\n%q", got, want)
	}
}

func TestALongRoleLineIsCutWhereTheURLRuleReadsEachURLWhole(t *testing.T) {
	t.Parallel()
	filler := strings.Repeat("x", maxLogLine-len(" https://planted-user"))
	const across = "https://planted-user-1@example.com/path?token=planted-query-token-1 done\n"
	for _, tc := range []struct {
		name, line, want string
	}{{
		name: "a URL across the mark",
		line: filler + " " + across,
		want: "tester: " + filler + " \n" + redact.URLCredentials("tester: "+across),
	}, {
		name: "a run with no byte that ends a URL",
		line: strings.Repeat("y", maxLogLine+5) + "\n",
		want: "tester: " + strings.Repeat("y", maxLogLine) + "\n" + "tester: yyyyy\n",
	}} {
		for _, size := range []int{4 << 10, 7, 1} {
			t.Run(fmt.Sprintf("%s, in writes of %d bytes", tc.name, size), func(t *testing.T) {
				out := &lockedBuffer{}
				log := &roleLog{stdout: redact.Writer(out), stderr: redact.Writer(out)}
				stdout, _ := log.writers("tester")
				for chunk := range slices.Chunk([]byte(tc.line), size) {
					_, _ = stdout.Write(chunk)
				}
				got := out.String()
				if at := strings.Index(got, "planted"); at >= 0 {
					t.Fatalf("the container's log holds %q, part of the URL's user name or query", got[max(0, at-40):min(len(got), at+60)])
				}
				if got != tc.want {
					t.Fatalf("the container's log is %v, want %v", logLines(got), logLines(tc.want))
				}
			})
		}
	}
}

func logLines(log string) []string {
	var lines []string
	for line := range strings.Lines(log) {
		lines = append(lines, fmt.Sprintf("%d bytes ending %q", len(line), line[max(0, len(line)-60):]))
	}
	return lines
}

func TestARoleInitThatFailsBeforeItsShimIsReportedAsASetupFailure(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		exit   int
		report string
		want   shimwire.LauncherExit
	}{
		{"role-init failed setting up", RoleInitSetupFailedExit, "", shimwire.LauncherExit{Generation: 4, Code: shimwire.LauncherExitSetupFailed}},
		{"role-init could not prepare the checkout", RoleInitMissingCheckoutExit, "", shimwire.LauncherExit{Generation: 4, Code: shimwire.LauncherExitMissingCheckout}},
		{"the shim exited with the same code", 0, strconv.Itoa(RoleInitMissingCheckoutExit << 8),
			shimwire.LauncherExit{Generation: 4, Code: RoleInitMissingCheckoutExit}},
		{"role-init panicked after its shim started", 2, "", shimwire.LauncherExit{Generation: 4, Code: 2}},
		{"the shim exited 1", 0, strconv.Itoa(1 << 8), shimwire.LauncherExit{Generation: 4, Code: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := &lockedBuffer{}
			m := &manager{role: "tester", namespaced: true, log: &roleLog{stdout: out, stderr: out}, requests: map[string]request{}}
			_, m.stderr = m.log.writers("tester")
			stdout, stderr := m.log.writers("tester")
			cmd := exec.Command("/bin/sh", "-c", fmt.Sprintf("printf 'role-init: the role'\"'\"'s gh directory: no such file'; exit %d", tc.exit))
			cmd.Stdout, cmd.Stderr = stdout, stderr
			read, write, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			if tc.report != "" {
				_, _ = write.WriteString(tc.report)
			}
			_ = write.Close()
			active := &child{generation: 4, pid: cmd.Process.Pid, process: cmd.Process, dir: t.TempDir(), status: read, output: []io.Writer{stdout, stderr}, done: make(chan struct{})}
			m.child = active
			m.wait(cmd, active)
			if m.lastExit == nil || *m.lastExit != tc.want {
				t.Fatalf("the generation's exit = %+v, want %+v; the log: %s", m.lastExit, tc.want, out.String())
			}
			if !strings.Contains(out.String(), "tester: role-init: the role's gh directory: no such file\n") {
				t.Fatalf("the generation's unfinished last line never reached the log whole: %q", out.String())
			}
			if setup := strings.Contains(out.String(), "failed before it started the agent"); setup != (tc.want.Code == shimwire.LauncherExitSetupFailed) {
				t.Fatalf("the launcher's line naming a setup failure is there: %v, want %v; the log: %s", setup, !setup, out.String())
			}
		})
	}
}

func TestAStopOfAReapedGenerationSignalsNothing(t *testing.T) {
	t.Parallel()
	reaped := exec.Command("/bin/true")
	if err := reaped.Start(); err != nil {
		t.Fatal(err)
	}
	if err := reaped.Wait(); err != nil {
		t.Fatal(err)
	}
	reuser := exec.Command("/bin/sh", "-c", `trap 'echo TERM' TERM; trap 'echo WINCH; exit 0' WINCH; echo ready; while :; do /bin/sleep 1 & wait $!; done`)
	reuser.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdout, err := reuser.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := reuser.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(-reuser.Process.Pid, syscall.SIGKILL); _ = reuser.Wait() })
	took := make(chan string, 8)
	go func() {
		defer close(took)
		for lines := bufio.NewScanner(stdout); lines.Scan(); {
			took <- lines.Text()
		}
	}()
	next := func(what string) string {
		t.Helper()
		select {
		case line, ok := <-took:
			if !ok {
				t.Fatalf("the process holding the reaped generation's number ended before it wrote %s", what)
			}
			return line
		case <-time.After(waitBound(t)):
			t.Fatalf("the process holding the reaped generation's number never wrote %s before its testwait bound expired", what)
		}
		return ""
	}
	if line := next("that it is ready"); line != "ready" {
		t.Fatalf("the process holding the reaped generation's number wrote %q, want ready", line)
	}
	m := &manager{role: "tester", namespaced: true}
	if err := m.signalChild(&child{pid: reuser.Process.Pid, process: reaped.Process}, syscall.SIGTERM); err != nil {
		t.Fatalf("signal a reaped generation = %v, want nothing to signal and no error", err)
	}
	if err := reuser.Process.Signal(syscall.SIGWINCH); err != nil {
		t.Fatal(err)
	}
	if line := next("the case's own SIGWINCH"); line != "WINCH" {
		t.Fatalf("the process now holding the reaped generation's number took %q before the case's own SIGWINCH: the stop was sent by number", line)
	}
}

func TestAStartAfterTheContainersStopIsRefused(t *testing.T) {
	t.Parallel()
	m := &manager{role: "controller", private: t.TempDir(), requests: map[string]request{}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	got := startCommand(ctx, t, m, shimwire.LauncherStart{ID: "start-1", Generation: 1, Argv: []string{"/bin/sh", "-c", "exit 0"}}, startMark{})
	if got.OK || !strings.Contains(got.Error, "generation 1 was stopped") {
		t.Fatalf("start after the container's stop = %#v, want a refusal", got)
	}
	if m.child != nil {
		t.Fatalf("a generation runs after the container's stop: %+v", m.child)
	}
	if entries, err := os.ReadDir(m.private); err != nil || len(entries) != 0 {
		t.Fatalf("the refused start left credentials behind: %v, %v", entries, err)
	}
}

//nolint:paralleltest // the reaper waits on every exited child of the whole process, so it would take the exit status another test's own wait reads.
func TestTheReaperSparesEveryManagersGenerationAndReapsTheRest(t *testing.T) {
	reaping := false
	waits := map[*exec.Cmd]func() error{}
	start := func(script string) *exec.Cmd {
		cmd := exec.Command("/bin/sh", "-c", script)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		waits[cmd] = ownWait(t, cmd, &reaping)
		return cmd
	}
	tester, reviewer := start("exit 7"), start("exit 9")
	orphan := start("exit 0")
	guarded := start("exit 5")
	managers := []*manager{
		{role: "tester", namespaced: true, log: &roleLog{}, child: &child{pid: tester.Process.Pid}},
		{role: "reviewer", namespaced: true, log: &roleLog{}, child: &child{pid: reviewer.Process.Pid}},
	}
	guard := &pidGuard{pids: map[int]bool{guarded.Process.Pid: true}}
	for _, cmd := range []*exec.Cmd{tester, reviewer, orphan, guarded} {
		awaitZombie(t, cmd.Process.Pid)
	}
	ctx, cancel := context.WithCancel(context.Background())
	signals := make(chan os.Signal, 1)
	done := make(chan struct{})
	reaping = true
	go func() { reapOrphans(ctx, signals, managers, guard); close(done) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(cleanupBound(t)):
			t.Error("the reaper did not return after its context ended, by the teardown's bound")
		}
	})
	signals <- syscall.SIGCHLD
	if !testwait.Holds(waitBound(t), testwait.Poll, func() bool {
		return errors.Is(syscall.Kill(orphan.Process.Pid, 0), syscall.ESRCH)
	}) {
		t.Fatal("the reaper left the orphan unreaped")
	}
	cancel()
	testwait.Receive(t, "the reaper's return after its context ended", done)
	for cmd, want := range map[*exec.Cmd]int{tester: 7, reviewer: 9, guarded: 5} {
		if err := waits[cmd](); cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != want {
			t.Errorf("a manager's generation reads %v (%v), want its own exit %d: the reaper took it", cmd.ProcessState, err, want)
		}
	}
}

func awaitZombie(t *testing.T, pid int) {
	t.Helper()
	testwait.WithinPolling(t, waitBound(t), testwait.Poll, fmt.Sprintf("process %d to exit", pid), func() bool { return zombie(pid) })
}

func reapedByAnother(err error) bool {
	return errors.Is(err, syscall.ECHILD) || errors.Is(err, syscall.ESRCH)
}

func ownWait(t *testing.T, cmd *exec.Cmd, reaping *bool) func() error {
	wait := sync.OnceValue(cmd.Wait)
	t.Cleanup(func() {
		if !*reaping {
			_ = cmd.Process.Kill()
		}
		_ = wait()
	})
	return wait
}

//nolint:paralleltest // each pass waits on every exited child of the whole process, so it would take the exit status another test's own wait reads.
func TestTheGuardsReapLeavesItsChildrenToTheirWaits(t *testing.T) {
	for _, tc := range []struct {
		name string
		pass func(guard *pidGuard) error
	}{
		{"the orphan reaper's pass", func(guard *pidGuard) error { return guard.reapOrphans() }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			guard := &pidGuard{}
			reaping := false
			held := exec.Command("/bin/sh", "-c", "exit 5")
			if _, err := guard.start(held); err != nil {
				t.Fatal(err)
			}
			waitHeld := ownWait(t, held, &reaping)
			other := exec.Command("/bin/sh", "-c", "exit 0")
			if err := other.Start(); err != nil {
				t.Fatal(err)
			}
			waitOther := ownWait(t, other, &reaping)
			awaitZombie(t, held.Process.Pid)
			awaitZombie(t, other.Process.Pid)
			reaping = true
			if err := tc.pass(guard); err != nil {
				t.Fatal(err)
			}
			if err := waitOther(); !reapedByAnother(err) {
				t.Errorf("the unheld child's own wait answered %v, want ECHILD or ESRCH: the reap left it unreaped", err)
			}
			if err := waitHeld(); held.ProcessState == nil || held.ProcessState.ExitCode() != 5 {
				t.Errorf("the held child reads %v (%v), want its own exit 5: the reap took it", held.ProcessState, err)
			}
		})
	}
}

func TestTheControllerPodsDrainLeavesTheGuardsChildrenToTheirWaits(t *testing.T) {
	t.Parallel()
	t.Logf("%s", runAsPIDOne(t, "TestControllerDrainPIDOneHelper"))
}

//nolint:paralleltest // a helper child, run in a process of its own; here it returns at once.
func TestControllerDrainPIDOneHelper(t *testing.T) {
	if os.Getenv(pidOneHelperEnv) != "1" {
		return
	}
	if os.Getpid() != 1 {
		t.Fatal("the drain helper is not PID 1")
	}
	guard := &pidGuard{}
	m := &manager{cfg: Config{ReapOrphans: true}, guard: guard, scope: 1}
	reaping := false
	held := exec.Command("/bin/sh", "-c", "exit 5")
	if _, err := guard.start(held); err != nil {
		t.Fatal(err)
	}
	waitHeld := ownWait(t, held, &reaping)
	other := exec.Command("/bin/sh", "-c", "exit 0")
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	waitOther := ownWait(t, other, &reaping)
	awaitZombie(t, held.Process.Pid)
	awaitZombie(t, other.Process.Pid)
	reaping = true
	if err := m.endScope(1); err != nil {
		t.Fatal(err)
	}
	if err := waitOther(); !reapedByAnother(err) {
		t.Errorf("the unheld child's own wait answered %v, want ECHILD or ESRCH: the drain left it unreaped", err)
	}
	if err := waitHeld(); held.ProcessState == nil || held.ProcessState.ExitCode() != 5 {
		t.Errorf("the held child reads %v (%v), want its own exit 5: the drain took it", held.ProcessState, err)
	}
}

const testInstance = "example-project:us-central1:example-instance"

var testDatabase = ompsessions.Database{Instance: testInstance, Name: "legion_sessions", User: "legion-sessions@example-project.iam"}

const testServiceAccount = "legion-sessions@example-project.iam.gserviceaccount.com"

type sessionDialer struct {
	addr  string
	check func() error

	mu       sync.Mutex
	bounds   []dialBound
	silent   string
	accounts []string
}

type dialBound struct {
	entered     time.Time
	deadline    time.Time
	hasDeadline bool
	ended       time.Time
}

func (d *sessionDialer) Dial(ctx context.Context, _ string) (net.Conn, error) {
	bound := dialBound{entered: time.Now()}
	bound.deadline, bound.hasDeadline = ctx.Deadline()
	d.mu.Lock()
	index := len(d.bounds)
	d.bounds = append(d.bounds, bound)
	silent := d.silent
	d.mu.Unlock()
	if silent != "" {
		conn, err := stalledDial(ctx, silent)
		d.mu.Lock()
		d.bounds[index].ended = time.Now()
		d.mu.Unlock()
		return conn, err
	}
	if d.check != nil {
		if err := d.check(); err != nil {
			return nil, err
		}
	}
	var dialer net.Dialer
	return dialer.DialContext(ctx, "tcp", d.addr)
}

func (d *sessionDialer) stallAt(addr string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.silent = addr
}

func (d *sessionDialer) Close() error { return nil }

func (d *sessionDialer) build(_ context.Context, signer sessionproxy.Signer) (sessionproxy.Dialer, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.accounts = append(d.accounts, signer.Account)
	return d, nil
}

func (d *sessionDialer) built() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.accounts)
}

func stalledDial(ctx context.Context, addr string) (net.Conn, error) {
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	client := tls.Client(conn, &tls.Config{InsecureSkipVerify: true, ServerName: "x"})
	if err := client.HandshakeContext(ctx); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return client, nil
}

func silentUpstream(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var held []net.Conn
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			held = append(held, conn)
			mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		_ = listener.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, conn := range held {
			_ = conn.Close()
		}
	})
	return listener.Addr().String()
}

func idleUpstream(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()
	return listener.Addr().String()
}

func TestAPartlyNamedSessionDatabaseIsRefusedBeforeTheLauncherStarts(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		database ompsessions.Database
		want     string
	}{
		"the instance alone": {ompsessions.Database{Instance: testInstance},
			"launcher: the session database is named in part: no --session-database, no --session-user"},
		"no login": {ompsessions.Database{Instance: testInstance, Name: testDatabase.Name},
			"launcher: the session database is named in part: no --session-user"},
		"no instance": {ompsessions.Database{Name: testDatabase.Name, User: testDatabase.User},
			"launcher: the session database is named in part: no --session-instance"},
		"the account alone": {ompsessions.Database{ImpersonateServiceAccount: testServiceAccount},
			"launcher: the session database is named in part: no --session-instance, no --session-database, no --session-user"},
		"the account and the instance": {ompsessions.Database{Instance: testInstance, ImpersonateServiceAccount: testServiceAccount},
			"launcher: the session database is named in part: no --session-database, no --session-user"},
	} {
		t.Run(name, func(t *testing.T) {
			err := Run(context.Background(), Config{
				Connect: "tcp://127.0.0.1:1", Token: "launcher-token", Sandbox: "legion-legion-legion-208",
				Role: "tester", PodUID: "pod-1", PrivateDir: t.TempDir(), SessionDatabase: tc.database,
			})
			if err == nil || err.Error() != tc.want {
				t.Fatalf("Run = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestAWriterAudienceIsRefusedWithoutItsAccountInAnotherFormOrInTheSingleRoleForm(t *testing.T) {
	t.Parallel()
	noAccount := writerDatabase
	noAccount.ImpersonateServiceAccount = ""
	otherForm := writerDatabase
	otherForm.WriterAudience = "projects/123456789012/locations/global/workloadIdentityPools/example-pool/providers/example-provider"
	singleRole := Config{
		Connect: "tcp://127.0.0.1:1", Token: "launcher-token", Sandbox: "legion-legion-legion-208",
		Role: "tester", PodUID: "pod-1", PrivateDir: t.TempDir(),
	}
	rolesDir := Config{
		Connect: "tcp://127.0.0.1:1", Sandbox: "legion-legion-legion-208", PodUID: "pod-1", RolesDir: t.TempDir(), Roles: []string{"tester"},
	}
	with := func(cfg Config, database ompsessions.Database) Config {
		cfg.SessionDatabase = database
		return cfg
	}
	for name, tc := range map[string]struct {
		cfg  Config
		want string
	}{
		"the audience alone": {with(rolesDir, ompsessions.Database{WriterAudience: testWriterAudience}),
			"launcher: the session database is named in part: no --session-instance, no --session-database, no --session-user"},
		"no service account": {with(rolesDir, noAccount),
			"launcher: --session-writer-audience needs --session-impersonate-service-account: the writer token signs in to Cloud SQL only by impersonating that service account"},
		"another form": {with(rolesDir, otherForm),
			`launcher: --session-writer-audience "` + otherForm.WriterAudience + `" is not a workload identity provider's full resource name, ` + ompsessions.WriterAudienceForm},
		"the single-role form": {with(singleRole, writerDatabase),
			"launcher: --session-writer-audience needs the roles-dir form (--roles-dir): the single-role form runs its agent in the container's own namespaces, where the writer token would be in the agent's view"},
	} {
		t.Run(name, func(t *testing.T) {
			if err := Run(context.Background(), tc.cfg); err == nil || err.Error() != tc.want {
				t.Fatalf("Run = %v, want %q", err, tc.want)
			}
		})
	}
	if err := with(rolesDir, writerDatabase).validate(); err != nil {
		t.Fatalf("the roles-dir form with the whole writer audience is refused: %v", err)
	}
}

func TestAChildFindsItsGenerationsSessionSocketAlreadyBound(t *testing.T) {
	t.Parallel()
	dialer := &sessionDialer{addr: idleUpstream(t)}
	g := newSessionRig(t, Config{SessionDatabase: testDatabase, SessionDialer: dialer.build})
	marker := filepath.Join(t.TempDir(), "marker")
	if got := g.start(g.childStart(4, marker, nil)); !got.OK {
		t.Fatalf("start result = %#v", got)
	}
	if seen := publishedAll(t, marker); seen.socket != "bound" {
		t.Fatalf("the child found its session socket %s, want it already bound", seen.socket)
	}
	g.stop(4)
}

func TestAGenerationsProxyIsBuiltForTheServiceAccountTheLauncherIsTold(t *testing.T) {
	t.Parallel()
	impersonating := testDatabase
	impersonating.ImpersonateServiceAccount = testServiceAccount
	for name, tc := range map[string]struct {
		database ompsessions.Database
		want     string
	}{
		"impersonating " + testServiceAccount: {impersonating, testServiceAccount},
		"as the pod itself":                   {testDatabase, ""},
	} {
		t.Run(name, func(t *testing.T) {
			dialer := &sessionDialer{addr: idleUpstream(t)}
			g := newSessionRig(t, Config{SessionDatabase: tc.database, SessionDialer: dialer.build})
			marker := filepath.Join(t.TempDir(), "marker")
			if got := g.start(g.childStart(2, marker, nil)); !got.OK {
				t.Fatalf("start result = %#v", got)
			}
			if got := dialer.built(); !slices.Equal(got, []string{tc.want}) {
				t.Fatalf("the generation's dialer factory was given %q, want %q once", got, tc.want)
			}
			publishedAll(t, marker)
			g.stop(2)
		})
	}
}

func TestAGenerationWhoseSessionDatabaseRefusesIsNotStarted(t *testing.T) {
	t.Parallel()
	dialer := &sessionDialer{addr: idleUpstream(t), check: func() error { return errors.New("the instance refused the login") }}
	g := newSessionRig(t, Config{SessionDatabase: testDatabase, SessionDialer: dialer.build})
	marker := filepath.Join(t.TempDir(), "marker")
	got := g.start(g.childStart(5, marker, nil))
	if got.OK || !strings.Contains(got.Error, "generation 5") || !strings.Contains(got.Error, testInstance) {
		t.Fatalf("start result = %#v, want a refusal naming generation 5 and %s", got, testInstance)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a generation whose session database refused it started its child")
	}
	dir := g.generationDir(5)
	if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the refused generation's directory survived: %v", err)
	}
	if conn, err := net.Dial("unix", filepath.Join(dir, ompsessions.SocketName)); err == nil {
		_ = conn.Close()
		t.Fatal("something is still listening at the refused generation's session socket")
	}
}

func TestStopCannotProveAnAmbiguousStartEndedUntilCleanupSucceeds(t *testing.T) {
	t.Parallel()
	m := &manager{role: "tester", namespaced: true, private: shortTempDir(t), guard: &pidGuard{},
		requests: map[string]request{}, cfg: Config{SessionDatabase: testDatabase, StopGrace: time.Second, StateHome: t.TempDir()}}
	dialer := &sessionDialer{addr: idleUpstream(t), check: func() error {
		m.commandsLeft.Store(1)
		return errors.New("the instance refused the login")
	}}
	m.cfg.SessionDialer = dialer.build
	start := shimwire.LauncherStart{ID: "start-5", Generation: 5, Argv: []string{"/bin/true"}}
	refused := startCommand(t.Context(), t, m, start, startMark{})
	if refused.OK || refused.Disposition != shimwire.StartMayHaveRun || !strings.Contains(refused.Error, errCommandLeft.Error()) {
		t.Fatalf("Start = %+v, want refused with a command left in its scope", refused)
	}

	stop := shimwire.LauncherStop{ID: "first-proof", Generation: start.Generation, ProveScope: true, GraceMs: 1}
	if result := m.stop(stop); result.OK || result.ScopeEnded || !strings.Contains(result.Error, errCommandLeft.Error()) {
		t.Fatalf("Stop with a command left = %+v, want no scope proof", result)
	}

	m.commandsLeft.Store(0)
	stop.ID = "second-proof"
	if result := m.stop(stop); !result.OK || !result.ScopeEnded {
		t.Fatalf("Stop after the command left = %+v, want scope proof", result)
	}
}

// resuming makes start one of Claude Code that goes on with a conversation, which the database of the file dsn holds.
func resuming(start shimwire.LauncherStart, dsn string) shimwire.LauncherStart {
	start.Agent = &shimwire.LauncherAgentOrder{Program: shimwire.AgentProgramClaudeCode, Conversation: claudeSession}
	start.Env = append(start.Env, ompsessions.StorageVariable+"="+ompsessions.SQLStorage)
	if dsn != "" {
		start.Env = append(start.Env, ompsessions.DSNFileVariable+"="+dsn)
	}
	return start
}

func TestAResumeLookupFailureProvesTheAgentDidNotStart(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	marker := filepath.Join(t.TempDir(), "child")
	command := resuming(g.childStart(5, marker, nil), filepath.Join(t.TempDir(), "missing-dsn"))

	got := g.start(command)
	if got.OK || got.Session != shimwire.SessionStoreUnreachable || got.Disposition != shimwire.StartNotStarted {
		t.Fatalf("start result = %+v, want a session store refusal proving no process started", got)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the child marker exists or could not be inspected: %v", err)
	}
	if _, err := os.Lstat(g.generationDir(5)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the refused generation's directory survived: %v", err)
	}
}

func TestADirectoryThatCannotBeRemovedLeavesNoStartUndecided(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	dsn := filepath.Join(t.TempDir(), "dsn")
	if err := syscall.Mkfifo(dsn, 0o600); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "child")
	command := resuming(g.childStart(5, marker, nil), dsn)

	away := g.private + ".away"
	blocked := make(chan error, 1)
	go func() {
		asked, err := os.OpenFile(dsn, os.O_WRONLY, 0)
		if err != nil {
			blocked <- err
			return
		}
		blocked <- errors.Join(os.Rename(g.private, away), os.WriteFile(g.private, nil, 0o600), asked.Close())
	}()
	got := g.start(command)
	if err := testwait.Receive(t, "the private directory to be out of reach", blocked); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(os.Remove(g.private), os.Rename(away, g.private)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(g.generationDir(5)); err != nil {
		t.Fatalf("the generation's directory was removed (%v), so this proves nothing", err)
	}
	if got.OK || !strings.Contains(got.Error, g.private) || got.Disposition != shimwire.StartNotStarted {
		t.Fatalf("start result = %+v, want a refusal that names the directory and proves no process started", got)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the child marker exists or could not be inspected: %v", err)
	}
}

func TestAGenerationWhoseSessionDatabaseNeverAnswersIsRefusedWhileTheDaemonWaits(t *testing.T) {
	t.Parallel()
	dialer := &sessionDialer{addr: idleUpstream(t)}
	dialer.stallAt(silentUpstream(t))
	const grace = 2 * time.Second
	g := newSessionRig(t, Config{SessionDatabase: testDatabase, SessionDialer: dialer.build, StopGrace: grace})
	marker := filepath.Join(t.TempDir(), "marker")

	sent := time.Now()
	g.send(g.childStart(1, marker, nil))
	stop := shimwire.LauncherStop{ID: "stop-1", Generation: 1, GraceMs: 1000}
	g.send(stop)
	got, ok := g.reply().(shimwire.LauncherStartResult)
	answered := time.Now()
	dialer.mu.Lock()
	bounds := append([]dialBound(nil), dialer.bounds...)
	dialer.mu.Unlock()
	if len(bounds) != 1 {
		t.Fatalf("generation 1 made %d dials, want its one proof dial", len(bounds))
	}
	if proof := bounds[0]; !proof.hasDeadline {
		t.Fatal("generation 1's proof dial had no deadline")
	} else if limit := proof.deadline.Sub(proof.entered); limit > grace/2 {
		t.Fatalf("generation 1's proof dial was given %s, past half the %s stop grace", limit, grace)
	} else if before, after := proof.entered.Sub(sent), answered.Sub(proof.ended); proof.ended.IsZero() || before+after > grace/2 {
		t.Fatalf("generation 1's start took %s outside its proof dial (%s before it, %s after it), past the other half of the %s stop grace", before+after, before, after, grace)
	}
	if !ok || got.OK || !strings.Contains(got.Error, "generation 1") || !strings.Contains(got.Error, testInstance) ||
		!strings.Contains(got.Error, "no answer within "+(grace/2).String()) {
		t.Fatalf("start result = %#v, want a refusal naming generation 1, %s and its %s bound", got, testInstance, grace/2)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a generation whose session database never answered started its child")
	}
	dir := g.generationDir(1)
	if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the refused generation's directory survived: %v", err)
	}
	if conn, err := net.Dial("unix", filepath.Join(dir, ompsessions.SocketName)); err == nil {
		_ = conn.Close()
		t.Fatal("something is still listening at the refused generation's session socket")
	}
	if stopped, ok := g.reply().(shimwire.LauncherStopResult); !ok || !stopped.OK || stopped.ID != stop.ID {
		t.Fatalf("stop result = %#v, want the queued stop obeyed", stopped)
	}

	dialer.stallAt("")
	next := filepath.Join(t.TempDir(), "marker")
	if got := g.start(g.childStart(2, next, nil)); !got.OK {
		t.Fatalf("start of generation 2 = %#v", got)
	}
	if seen := publishedAll(t, next); seen.socket != "bound" {
		t.Fatalf("generation 2's child found its session socket %s, want it already bound", seen.socket)
	}
	conn, err := net.Dial("unix", filepath.Join(g.generationDir(2), ompsessions.SocketName))
	if err != nil {
		t.Fatalf("dial generation 2's session socket: %v", err)
	}
	_ = conn.Close()
	g.stop(2)
}

func TestASessionDatabaseIsHeldForItsGenerationAndNothingBetween(t *testing.T) {
	t.Parallel()
	dialer := &sessionDialer{addr: idleUpstream(t)}
	g := newSessionRig(t, Config{SessionDatabase: testDatabase, SessionDialer: dialer.build})
	running := func(generation uint64) (socket, file string) {
		t.Helper()
		marker := filepath.Join(t.TempDir(), "marker")
		if got := g.start(g.childStart(generation, marker, nil)); !got.OK {
			t.Fatalf("start of generation %d = %#v", generation, got)
		}
		publishedAll(t, marker)
		dir := g.generationDir(generation)
		socket, file = filepath.Join(dir, ompsessions.SocketName), filepath.Join(dir, ompsessions.DSNFileName)
		conn, err := net.Dial("unix", socket)
		if err != nil {
			t.Fatalf("dial generation %d's session socket: %v", generation, err)
		}
		_ = conn.Close()
		info, err := os.Lstat(file)
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
			t.Fatalf("generation %d's connection file: %v, %v; want an owner-only regular file", generation, info, err)
		}
		return socket, file
	}
	ended := func(generation uint64, socket, file string) {
		t.Helper()
		if conn, err := net.Dial("unix", socket); err == nil {
			_ = conn.Close()
			t.Fatalf("generation %d's session socket is still served after it ended", generation)
		}
		if _, err := os.Lstat(file); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("generation %d's connection file outlived it: %v", generation, err)
		}
	}

	first, firstFile := running(6)
	g.stop(6)
	ended(6, first, firstFile)
	second, secondFile := running(7)
	g.stop(7)
	ended(7, second, secondFile)
}

func TestOnTheContainersShutdownASessionDatabaseEndsOnceItsWedgedChildIsKilled(t *testing.T) {
	t.Parallel()
	t.Run("its child is served for as long as it lives through the stop", func(t *testing.T) {
		marks := t.TempDir()
		ready, termed, release := filepath.Join(marks, "ready"), filepath.Join(marks, "termed"), filepath.Join(marks, "go")
		dialer := &sessionDialer{addr: idleUpstream(t)}
		g := newSessionRig(t, Config{SessionDatabase: testDatabase, SessionDialer: dialer.build, StopGrace: waitBound(t)})
		t.Cleanup(func() { _ = os.WriteFile(release, nil, 0o644) })
		start := shimwire.LauncherStart{
			ID: "start-1", Generation: 1,
			Argv:  []string{"/bin/sh", "-c", `trap ': > "$TERMED"' INT TERM; printf '%s ' "$$" > "$READY.tmp" && mv "$READY.tmp" "$READY"; while [ ! -e "$RELEASE" ]; do sleep 0.05; done; exit 0`},
			Env:   []string{"READY=" + ready, "TERMED=" + termed, "RELEASE=" + release, ompsessions.StorageVariable + "=" + ompsessions.SQLStorage},
			Agent: &shimwire.LauncherAgentOrder{Program: shimwire.AgentProgramOhMyPi, Executable: "/bin/sh"},
		}
		if got := g.start(start); !got.OK {
			t.Fatalf("start result = %#v", got)
		}
		pid, _ := published(t, ready)
		dir := g.generationDir(1)
		socket := filepath.Join(dir, ompsessions.SocketName)
		upstreamDials := func() int {
			dialer.mu.Lock()
			defer dialer.mu.Unlock()
			return len(dialer.bounds)
		}
		before := upstreamDials()

		g.cancel()
		testwait.WithinPolling(t, waitBound(t), testwait.Poll, "the child to take the container's SIGTERM", func() bool {
			_, err := os.Stat(termed)
			return err == nil
		})
		conn, err := net.Dial("unix", socket)
		if err != nil {
			t.Fatalf("the session socket refused a dial while its child lived through the stop: %v", err)
		}
		defer conn.Close()
		testwait.WithinPolling(t, waitBound(t), testwait.Poll, "the proxy to dial the upstream for the connection made during the stop", func() bool {
			return upstreamDials() > before
		})
		if err := syscall.Kill(pid, 0); err != nil {
			t.Fatalf("the child %d was gone before the case let it go: %v", pid, err)
		}
		select {
		case err := <-g.result:
			t.Fatalf("Run returned %v while the generation's child still lived", err)
		default:
		}
		_ = conn.Close()
		if err := os.WriteFile(release, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		select {
		case err, ok := <-g.result:
			if !ok {
				t.Fatal("the launcher's result was taken before this test read it")
			}
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("Run = %v, want the container's shutdown", err)
			}
		case <-time.After(waitBound(t)):
			t.Fatal("Run did not return after the generation's child ended, before its testwait bound expired")
		}
		if conn, err := net.Dial("unix", socket); err == nil {
			_ = conn.Close()
			t.Fatal("the session socket is still served after Run returned")
		}
		if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("the generation's directory outlived Run: %v", err)
		}
	})

	t.Run("a child that ignores SIGTERM is killed at the grace, and Run returns with its proxy closed", func(t *testing.T) {
		dialer := &sessionDialer{addr: idleUpstream(t)}
		const grace = 500 * time.Millisecond
		g := newSessionRig(t, Config{SessionDatabase: testDatabase, SessionDialer: dialer.build, StopGrace: grace})
		ready := filepath.Join(t.TempDir(), "ready")
		start := shimwire.LauncherStart{
			ID: "start-1", Generation: 1,
			Argv:  []string{"/bin/sh", "-c", `trap '' INT TERM; printf '%s ' "$$" > "$READY.tmp" && mv "$READY.tmp" "$READY"; while :; do sleep 0.05; done`},
			Env:   []string{"READY=" + ready, ompsessions.StorageVariable + "=" + ompsessions.SQLStorage},
			Agent: &shimwire.LauncherAgentOrder{Program: shimwire.AgentProgramOhMyPi, Executable: "/bin/sh"},
		}
		if got := g.start(start); !got.OK {
			t.Fatalf("start result = %#v", got)
		}
		pid, _ := published(t, ready)
		t.Cleanup(func() { killGroupLedBy(pid) })
		dir := g.generationDir(1)
		socket := filepath.Join(dir, ompsessions.SocketName)

		stopped := time.Now()
		g.cancel()
		select {
		case err, ok := <-g.result:
			if !ok {
				t.Fatal("the launcher's result was taken before this test read it")
			}
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("Run = %v, want the container's shutdown", err)
			}
		case <-time.After(waitBound(t)):
			t.Fatal("Run did not return after the wedged child's stop grace, before its testwait bound expired")
		}
		if waited := time.Since(stopped); waited < grace {
			t.Fatalf("Run returned %s after the shutdown, inside the %s grace a child ignoring SIGTERM is owed", waited, grace)
		} else if waited >= underTheDefaultGrace {
			t.Fatalf("Run returned %s after the shutdown, not before %s: it killed the wedged child at the launcher's default grace of 30 s, not at the %s the case configured", waited, underTheDefaultGrace, grace)
		}
		if !gone(t, pid) {
			t.Fatalf("the wedged child %d outlived its stop grace", pid)
		}
		if conn, err := net.Dial("unix", socket); err == nil {
			_ = conn.Close()
			t.Fatal("the session socket is still served after Run returned")
		}
		if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("the generation's directory outlived Run: %v", err)
		}
	})
}

const underTheDefaultGrace = 20 * time.Second

func echoUpstream(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var held []net.Conn
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			held = append(held, conn)
			mu.Unlock()
			go func() {
				_, _ = io.Copy(conn, conn)
				_ = conn.Close()
			}()
		}
	}()
	t.Cleanup(func() {
		_ = listener.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, conn := range held {
			_ = conn.Close()
		}
	})
	return listener.Addr().String()
}

func holdSessionSocket(t *testing.T, socket string) net.Conn {
	t.Helper()
	conn, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatalf("dial the generation's session socket: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if err := conn.SetDeadline(time.Now().Add(waitBound(t))); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write([]byte("ping")); err != nil {
		t.Fatalf("write through the session socket: %v", err)
	}
	echoed := make([]byte, len("ping"))
	if _, err := io.ReadFull(conn, echoed); err != nil || string(echoed) != "ping" {
		t.Fatalf("the upstream echoed %q, %v; want ping", echoed, err)
	}
	if err := conn.SetDeadline(time.Time{}); err != nil {
		t.Fatal(err)
	}
	return conn
}

func expectHeldClosed(t *testing.T, conn net.Conn) {
	t.Helper()
	requireRunsAlone(t, "expectHeldClosed")
	raw, err := conn.(syscall.Conn).SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 16)
	n, readErr := -1, error(nil)
	if err := raw.Read(func(fd uintptr) bool {
		n, readErr = syscall.Read(int(fd), buf)
		return true
	}); err != nil {
		t.Fatal(err)
	}
	if n != 0 || readErr != nil {
		t.Fatalf("the held connection read %q, %v; want it closed, its end of file already there", buf[:max(n, 0)], readErr)
	}
}

//nolint:paralleltest // it reads the held connection's end of file the moment the proxy has closed its end (expectHeldClosed), and a child another test forks in that window holds a copy of the proxy's socket until it execs, so the end of file comes late (-parallel 8, scratch job 139138439208).
func TestASocketHolderOutsideTheGenerationCannotHoldItOpenOnTheContainersShutdown(t *testing.T) {
	dialer := &sessionDialer{addr: echoUpstream(t)}
	const grace = 300 * time.Millisecond
	g := newSessionRig(t, Config{SessionDatabase: testDatabase, SessionDialer: dialer.build, StopGrace: grace})
	marker := filepath.Join(t.TempDir(), "marker")
	if got := g.start(g.childStart(1, marker, nil)); !got.OK {
		t.Fatalf("start result = %#v", got)
	}
	publishedAll(t, marker)
	dir := g.generationDir(1)
	socket := filepath.Join(dir, ompsessions.SocketName)
	held := holdSessionSocket(t, socket)

	g.cancel()
	select {
	case err, ok := <-g.result:
		if !ok {
			t.Fatal("the launcher's result was taken before this test read it")
		}
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Run = %v, want the container's shutdown", err)
		}
	case <-time.After(waitBound(t)):
		t.Fatal("Run did not return while a holder outside the generation kept its session socket open, before its testwait bound expired")
	}
	if conn, err := net.Dial("unix", socket); err == nil {
		_ = conn.Close()
		t.Fatal("the session socket is still served after Run returned")
	}
	if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the generation's directory outlived Run: %v", err)
	}
	expectHeldClosed(t, held)
	if logged := g.stderr.String(); !strings.Contains(logged, "still open after "+sessionDrain.String()) {
		t.Fatalf("the launcher logged %q, want the connection closed after the drain named", logged)
	}
}

//nolint:paralleltest // it reads the held connection's end of file the moment the proxy has closed its end (expectHeldClosed), and a child another test forks in that window holds a copy of the proxy's socket until it execs, so the end of file comes late (-parallel 8, scratch job 139138439208).
func TestASocketHolderOutsideTheGenerationCannotHoldUpTheDaemonsStop(t *testing.T) {
	dialer := &sessionDialer{addr: echoUpstream(t)}
	g := newSessionRig(t, Config{SessionDatabase: testDatabase, SessionDialer: dialer.build, StopGrace: 300 * time.Millisecond})
	marker := filepath.Join(t.TempDir(), "marker")
	if got := g.start(g.childStart(1, marker, nil)); !got.OK {
		t.Fatalf("start result = %#v", got)
	}
	publishedAll(t, marker)
	dir := g.generationDir(1)
	held := holdSessionSocket(t, filepath.Join(dir, ompsessions.SocketName))

	g.stop(1)
	if logged := g.stderr.String(); !strings.Contains(logged, "still open after "+sessionDrain.String()) {
		t.Fatalf("the launcher logged %q, want the held connection closed after the drain named", logged)
	}
	expectHeldClosed(t, held)
	if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the stopped generation's directory survived: %v", err)
	}

	next := filepath.Join(t.TempDir(), "marker")
	if got := g.start(g.childStart(2, next, nil)); !got.OK {
		t.Fatalf("start of generation 2 = %#v", got)
	}
	if seen := publishedAll(t, next); seen.socket != "bound" {
		t.Fatalf("generation 2's child found its session socket %s, want it already bound", seen.socket)
	}
	_ = holdSessionSocket(t, filepath.Join(g.generationDir(2), ompsessions.SocketName)).Close()
	g.stop(2)
}

func TestTheSessionConnectionFileIsTheAgentsSpellingAndCarriesNoPassword(t *testing.T) {
	t.Parallel()
	dialer := &sessionDialer{addr: idleUpstream(t)}
	g := newSessionRig(t, Config{SessionDatabase: testDatabase, SessionDialer: dialer.build})
	marker := filepath.Join(t.TempDir(), "marker")
	if got := g.start(g.childStart(3, marker, nil)); !got.OK {
		t.Fatalf("start result = %#v", got)
	}
	publishedAll(t, marker)
	dir := g.generationDir(3)
	body, err := os.ReadFile(filepath.Join(dir, ompsessions.DSNFileName))
	if err != nil {
		t.Fatal(err)
	}
	want := ompsessions.Endpoint{SocketDir: dir, Database: testDatabase.Name, User: testDatabase.User}.AgentURL()
	if string(body) != want {
		t.Fatalf("the connection file holds %q, want %q", body, want)
	}
	parsed, err := url.Parse(string(body))
	if err != nil {
		t.Fatal(err)
	}
	if password, held := parsed.User.Password(); held {
		t.Fatalf("the connection file carries a password: %q", password)
	}
	if parsed.User.Username() != testDatabase.User {
		t.Fatalf("the connection file signs in as %q, want %q", parsed.User.Username(), testDatabase.User)
	}
	g.stop(3)
}

func testDialTCP(ctx context.Context, address string) (net.Conn, error) {
	return (&net.Dialer{}).DialContext(ctx, "tcp", address)
}
