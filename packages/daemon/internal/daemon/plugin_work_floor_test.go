package daemon

import (
	"context"
	"encoding/json"
	"errors"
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
				// The machine kept the task owed because this process cannot run it, and said so
				// for this delivery (supervise.PluginContractUnavailable.Delivery): the outbox takes
				// that as the start done and finishes the row (keptPluginBlockedTask), rather than
				// retrying a start the claim already holds.
				testwait.Eventually(t, "the outbox finishing the start whose task the machine kept owed", func() bool {
					var left int
					var lastError string
					if err := r.pool.QueryRow(t.Context(), `select count(*), coalesce(max(last_error), '') from outbox
						where issue = $1 and kind = $2`, issue, string(record.OutboxKindSupervise)).Scan(&left, &lastError); err != nil {
						t.Fatalf("read the outbox's start rows of %s: %v", issue, err)
					}
					if lastError != "" {
						t.Fatalf("the outbox retried the start whose task the machine kept owed: %s", lastError)
					}
					return left == 0
				})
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

// readyOlderAttempt registers an attempt of c's claim on contract below its work's floor, has the
// same process register again, and has it say it is ready, each through the daemon's own routes,
// and requires each to be answered as any process's is (R43). It returns the secret the last
// registration issued.
func readyOlderAttempt(t *testing.T, r *pauseDaemonRig, token claim.Token, register claim.RegisterRequest, generation uint64) string {
	t.Helper()
	var registered claim.RegisterResponse
	for _, which := range []string{"registration", "repeated registration"} {
		status, body := r.d.request(http.MethodPost, "/legion/v1/claims/register", register, false)
		if status != http.StatusOK {
			t.Fatalf("the %s below the work's floor on contract %d = %d %s, want 200: the registration stands",
				which, register.PluginContract, status, body)
		}
		if err := json.Unmarshal(body, &registered); err != nil {
			t.Fatal(err)
		}
	}
	if status, body := r.d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: token, SessionID: register.SessionID, Secret: registered.Secret, Generation: generation,
	}, false); status != http.StatusNoContent {
		t.Fatalf("ready after the registration below the work's floor = %d %s, want 204", status, body)
	}
	return registered.Secret
}

// An adopted process on an older plugin is restarted once for marked work (R43). Where that
// replacement loads the older plugin again and registers below the work's floor, its
// registration, the same process registering again and its ready are answered as any process's
// are. Nothing restarts it again: it keeps its launch, the work stays owed under the same
// delivery and reaches no process, and no failure is recorded.
func TestAMarkedReplacementBelowTheFloorIsAcceptedAndRestartsNoMore(t *testing.T) {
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
	r.machine(old.Token).Wait()
	owed := r.claim(old.Token).Pending
	if owed == nil || owed.Task != task {
		t.Fatalf("the restart holds %+v, want the marked task %q", owed, task)
	}
	launch := lastLaunch(t, r.rt.Runtime, old.Token)
	sh := r.dialShim(launch.BootToken)

	readyOlderAttempt(t, r, old.Token, claim.RegisterRequest{
		BootToken: launch.BootToken, SessionID: old.Session, OmpSessionFile: old.SessionFile, AgentID: "old-replacement", PluginContract: floor - 1,
	}, launch.Generation)
	r.machine(old.Token).Wait()
	noPluginFloorPrompt(t, sh)

	c := r.claim(old.Token)
	if c.State != supervise.StateReady || c.FailureCause != "" || c.Generation != launch.Generation || c.PluginContract != floor-1 ||
		c.Pending == nil || c.Pending.ID != owed.ID || c.Pending.MinPluginContract != floor || !c.Pending.ConfirmedAt.IsZero() ||
		len(r.rt.launchesOf(old.Token)) != 1 {
		t.Fatalf("the replacement below the floor left %+v with launches %+v; want it ready on contract %d at generation %d, failed by nothing, with delivery %s owed and no second replacement",
			c, r.rt.launchesOf(old.Token), floor-1, launch.Generation, owed.ID)
	}
}

// A direct launch whose start names a minimum plugin contract can register below it before the
// outbox queues its task, and is answered as any launch is (R43). Once its task is queued, the
// task restarts the process once onto this daemon's plugin, holding the same delivery; a
// replacement that loads the older plugin again is accepted too and restarted no more, and the
// task stays owed with no failure recorded.
func TestAMarkedDirectLaunchBelowItsFloorIsAcceptedAndRestartsOnceForItsTask(t *testing.T) {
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
	// The direct launch's shim says no hello. The fake runtime does not end the stream of a process
	// its relaunch stops, as a real process's exit does, so a stream left open here would keep the
	// claim's slot bound and refuse the replacement's hello ("already bound to a live stream"). The
	// task's relaunch decides the same with no stream (raiseStaleTaskRelaunchUnheard).
	launch := lastLaunch(t, r.rt.Runtime, token)
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: launch.BootToken, SessionID: "ses_floor_direct", OmpSessionFile: "/sessions/ses_floor_direct.jsonl",
		AgentID: "plugin-floor-direct-test", PluginContract: floor - 1,
	}, false)
	if status != http.StatusOK {
		t.Fatalf("the direct launch's registration below its floor %d = %d %s, want 200: the registration stands", floor, status, body)
	}
	var registered claim.RegisterResponse
	if err := json.Unmarshal(body, &registered); err != nil {
		t.Fatal(err)
	}
	releaseTask()
	testwait.Eventually(t, "the task its outbox row owed to reach the registered launch", func() bool {
		c := r.claim(token)
		return c.Pending != nil && c.Pending.Task == task
	})
	owed := r.claim(token).Pending.ID
	if status, body := r.d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: token, SessionID: "ses_floor_direct", Secret: registered.Secret, Generation: launch.Generation,
	}, false); status != http.StatusNoContent {
		t.Fatalf("ready of the direct launch below its floor = %d %s, want 204", status, body)
	}
	testwait.Eventually(t, "the task's one restart of the direct launch", func() bool { return len(r.rt.launchesOf(token)) == 2 })
	r.machine(token).Wait()
	restart := lastLaunch(t, r.rt.Runtime, token)
	sh := r.dialShim(restart.BootToken)

	readyOlderAttempt(t, r, token, claim.RegisterRequest{
		BootToken: restart.BootToken, SessionID: "ses_floor_direct", OmpSessionFile: "/sessions/ses_floor_direct.jsonl",
		AgentID: "plugin-floor-direct-test", PluginContract: floor - 1,
	}, restart.Generation)
	r.machine(token).Wait()
	noPluginFloorPrompt(t, sh)

	c = r.claim(token)
	if c.State != supervise.StateReady || c.FailureCause != "" || c.Generation != restart.Generation || c.PluginContract != floor-1 ||
		c.Pending == nil || c.Pending.ID != owed || c.Pending.MinPluginContract != floor || !c.Pending.ConfirmedAt.IsZero() ||
		len(r.rt.launchesOf(token)) != 2 {
		t.Fatalf("the direct launch's replacement below the floor left %+v with launches %+v; want it ready on contract %d at generation %d, failed by nothing, with delivery %s owed and no third launch",
			c, r.rt.launchesOf(token), floor-1, restart.Generation, owed)
	}
}
