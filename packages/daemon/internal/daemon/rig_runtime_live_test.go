//go:build e2e

// The rig's two options of localRuntime's launch, the end of what a generation left under its
// state home (endRoleProcesses), the rig's worker-stream relay and its front to the listener
// (RIG.md).
//
// The rig launches every process it runs for the daemon through localruntime_live_test.go's
// runtime, localRuntime itself, with no wrapper: each worker the real `legion worker-shim` around
// a real Oh My Pi, as a child process group of the test process. startRig sets the two options
// of localRuntime's launch that every check on the rig needs:
//
//   - every secret of the spec written as a launch file beside its boot token's and named to the
//     pane, as the tmux runtime writes them (its secretFiles), so a pane presents the daemon's
//     Envoy token to the real listener, which the stand-in listener of the other proofs never
//     asked for (rigSecretFiles);
//   - a state home of each claim's own, as the sandbox runtime gives each role one, and the end of
//     what a generation left running under it once its process group has ended (rigRoleStateHome,
//     endRoleProcesses).
//
// That launch runs the project's own controller (`controller: daemon`) in the window and the
// working directory the tmux runtime gives it (its controllerWindow), since it works on no issue.
// A check reads a claim's process from localRuntime's own record of every launch (current), and
// the relay names a connection by that record (bootTokenOf).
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
	"debug/buildinfo"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// rigHeadListener builds the checkout's listener and verifies its embedded revision and dirty bit.
// Only the retry proof uses it, until the production listener pin carries the conditional route.
func rigHeadListener(t *testing.T) (string, string) {
	t.Helper()
	root := proofCheckoutRoot(t)
	revisionCmd := exec.Command("git", "-C", root, "rev-parse", "--verify", "HEAD")
	revisionBytes, err := revisionCmd.Output()
	if err != nil {
		t.Fatalf("read checkout revision: %v", err)
	}
	revision := strings.TrimSpace(string(revisionBytes))
	if len(revision) != 40 {
		t.Fatalf("checkout revision %q is not a full commit", revision)
	}
	binary := filepath.Join(t.TempDir(), "listener")
	build := exec.Command("go", "build", "-buildvcs=true", "-o", binary, "./cmd/listener")
	build.Dir = filepath.Join(root, "packages", "envoy")
	build.Env = append(os.Environ(), "GOFLAGS=")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build listener from %s: %v\n%s", build.Dir, err, out)
	}
	info, err := buildinfo.ReadFile(binary)
	if err != nil || info.Path != "github.com/sjawhar/envoy/cmd/listener" {
		t.Fatalf("read listener build information from %s: %v", binary, err)
	}
	settings := make(map[string]string, len(info.Settings))
	for _, setting := range info.Settings {
		settings[setting.Key] = setting.Value
	}
	if settings["vcs.revision"] != revision || settings["vcs.modified"] != "false" {
		t.Fatalf("listener build names revision %q and modified %q, want %s and false", settings["vcs.revision"], settings["vcs.modified"], revision)
	}
	return binary, revision
}

// rigRoleStateHome is the state home a claim's panes keep, every generation the same one, as the
// sandbox runtime keeps a role's under its scratch volume.
func rigRoleStateHome(stateDir string, token claim.Token) string {
	return filepath.Join(stateDir, "role-state", string(token))
}

// endRoleProcesses kills every process that generation left under stateHome, each whose
// environment names stateHome as its XDG_STATE_HOME and generation as its LEGION_GENERATION, which
// every process a pane starts inherits, and waits up to 5 s for them to go: what the generation's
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
	// Each variable as /proc/<pid>/environ holds it: NUL-terminated, and the first one or one after
	// a NUL.
	wanted := [][]byte{
		[]byte("XDG_STATE_HOME=" + stateHome + "\x00"),
		[]byte("LEGION_GENERATION=" + strconv.FormatUint(generation, 10) + "\x00"),
	}
	holds := func(env, variable []byte) bool {
		return bytes.HasPrefix(env, variable) || bytes.Contains(env, append([]byte{0}, variable...))
	}
	var killed []int
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid == os.Getpid() {
			continue
		}
		env, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "environ"))
		if err != nil || !holds(env, wanted[0]) || !holds(env, wanted[1]) {
			continue
		}
		if syscall.Kill(pid, syscall.SIGKILL) == nil {
			killed = append(killed, pid)
		}
	}
	testwait.Holds(5*time.Second, 20*time.Millisecond, func() bool {
		return !slices.ContainsFunc(killed, alive)
	})
	slices.Sort(killed)
	return killed
}

// rigSecretFiles are the files the spec's secrets beside its boot token are written to, under
// runtime.SecretsDir, each named as the tmux runtime names it (its secretFiles):
// `<claim>-<lowercased name>`, sorted by name. The launch writes the boot token's itself, as
// `<claim>` (bootTokenFile).
func rigSecretFiles(stateDir string, spec runtime.SpawnSpec) []runtime.SecretFile {
	files := make([]runtime.SecretFile, 0, len(spec.Secrets))
	for _, name := range slices.Sorted(maps.Keys(spec.Secrets)) {
		files = append(files, runtime.SecretFile{
			Variable: name,
			Path:     runtime.SecretFilePath(stateDir, string(spec.Claim)+"-"+strings.ToLower(name)),
			Value:    spec.Secrets[name],
		})
	}
	return files
}

// killGroup SIGKILLs the process group pid leads, as a person ends a process on its node.
func killGroup(pid int) error { return syscall.Kill(-pid, syscall.SIGKILL) }

// ---- the worker-stream relay ---------------------------------------------------------------------

// rigRelay carries every shim's connection to the daemon's worker stream: it accepts on a socket
// of its own, which every shim of the rig dials, reads the shim's hello, dials the daemon's stream
// (whatever address the daemon booted last bound it at) and copies each line both ways, recording
// each frame of either direction. Unarmed, it carries every byte as it was sent; a proof may
// arm it once to drop one claim's next plain agent_end line (dropTurnEnd).
// The relay can hide a bound shim's shutdown without hiding a stale redial's
// shutdown before hello_ack, so the proof can end the lock-out through a cut.
type rigRelay struct {
	address  string
	upstream atomic.Value
	resolve  func(string) (claim.Token, uint64, bool)
	ln       net.Listener

	mu       sync.Mutex
	links    []*relayLink
	stubborn map[string]bool
	held     map[string]bool
	seq      int
	// ends is the one armed drop, nil while none is.
	ends atomic.Pointer[relayEnds]
}

// relayEnds is what the relay did with the plain agent_end lines claim's shims sent the daemon
// once a proof armed the drop: the channel the drop is sent on, nil once the drop is made, and
// when it carried each agent_end line after the drop. drop and carried are held under the
// relay's mu.
type relayEnds struct {
	claim   claim.Token
	drop    chan relayDrop
	carried []time.Time
}

// relayDrop is the agent_end the relay dropped: when, and the connection that sent it.
type relayDrop struct {
	at   time.Time
	conn string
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
	held       bool
	ackAt      time.Time
	closedAt   time.Time
	cut        bool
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

type relayFrame struct {
	at      time.Time
	typ     string
	id      string
	command string
	dropped bool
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
	r := &rigRelay{address: "unix://" + path, ln: ln, stubborn: map[string]bool{}, held: map[string]bool{}}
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

// A held redial never reaches the daemon, so the newer shim can bind first.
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
	held := r.held[token]
	c.rec.held = held
	r.mu.Unlock()
	if held {
		r.finish(c)
		return
	}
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

// copyLines copies one direction line by line, and records each frame it reads.
// Of a shim's lines it drops the one agent_end line a proof armed a drop for (dropsEnd).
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
				frame.dropped = frame.typ == shimwire.TypeShutdown && !c.rec.ackAt.IsZero() && r.stubborn[c.rec.bootToken]
				c.rec.toShim = append(c.rec.toShim, frame)
			} else {
				c.rec.toDaemon = append(c.rec.toDaemon, frame)
			}
			r.mu.Unlock()
			if !frame.dropped && (toShim || !r.dropsEnd(c, line)) {
				if _, werr := to.Write(line); werr != nil {
					return
				}
			}
		}
		if err != nil {
			return
		}
	}
}

// dropTurnEnd arms the relay to drop the next plain agent_end line a shim of token sends the
// daemon, so the daemon never reads that turn's end, and fails t where a drop is already armed.
// The channel receives the drop once it is made; endsCarried is every agent_end line of token's
// the relay carried after it. Only a line whose own type is agent_end is dropped or recorded: an
// agent_end too large for one line crosses as an rpc_chunk sequence, which the relay carries
// whole, and then the channel stays empty.
func (r *rigRelay) dropTurnEnd(t testing.TB, token claim.Token) <-chan relayDrop {
	t.Helper()
	// The caller's copy of the channel: once the record is published, dropsEnd sets its drop to
	// nil under the relay's mu, so the record's field is no longer this function's to read.
	drop := make(chan relayDrop, 1)
	ends := &relayEnds{claim: token, drop: drop}
	if !r.ends.CompareAndSwap(nil, ends) {
		t.Fatalf("the relay already has a drop armed, for %s; it arms one", r.ends.Load().claim)
	}
	return drop
}

// endsCarried is when the relay carried each agent_end line of token's to the daemon after the
// one it dropped (dropTurnEnd), oldest first.
func (r *rigRelay) endsCarried(token claim.Token) []time.Time {
	ends := r.ends.Load()
	if ends == nil || ends.claim != token {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(ends.carried)
}

// dropsEnd reads one line c's shim sent and answers whether the relay drops it: the armed claim's
// first agent_end line since the drop was armed. It records each later agent_end line of that
// claim's, which the relay carries. c's claim is read without the lock: carry sets it before it
// starts either copy.
func (r *rigRelay) dropsEnd(c *relayLink, line []byte) bool {
	ends := r.ends.Load()
	if ends == nil || c.rec.claim != ends.claim {
		return false
	}
	frame := relayFrameOf(line)
	if frame.typ != shimwire.TypeAgentEnd {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if ends.drop == nil {
		ends.carried = append(ends.carried, frame.at)
		return false
	}
	ends.drop <- relayDrop{at: frame.at, conn: c.rec.label()}
	ends.drop = nil
	return true
}

// Read the header without decoding a frame, so malformed lines remain visible.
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

func (r *rigRelay) finish(c *relayLink) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if c.rec.closedAt.IsZero() {
		c.rec.closedAt = time.Now()
	}
	c.end()
}

func (r *rigRelay) makeStubborn(bootToken string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stubborn[bootToken] = true
}

func (r *rigRelay) hold(bootToken string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.held[bootToken] = true
}

func (r *rigRelay) release(bootToken string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.held, bootToken)
}

func (r *rigRelay) cut(bootToken string) (time.Time, int) {
	r.mu.Lock()
	var open []*relayLink
	for _, c := range r.links {
		if c.rec.bootToken == bootToken && c.rec.closedAt.IsZero() {
			c.rec.cut = true
			open = append(open, c)
		}
	}
	r.mu.Unlock()
	at := time.Now()
	for _, c := range open {
		r.finish(c)
	}
	return at, len(open)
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

func (c relayConn) typesToShim() string {
	var types []string
	for _, f := range c.toShim {
		word := f.typ
		if f.dropped {
			word += "(dropped)"
		}
		types = append(types, word)
	}
	if len(types) == 0 {
		return "none"
	}
	return strings.Join(types, ",")
}

// ---- the listener's front ------------------------------------------------------------------------

// rigFront is the address every pane and the daemon reach the listener at: a reverse proxy that
// carries every request to the real listener unchanged, but where a check blocks a session's
// registrations (blockRegistrations): its registration and its role claim
// (`/v1/interests/subscribe`, `/v1/roles/set`, each naming the session in its body) end with the
// connection closed and no answer, as a listener the session cannot reach ends them, while every
// other session and every read go through. A check can instead hold a role claim without closing
// its connection (blockRole), until it releases the request.
type rigFront struct {
	url   string
	proxy *httputil.ReverseProxy

	mu           sync.Mutex
	blocked      map[string]bool
	blockedRoles map[string]chan struct{}
	roleSeen     map[string]bool
	refused      []rigFrontRefusal
	roleReset    *rigRoleReset
}

// rigFrontRefusal is one request the front ended for a blocked session.
type rigFrontRefusal struct {
	at      time.Time
	session string
	path    string
}

// rigRoleReset holds the first selected claim until the test records the worker's identity, then
// resets two attempts of that call. A single reset is not enough: main retries once in the client.
type rigRoleReset struct {
	role         string
	remaining    int
	closed       int
	conditionals []rigFrontRefusal
	first        chan rigFrontRefusal
	release      chan struct{}
	once         sync.Once
}

func (f *rigFront) resetRoleClaim(t *testing.T, role string) *rigRoleReset {
	t.Helper()
	reset := &rigRoleReset{role: role, remaining: 2, first: make(chan rigFrontRefusal, 1), release: make(chan struct{})}
	t.Cleanup(reset.resume)
	f.mu.Lock()
	f.roleReset = reset
	f.mu.Unlock()
	return reset
}

func (r *rigRoleReset) resume() { r.once.Do(func() { close(r.release) }) }

func (f *rigFront) resetCount(r *rigRoleReset) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return r.closed
}

func (f *rigFront) conditionalClaims(r *rigRoleReset) []rigFrontRefusal {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(r.conditionals)
}

// newRigFront serves the front at a loopback address of its own (testport.ListenLoopback,
// docs/testing/the-fixtures-a-test-takes-rather-than-copies.md) until the test ends.
func newRigFront(t *testing.T, listenerURL string) *rigFront {
	t.Helper()
	target, err := url.Parse(listenerURL)
	if err != nil {
		t.Fatalf("parse the listener's address %s: %v", listenerURL, err)
	}
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen for the rig's front to the listener: %v", err)
	}
	f := &rigFront{proxy: httputil.NewSingleHostReverseProxy(target), blocked: map[string]bool{}, blockedRoles: map[string]chan struct{}{}, roleSeen: map[string]bool{}}
	server := httptest.NewUnstartedServer(f)
	// The unstarted server has bound 127.0.0.1 itself, which a stray client of another test can
	// reach; that socket is closed unused, and the front serves on its own address.
	_ = server.Listener.Close()
	server.Listener = listener
	server.Start()
	t.Cleanup(server.Close)
	t.Cleanup(f.unblockAllRoles)
	f.url = server.URL
	return f
}

func (f *rigFront) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.Method == http.MethodPost && (req.URL.Path == "/v1/interests/subscribe" || req.URL.Path == "/v1/roles/set" || req.URL.Path == "/v1/roles/set-if-holder") {
		body, err := io.ReadAll(req.Body)
		req.Body.Close()
		if err != nil {
			http.Error(w, "read the request", http.StatusBadRequest)
			return
		}
		var named struct {
			SessionID string `json:"session_id"`
			Role      string `json:"role"`
		}
		_ = json.Unmarshal(body, &named)
		req.Body = io.NopCloser(bytes.NewReader(body))
		req.ContentLength = int64(len(body))
		f.mu.Lock()
		blocked, roleHold := f.blocked[named.SessionID], f.blockedRoles[named.Role]
		var first *rigRoleReset
		var injected *rigRoleReset
		if reset := f.roleReset; !blocked && reset != nil && (req.URL.Path == "/v1/roles/set" || req.URL.Path == "/v1/roles/set-if-holder") && named.Role == reset.role && reset.remaining > 0 {
			blocked = true
			injected = reset
			if reset.remaining == 2 {
				first = reset
			}
			reset.remaining--
		}
		if reset := f.roleReset; !blocked && reset != nil && req.URL.Path == "/v1/roles/set-if-holder" && named.Role == reset.role {
			reset.conditionals = append(reset.conditionals, rigFrontRefusal{at: time.Now(), session: named.SessionID, path: req.URL.Path})
		}
		if blocked {
			refusal := rigFrontRefusal{at: time.Now(), session: named.SessionID, path: req.URL.Path}
			f.refused = append(f.refused, refusal)
			if first != nil {
				first.first <- refusal
			}
		}
		if roleHold != nil {
			f.roleSeen[named.Role] = true
		}
		f.mu.Unlock()
		if roleHold != nil && !blocked {
			select {
			case <-roleHold:
			case <-req.Context().Done():
				return
			}
		}
		if first != nil {
			select {
			case <-first.release:
			case <-req.Context().Done():
				return
			}
		}
		if blocked {
			// The connection is closed with nothing written on it, as an unreachable listener
			// leaves the request. A writer that cannot be hijacked is aborted instead, which the
			// server ends the same way.
			if hijacker, ok := w.(http.Hijacker); ok {
				if conn, _, err := hijacker.Hijack(); err == nil {
					if injected != nil {
						f.mu.Lock()
						injected.closed++
						f.mu.Unlock()
					}
					_ = conn.Close()
					return
				}
			}
			if injected != nil {
				f.mu.Lock()
				injected.closed++
				f.mu.Unlock()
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

// blockRole holds claims of role until the proof lets them through.
func (f *rigFront) blockRole(role claim.Token) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.blockedRoles[string(role)] = make(chan struct{})
	delete(f.roleSeen, string(role))
}

func (f *rigFront) unblockRole(role claim.Token) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if held := f.blockedRoles[string(role)]; held != nil {
		delete(f.blockedRoles, string(role))
		close(held)
	}
}

func (f *rigFront) unblockAllRoles() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for role, held := range f.blockedRoles {
		delete(f.blockedRoles, role)
		close(held)
	}
}

func (f *rigFront) heldRole(role claim.Token) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.roleSeen[string(role)]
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

// TestRoleClaimSurvivesLostAnswers runs the real daemon, listener, worker shim and Oh My Pi.
// The front resets both transport attempts of the first role-set call: main retries once inside
// that call, so resetting only one connection would not exercise the failure.
//
//nolint:paralleltest // startRig restores the process environment for the live proof.
func TestRoleClaimSurvivesLostAnswers(t *testing.T) {
	r := startRig(t, rigOptions{script: "scripts/e2e/lib/live-rig.sh", model: rigModelStandin, headListener: true})
	key := r.cfg.Project + "-1"
	token := r.token(key, claim.RoleImplementer)
	r.seed(rigSeed{issue: key, phase: phase.Implementing, role: claim.RoleImplementer, task: rigSmokeTask})
	reset := r.front.resetRoleClaim(t, string(token))
	r.boot()

	var first rigFrontRefusal
	select {
	case first = <-reset.first:
	case <-time.After(paneReady):
		t.Fatal("the worker did not send its first role claim")
	}
	if first.session == "" {
		t.Fatal("the first role claim named no session")
	}
	pane := r.rt.current(token)
	if pane == nil || !pane.running() {
		t.Fatal("the worker's first process was not running when its role claim arrived")
	}
	ompPID := rigChildRunning(pane.pid, r.omp)
	if ompPID == 0 {
		t.Fatalf("the worker shim %d had no live Oh My Pi child", pane.pid)
	}
	shimStart, shimRunning, shimErr := startTicks(pane.pid)
	ompStart, ompRunning, ompErr := startTicks(ompPID)
	if shimErr != nil || ompErr != nil || !shimRunning || !ompRunning {
		t.Fatalf("read the worker processes: shim=%d running=%v err=%v, omp=%d running=%v err=%v", pane.pid, shimRunning, shimErr, ompPID, ompRunning, ompErr)
	}
	reset.resume()

	var holder, state string
	var roleErr error
	observed := testwait.Holds(time.Minute, 250*time.Millisecond, func() bool {
		if !pane.running() {
			return true
		}
		holder, state, roleErr = r.roleHolder(token)
		return roleErr == nil && holder == first.session
	})
	if !observed || !pane.running() {
		out, _ := os.ReadFile(pane.log)
		t.Fatalf("the original worker did not keep its process and claim its role: observed=%v running=%v resets=%d holder=%q state=%q err=%v\n%s",
			observed, pane.running(), r.front.resetCount(reset), holder, state, roleErr, out)
	}
	held := r.claim(token)
	if held.Session != first.session {
		t.Fatalf("registered claim session %q differs from role request session %q", held.Session, first.session)
	}
	if _, found, err := r.sessionRow(first.session); err != nil || !found {
		t.Fatalf("session %s was not registered with the listener: found=%v err=%v", first.session, found, err)
	}
	if current := r.rt.current(token); current != pane || current.pid != pane.pid {
		t.Fatalf("the daemon replaced the original worker after the lost answers")
	}
	newShimStart, shimRunning, shimErr := startTicks(pane.pid)
	newOmpStart, ompRunning, ompErr := startTicks(ompPID)
	if shimErr != nil || ompErr != nil || !shimRunning || !ompRunning || newShimStart != shimStart || newOmpStart != ompStart || rigChildRunning(pane.pid, r.omp) != ompPID {
		t.Fatalf("the worker process changed: shim %d running=%v err=%v, omp %d running=%v err=%v", pane.pid, shimRunning, shimErr, ompPID, ompRunning, ompErr)
	}
	refusals := r.front.refusals(first.session)
	if len(refusals) != 2 || refusals[0].path != "/v1/roles/set" || (refusals[1].path != "/v1/roles/set" && refusals[1].path != "/v1/roles/set-if-holder") {
		t.Fatalf("the front reset %v for %s, want the first two role-set attempts", refusals, first.session)
	}
	if got := r.front.resetCount(reset); got != 2 {
		t.Fatalf("the front closed %d role-set connections, want two", got)
	}
	conditionals := r.front.conditionalClaims(reset)
	if len(conditionals) == 0 || conditionals[0].session != first.session {
		t.Fatalf("conditional claims %v did not include the original session %s", conditionals, first.session)
	}
	t.Logf("session %s held %s after two lost answers; shim %d and Oh My Pi %d remained running", first.session, token, pane.pid, ompPID)
}
