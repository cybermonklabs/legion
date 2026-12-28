package daemon

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A daemon restarted under a moved address keeps a role's running turn, and the route its end is
// reported by, until that turn ends (dispatch://INFRA-3570/spec#b-w-in-flight; the E3 lead's
// ruling of 2026-12-27 23:12Z). Each test runs the product's worker shim and launcher against a
// daemon restarted with one address moved. A TCP forwarder stands in for the Service that keeps an
// old address reachable: the daemon itself never listens on an old port.
//
// The arms, for each of the four addresses:
//   - reachable: the old address still reaches the restarted daemon (or its service). The daemon
//     holds the role in its turn, the turn's end arrives, and the process is replaced once, after it.
//   - disconnected: nothing answers at the old address. The pod and the claim stay as they are in
//     their turn through the observation window: no suspension, no replacement.
//   - idle: no turn runs, and the process is replaced at once.
//
// One more test: the generation exits while it is held, and the hold settles as gone.

type movedAddressKind struct {
	name     string
	variable string
	podLevel bool
}

var (
	movedWorkerStream = movedAddressKind{name: "worker stream", variable: "--connect", podLevel: true}
	movedDaemonURL    = movedAddressKind{name: "daemon URL", variable: "LEGION_DAEMON_URL"}
	movedEnvoyURL     = movedAddressKind{name: "Envoy URL", variable: "ENVOY_URL"}
	movedNATSURL      = movedAddressKind{name: "NATS URL", variable: "ENVOY_NATS_URL"}
)

const (
	movedHoldLine    = "supervise: the process holds an address or role profile a process launched now is not handed; its relaunch waits for the agent's turn to end"
	movedRepointLine = "supervise: the process is alive at a stale address; replacing it with one at the current address"
	movedDiedLine    = "supervise: process died"
	movedTurnEnded   = "supervise: a turn ended"
	movedProbe       = time.Second
	movedWindow      = 5 * movedProbe
)

func TestAMovedWorkerStreamHoldsTheTurnUntilItsEndArrivesOverTheOldRoute(t *testing.T) {
	t.Parallel()
	movedAddressReachable(t, movedWorkerStream)
}

func TestAMovedWorkerStreamWithNoRouteBackKeepsThePodAndClaimInTheirTurn(t *testing.T) {
	t.Parallel()
	movedAddressDisconnected(t, movedWorkerStream)
}

func TestAMovedWorkerStreamOfAnIdleRoleIsReplacedAtOnce(t *testing.T) {
	t.Parallel()
	movedAddressIdle(t, movedWorkerStream)
}

func TestAMovedDaemonURLHoldsTheTurnUntilItsEndArrivesOverTheOldRoute(t *testing.T) {
	t.Parallel()
	movedAddressReachable(t, movedDaemonURL)
}

func TestAMovedDaemonURLWithNoRouteBackKeepsThePodAndClaimInTheirTurn(t *testing.T) {
	t.Parallel()
	movedAddressDisconnected(t, movedDaemonURL)
}

func TestAMovedDaemonURLOfAnIdleRoleIsReplacedAtOnce(t *testing.T) {
	t.Parallel()
	movedAddressIdle(t, movedDaemonURL)
}

func TestAMovedEnvoyURLHoldsTheTurnUntilItsEndArrivesOverTheOldRoute(t *testing.T) {
	t.Parallel()
	movedAddressReachable(t, movedEnvoyURL)
}

func TestAMovedEnvoyURLWithNoRouteBackKeepsThePodAndClaimInTheirTurn(t *testing.T) {
	t.Parallel()
	movedAddressDisconnected(t, movedEnvoyURL)
}

func TestAMovedEnvoyURLOfAnIdleRoleIsReplacedAtOnce(t *testing.T) {
	t.Parallel()
	movedAddressIdle(t, movedEnvoyURL)
}

func TestAMovedNATSURLHoldsTheTurnUntilItsEndArrivesOverTheOldRoute(t *testing.T) {
	t.Parallel()
	movedAddressReachable(t, movedNATSURL)
}

func TestAMovedNATSURLWithNoRouteBackKeepsThePodAndClaimInTheirTurn(t *testing.T) {
	t.Parallel()
	movedAddressDisconnected(t, movedNATSURL)
}

func TestAMovedNATSURLOfAnIdleRoleIsReplacedAtOnce(t *testing.T) {
	t.Parallel()
	movedAddressIdle(t, movedNATSURL)
}

func TestAGenerationThatExitsWhileItsMovedStreamWaitsForItsTurnIsGone(t *testing.T) {
	t.Parallel()
	m := newMovedAddressRig(t, movedWorkerStream, idleRigPlan{StayInTurn: true})
	generation := m.awaitTurn()
	m.move(true)
	m.awaitHold()
	m.awaitRedialled()
	m.agents.setPlan(m.issue.key, string(m.issue.role), idleRigPlan{StayInTurn: true, ExitNow: true})
	var died map[string]any
	idleRigEventually(t, "the held "+m.issue.key+" read gone once its generation exited", func() bool {
		for _, entry := range m.entriesSinceMove() {
			if entry["msg"] == movedDiedLine {
				died = entry
				return true
			}
		}
		return false
	})
	if observed, detail, want := fmt.Sprint(died["observed"]), fmt.Sprint(died["detail"]), fmt.Sprintf("reports generation %d exited", generation); observed != "gone" || !strings.Contains(detail, want) {
		t.Fatalf("the held role's end was read %s (%s), want gone naming %q", observed, detail, want)
	}
	if replaced := m.sinceMove(movedRepointLine); replaced != 0 {
		t.Fatalf("the held role was replaced as at a stale address %d times, want its exit to settle the hold as gone", replaced)
	}
}

type movedAddressRig struct {
	*idleWakeRig
	kind  movedAddressKind
	issue idleRigIssue

	// old fronts the moved address from the first boot (the environment's addresses) or from the
	// restart (the stream, whose port the first daemon listened on); direct is what the restarted
	// daemon is configured with.
	old    *movedRoute
	direct string
	mark   int
}

func newMovedAddressRig(t *testing.T, kind movedAddressKind, plan idleRigPlan) *movedAddressRig {
	t.Helper()
	m := &movedAddressRig{kind: kind}
	m.idleWakeRig = newIdleRigWith(t, idleRigOptions{
		realShim: true, seededLaunchersOnly: true,
		configure: func(cfg *config.Config) {
			cfg.ProbeInterval = movedProbe
			m.frontTheOldAddress(t, cfg)
		},
	}, idleRigSeed{name: "moved", roles: []claim.Role{claim.RoleImplementer}, plan: &plan})
	m.issue = m.idleWakeRig.issue("moved")
	m.launch(m.issue)
	return m
}

func (m *movedAddressRig) frontTheOldAddress(t *testing.T, cfg *config.Config) {
	t.Helper()
	switch m.kind {
	case movedDaemonURL:
		m.direct = cfg.DaemonURL
		m.old = listenRoute(t, "127.0.0.1:"+strconv.Itoa(cfg.Port))
		cfg.DaemonURL = "http://" + m.old.address()
	case movedEnvoyURL:
		m.direct = cfg.EnvoyURL
		m.old = listenRoute(t, hostOf(t, cfg.EnvoyURL))
		cfg.EnvoyURL = "http://" + m.old.address()
	case movedNATSURL:
		if len(cfg.NatsURLs) != 1 {
			t.Fatalf("the rig's daemon is configured with the NATS URLs %v, want one", cfg.NatsURLs)
		}
		m.direct = cfg.NatsURLs[0]
		parsed, err := url.Parse(m.direct)
		if err != nil {
			t.Fatalf("parse the rig's NATS URL: %v", err)
		}
		m.old = listenRoute(t, parsed.Host)
		parsed.Host = m.old.address()
		cfg.NatsURLs = []string{parsed.String()}
	}
}

func hostOf(t *testing.T, raw string) string {
	t.Helper()
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" {
		t.Fatalf("the URL %q names no host: %v", raw, err)
	}
	return parsed.Host
}

// move restarts the daemon with the address moved. With reachable, the old address still reaches
// what the new one does; without, nothing answers there.
func (m *movedAddressRig) move(reachable bool) {
	t := m.t
	t.Helper()
	m.stopDaemon()
	switch m.kind {
	case movedWorkerStream:
		old := m.streamSocket
		socket, port := heldSocket(t)
		m.streamSocket, m.cfg.WorkerStreamPort = socket, port
		if reachable {
			listener, err := net.FileListener(old)
			if err != nil {
				t.Fatalf("take the first daemon's stream port for its stand-in Service: %v", err)
			}
			m.old = forwardRoute(t, listener, "127.0.0.1:"+strconv.Itoa(port))
		}
		_ = old.Close()
	case movedDaemonURL:
		m.cfg.DaemonURL = m.direct
	case movedEnvoyURL:
		m.cfg.EnvoyURL = m.direct
	case movedNATSURL:
		m.cfg.NatsURLs = []string{m.direct}
	}
	if !reachable && m.old != nil {
		m.old.close()
	}
	m.mark = len(m.logs.String())
	m.boot()
}

func (m *movedAddressRig) token() string { return string(m.idleWakeRig.token(m.issue)) }

func (m *movedAddressRig) claim() supervise.Claim {
	return checkerWaitClaim(m.t, m.idleWakeRig, m.issue)
}

func (m *movedAddressRig) entriesSinceMove() []map[string]any {
	var entries []map[string]any
	for _, line := range strings.Split(m.logs.String()[m.mark:], "\n") {
		var entry map[string]any
		if json.Unmarshal([]byte(line), &entry) != nil || fmt.Sprint(entry["claim"]) != m.token() {
			continue
		}
		entries = append(entries, entry)
	}
	return entries
}

func (m *movedAddressRig) sinceMove(msg string) int {
	count := 0
	for _, entry := range m.entriesSinceMove() {
		if entry["msg"] == msg {
			count++
		}
	}
	return count
}

func (m *movedAddressRig) awaitTurn() uint64 {
	m.t.Helper()
	return m.awaitHeld("in its turn", func(c supervise.Claim) bool { return c.State == supervise.StateWorking })
}

// awaitHeld waits for the role's stored claim to hold a state and returns the generation the same
// row records, once that generation is the one the process itself registered last
// (LEGION_GENERATION): the generation that holds the state, not one a launch only wrote. A timeout
// names the stored and the registered generation.
func (m *movedAddressRig) awaitHeld(what string, holds func(supervise.Claim) bool) uint64 {
	t := m.t
	t.Helper()
	var last supervise.Claim
	var registered, want uint64
	var seen bool
	if testwait.Holds(testwait.Remaining(t), idleRigPoll, func() bool {
		last = m.claim()
		registrations := m.agents.role(m.issue.key, string(m.issue.role)).Registrations
		if seen = len(registrations) > 0; seen {
			registered = registrations[len(registrations)-1].Generation
		}
		want = registered
		return holds(last) && seen && last.Generation == want
	}) {
		return last.Generation
	}
	t.Fatalf("timed out waiting for the %s of %s %s: the stored claim reads generation %d in state %v, the process registered generation %d (any registration: %t); want the stored generation to be %d",
		m.issue.role, m.issue.key, what, last.Generation, last.State, registered, seen, want)
	return 0
}

// awaitHold waits for the restarted daemon's decision on the moved address: the hold for the turn,
// or a replacement, which fails the test.
func (m *movedAddressRig) awaitHold() {
	t := m.t
	t.Helper()
	idleRigEventually(t, "the restarted daemon deciding the moved "+m.kind.name+" of "+m.issue.key+" in its turn", func() bool {
		return m.sinceMove(movedHoldLine)+m.sinceMove(movedRepointLine) > 0
	})
	for _, entry := range m.entriesSinceMove() {
		if entry["msg"] == movedRepointLine {
			t.Fatalf("the restarted daemon replaced the process of %s in its turn for its moved %s (%s), want it held until the turn ends",
				m.issue.key, m.kind.name, entry["detail"])
		}
	}
	for _, entry := range m.entriesSinceMove() {
		if entry["msg"] == movedHoldLine && !strings.Contains(fmt.Sprint(entry["detail"]), m.kind.variable+" ") {
			t.Fatalf("the hold of %s names %s, want its moved %s (%s)", m.issue.key, entry["detail"], m.kind.name, m.kind.variable)
		}
	}
}

// awaitRedialled waits for two connections through the stand-in Service on the first daemon's
// port, the launcher's and the worker shim's redials of the moved stream. The count alone cannot
// tell the clients apart: the turn's end and the reported exit the tests wait for next show each
// client reached the restarted daemon.
func (m *movedAddressRig) awaitRedialled() {
	if m.kind != movedWorkerStream {
		return
	}
	idleRigEventually(m.t, "two connections of "+m.issue.key+" carried from the first daemon's stream port", func() bool {
		return m.old.carried.Load() >= 2
	})
}

// wantKept checks the pod and the claim stay as they were in the turn through the observation
// window: the same pod, unsuspended, the same generation, the claim working, nothing replaced.
func (m *movedAddressRig) wantKept(pod string, generation uint64) {
	t := m.t
	t.Helper()
	var broke string
	if testwait.Holds(movedWindow, idleRigPoll, func() bool {
		c := m.claim()
		switch {
		case m.podUID(m.issue) != pod:
			broke = "its pod " + pod + " was replaced by " + m.podUID(m.issue)
		case m.kube.mode(m.issue.pod) != "Running":
			broke = "its Sandbox reads " + m.kube.mode(m.issue.pod)
		case c.Generation != generation:
			broke = fmt.Sprintf("its claim moved to generation %d", c.Generation)
		case c.State != supervise.StateWorking:
			broke = "its claim left its turn for " + string(c.State)
		case m.sinceMove(movedRepointLine)+m.sinceMove(movedDiedLine) > 0:
			broke = "its process was replaced or read gone"
		default:
			return false
		}
		return true
	}) {
		t.Fatalf("the held %s of %s did not survive the %s observation window: %s", m.issue.role, m.issue.key, movedWindow, broke)
	}
}

// awaitReplacedOnce waits for the one replacement the moved address asks for, and its start: the
// decision names the moved address, the claim runs a later generation that registered again, a
// moved stream replaces the pod, and an address of the environment starts that generation in the
// pod it ran in. It then checks no second replacement follows through the window.
func (m *movedAddressRig) awaitReplacedOnce(pod string, generation uint64, registered int) {
	t := m.t
	t.Helper()
	starts := m.pods.starts(m.issue.pod)
	var replaced uint64
	idleRigEventually(t, "the process of "+m.issue.key+" replaced at the current "+m.kind.name+" and registered again", func() bool {
		c := m.claim()
		replacedPod := m.podUID(m.issue) != pod && m.podUID(m.issue) != ""
		later := m.registeredAfter(generation)
		replaced = c.Generation
		return m.sinceMove(movedRepointLine) > 0 && replacedPod == m.kind.podLevel &&
			len(later) > 0 && later[len(later)-1] == c.Generation &&
			m.agents.role(m.issue.key, string(m.issue.role)).Registered > registered &&
			(c.State == supervise.StateReady || c.State == supervise.StateWorking || c.State == supervise.StateIdle)
	})
	for _, entry := range m.entriesSinceMove() {
		if entry["msg"] == movedRepointLine && !strings.Contains(fmt.Sprint(entry["detail"]), m.kind.variable+" ") {
			t.Fatalf("the replacement of %s names %s, want its moved %s (%s)", m.issue.key, entry["detail"], m.kind.name, m.kind.variable)
		}
	}
	if !m.kind.podLevel && m.pods.starts(m.issue.pod) != starts {
		t.Fatalf("the moved %s of %s started its pod %d times, want its next generation in the pod it ran in", m.kind.name, m.issue.key, m.pods.starts(m.issue.pod)-starts)
	}
	after := m.podUID(m.issue)
	if testwait.Holds(movedWindow, idleRigPoll, func() bool {
		return m.sinceMove(movedRepointLine) != 1 || m.podUID(m.issue) != after || len(m.registeredAfter(generation)) != 1 ||
			m.claim().Generation != replaced
	}) {
		t.Fatalf("the moved %s of %s was replaced more than once: %d replacement lines, pod %s then %s, generations registered after %d: %v, the claim on generation %d then %d",
			m.kind.name, m.issue.key, m.sinceMove(movedRepointLine), after, m.podUID(m.issue), generation, m.registeredAfter(generation), replaced, m.claim().Generation)
	}
}

// registeredAfter lists, in order, the distinct generations of the role that began to register
// after the given one: one replacement starts exactly one.
func (m *movedAddressRig) registeredAfter(generation uint64) []uint64 {
	var later []uint64
	for _, r := range m.agents.role(m.issue.key, string(m.issue.role)).Registrations {
		if r.Generation > generation && !slices.Contains(later, r.Generation) {
			later = append(later, r.Generation)
		}
	}
	return later
}

// readTurnEnd reports whether a log entry is the held generation's turn end the daemon read from
// the process over the route it holds: the stream's end of the turn, or the process's own answer
// to the state the daemon asks it after reconnecting (askTurnOver), both carried by that route. It
// is not a turn outcome the agent posted (sequence), nor an end the daemon wrote for a turn whose
// end it never read (endRead=false).
func readTurnEnd(entry map[string]any, generation uint64) bool {
	_, outcome := entry["sequence"]
	_, unread := entry["endRead"]
	held, _ := entry["generation"].(float64)
	return entry["msg"] == movedTurnEnded && !outcome && !unread && uint64(held) == generation
}

func movedAddressReachable(t *testing.T, kind movedAddressKind) {
	m := newMovedAddressRig(t, kind, idleRigPlan{StayInTurn: true})
	generation := m.awaitTurn()
	pod := m.podUID(m.issue)
	m.move(true)
	m.awaitHold()
	m.awaitRedialled()
	m.wantKept(pod, generation)
	registered := m.agents.role(m.issue.key, string(m.issue.role)).Registered
	m.agents.setPlan(m.issue.key, string(m.issue.role), idleRigPlan{TakeTurn: true})
	m.awaitReplacedOnce(pod, generation, registered)
	ended, replaced := -1, -1
	for i, entry := range m.entriesSinceMove() {
		switch {
		case ended < 0 && readTurnEnd(entry, generation):
			ended = i
		case replaced < 0 && entry["msg"] == movedRepointLine:
			replaced = i
		}
	}
	if ended < 0 || replaced < ended {
		t.Fatalf("the restarted daemon read generation %d's turn end at line %d and replaced the process at line %d of its log for %s, want the end read first, over the old route",
			generation, ended, replaced, m.issue.key)
	}
}

func movedAddressDisconnected(t *testing.T, kind movedAddressKind) {
	m := newMovedAddressRig(t, kind, idleRigPlan{StayInTurn: true})
	generation := m.awaitTurn()
	pod := m.podUID(m.issue)
	m.move(false)
	m.awaitHold()
	m.wantKept(pod, generation)
}

func movedAddressIdle(t *testing.T, kind movedAddressKind) {
	m := newMovedAddressRig(t, kind, idleRigPlan{TakeTurn: true})
	generation := m.awaitHeld("idle after its first turn", func(c supervise.Claim) bool { return c.State == supervise.StateIdle })
	pod := m.podUID(m.issue)
	registered := m.agents.role(m.issue.key, string(m.issue.role)).Registered
	m.move(false)
	m.awaitReplacedOnce(pod, generation, registered)
	if held := m.sinceMove(movedHoldLine); held != 0 {
		t.Fatalf("the idle %s of %s was held %d times for a turn it was not in, want it replaced at once", m.issue.role, m.issue.key, held)
	}
}

// movedRoute is the test's stand-in for the Service that keeps an old address reachable: it
// forwards each connection made to its listener to the target, and close cuts every connection it
// carries, so nothing answers at the old address any more.
type movedRoute struct {
	listener net.Listener
	target   string
	carried  atomic.Int64

	mu     sync.Mutex
	conns  []net.Conn
	closed bool
}

func listenRoute(t *testing.T, target string) *movedRoute {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for the stand-in Service: %v", err)
	}
	return forwardRoute(t, listener, target)
}

func forwardRoute(t *testing.T, listener net.Listener, target string) *movedRoute {
	t.Helper()
	r := &movedRoute{listener: listener, target: target}
	go r.serve()
	t.Cleanup(r.close)
	return r
}

func (r *movedRoute) address() string { return r.listener.Addr().String() }

func (r *movedRoute) serve() {
	for {
		conn, err := r.listener.Accept()
		if err != nil {
			return
		}
		upstream, err := net.Dial("tcp", r.target)
		if err != nil {
			_ = conn.Close()
			continue
		}
		if !r.carry(conn, upstream) {
			return
		}
		r.carried.Add(1)
		go movedPipe(upstream, conn)
		go movedPipe(conn, upstream)
	}
}

func (r *movedRoute) carry(conns ...net.Conn) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		for _, conn := range conns {
			_ = conn.Close()
		}
		return false
	}
	r.conns = append(r.conns, conns...)
	return true
}

func movedPipe(to, from net.Conn) {
	_, _ = io.Copy(to, from)
	_ = to.Close()
	_ = from.Close()
}

func (r *movedRoute) close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return
	}
	r.closed = true
	_ = r.listener.Close()
	for _, conn := range r.conns {
		_ = conn.Close()
	}
}
