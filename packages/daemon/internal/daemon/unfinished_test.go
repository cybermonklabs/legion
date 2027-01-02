package daemon

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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
	d.answers(token, spec.Generation, "ses_"+string(token))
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
		d.answers(token, spec.Generation, "ses_"+string(token))
		wantRelaunchedReady(t, d, token)
	}
}
