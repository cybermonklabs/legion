package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func putUnfinished(t *testing.T, cfg config.Config, issue string, role claim.Role) (claim.Token, string) {
	t.Helper()
	project, _ := claim.ProjectToken(cfg.Project)
	token, _ := claim.NewToken(project, issue, role)
	bootToken := "interrupted-" + randomSuffix(t)
	putClaim(t, cfg, supervise.Claim{
		Token: token, Project: project, Tree: "LEGION-1", Issue: issue, Role: role,
		Generation: 1, State: supervise.StateLaunching, BootTokenHash: supervise.HashBootToken(bootToken),
		LaunchFrom: supervise.LaunchFrom{Origin: "automatic"},
	})
	writePrompt(t, cfg, token)
	return token, bootToken
}

func newTestShim(t *testing.T, conn net.Conn) *shim {
	t.Helper()
	s := &shim{t: t, conn: conn, lines: bufio.NewReader(conn), writer: shimwire.NewWriter(conn), stopping: make(chan struct{})}
	t.Cleanup(s.end)
	return s
}

func registerReady(t *testing.T, d *daemon, spec runtime.SpawnSpec) {
	t.Helper()
	session := "ses_" + string(spec.Claim)
	status, body := d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: spec.BootToken, SessionID: session, OmpSessionFile: "/sessions/" + string(spec.Claim) + ".jsonl",
		AgentID: "agent", PluginContract: api.DaemonAPIVersion(),
	}, false)
	if status != http.StatusOK {
		t.Fatalf("register %s at generation %d = %d; body %s", spec.Claim, spec.Generation, status, body)
	}
	var registered claim.RegisterResponse
	if err := json.Unmarshal(body, &registered); err != nil {
		t.Fatalf("decode the registration: %v", err)
	}
	if status, body := d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: spec.Claim, SessionID: session, Secret: registered.Secret, Generation: spec.Generation,
	}, false); status != http.StatusNoContent {
		t.Fatalf("ready %s at generation %d = %d; body %s", spec.Claim, spec.Generation, status, body)
	}
}

func wantRelaunchedReady(t *testing.T, d *daemon, token claim.Token) {
	t.Helper()
	if c := d.claim(token); !claimHeldIn(c, supervise.StateReady, d.stored(token)) || c.Generation != 2 || c.Budgets.LaunchFailures != 0 {
		t.Fatalf("%s is %s at generation %d with %d launch failures, want ready at generation 2 with none",
			token, c.State, c.Generation, c.Budgets.LaunchFailures)
	}
}

var probeClient = &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: time.Second}

func answersHealthz(base string) bool {
	response, err := probeClient.Get(base + "/healthz")
	if err != nil {
		return false
	}
	response.Body.Close()
	return response.StatusCode == http.StatusOK
}

type clusterRoutedRuntime struct {
	*fake.Runtime
	base     string
	wait     time.Duration
	timedOut atomic.Int32
	started  chan runtime.SpawnSpec
}

func (r *clusterRoutedRuntime) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	deadline := time.Now().Add(r.wait)
	for !answersHealthz(r.base) {
		if time.Now().After(deadline) {
			r.timedOut.Add(1)
			return runtime.Locator{}, fmt.Errorf("launch %s: wait for its role launcher: timed out after %s waiting for role launcher %s",
				spec.Claim, r.wait, spec.Claim)
		}
		select {
		case <-ctx.Done():
			return runtime.Locator{}, fmt.Errorf("launch %s: wait for its role launcher: %w", spec.Claim, ctx.Err())
		case <-time.After(20 * time.Millisecond):
		}
	}
	loc, err := r.Runtime.Spawn(ctx, spec)
	if err == nil {
		r.started <- spec
	}
	return loc, err
}

func TestABootAnswersHealthzBeforeItRelaunchesAnUnfinishedLaunchAndTheRelaunchRegisters(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	token, _ := putUnfinished(t, cfg, "LEGION-3", claim.RolePlanner)
	const launcherWait = 5 * time.Second
	rt := &clusterRoutedRuntime{
		Runtime: fake.NewRuntime(), base: "http://127.0.0.1:" + strconv.Itoa(cfg.Port), wait: launcherWait,
		started: make(chan runtime.SpawnSpec, 4),
	}
	var record built

	d := startDaemonLogging(t, cfg, fakeRuntime(rt, &record), quietLogger())

	if failed := rt.timedOut.Load(); failed != 0 {
		t.Fatalf("the daemon answered /healthz only after %d relaunch attempts timed out waiting for it", failed)
	}
	var spec runtime.SpawnSpec
	select {
	case spec = <-rt.started:
	case <-time.After(testwait.Remaining(t)):
		t.Fatalf("the unfinished launch was never relaunched; the runtime saw %v", rt.Methods())
	}
	if spec.Claim != token || spec.Generation != 2 {
		t.Fatalf("the runtime started %s at generation %d, want %s at generation 2", spec.Claim, spec.Generation, token)
	}
	dialShim(t, record.address, spec.BootToken)
	registerReady(t, d, spec)
	wantRelaunchedReady(t, d, token)
	if spawns := rt.CallsOf("Spawn"); len(spawns) != 1 {
		t.Fatalf("spawns = %d, want the one relaunch", len(spawns))
	}
}

type coldStartRuntime struct {
	*fake.Runtime
	entered chan runtime.SpawnSpec
	warm    chan struct{}
	left    atomic.Int32
}

func (r *coldStartRuntime) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	r.entered <- spec
	select {
	case <-ctx.Done():
		r.left.Add(1)
		return runtime.Locator{}, fmt.Errorf("launch %s: %w", spec.Claim, ctx.Err())
	case <-r.warm:
	}
	return r.Runtime.Spawn(ctx, spec)
}

func TestABootWaitsForNoneOfItsUnfinishedLaunches(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	tokens := []claim.Token{}
	for _, issue := range []string{"LEGION-3", "LEGION-4"} {
		token, _ := putUnfinished(t, cfg, issue, claim.RolePlanner)
		tokens = append(tokens, token)
	}
	rt := &coldStartRuntime{Runtime: fake.NewRuntime(), entered: make(chan runtime.SpawnSpec, 8), warm: make(chan struct{})}
	var warmed sync.Once
	letThrough := func() { warmed.Do(func() { close(rt.warm) }) }
	t.Cleanup(letThrough)
	var record built

	d := startDaemonLogging(t, cfg, fakeRuntime(rt, &record), quietLogger())

	waiting := map[claim.Token]runtime.SpawnSpec{}
	deadline := time.After(testwait.Remaining(t))
	for len(waiting) < len(tokens) {
		select {
		case spec := <-rt.entered:
			waiting[spec.Claim] = spec
		case <-deadline:
			t.Fatalf("%d of %d relaunches wait in the runtime at once, want every one: they are run one after another",
				len(waiting), len(tokens))
		}
	}
	if left := rt.left.Load(); left != 0 {
		t.Fatalf("%d relaunches left the runtime, their launch ended, before every relaunch waited in it: they are run one after another", left)
	}
	first := waiting[tokens[0]]
	dialShim(t, record.address, first.BootToken)

	letThrough()
	for _, token := range tokens {
		spec := waiting[token]
		if spec.Generation != 2 {
			t.Fatalf("%s relaunched at generation %d, want 2", token, spec.Generation)
		}
		testwait.Eventually(t, "the relaunch of "+string(token)+" to record its process", func() bool {
			c := d.claim(token)
			return !claimHeldIn(c, supervise.StateQueued, nil) && c.Locator != nil
		})
		registerReady(t, d, spec)
		wantRelaunchedReady(t, d, token)
	}
}

type stopsEarlierRuntime struct {
	*fake.Runtime
	mu      sync.Mutex
	earlier map[claim.Token]net.Conn
}

func (r *stopsEarlierRuntime) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	r.mu.Lock()
	if conn, ok := r.earlier[spec.Claim]; ok {
		_ = conn.Close()
		delete(r.earlier, spec.Claim)
	}
	r.mu.Unlock()
	return r.Runtime.Spawn(ctx, spec)
}

func dialShimUntilAcked(t *testing.T, address, bootToken string) *shim {
	t.Helper()
	return dialHelloUntilAcked(t, address, shimwire.Hello2{BootToken: bootToken})
}

func dialHelloUntilAcked(t *testing.T, address string, hello shimwire.Hello2) *shim {
	t.Helper()
	acked, err := ackedHello(t, address, hello)
	if err != nil {
		t.Fatalf("no hello with %s was acked: %v", hello.BootToken, err)
	}
	return acked
}

func ackedHello(t *testing.T, address string, hello shimwire.Hello2) (*shim, error) {
	t.Helper()
	network, target := "unix", strings.TrimPrefix(address, "unix://")
	if bound, ok := strings.CutPrefix(address, "tcp://"); ok {
		network, target = "tcp", bound
	}
	var last error
	var acked *shim
	if !testwait.Holds(10*time.Second, 50*time.Millisecond, func() bool {
		conn, err := net.Dial(network, target)
		if err != nil {
			last = err
			return false
		}
		s := newTestShim(t, conn)
		if err := s.writer.WriteFrame(hello); err != nil {
			conn.Close()
			last = err
			return false
		}
		if err := conn.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
			t.Fatalf("set the read deadline: %v", err)
		}
		line, err := s.lines.ReadBytes('\n')
		if err == nil {
			if frame, decodeErr := shimwire.Decode(line); decodeErr == nil && frame.FrameType() == shimwire.TypeHelloAck {
				acked = s
				return true
			}
		}
		conn.Close()
		last = fmt.Errorf("hello refused: %v", err)
		return false
	}) {
		return nil, last
	}
	return acked, nil
}

func TestAPreRestartProcessAdmittedBeforeItsRelaunchNeitherMovesItsClaimNorLocksOutTheNext(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	token, oldBootToken := putUnfinished(t, cfg, "LEGION-3", claim.RolePlanner)
	letRelease := refuseRelease(t, cfg, token)
	rt := &stopsEarlierRuntime{Runtime: fake.NewRuntime(), earlier: map[claim.Token]net.Conn{}}
	var record built
	o := fakeRuntime(rt, &record)
	o.orphanSweep = 20 * time.Millisecond
	clock := relaunchClock()
	o.clock = clock
	d := startDaemon(t, cfg, o)

	old := dialShim(t, record.address, oldBootToken)
	status, body := d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: oldBootToken, SessionID: "old-session", OmpSessionFile: "/sessions/old.jsonl", AgentID: "old-agent", PluginContract: api.DaemonAPIVersion(),
	}, false)
	if status != http.StatusConflict || !strings.Contains(string(body), "the launch records no process") {
		t.Fatalf("the pre-restart process's registration = %d %s, want a named 409", status, body)
	}
	if c := storedClaim(t, cfg, token); c.State != supervise.StateLaunching || c.Locator != nil || c.Generation != 1 {
		t.Fatalf("the admitted pre-restart hello left the claim stored %s at generation %d with locator %+v, want launching at 1 with none",
			c.State, c.Generation, c.Locator)
	}
	rt.mu.Lock()
	rt.earlier[token] = old.conn
	rt.mu.Unlock()

	// The refusal rebuilt the machine over the row, and the rebuild armed its relaunch: only then is
	// the trigger removed, so the release the test lets through is the one the refusal left waiting.
	testwait.Eventually(t, "the machine rebuilt over the refused release to arm its relaunch", func() bool {
		return clock.liveOfKind(supervise.TimerRelaunch) > 0
	})
	letRelease()
	relaunch(t, clock, cfg.ProbeInterval, "the claim to relaunch once the store takes its release", func() bool {
		c := d.claim(token)
		return claimHeldIn(c, supervise.StateLaunching, nil) && c.Locator != nil
	})
	spec := lastLaunch(t, rt.Runtime, token)
	if spec.Generation != 2 {
		t.Fatalf("the relaunch is at generation %d, want 2", spec.Generation)
	}
	dialShimUntilAcked(t, record.address, spec.BootToken)
	registerReady(t, d, spec)
	wantRelaunchedReady(t, d, token)

	stale := dialRaw(t, record.address)
	stale.send(shimwire.Hello2{BootToken: oldBootToken})
	stale.closed()
}

func dialRaw(t *testing.T, address string) *shim {
	t.Helper()
	conn, err := net.Dial("unix", strings.TrimPrefix(address, "unix://"))
	if err != nil {
		t.Fatalf("dial the worker stream %s: %v", address, err)
	}
	return newTestShim(t, conn)
}
