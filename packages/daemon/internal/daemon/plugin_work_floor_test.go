package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestMarkedWorkUsesItsOwnPluginContractFloor(t *testing.T) {
	t.Parallel()
	floor := api.DaemonAPIVersion() - 1
	for _, tc := range []struct {
		name       string
		registered int
		installs   bool
		relaunch   bool
	}{
		{name: "below", registered: floor - 1, installs: true, relaunch: true},
		{name: "equal", registered: floor, installs: true},
		{name: "newer", registered: api.DaemonAPIVersion() + 1, installs: true},
		{name: "below without installer", registered: floor - 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newPauseDaemonRig(t, func(cfg *config.Config) {
				cfg.WorkerWakesPerMinute = 0
				if tc.installs {
					cfg.Runtime.Kubernetes.Plugins = &config.PluginsConfig{PiLegion: "9.7.0", PiEnvoy: "9.6.1"}
				}
			})
			issue := r.issue(1)
			old := r.running(issue, claim.RoleImplementer, supervise.StateIdle)
			old.PluginContract = tc.registered
			r.seed(r.root(issue, phase.Implementing), old)
			r.boot()

			const task = "work requiring the new plugin operation"
			row := mustOutboxRow(t, issue, record.SuperviseRequest{
				Op: "start", Tree: issue, Role: old.Role, Generation: 1, Task: task, MinPluginContract: floor,
			}, time.Now().Add(-time.Minute))
			enqueueOutbox(t, r.pool, r.records, row)
			readOwed := func() supervise.Delivery {
				t.Helper()
				c, found, err := r.st.ClaimOfProject(t.Context(), r.project, old.Token)
				if err != nil || !found || c.Pending == nil {
					t.Fatalf("read the durably owed task: claim found=%t, pending=%+v, error=%v", found, c.Pending, err)
				}
				if c.Pending.Task != task || c.Pending.MinPluginContract != floor || !c.Pending.ConfirmedAt.IsZero() {
					t.Fatalf("durably owed task = %+v, want %q unconfirmed at floor %d", c.Pending, task, floor)
				}
				return *c.Pending
			}
			testwait.Eventually(t, "the real outbox's task reaching the claim", func() bool {
				c := r.claim(old.Token)
				return c.Pending != nil && c.Pending.Task == task
			})
			r.machine(old.Token).Wait()
			owed := readOwed()
			if tc.relaunch {
				if launched := r.rt.launchesOf(old.Token); len(launched) != 1 {
					t.Fatalf("below-floor work raised %d replacement launches, want 1", len(launched))
				}
				launch := lastLaunch(t, r.rt.Runtime, old.Token)
				sh := r.dialShim(launch.BootToken)
				readyPluginFloorAttempt(t, r, old, launch.BootToken, launch.Generation, floor)
				if prompt := sh.prompt(); !strings.HasSuffix(prompt.Message, "\n\n"+task) || !strings.Contains(prompt.Message, "Your previous process ended because") {
					t.Fatalf("replacement's first prompt = %q, want the relaunch record and the marked task together", prompt.Message)
				}
				return
			}
			if !tc.installs {
				r.restart()
				if after := readOwed(); after.ID != owed.ID {
					t.Fatalf("the daemon's restart replaced the owed delivery %s with %s", owed.ID, after.ID)
				}
			}
			sh := r.dialShim(pauseRigBootToken(old.Token))
			if tc.installs {
				if prompt := sh.prompt(); prompt.Message != task || prompt.DeliveryID != owed.ID {
					t.Fatalf("the compatible process's prompt = %+v, want only the marked delivery %s", prompt, owed.ID)
				}
			} else {
				noPluginFloorPrompt(t, sh)
				readOwed()
			}
			got := r.claim(old.Token)
			if launched := r.rt.launchesOf(old.Token); len(launched) != 0 || got.Generation != old.Generation ||
				got.Locator == nil || got.Locator.Incarnation != old.Locator.Incarnation {
				t.Fatalf("the marked task unexpectedly replaced generation %d process %v: got %+v, launches %+v",
					old.Generation, old.Locator, got, launched)
			}
		})
	}
}

func noPluginFloorPrompt(t *testing.T, sh *shim) {
	t.Helper()
	if err := sh.conn.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	for {
		line, err := sh.lines.ReadBytes('\n')
		if errors.Is(err, os.ErrDeadlineExceeded) {
			return
		}
		if err != nil {
			t.Fatalf("connection to the incompatible adopted process: %v", err)
		}
		frame, err := shimwire.Decode(line)
		if err != nil {
			t.Fatal(err)
		}
		switch f := frame.(type) {
		case shimwire.NegotiateProtocol:
			sh.send(shimwire.Response{ID: f.ID, Command: shimwire.TypeNegotiateProtocol, Success: true})
		case shimwire.GetState:
			sh.answerState(f.ID, false)
		case shimwire.Prompt:
			t.Fatalf("below-floor plugin received the marked prompt %q", f.Message)
		}
	}
}

func readyPluginFloorAttempt(t *testing.T, r *pauseDaemonRig, c supervise.Claim, boot string, generation uint64, contract int) {
	t.Helper()
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: boot, SessionID: c.Session, OmpSessionFile: c.SessionFile, AgentID: "plugin-floor-test", PluginContract: contract,
	}, false)
	if status != http.StatusOK {
		t.Fatalf("register a compatible attempt at contract %d: %d %s", contract, status, body)
	}
	var registered claim.RegisterResponse
	if err := json.Unmarshal(body, &registered); err != nil {
		t.Fatal(err)
	}
	if status, body := r.d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: c.Token, SessionID: c.Session, Secret: registered.Secret, Generation: generation,
	}, false); status != http.StatusNoContent {
		t.Fatalf("ready after registering at contract %d: %d %s", contract, status, body)
	}
}

func TestMarkedReplacementRegistrationBelowTheFloorFailsOnce(t *testing.T) {
	t.Parallel()
	floor := api.DaemonAPIVersion() - 1
	r := newPauseDaemonRig(t, func(cfg *config.Config) {
		cfg.Runtime.Kubernetes.Plugins = &config.PluginsConfig{PiLegion: "9.7.0", PiEnvoy: "9.6.1"}
		cfg.WorkerWakesPerMinute = 0
	})
	issue := r.issue(1)
	old := r.running(issue, claim.RoleImplementer, supervise.StateIdle)
	old.PluginContract = floor - 1
	r.seed(r.root(issue, phase.Implementing), old)
	r.boot()
	const task = "keep this marked task owed when the replacement is incompatible"
	enqueueOutbox(t, r.pool, r.records, mustOutboxRow(t, issue, record.SuperviseRequest{
		Op: "start", Tree: issue, Role: old.Role, Generation: 1, Task: task, MinPluginContract: floor,
	}, time.Now().Add(-time.Minute)))
	testwait.Eventually(t, "one owed replacement to start", func() bool { return len(r.rt.launchesOf(old.Token)) == 1 })
	launch := lastLaunch(t, r.rt.Runtime, old.Token)
	r.dialShim(launch.BootToken)
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: launch.BootToken, SessionID: old.Session, OmpSessionFile: old.SessionFile, AgentID: "old-replacement", PluginContract: floor - 1,
	}, false)
	if status != http.StatusConflict || !strings.Contains(string(body), fmt.Sprint(floor)) {
		t.Fatalf("below-floor replacement registration = %d %s, want 409 naming floor %d", status, body, floor)
	}
	r.machine(old.Token).Wait()
	c := r.awaitState(old.Token, supervise.StateFailed, "a replacement registered below the work's floor")
	if c.FailureCause != supervise.CauseStalePlugin || c.Pending == nil || c.Pending.Task != task ||
		c.Pending.MinPluginContract != floor || !c.Pending.ConfirmedAt.IsZero() || len(r.rt.launchesOf(old.Token)) != 1 {
		t.Fatalf("incompatible attempt's failure = %+v; want one replacement and the same work left owed", c)
	}
}

func TestMarkedDirectLaunchRejectsRegistrationBeforeItsTaskIsQueued(t *testing.T) {
	t.Parallel()
	floor := api.DaemonAPIVersion()
	r := newPauseDaemonRig(t, func(cfg *config.Config) {
		cfg.Runtime.Kubernetes.Plugins = &config.PluginsConfig{PiLegion: "9.7.0", PiEnvoy: "9.6.1"}
		cfg.WorkerWakesPerMinute = 0
	})
	issue := r.issue(1)
	token := r.token(issue, claim.RoleImplementer)
	const task = "the direct launch must not lose its marked work"
	beforeTask, giveTask := make(chan struct{}, 1), make(chan struct{})
	r.o.beforeStartTask = func(ctx context.Context, _ record.OutboxRow, start record.SuperviseRequest) {
		if start.Task != task {
			return
		}
		beforeTask <- struct{}{}
		select {
		case <-giveTask:
		case <-ctx.Done():
		}
	}
	releaseTask := sync.OnceFunc(func() { close(giveTask) })
	defer releaseTask()
	r.seed(r.root(issue, phase.Implementing))
	r.boot()
	enqueueOutbox(t, r.pool, r.records, mustOutboxRow(t, issue, record.SuperviseRequest{
		Op: "start", Tree: issue, Role: claim.RoleImplementer, Generation: 1, Task: task, MinPluginContract: floor,
	}, time.Now().Add(-time.Minute)))
	testwait.Receive(t, "the direct launch before its task reached the machine", beforeTask)
	c, found, err := r.st.ClaimOfProject(t.Context(), r.project, token)
	if err != nil || !found || c.Pending != nil || c.Locator == nil || c.Start.MinPluginContract != floor {
		t.Fatalf("located direct launch before queueing = %+v, found %t, error %v; want only its persisted launch requirement %d", c, found, err, floor)
	}
	launch := lastLaunch(t, r.rt.Runtime, token)
	r.dialShim(launch.BootToken)
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: launch.BootToken, SessionID: "ses_floor_direct", OmpSessionFile: "/sessions/ses_floor_direct.jsonl",
		AgentID: "plugin-floor-direct-test", PluginContract: floor - 1,
	}, false)
	if status != http.StatusConflict || !strings.Contains(string(body), fmt.Sprintf("requires contract %d", floor)) {
		t.Fatalf("the direct launch registered below the floor: %d %s", status, body)
	}
	releaseTask()
	testwait.Eventually(t, "the failed launch retaining the task its outbox row still owed", func() bool {
		c := r.claim(token)
		return c.State == supervise.StateFailed && c.Pending != nil && c.Pending.Task == task
	})
	c = r.claim(token)
	if c.FailureCause != supervise.CauseStalePlugin || c.Pending.MinPluginContract != floor ||
		!c.Pending.ConfirmedAt.IsZero() || len(r.rt.launchesOf(token)) != 1 {
		t.Fatalf("direct launch's failure = %+v: want one attempt and marked task still owed", c)
	}
}
