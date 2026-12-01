//go:build e2e

// The rig's runtime, its worker-stream relay and its front to the listener (RIG.md).
//
// rigRuntime is localruntime_live_test.go's runtime: each worker the real `legion worker-shim`
// around a real Oh My Pi, as a child process group of the test process. Its launch
// (rigRuntime.launch) is localRuntime's, built from localRuntime's own parts (agentCommand,
// paneEnvironment, workDir, startTicks, report), with what every check on the rig needs beside it:
//
//   - every secret of the spec written as a launch file and named to the pane, as the tmux runtime
//     writes them (its secretFiles), so a pane presents the daemon's Envoy token to the real
//     listener, which the stand-in listener of the other proofs never asked for;
//   - the project's own controller (`controller: daemon`) in the window and the working directory
//     the tmux runtime gives it (its controllerWindow), since it works on no issue;
//   - a state home of each claim's own, as the sandbox runtime gives each role one, and the end of
//     what a generation left running under it once its process group has ended (endRoleProcesses);
//   - the record of every launch (rigStart), which a check reads a claim's process from, and by
//     which the relay names a connection (bootTokenOf).
//
// The shim dials the relay rather than the daemon's own socket: the rig's runtime factory sets
// localRuntime.stream, which agentCommand reads, to the relay's address, and hands the daemon's
// own address to the relay (rigRelay.setUpstream). Everything else is localRuntime's: its stop,
// its probe, its observation sweep, its orphan reconciliation.
//
// rigRelay carries every shim's connection to the daemon's worker stream and records the frames
// each side sends; rigFront is the address every pane and the daemon reach the listener at, which
// carries each request to it and refuses a blocked session's registrations. Both carry what they
// are given unchanged otherwise. The seams one check alone uses are added by that check's piece.
package daemon

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testnats"
)

// rigRuntime is localRuntime with the rig's launch and its record of every launch.
type rigRuntime struct {
	*localRuntime
	relay *rigRelay

	mu       sync.Mutex
	launches []*rigStart
}

// rigStart is one process the runtime started for the daemon: the spec it was started from (its
// generation and boot token among it), the pane, and when.
type rigStart struct {
	spec runtime.SpawnSpec
	pane *localPane
	at   time.Time
}

// running is whether the launch's process group's leader still runs.
func (s *rigStart) running() bool {
	select {
	case <-s.pane.done:
		return false
	default:
		return true
	}
}

// newRigRuntime wraps local, whose cleanup already kills every process group it started, and has
// relay name each connection by the launch that minted its boot token.
func newRigRuntime(local *localRuntime, relay *rigRelay) *rigRuntime {
	r := &rigRuntime{localRuntime: local, relay: relay}
	relay.resolve = r.bootTokenOf
	return r
}

// Spawn is localRuntime's, over the rig's launch.
func (r *rigRuntime) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	if spec.ResumeSessionFile != "" {
		return runtime.Locator{}, fmt.Errorf("spawn %s: a spec with a session file is Resume's", spec.Claim)
	}
	return r.launch(ctx, spec)
}

// Resume is localRuntime's, over the rig's launch: it waits out the previous process and refuses a
// session file that is not there before it launches.
func (r *rigRuntime) Resume(ctx context.Context, prev *runtime.Locator, spec runtime.SpawnSpec) (runtime.Locator, error) {
	if prev != nil {
		if err := r.awaitGone(ctx, *prev); err != nil {
			return runtime.Locator{}, err
		}
	}
	if spec.ResumeSessionFile != "" {
		if _, err := os.Stat(spec.ResumeSessionFile); err != nil {
			return runtime.Locator{}, fmt.Errorf("resume %s: the recorded session file is missing: %s", spec.Claim, spec.ResumeSessionFile)
		}
	}
	return r.launch(ctx, spec)
}

// launch is localRuntime.launch with what the rig adds (the file's header says what and why). The
// argv and the pairs beside it are localRuntime.agentCommand's, so the rig builds no second
// worker-shim command: a resume carries runtime.SessionExclusiveVariable there, as every runtime's
// resumed Oh My Pi does.
func (r *rigRuntime) launch(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	if err := runtime.ValidateSpawnSpec(spec, nil); err != nil {
		return runtime.Locator{}, err
	}
	l := r.localRuntime
	l.mu.Lock()
	if l.stopped {
		l.mu.Unlock()
		return runtime.Locator{}, fmt.Errorf("spawn %s: the proof's runtime has stopped", spec.Claim)
	}
	if live, ok := l.panes[spec.Claim]; ok && alive(live.pid) {
		l.mu.Unlock()
		return runtime.Locator{}, fmt.Errorf("spawn %s: its process (pid %d) still runs", spec.Claim, live.pid)
	}
	l.seq++
	seq := l.seq
	l.mu.Unlock()

	// The daemon's own controller works on no issue, so it runs in a window and a working
	// directory of its own, named as the tmux runtime names them: a locator whose window is empty
	// is one the store refuses to read back.
	window, workDir := strings.ToLower(spec.Issue), l.workDir(spec.Issue)
	if spec.Role == claim.RoleController {
		window, workDir = "controller", filepath.Join(l.stateDir, "controller")
	}
	if err := os.MkdirAll(workDir, 0o700); err != nil {
		return runtime.Locator{}, fmt.Errorf("spawn %s: make its working directory: %w", spec.Claim, err)
	}
	files := rigSecretFiles(l.stateDir, spec)
	if err := runtime.WriteSecretFiles(l.stateDir, files); err != nil {
		return runtime.Locator{}, fmt.Errorf("spawn %s: %w", spec.Claim, err)
	}
	prompt, err := runtime.ComposePrompt(spec.Prompt)
	if err != nil {
		return runtime.Locator{}, fmt.Errorf("spawn %s: %w", spec.Claim, err)
	}
	promptFile, err := runtime.WriteSystemPrompt(l.stateDir, string(spec.Claim), prompt)
	if err != nil {
		return runtime.Locator{}, fmt.Errorf("spawn %s: %w", spec.Claim, err)
	}
	variables, err := tmux.PaneVariables(spec, tmux.PaneInputs{
		StateDir: l.stateDir, Workspace: workDir, DaemonURL: l.daemonURL, EnvoyURL: l.envoyURL,
		DispatchURL: l.dispatchURL, DispatchTokenFile: l.dispatchTokenFile,
		NATSURLs: l.natsURLs, RoleConfigFiles: l.overlays(spec.Claim),
	}, files)
	if err != nil {
		return runtime.Locator{}, fmt.Errorf("spawn %s: %w", spec.Claim, err)
	}
	argv, pairs, err := l.agentCommand(spec, files[0], promptFile)
	if err != nil {
		return runtime.Locator{}, err
	}
	// Each claim keeps a state home of its own, as the sandbox runtime gives each role one
	// (roleStateHome), so its Oh My Pi runs a worker-daemon broker of its own; endRoleProcesses
	// ends what the pane's generation left under it once the pane's process group has ended. It
	// comes after every pair a pane is told, the XDG directories among them, so it is the one the
	// pane reads.
	stateHome := rigRoleStateHome(l.stateDir, spec.Claim)
	if err := os.MkdirAll(stateHome, 0o700); err != nil {
		return runtime.Locator{}, fmt.Errorf("spawn %s: make its state home: %w", spec.Claim, err)
	}
	logPath := filepath.Join(l.paneLogs, fmt.Sprintf("%s.%d.log", spec.Claim, seq))
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return runtime.Locator{}, fmt.Errorf("spawn %s: open its log %s: %w", spec.Claim, logPath, err)
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = workDir
	cmd.Env = append(append(l.paneEnvironment(spec.Claim, variables, workDir), pairs...), "XDG_STATE_HOME="+stateHome)
	cmd.Stdout, cmd.Stderr = logFile, logFile
	// Its own process group: one signal ends the shim, Oh My Pi and whatever Oh My Pi started.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		logFile.Close()
		return runtime.Locator{}, fmt.Errorf("spawn %s: %w", spec.Claim, err)
	}
	pid := cmd.Process.Pid
	ticks, _, err := startTicks(pid)
	if err != nil {
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		_ = cmd.Wait()
		logFile.Close()
		return runtime.Locator{}, fmt.Errorf("spawn %s: read pid %d's start ticks: %w", spec.Claim, pid, err)
	}
	pane := &localPane{
		spec: spec, cmd: cmd, pid: pid, log: logPath, done: make(chan struct{}),
		locator: runtime.Locator{
			Runtime:     runtime.RuntimeTmux,
			Claim:       spec.Claim,
			Incarnation: strconv.Itoa(pid) + ":" + strconv.FormatUint(ticks, 10),
			Tmux:        &runtime.TmuxLocator{Window: window, Pane: "%" + strconv.Itoa(pid)},
		},
	}
	l.mu.Lock()
	l.panes[spec.Claim] = pane
	l.started = append(l.started, pane)
	l.mu.Unlock()
	r.mu.Lock()
	r.launches = append(r.launches, &rigStart{spec: spec, pane: pane, at: time.Now()})
	r.mu.Unlock()
	go func() {
		_ = cmd.Wait()
		if ended := endRoleProcesses(stateHome, spec.Generation); len(ended) > 0 {
			fmt.Fprintf(logFile, "rig: the process group ended; ended the %d processes of generation %d left under its state home %s, as the generation's namespace ends them: %v\n",
				len(ended), spec.Generation, stateHome, ended)
		}
		logFile.Close()
		close(pane.done)
		l.report(runtime.Observation{Locator: pane.locator, Kind: runtime.Gone, At: time.Now(),
			Detail: "the worker's process group ended; its log is " + logPath})
	}()
	return pane.locator, nil
}

// rigRoleStateHome is the state home a claim's panes keep, every generation the same one, as the
// sandbox runtime keeps a role's under its scratch volume.
func rigRoleStateHome(stateDir string, token claim.Token) string {
	return filepath.Join(stateDir, "role-state", string(token))
}

// endRoleProcesses kills every process that generation left under stateHome, each whose
// environment names stateHome as its XDG_STATE_HOME and generation as its LEGION_GENERATION, which
// every process a pane starts inherits, and waits up to 5 s for each to go: what the generation's
// PID namespace's end takes with it in a pod (internal/launcher's role-init, Kill(-1, SIGKILL) at
// the generation's end), which a process-group kill does not reach — Oh My Pi's worker-daemon
// broker and the named services it runs, each in a session of its own. The state home is the
// claim's, every generation the same one, so the generation keeps the sweep to the namespace that
// ended: a later generation of the claim that runs beside an earlier one's process keeps its
// processes, as its own namespace does in a pod. It runs once the pane's process group has ended,
// before the pane is reported gone, so no next launch of the claim starts while they run. It
// answers the pids it killed.
func endRoleProcesses(stateHome string, generation uint64) []int {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	home := "XDG_STATE_HOME=" + stateHome + "\x00"
	ofGeneration := "LEGION_GENERATION=" + strconv.FormatUint(generation, 10) + "\x00"
	var killed []int
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid == os.Getpid() {
			continue
		}
		env, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "environ"))
		if err != nil {
			continue
		}
		if variables := strings.SplitAfter(string(env), "\x00"); !slices.Contains(variables, home) || !slices.Contains(variables, ofGeneration) {
			continue
		}
		if syscall.Kill(pid, syscall.SIGKILL) == nil {
			killed = append(killed, pid)
		}
	}
	for _, pid := range killed {
		for deadline := time.Now().Add(5 * time.Second); alive(pid) && time.Now().Before(deadline); {
			time.Sleep(20 * time.Millisecond)
		}
	}
	sort.Ints(killed)
	return killed
}

// rigSecretFiles are the files a spec's secrets are written to, under runtime.SecretsDir, named as
// the tmux runtime names them (its secretFiles): the boot token as `<claim>`, first, and each
// other secret as `<claim>-<lowercased name>`, sorted by name.
func rigSecretFiles(stateDir string, spec runtime.SpawnSpec) []runtime.SecretFile {
	files := []runtime.SecretFile{{Variable: "LEGION_BOOT_TOKEN", Path: runtime.SecretFilePath(stateDir, string(spec.Claim)), Value: spec.BootToken}}
	names := make([]string, 0, len(spec.Secrets))
	for name := range spec.Secrets {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		files = append(files, runtime.SecretFile{
			Variable: name,
			Path:     runtime.SecretFilePath(stateDir, string(spec.Claim)+"-"+strings.ToLower(name)),
			Value:    spec.Secrets[name],
		})
	}
	return files
}

// launchesOf is every launch of token, oldest first.
func (r *rigRuntime) launchesOf(token claim.Token) []*rigStart {
	r.mu.Lock()
	defer r.mu.Unlock()
	var launches []*rigStart
	for _, s := range r.launches {
		if s.spec.Claim == token {
			launches = append(launches, s)
		}
	}
	return launches
}

// current is token's latest launch, and nil before its first.
func (r *rigRuntime) current(token claim.Token) *rigStart {
	launches := r.launchesOf(token)
	if len(launches) == 0 {
		return nil
	}
	return launches[len(launches)-1]
}

// bootTokenOf is the claim and generation the launch that minted token was started for: what
// the relay names a connection by, since a boot token is a secret and is never printed.
func (r *rigRuntime) bootTokenOf(token string) (claim.Token, uint64, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, s := range r.launches {
		if s.spec.BootToken == token {
			return s.spec.Claim, s.spec.Generation, true
		}
	}
	return "", 0, false
}

// killGroup SIGKILLs the process group pid leads, as a person ends a process on its node.
func killGroup(pid int) error { return syscall.Kill(-pid, syscall.SIGKILL) }

// ---- the worker-stream relay ---------------------------------------------------------------------

// rigRelay carries every shim's connection to the daemon's worker stream: it accepts on a socket
// of its own, which every shim of the rig dials, reads the shim's hello, dials the daemon's stream
// (whatever address the daemon booted last bound it at) and copies each line both ways, recording
// what it carried. It changes nothing it carries.
type rigRelay struct {
	address  string
	upstream atomic.Value
	resolve  func(string) (claim.Token, uint64, bool)
	ln       net.Listener

	mu    sync.Mutex
	links []*relayLink
	seq   int
}

// relayConn is the record of one connection the relay carried, named by the launch its boot
// token was minted for (the token itself is never printed): what a check reads, as a copy
// (connsOf).
type relayConn struct {
	id         int
	bootToken  string
	claim      claim.Token
	generation uint64
	known      bool
	opened     time.Time
	helloAt    time.Time
	ackAt      time.Time
	closedAt   time.Time
	toShim     []relayFrame
	toDaemon   []relayFrame
}

// relayLink is one connection while the relay carries it: its record and its two sockets. Its
// own lock orders the daemon's socket arriving against an end, so an end that lands while the
// relay is still dialling the daemon closes that socket too.
type relayLink struct {
	rec          relayConn
	mu           sync.Mutex
	ended        bool
	shim, daemon net.Conn
}

// relayFrame is one line the relay carried: when, its type, and the request id and command a
// response answers.
type relayFrame struct {
	at      time.Time
	typ     string
	id      string
	command string
}

// label names a connection as a note prints it.
func (c relayConn) label() string {
	if !c.known {
		return fmt.Sprintf("connection %d (a boot token the rig's launches never minted)", c.id)
	}
	return fmt.Sprintf("connection %d (%s generation %d)", c.id, c.claim, c.generation)
}

// newRigRelay listens on a socket of its own, under a short directory: a unix socket's path is
// bounded at about a hundred bytes. The test's cleanup closes it and every connection it carries.
func newRigRelay(t *testing.T) *rigRelay {
	t.Helper()
	path := filepath.Join(shortTempDir(t), "relay.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatalf("listen for the rig's worker-stream relay: %v", err)
	}
	r := &rigRelay{address: "unix://" + path, ln: ln}
	r.upstream.Store("")
	t.Cleanup(r.close)
	go r.accept()
	return r
}

// setUpstream is the daemon's stream address, which every daemon boot hands its runtime.
func (r *rigRelay) setUpstream(address string) { r.upstream.Store(address) }

func (r *rigRelay) accept() {
	for {
		shim, err := r.ln.Accept()
		if err != nil {
			return
		}
		go r.carry(shim)
	}
}

func (r *rigRelay) close() {
	_ = r.ln.Close()
	r.mu.Lock()
	links := slices.Clone(r.links)
	r.mu.Unlock()
	for _, c := range links {
		c.end()
	}
}

// end closes both of the link's sockets, the daemon's once it has one.
func (c *relayLink) end() {
	c.mu.Lock()
	c.ended = true
	shim, daemon := c.shim, c.daemon
	c.mu.Unlock()
	if shim != nil {
		_ = shim.Close()
	}
	if daemon != nil {
		_ = daemon.Close()
	}
}

// withDaemon records the daemon's socket, and answers false when the link has already ended.
func (c *relayLink) withDaemon(daemon net.Conn) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ended {
		return false
	}
	c.daemon = daemon
	return true
}

// carry reads the shim's hello, names the connection by its boot token, dials the daemon, and
// copies both ways until either side ends.
func (r *rigRelay) carry(shim net.Conn) {
	c := &relayLink{shim: shim, rec: relayConn{opened: time.Now()}}
	r.mu.Lock()
	r.seq++
	c.rec.id = r.seq
	r.links = append(r.links, c)
	r.mu.Unlock()

	fromShim := bufio.NewReaderSize(shim, 64*1024)
	_ = shim.SetReadDeadline(time.Now().Add(30 * time.Second))
	hello, err := fromShim.ReadBytes('\n')
	_ = shim.SetReadDeadline(time.Time{})
	if err != nil {
		r.finish(c)
		return
	}
	token := ""
	if frame, err := shimwire.Decode(hello); err == nil {
		switch f := frame.(type) {
		case shimwire.Hello2:
			token = f.BootToken
		case shimwire.Hello:
			token = f.BootToken
		}
	}
	claimToken, generation, known := r.resolve(token)
	r.mu.Lock()
	c.rec.bootToken, c.rec.claim, c.rec.generation, c.rec.known, c.rec.helloAt = token, claimToken, generation, known, time.Now()
	r.mu.Unlock()
	address, _ := r.upstream.Load().(string)
	network, at, ok := strings.Cut(address, "://")
	if !ok {
		r.finish(c)
		return
	}
	daemon, err := net.DialTimeout(network, at, 10*time.Second)
	if err != nil {
		r.finish(c)
		return
	}
	if !c.withDaemon(daemon) {
		_ = daemon.Close()
		r.finish(c)
		return
	}
	if _, err := daemon.Write(hello); err != nil {
		r.finish(c)
		return
	}
	done := make(chan struct{}, 2)
	go func() { r.copyLines(c, bufio.NewReaderSize(daemon, 64*1024), shim, true); done <- struct{}{} }()
	go func() { r.copyLines(c, fromShim, daemon, false); done <- struct{}{} }()
	<-done
	r.finish(c)
	<-done
}

// copyLines copies one direction line by line, recording each line's frame.
func (r *rigRelay) copyLines(c *relayLink, from *bufio.Reader, to net.Conn, toShim bool) {
	for {
		line, err := from.ReadBytes('\n')
		if len(line) > 0 {
			frame := relayFrameOf(line)
			r.mu.Lock()
			if toShim {
				if frame.typ == shimwire.TypeHelloAck && c.rec.ackAt.IsZero() {
					c.rec.ackAt = frame.at
				}
				c.rec.toShim = append(c.rec.toShim, frame)
			} else {
				c.rec.toDaemon = append(c.rec.toDaemon, frame)
			}
			r.mu.Unlock()
			if _, werr := to.Write(line); werr != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

// relayFrameOf is the record of one line: its type, and the id and command of a response, read
// without the frame's own rules, so a line no frame decodes is still recorded.
func relayFrameOf(line []byte) relayFrame {
	var head struct {
		Type    string `json:"type"`
		ID      any    `json:"id"`
		Command string `json:"command"`
	}
	_ = json.Unmarshal(line, &head)
	id := ""
	if head.ID != nil {
		id = fmt.Sprint(head.ID)
	}
	return relayFrame{at: time.Now(), typ: head.Type, id: id, command: head.Command}
}

// finish ends the link and records when it closed, once.
func (r *rigRelay) finish(c *relayLink) {
	c.end()
	r.mu.Lock()
	if c.rec.closedAt.IsZero() {
		c.rec.closedAt = time.Now()
	}
	r.mu.Unlock()
}

// connsOf is a copy of the record of every connection bootToken's shims made, oldest first.
func (r *rigRelay) connsOf(bootToken string) []relayConn {
	r.mu.Lock()
	defer r.mu.Unlock()
	var conns []relayConn
	for _, c := range r.links {
		if c.rec.bootToken == bootToken {
			copied := c.rec
			copied.toShim = slices.Clone(c.rec.toShim)
			copied.toDaemon = slices.Clone(c.rec.toDaemon)
			conns = append(conns, copied)
		}
	}
	return conns
}

// firstFrame is the first frame of typ the daemon sent c, and whether there was one.
func (c relayConn) firstFrame(typ string) (relayFrame, bool) {
	for _, f := range c.toShim {
		if f.typ == typ {
			return f, true
		}
	}
	return relayFrame{}, false
}

// ---- the listener's front ------------------------------------------------------------------------

// rigFront is the address every pane and the daemon reach the listener at: a reverse proxy that
// carries every request to the real listener unchanged, but where a check blocks a session's
// registrations (blockRegistrations): its registration and its role claim
// (`/v1/interests/subscribe`, `/v1/roles/set`, each naming the session in its body) end with the
// connection closed and no answer, as a listener the session cannot reach ends them, while every
// other session and every read go through.
type rigFront struct {
	url   string
	proxy *httputil.ReverseProxy

	mu      sync.Mutex
	blocked map[string]bool
	refused []rigFrontRefusal
}

// rigFrontRefusal is one request the front ended for a blocked session.
type rigFrontRefusal struct {
	at      time.Time
	session string
	path    string
}

// newRigFront serves the front at a loopback address of its own (testnats.ListenLoopback,
// docs/testing.md) until the test ends.
func newRigFront(t *testing.T, listenerURL string) *rigFront {
	t.Helper()
	target, err := url.Parse(listenerURL)
	if err != nil {
		t.Fatalf("parse the listener's address %s: %v", listenerURL, err)
	}
	listener, err := testnats.ListenLoopback()
	if err != nil {
		t.Fatalf("listen for the rig's front to the listener: %v", err)
	}
	f := &rigFront{proxy: httputil.NewSingleHostReverseProxy(target), blocked: map[string]bool{}}
	server := httptest.NewUnstartedServer(f)
	// The unstarted server has bound 127.0.0.1 itself, which a stray client of another test can
	// reach; that socket is closed unused, and the front serves on its own address.
	_ = server.Listener.Close()
	server.Listener = listener
	server.Start()
	t.Cleanup(server.Close)
	f.url = server.URL
	return f
}

func (f *rigFront) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.Method == http.MethodPost && (req.URL.Path == "/v1/interests/subscribe" || req.URL.Path == "/v1/roles/set") {
		body, err := io.ReadAll(req.Body)
		req.Body.Close()
		if err != nil {
			http.Error(w, "read the request", http.StatusBadRequest)
			return
		}
		var named struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(body, &named)
		req.Body = io.NopCloser(bytes.NewReader(body))
		req.ContentLength = int64(len(body))
		f.mu.Lock()
		blocked := f.blocked[named.SessionID]
		if blocked {
			f.refused = append(f.refused, rigFrontRefusal{at: time.Now(), session: named.SessionID, path: req.URL.Path})
		}
		f.mu.Unlock()
		if blocked {
			// The connection is closed with nothing written on it, as an unreachable listener
			// leaves the request. A writer that cannot be hijacked is aborted instead, which the
			// server ends the same way.
			if hijacker, ok := w.(http.Hijacker); ok {
				if conn, _, err := hijacker.Hijack(); err == nil {
					_ = conn.Close()
					return
				}
			}
			panic(http.ErrAbortHandler)
		}
	}
	f.proxy.ServeHTTP(w, req)
}

// blockRegistrations ends every registration and role claim of session until unblock.
func (f *rigFront) blockRegistrations(session string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.blocked[session] = true
}

// unblock lets session's registrations and role claims through again.
func (f *rigFront) unblock(session string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.blocked, session)
}

// refusals is every request the front ended for session, oldest first.
func (f *rigFront) refusals(session string) []rigFrontRefusal {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []rigFrontRefusal
	for _, r := range f.refused {
		if r.session == session {
			out = append(out, r)
		}
	}
	return out
}
