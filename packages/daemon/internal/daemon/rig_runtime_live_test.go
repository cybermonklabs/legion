//go:build e2e

// The rig's two options of localRuntime's launch, the end of what a generation left under its
// state home (endRoleProcesses), the rig's worker-stream relay, its front to the listener and its
// front to the daemon's API (RIG.md).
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
// carries each request to it and refuses a blocked session's registrations; and rigDaemonFront,
// where a proof asks for it, is the address every pane reaches the daemon's API at, which keeps
// each claim's registration answer in memory and can leave a claim's activity reports unanswered.
// Each carries what it is given unchanged otherwise. The seams one check alone uses are added by
// that check's piece.
package daemon

import (
	"bufio"
	"bytes"
	"context"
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
	"github.com/sjawhar/legion/daemon/internal/testnats"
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
// each frame the daemon sends the shim and each turn's start and end the shim sends the daemon. It
// changes nothing it carries.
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
// (connsOf, connsOfClaim). fromShim holds the shim's turn frames alone, agent_start and
// agent_end, each read whole however the shim chunked it (shimTurnFrame).
type relayConn struct {
	id         int
	bootToken  string
	claim      claim.Token
	generation uint64
	known      bool
	opened     time.Time
	helloAt    time.Time
	ackAt      time.Time
	toShim     []relayFrame
	fromShim   []relayFrame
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

// relayFrame is one line the relay carried: when it carried it, its type, and for a prompt the
// daemon sent, the logical delivery it carries (shimwire.Prompt.DeliveryID), which a step names a
// send of one task by.
type relayFrame struct {
	at       time.Time
	typ      string
	delivery string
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
		c.end()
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
		c.end()
		return
	}
	daemon, err := net.DialTimeout(network, at, 10*time.Second)
	if err != nil {
		c.end()
		return
	}
	if !c.withDaemon(daemon) {
		_ = daemon.Close()
		c.end()
		return
	}
	if _, err := daemon.Write(hello); err != nil {
		c.end()
		return
	}
	done := make(chan struct{}, 2)
	go func() { r.copyLines(c, bufio.NewReaderSize(daemon, 64*1024), shim, true); done <- struct{}{} }()
	go func() { r.copyLines(c, fromShim, daemon, false); done <- struct{}{} }()
	<-done
	c.end()
	<-done
}

// copyLines copies one direction line by line, and records each frame of the daemon's to the shim
// and each turn frame of the shim's to the daemon. The shim's are read through a reassembly of its
// rpc_chunk sequences, one for the direction, as the daemon's own reader reads them
// (internal/stream's Conn.read): agent_end carries the turn's whole transcript, so it is the frame
// that crosses chunked, and a count of the shim's raw lines would miss a turn's end.
func (r *rigRelay) copyLines(c *relayLink, from *bufio.Reader, to net.Conn, toShim bool) {
	var chunks shimwire.Reassembler
	for {
		line, err := from.ReadBytes('\n')
		if len(line) > 0 {
			if toShim {
				frame := relayFrameOf(line)
				r.mu.Lock()
				if frame.typ == shimwire.TypeHelloAck && c.rec.ackAt.IsZero() {
					c.rec.ackAt = frame.at
				}
				c.rec.toShim = append(c.rec.toShim, frame)
				r.mu.Unlock()
			} else if turn, ok := shimTurnFrame(&chunks, line); ok {
				r.mu.Lock()
				c.rec.fromShim = append(c.rec.fromShim, turn)
				r.mu.Unlock()
			}
			if _, werr := to.Write(line); werr != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

// relayFrameOf is the record of one line: its type and, for a prompt, its delivery, read without
// the frame's own rules, so a line no frame decodes is still recorded.
func relayFrameOf(line []byte) relayFrame {
	var head struct {
		Type       string `json:"type"`
		DeliveryID string `json:"deliveryId"`
	}
	_ = json.Unmarshal(line, &head)
	return relayFrame{at: time.Now(), typ: head.Type, delivery: head.DeliveryID}
}

// shimTurnFrame is the record of line where it is, or where it completes an rpc_chunk sequence
// that is, a turn's start or end the shim sent (shimwire.TypeAgentStart, shimwire.TypeAgentEnd),
// and false for every other line. A sequence the reassembly drops records nothing.
func shimTurnFrame(chunks *shimwire.Reassembler, line []byte) (relayFrame, bool) {
	frame := relayFrameOf(line)
	if frame.typ == shimwire.TypeRPCChunk {
		decoded, err := shimwire.Decode(line)
		if err != nil {
			return relayFrame{}, false
		}
		chunk, ok := decoded.(shimwire.RPCChunk)
		if !ok {
			return relayFrame{}, false
		}
		whole, err := chunks.Push(chunk)
		if err != nil || whole == nil {
			return relayFrame{}, false
		}
		frame = relayFrameOf(whole)
	} else {
		_ = chunks.Interrupt()
	}
	if frame.typ != shimwire.TypeAgentStart && frame.typ != shimwire.TypeAgentEnd {
		return relayFrame{}, false
	}
	return frame, true
}

// connsOf is a copy of the record of every connection bootToken's shims made, oldest first.
func (r *rigRelay) connsOf(bootToken string) []relayConn {
	return r.connsWhere(func(c relayConn) bool { return c.bootToken == bootToken })
}

// connsOfClaim is a copy of the record of every connection the launches of token made, whichever
// generation, oldest first.
func (r *rigRelay) connsOfClaim(token claim.Token) []relayConn {
	return r.connsWhere(func(c relayConn) bool { return c.known && c.claim == token })
}

// connsWhere is a copy of the record of every connection keep takes, oldest first.
func (r *rigRelay) connsWhere(keep func(relayConn) bool) []relayConn {
	r.mu.Lock()
	defer r.mu.Unlock()
	var conns []relayConn
	for _, c := range r.links {
		if keep(c.rec) {
			copied := c.rec
			copied.toShim = slices.Clone(c.rec.toShim)
			copied.fromShim = slices.Clone(c.rec.fromShim)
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

	mu        sync.Mutex
	blocked   map[string]bool
	refused   []rigFrontRefusal
	roleReset *rigRoleReset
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

// newRigFront serves the front at a loopback address of its own (testnats.ListenLoopback,
// docs/testing.md) until the test ends.
func newRigFront(t *testing.T, listenerURL string) *rigFront {
	t.Helper()
	target, err := url.Parse(listenerURL)
	if err != nil {
		t.Fatalf("parse the listener's address %s: %v", listenerURL, err)
	}
	f := &rigFront{proxy: httputil.NewSingleHostReverseProxy(target), blocked: map[string]bool{}}
	f.url = serveLoopback(t, f, "the listener")
	return f
}

func (f *rigFront) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.Method == http.MethodPost && (req.URL.Path == "/v1/interests/subscribe" || req.URL.Path == "/v1/roles/set" || req.URL.Path == "/v1/roles/set-if-holder") {
		body, ok := peekBody(w, req)
		if !ok {
			return
		}
		var named struct {
			SessionID string `json:"session_id"`
			Role      string `json:"role"`
		}
		_ = json.Unmarshal(body, &named)
		f.mu.Lock()
		blocked := f.blocked[named.SessionID]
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
		f.mu.Unlock()
		if first != nil {
			select {
			case <-first.release:
			case <-req.Context().Done():
				return
			}
		}
		if blocked {
			if injected != nil {
				f.mu.Lock()
				injected.closed++
				f.mu.Unlock()
			}
			endUnanswered(w)
			return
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

// endUnanswered ends a request with the connection closed and nothing written on it, as a server
// the caller cannot reach leaves it. A writer that cannot be hijacked is aborted instead, which
// the server ends the same way.
func endUnanswered(w http.ResponseWriter) {
	if hijacker, ok := w.(http.Hijacker); ok {
		if conn, _, err := hijacker.Hijack(); err == nil {
			_ = conn.Close()
			return
		}
	}
	panic(http.ErrAbortHandler)
}

// serveLoopback serves h at a loopback address of its own (testnats.ListenLoopback,
// docs/testing.md) until the test ends, and answers its URL; what names what the front carries
// requests to, for a failure to listen.
func serveLoopback(t *testing.T, h http.Handler, what string) string {
	t.Helper()
	listener, err := testnats.ListenLoopback()
	if err != nil {
		t.Fatalf("listen for the rig's front to %s: %v", what, err)
	}
	server := httptest.NewUnstartedServer(h)
	// The unstarted server has bound 127.0.0.1 itself, which a stray client of another test can
	// reach; that socket is closed unused, and the front serves on its own address.
	_ = server.Listener.Close()
	server.Listener = listener
	server.Start()
	t.Cleanup(server.Close)
	return server.URL
}

// peekBody reads req's body whole and puts the bytes back as its body, so the proxy still sends
// it on. A body that cannot be read is answered 400, and peekBody answers false.
func peekBody(w http.ResponseWriter, req *http.Request) ([]byte, bool) {
	body, err := io.ReadAll(req.Body)
	req.Body.Close()
	if err != nil {
		http.Error(w, "read the request", http.StatusBadRequest)
		return nil, false
	}
	req.Body = io.NopCloser(bytes.NewReader(body))
	req.ContentLength = int64(len(body))
	return body, true
}

// ---- the daemon's front --------------------------------------------------------------------------

// rigDaemonFront is the address every pane reaches the daemon's API at where a proof asks for it
// (rigOptions.daemonFront): a reverse proxy that carries each request to the daemon and each answer
// back unchanged, and keeps, in this process's memory alone, each claim's newest registration
// answer with the session that registration named (registration), which is what a step needs to
// post as that claim's session. Nothing of a registration is printed or written anywhere:
// rigRegistration prints as its claim and generation alone. It records each claim route a pane
// posts (posts): the route and the claim it names, never the secret or the session the request
// carries. And it can leave one claim's activity reports unanswered (blockActivity), as a daemon
// its session cannot reach leaves them, so a turn ends with its report owed.
type rigDaemonFront struct {
	url   string
	proxy *httputil.ReverseProxy

	mu         sync.Mutex
	registered map[claim.Token]rigRegistration
	blocked    map[claim.Token]bool
	recorded   []rigFrontPost
}

// rigRegistration is the registration answer the daemon gave a claim's session: the claim, the
// session the request named, the generation and the secret the session's later calls carry.
type rigRegistration struct {
	token      claim.Token
	session    string
	generation uint64
	secret     string
}

// String names the registration by its claim and generation alone, so no format verb a failure
// line uses prints its secret or its session.
func (g rigRegistration) String() string {
	return fmt.Sprintf("the registration of %s at generation %d", g.token, g.generation)
}

// GoString is String, for %#v.
func (g rigRegistration) GoString() string { return g.String() }

// rigFrontPost is one claim route a pane posted through the daemon's front: when it reached the
// front, the route, the claim it named (none for a registration, which names a boot token), and
// whether the front left it unanswered (blockActivity).
type rigFrontPost struct {
	at      time.Time
	path    string
	claim   claim.Token
	refused bool
}

// rigRegisteringSession is the context key under which a registration's request carries the
// session it names to the answer's read (keepRegistration).
type rigRegisteringSession struct{}

// rigActivityRoute and rigRegisterRoute are the claim routes the front reads: a session's activity
// report and its registration (packages/daemon/internal/api).
const (
	rigActivityRoute = "/legion/v1/claims/activity"
	rigRegisterRoute = "/legion/v1/claims/register"
)

// newRigDaemonFront serves the front to the daemon at daemonURL, at a loopback address of its own
// (testnats.ListenLoopback, docs/testing.md), until the test ends. A daemon the rig restarts serves
// on the same port, so the front carries on to it.
func newRigDaemonFront(t *testing.T, daemonURL string) *rigDaemonFront {
	t.Helper()
	target, err := url.Parse(daemonURL)
	if err != nil {
		t.Fatalf("parse the daemon's address %s: %v", daemonURL, err)
	}
	f := &rigDaemonFront{proxy: httputil.NewSingleHostReverseProxy(target),
		registered: map[claim.Token]rigRegistration{}, blocked: map[claim.Token]bool{}}
	f.proxy.ModifyResponse = f.keepRegistration
	f.url = serveLoopback(t, f, "the daemon")
	return f
}

func (f *rigDaemonFront) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost || !strings.HasPrefix(req.URL.Path, "/legion/v1/claims/") {
		f.proxy.ServeHTTP(w, req)
		return
	}
	body, ok := peekBody(w, req)
	if !ok {
		return
	}
	// The request's secret is never decoded here: only the fields the record keeps.
	var named struct {
		ClaimToken claim.Token `json:"claimToken"`
		SessionID  string      `json:"sessionId"`
	}
	_ = json.Unmarshal(body, &named)
	post := rigFrontPost{at: time.Now(), path: req.URL.Path, claim: named.ClaimToken}
	if req.URL.Path == rigRegisterRoute {
		req = req.WithContext(context.WithValue(req.Context(), rigRegisteringSession{}, named.SessionID))
	}
	f.mu.Lock()
	post.refused = req.URL.Path == rigActivityRoute && f.blocked[named.ClaimToken]
	f.recorded = append(f.recorded, post)
	f.mu.Unlock()
	if post.refused {
		endUnanswered(w)
		return
	}
	f.proxy.ServeHTTP(w, req)
}

// keepRegistration is the proxy's read of each answer: a registration the daemon answered 200 is
// kept as its claim's newest (registration), with the session its request named. The answer's body
// is read whole and given back unchanged.
func (f *rigDaemonFront) keepRegistration(response *http.Response) error {
	session, registering := response.Request.Context().Value(rigRegisteringSession{}).(string)
	if !registering || response.StatusCode != http.StatusOK {
		return nil
	}
	body, err := io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil {
		return err
	}
	response.Body = io.NopCloser(bytes.NewReader(body))
	var answer claim.RegisterResponse
	if json.Unmarshal(body, &answer) != nil || answer.ClaimToken == "" || answer.Secret == "" {
		return nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.registered[answer.ClaimToken] = rigRegistration{token: answer.ClaimToken, session: session,
		generation: answer.Generation, secret: answer.Secret}
	return nil
}

// registration is token's newest registration answer, and false while its session has registered
// through the front with none.
func (f *rigDaemonFront) registration(token claim.Token) (rigRegistration, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	registered, ok := f.registered[token]
	return registered, ok
}

// blockActivity leaves every activity report of token unanswered until unblockActivity.
func (f *rigDaemonFront) blockActivity(token claim.Token) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.blocked[token] = true
}

// unblockActivity lets token's activity reports through again.
func (f *rigDaemonFront) unblockActivity(token claim.Token) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.blocked, token)
}

// posts is every claim route a pane posted through the front, oldest first.
func (f *rigDaemonFront) posts() []rigFrontPost {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.recorded)
}

// TestRoleClaimSurvivesLostAnswers runs the real daemon, listener, worker shim and Oh My Pi.
// The front resets both transport attempts of the first role-set call: main retries once inside
// that call, so resetting only one connection would not exercise the failure.
func TestRoleClaimSurvivesLostAnswers(t *testing.T) {
	// Not parallel: startRig restores the process environment for the live proof.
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
