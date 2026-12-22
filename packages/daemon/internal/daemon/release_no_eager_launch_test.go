package daemon

import (
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestAReleaseDoesNotRelaunchAControllerOrWorkerWithoutWork(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	cfg := testConfig(t)
	cfg.PostgresDSN = pool.Config().ConnString()
	cfg.ControllerLaunch = config.ControllerLaunchDaemon
	cfg.WorkerWakesPerMinute = 0
	cfg.WorkerBootTimeout = time.Hour
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	const secret = "release-test-capability"
	const bootToken = "release-test-worker-boot"
	old := api.DaemonAPIVersion() - 1
	controller := claim.ControllerToken(project)
	controllerClaim := liveClaim(1, controller, old)
	controllerClaim.Token, controllerClaim.Project, controllerClaim.Role = controller, project, claim.RoleController
	controllerClaim.State = supervise.StateIdle
	// An independent role-profile migration must not replace the process in a
	// proof about changes to the plugin contract alone.
	controllerClaim.LaunchProfile = runtime.RebuiltRoleProfile
	if _, err := openOutboxStore(t, pool).PutClaim(t.Context(), controllerClaim); err != nil {
		t.Fatalf("seed the adopted controller: %v", err)
	}
	working, registered := supervise.Claim{}, supervise.Claim{}
	waveClaimsFrom(t, cfg, claim.RoleImplementer, 2, 2, func(i int, token claim.Token) supervise.Claim {
		c := liveClaim(i, token, old)
		c.Token = token
		if i == 2 {
			c.BootTokenHash = supervise.HashBootToken(bootToken)
			c.LastTurnStart = time.Now().Add(-time.Minute)
			working = c
		} else {
			c.State = supervise.StateRegistered
			c.CapabilityHash = supervise.HashBootToken(secret)
			registered = c
		}
		return c
	})

	rt, logs := fake.NewRuntime(), &syncBuffer{}
	o := fakeRuntime(rt, &built{})
	o.clock = supervise.RealClock{}
	o.orphanSweep = 50 * time.Millisecond
	o.controllerTicks = make(chan time.Time)
	d := startDaemonLogging(t, cfg, o, jsonLogger(logs))
	assertSameProcess := func(c supervise.Claim, when string) bool {
		t.Helper()
		got := d.claim(c.Token)
		if got.Generation != c.Generation || got.Session != c.Session || got.Locator == nil ||
			got.Locator.Incarnation != c.Locator.Incarnation {
			t.Errorf("release relaunched %s %s: its original process %s at launch %d became %+v", c.Token, when,
				c.Locator.Incarnation, c.Generation, got)
			return false
		}
		return true
	}
	if assertSameProcess(working, "before its first turn ended") {
		turn := dialWaveTurn(t, waveStreamAddress(t, logs), bootToken, working.Token)
		testwait.Eventually(t, "the adopted worker still in its original turn", func() bool {
			c := d.claim(working.Token)
			return c.Generation == working.Generation && c.LastTurnStart != nil &&
				(c.LastTurnEnd == nil || c.LastTurnEnd.Before(*c.LastTurnStart))
		})
		turn.endTurn()
		testwait.Eventually(t, "the adopted worker's turn end or replacement", func() bool {
			c := d.claim(working.Token)
			return c.Generation > working.Generation || (c.LastTurnEnd != nil && c.LastTurnEnd.After(working.LastTurnStart))
		})
	}
	if assertSameProcess(registered, "before its ready") {
		status, body := d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
			ClaimToken: registered.Token, SessionID: registered.Session, Generation: registered.Generation, Secret: secret,
		}, false)
		if status != http.StatusNoContent {
			t.Errorf("the adopted registered worker's ready = %d %s, want 204 without a replacement", status, body)
		}
	}
	sweeps := len(rt.CallsOf("ReconcileOrphans"))
	testwait.Eventually(t, "two orphan sweeps after the release boot and the worker's turn end", func() bool {
		return len(rt.CallsOf("ReconcileOrphans")) >= sweeps+2
	})
	for _, c := range []supervise.Claim{controllerClaim, registered, working} {
		assertSameProcess(c, "without a new task")
		for _, method := range []string{"Spawn", "Resume"} {
			for _, call := range rt.CallsOf(method) {
				if call.Spec.Claim == c.Token {
					t.Errorf("release called %s for %s without a new task", method, c.Token)
				}
			}
		}
	}
}
