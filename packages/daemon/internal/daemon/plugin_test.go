package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnkeys"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func newPluginSupervisor(t *testing.T, contract int, relaunchable bool) (*supervisor, *fake.Runtime) {
	t.Helper()
	rt := fake.NewRuntime()
	sup := newSupervisor(context.Background(), nil, "legion", "LEGION", t.TempDir(), quietLogger())
	sup.deps = supervise.Deps{
		Runtime: rt, Conns: fake.NewConns(), Store: &outboxClaimStore{}, Specs: outboxSpecs{}, Clock: stillClock{}, Log: quietLogger(),
		Limits:             supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2},
		Timeouts:           supervise.Timeouts{Boot: time.Second, RegistrationIntervals: 2, RPC: time.Second, Probe: time.Second, Stop: time.Second, LaunchBackoff: time.Millisecond},
		PluginContract:     contract,
		PluginRelaunchable: relaunchable,
	}
	t.Cleanup(sup.stop)
	return sup, rt
}

func pluginTestLocator(token claim.Token) *runtime.Locator {
	return &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: token, Incarnation: "4242:1", Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%1"}}
}

const (
	staleRelaunchMessage = "supervise: the process speaks another plugin contract; relaunching it onto the current plugin"
	staleHoldMessage     = "supervise: the process speaks another plugin contract; its relaunch waits for the agent's turn to end"
)

func loggedOf(t *testing.T, logs *syncBuffer, msg string, token claim.Token) []map[string]any {
	t.Helper()
	var of []map[string]any
	for _, line := range loggedLines(t, logs.String(), msg) {
		if line["msg"] == msg && line["claim"] == string(token) {
			of = append(of, line)
		}
	}
	return of
}

func awaitHeldForTurn(t *testing.T, logs *syncBuffer, token claim.Token) map[string]any {
	t.Helper()
	var held []map[string]any
	testwait.Eventually(t, "the relaunch of "+string(token)+" to wait for its turn's end", func() bool {
		held = loggedOf(t, logs, staleHoldMessage, token)
		return len(held) > 0
	})
	return held[0]
}

func staleShim(t *testing.T, record *built, bootToken string, inTurn bool) *shim {
	t.Helper()
	record.mu.Lock()
	address := record.address
	record.mu.Unlock()
	sh := dialShim(t, address, bootToken)
	sh.inTurn.Store(inTurn)
	sh.serve(func() {
		for {
			line, err := sh.lines.ReadBytes('\n')
			if err != nil {
				return
			}
			frame, err := shimwire.Decode(line)
			if err != nil {
				continue
			}
			switch f := frame.(type) {
			case shimwire.NegotiateProtocol:
				_ = sh.writer.WriteFrame(shimwire.Response{ID: f.ID, Command: shimwire.TypeNegotiateProtocol, Success: true})
			case shimwire.GetState:
				streaming := sh.inTurn.Load()
				data, _ := json.Marshal(shimwire.StateData{IsStreaming: &streaming})
				_ = sh.writer.WriteFrame(shimwire.Response{ID: f.ID, Command: shimwire.TypeGetState, Success: true, Data: data})
			}
		}
	})
	return sh
}

type staleBoot struct {
	controller, idle, working       claim.Token
	idleBootToken, workingBootToken string
}

func seedStaleBoot(t *testing.T, cfg config.Config) staleBoot {
	t.Helper()
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	root := cfg.Project + "-1"
	idle, err := claim.NewToken(project, root, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	working, err := claim.NewToken(project, root, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	seed := staleBoot{controller: claim.ControllerToken(project), idle: idle, working: working,
		idleBootToken: "idle-" + randomSuffix(t), workingBootToken: "working-" + randomSuffix(t)}
	live := func(token claim.Token, role claim.Role, state supervise.ClaimState, bootToken string) supervise.Claim {
		return supervise.Claim{Token: token, Project: project, Tree: root, Issue: root, Role: role, Generation: 1, State: state,
			Session: "ses_" + string(role), SessionFile: filepath.Join(cfg.StateDir, string(role)+".jsonl"),
			PluginContract: 0, Locator: pluginTestLocator(token), BootTokenHash: supervise.HashBootToken(bootToken)}
	}
	inTurn := live(working, claim.RoleImplementer, supervise.StateWorking, seed.workingBootToken)
	inTurn.LastTurnStart = time.Now().Add(-time.Hour)
	seedWorkflowTree(t, cfg.PostgresDSN, project,
		record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: cfg.Project, Tree: root, Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress", HandedOver: true, Rank: "U"},
		live(idle, claim.RoleArchitect, supervise.StateIdle, seed.idleBootToken), inTurn)
	putClaim(t, cfg, supervise.Claim{Token: seed.controller, Project: project, Role: claim.RoleController, Generation: 1,
		State: supervise.StateReady, Session: "ses_controller", SessionFile: filepath.Join(cfg.StateDir, "controller.jsonl"),
		PluginContract: 0, Locator: pluginTestLocator(seed.controller), LaunchProfile: runtime.RebuiltRoleProfile})
	return seed
}

func TestABootOnANewContractKeepsTheControllerAndWorkersWithoutWork(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	cfg := testConfig(t)
	cfg.PostgresDSN = pool.Config().ConnString()
	cfg.ControllerLaunch = config.ControllerLaunchDaemon
	seed := seedStaleBoot(t, cfg)
	rt := fake.NewRuntime()
	record := &built{}
	logs := &syncBuffer{}

	d := startDaemonLogging(t, cfg, fakeRuntime(rt, record), jsonLogger(logs))
	staleShim(t, record, seed.workingBootToken, true).send(shimwire.AgentEnd{})
	testwait.Eventually(t, "the original worker's turn end", func() bool {
		return d.claim(seed.working).LastTurnEnd != nil
	})
	for _, token := range []claim.Token{seed.controller, seed.working, seed.idle} {
		got := d.claim(token)
		if got.Locator == nil || got.Locator.Incarnation != pluginTestLocator(token).Incarnation || got.Generation != 1 {
			t.Errorf("the boot replaced %s without work: %+v", token, got)
		}
		if resumed := resumesOf(rt, token); len(resumed) != 0 {
			t.Errorf("the release resumed %s without work: %+v", token, resumed)
		}
	}
	if lines := loggedLines(t, logs.String(), staleRelaunchMessage); len(lines) != 0 {
		t.Fatalf("the release raised refreshes without work: %+v", lines)
	}
}

func TestABootWithNoControllerOfItsOwnRelaunchesNoIdleSession(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	cfg := testConfig(t)
	cfg.PostgresDSN = pool.Config().ConnString()
	seed := seedStaleBoot(t, cfg)
	rt := fake.NewRuntime()
	logs := &syncBuffer{}

	d := startDaemonLogging(t, cfg, fakeRuntime(rt, &built{}), jsonLogger(logs))

	if c := storedClaim(t, cfg, seed.controller); c.State != supervise.StateQueued {
		t.Fatalf("the controller's claim an earlier daemon left is %s, want it stopped to queued: this daemon runs no controller", c.State)
	}
	if lines := loggedLines(t, logs.String(), staleRelaunchMessage); len(lines) != 0 {
		t.Fatalf("the boot relaunched %v, want no session relaunched", lines)
	}
	if resumes := rt.CallsOf("Resume"); len(resumes) != 0 {
		t.Fatalf("the boot resumed %v, want nothing", resumes)
	}
	if c := d.claim(seed.idle); c.State != string(api.ClaimRunning) || c.InTurn || c.Generation != 1 {
		t.Fatalf("the idle session is %s (in a turn %t) at generation %d, want it left running out of a turn at 1", c.State, c.InTurn, c.Generation)
	}
}

func TestAMessageTurnOnAnIdleStaleSessionAcrossASweepEndsWithNoRelaunch(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	cfg := testConfig(t)
	cfg.PostgresDSN = pool.Config().ConnString()
	seed := seedStaleBoot(t, cfg)
	rt := fake.NewRuntime()
	record := &built{}
	o := fakeRuntime(rt, record)
	o.orphanSweep = 20 * time.Millisecond
	logs := &syncBuffer{}

	d := startDaemonLogging(t, cfg, o, jsonLogger(logs))

	if lines := loggedOf(t, logs, staleRelaunchMessage, seed.idle); len(lines) != 0 {
		t.Fatalf("the boot relaunched the idle session (%v), want it left for its next task", lines)
	}
	sh := staleShim(t, record, seed.idleBootToken, false)
	sh.send(shimwire.AgentStart{})
	testwait.Eventually(t, "the message turn to put the idle session to work", func() bool {
		c := d.claim(seed.idle)
		return c.State == string(api.ClaimRunning) && c.InTurn
	})
	swept := len(rt.CallsOf("ReconcileOrphans"))
	testwait.Eventually(t, "a whole sweep while the message turn runs", func() bool {
		return len(rt.CallsOf("ReconcileOrphans")) >= swept+2
	})

	sh.send(shimwire.AgentEnd{})

	testwait.Eventually(t, "the message turn's end", func() bool {
		return !d.claim(seed.idle).InTurn
	})
	if c := d.claim(seed.idle); c.State != string(api.ClaimRunning) || c.InTurn || c.Generation != 1 {
		t.Fatalf("after its message turn the session is %s (in a turn %t) at generation %d, want it running out of a turn at 1", c.State, c.InTurn, c.Generation)
	}
	for _, msg := range []string{staleRelaunchMessage, staleHoldMessage} {
		if lines := loggedOf(t, logs, msg, seed.idle); len(lines) != 0 {
			t.Fatalf("the session's message turn logged %v, want no relaunch raised or held for it", lines)
		}
	}
	if resumes := resumesOf(rt, seed.idle); len(resumes) != 0 {
		t.Fatalf("the session was resumed %v, want nothing", resumes)
	}
}

func TestARestartDuringAMessageTurnKeepsTheSessionAfterItsTurn(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	cfg := testConfig(t)
	cfg.PostgresDSN = pool.Config().ConnString()
	seed := seedStaleBoot(t, cfg)
	first := &built{}
	firstLogs := &syncBuffer{}
	d := startDaemonLogging(t, cfg, fakeRuntime(fake.NewRuntime(), first), jsonLogger(firstLogs))
	if lines := loggedOf(t, firstLogs, staleRelaunchMessage, seed.idle); len(lines) != 0 {
		t.Fatalf("the boot relaunched the idle session (%v), want it left for its next task", lines)
	}
	staleShim(t, first, seed.idleBootToken, false).send(shimwire.AgentStart{})
	testwait.Eventually(t, "the store to hold the session in its message turn", func() bool {
		return storedClaim(t, cfg, seed.idle).State == supervise.StateWorking
	})

	d.stop()
	rebindHeldPorts(t, &cfg)
	rt := fake.NewRuntime()
	second := &built{}
	logs := &syncBuffer{}
	d = startDaemonLogging(t, cfg, fakeRuntime(rt, second), jsonLogger(logs))
	before := d.claim(seed.idle)
	if before.Locator == nil || before.LastTurnStart == nil || before.Generation != 1 {
		t.Fatalf("the restart did not adopt the worker's original turn: %+v", before)
	}

	staleShim(t, second, seed.idleBootToken, true).send(shimwire.AgentEnd{})

	testwait.Eventually(t, "the message turn's end in its original process", func() bool {
		got := d.claim(seed.idle)
		return got.LastTurnEnd != nil && got.LastTurnEnd.After(*before.LastTurnStart)
	})
	after := d.claim(seed.idle)
	if after.Generation != before.Generation || after.Locator == nil || after.Locator.Incarnation != before.Locator.Incarnation ||
		len(resumesOf(rt, seed.idle)) != 0 || len(loggedOf(t, logs, staleRelaunchMessage, seed.idle)) != 0 {
		t.Fatalf("ending a message turn on the older plugin replaced its process: before %+v, after %+v", before, after)
	}
}

func TestRunRelaunchesAClaimThatStillOwesWorkAfterItsTurnChargingNothing(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	cfg := testConfig(t)
	cfg.PostgresDSN = pool.Config().ConnString()
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	root := cfg.Project + "-1"
	architect, err := claim.NewToken(project, root, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	implementer, err := claim.NewToken(project, root, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	sessionFiles := map[claim.Token]string{
		architect:   filepath.Join(cfg.StateDir, "architect.jsonl"),
		implementer: filepath.Join(cfg.StateDir, "implementer.jsonl"),
	}
	contracts := map[claim.Token]int{architect: 0, implementer: 23}
	bootTokens := map[claim.Token]string{architect: "architect-" + randomSuffix(t), implementer: "implementer-" + randomSuffix(t)}
	began := time.Now().Add(-time.Hour)
	inTurn := func(token claim.Token, role claim.Role) supervise.Claim {
		return supervise.Claim{Token: token, Project: project, Tree: root, Issue: root, Role: role,
			Generation: 1, State: supervise.StateWorking, Session: "ses_" + string(role), SessionFile: sessionFiles[token],
			PluginContract: contracts[token], Locator: pluginTestLocator(token), LastTurnStart: began,
			BootTokenHash: supervise.HashBootToken(bootTokens[token]),
			Pending: &supervise.Delivery{ID: "outbox:before-boot", Task: "continue the plan", QueuedAt: began,
				MinPluginContract: api.DaemonAPIVersion()}}
	}
	seedWorkflowTree(t, cfg.PostgresDSN, project,
		record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: cfg.Project, Tree: root, Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress", HandedOver: true, Rank: "U"},
		inTurn(architect, claim.RoleArchitect), inTurn(implementer, claim.RoleImplementer))
	rt := fake.NewRuntime()
	rt.RefuseRunningPrevious = true
	record := &built{}
	logs := &syncBuffer{}

	d := startDaemonLogging(t, cfg, fakeRuntime(rt, record), jsonLogger(logs))

	for _, token := range []claim.Token{architect, implementer} {
		stale := *pluginTestLocator(token)
		awaitHeldForTurn(t, logs, token)
		if resumes := resumesOf(rt, token); len(resumes) != 0 {
			t.Fatalf("%s was resumed %v while its turn runs, want its relaunch held for the turn's end", token, resumes)
		}
		staleShim(t, record, bootTokens[token], true).send(shimwire.AgentEnd{})
		testwait.Eventually(t, "the stale-plugin relaunch of "+string(token)+" at its turn's end", func() bool {
			loc := d.claim(token).Locator
			return loc != nil && loc.Incarnation != stale.Incarnation
		})
		resumes := resumesOf(rt, token)
		if len(resumes) != 1 || resumes[0].Spec.ResumeSessionFile != sessionFiles[token] || resumes[0].Spec.Generation != 2 {
			t.Fatalf("resumed %+v, want one resume of %s's recorded session at generation 2", resumes, token)
		}
		if c := d.claim(token); c.Generation != 2 || c.Budgets.LaunchFailures != 0 || c.Budgets.Deaths != 0 {
			t.Fatalf("%s after the stale-plugin relaunch is at generation %d with budgets %+v, want generation 2 and zero budgets",
				token, c.Generation, c.Budgets)
		}
		wantStoppedBeforeResumed(t, rt, stale)
	}
	lines := loggedLines(t, logs.String(), staleRelaunchMessage)
	if len(lines) != 2 {
		t.Fatalf("relaunch log lines = %d, want one per claim (log: %s)", len(lines), logs.String())
	}
	seen := map[claim.Token]bool{}
	for _, line := range lines {
		token := claim.Token(line["claim"].(string))
		if line["pluginContract"] != float64(contracts[token]) || line["daemonApiVersion"] != float64(api.DaemonAPIVersion()) || line["trigger"] != "boot" {
			t.Fatalf("relaunch log line of %s = %+v, want pluginContract %d, daemonApiVersion %d, trigger boot",
				token, line, contracts[token], api.DaemonAPIVersion())
		}
		seen[token] = true
	}
	if !seen[architect] || !seen[implementer] {
		t.Fatalf("relaunch log lines = %+v, want one naming each claim", lines)
	}
	if calls := rt.CallsOf("Spawn"); len(calls) != 0 {
		t.Fatalf("spawned %v, want every relaunch to resume the recorded session instead", calls)
	}
}

func TestAStalePluginRelaunchTheLaunchPathRefusesIsRetriedAtTheNextSweep(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	cfg := testConfig(t)
	cfg.PostgresDSN = pool.Config().ConnString()
	cfg.ControllerLaunch = config.ControllerLaunchDaemon
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	root := cfg.Project + "-1"
	stale := claim.ControllerToken(project)
	current, err := claim.NewToken(project, root, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	sessionFile := filepath.Join(cfg.StateDir, "controller.jsonl")
	seedWorkflowTree(t, cfg.PostgresDSN, project,
		record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: cfg.Project, Tree: root, Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress", HandedOver: true, Rank: "U"},
		supervise.Claim{Token: current, Project: project, Tree: root, Issue: root, Role: claim.RoleArchitect,
			Generation: 1, State: supervise.StateReady, Session: "ses_architect", SessionFile: filepath.Join(cfg.StateDir, "architect.jsonl"),
			PluginContract: api.DaemonAPIVersion(), Locator: pluginTestLocator(current)},
	)
	putClaim(t, cfg, supervise.Claim{Token: stale, Project: project, Role: claim.RoleController, Generation: 1,
		State: supervise.StateReady, Session: "ses_controller", SessionFile: sessionFile,
		PluginContract: 0, Locator: pluginTestLocator(stale), LaunchProfile: runtime.RebuiltRoleProfile})
	if err := openOutboxStore(t, pool).PutDelivery(t.Context(), stale,
		supervise.Delivery{ID: "outbox:controller-task", Task: "read the work queue", QueuedAt: time.Now(),
			MinPluginContract: api.DaemonAPIVersion()}); err != nil {
		t.Fatalf("seed the controller's pending task: %v", err)
	}
	rt := fake.NewRuntime()
	o := fakeRuntime(rt, &built{})
	o.orphanSweep = 20 * time.Millisecond
	var refuse atomic.Bool
	refuse.Store(true)
	var asked atomic.Int64
	o.checkLaunch = func(context.Context, supervise.Claim) error {
		asked.Add(1)
		if refuse.Load() {
			return fmt.Errorf("launch claim: %w", treelifecycle.ErrCleanupReserved)
		}
		return nil
	}
	logs := &syncBuffer{}

	startDaemonLogging(t, cfg, o, jsonLogger(logs))

	testwait.Eventually(t, "the launch gate asked more than once while refusing "+string(stale), func() bool {
		return asked.Load() > 1
	})
	if c := storedClaim(t, cfg, stale); c.PluginRelaunchFor != 0 || c.State != supervise.StateReady || c.Generation != 1 {
		t.Fatalf("the stale claim after the refused boot relaunch = %+v, want it exactly as it was: ready at generation 1, no relaunch marked", c)
	}
	if lines := loggedLines(t, logs.String(), "relaunching it onto the current plugin"); len(lines) != 0 {
		t.Fatalf("logs %s carry a relaunching line while the refusal lasted, want none", logs.String())
	}
	if calls := resumesOf(rt, stale); len(calls) != 0 {
		t.Fatalf("resumed %v while the launch path refuses every attempt, want none", calls)
	}

	refuse.Store(false)

	testwait.Eventually(t, "the sweep's retry of "+string(stale), func() bool {
		return len(resumesOf(rt, stale)) == 1
	})
	resume := resumesOf(rt, stale)[0]
	if resume.Spec.ResumeSessionFile != sessionFile || resume.Spec.Generation != 2 {
		t.Fatalf("resumed %+v, want the recorded session at generation 2", resume.Spec)
	}
	if c := storedClaim(t, cfg, stale); c.PluginRelaunchFor != api.DaemonAPIVersion() {
		t.Fatalf("PluginRelaunchFor after the sweep's relaunch = %d, want %d", c.PluginRelaunchFor, api.DaemonAPIVersion())
	}
	testwait.Eventually(t, "the sweep-triggered relaunch line", func() bool {
		return len(loggedLines(t, logs.String(), `"trigger":"sweep"`)) > 0
	})
	if calls := resumesOf(rt, current); len(calls) != 0 {
		t.Fatalf("resumed the current claim %v, want it untouched across every sweep", calls)
	}
}

func TestRunLeavesAClaimAtTheDaemonsContractAloneAtBoot(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	cfg := testConfig(t)
	cfg.PostgresDSN = pool.Config().ConnString()
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	root := cfg.Project + "-1"
	current, err := claim.NewToken(project, root, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	stale, err := claim.NewToken(project, root, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	currentSessionFile := filepath.Join(cfg.StateDir, "architect.jsonl")
	seedWorkflowTree(t, cfg.PostgresDSN, project,
		record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: cfg.Project, Tree: root, Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress", HandedOver: true, Rank: "U"},
		supervise.Claim{Token: current, Project: project, Tree: root, Issue: root, Role: claim.RoleArchitect,
			Generation: 1, State: supervise.StateReady, Session: "ses_architect", SessionFile: currentSessionFile,
			PluginContract: api.DaemonAPIVersion(), Locator: pluginTestLocator(current),
			Pending: &supervise.Delivery{ID: "outbox:current", Task: "read the queue", QueuedAt: time.Now(),
				MinPluginContract: api.DaemonAPIVersion()}},
		supervise.Claim{Token: stale, Project: project, Tree: root, Issue: root, Role: claim.RoleImplementer,
			Generation: 1, State: supervise.StateWorking, Session: "ses_implementer", SessionFile: filepath.Join(cfg.StateDir, "implementer.jsonl"),
			PluginContract: 0, Locator: pluginTestLocator(stale), LastTurnStart: time.Now().Add(-time.Hour),
			Pending: &supervise.Delivery{ID: "outbox:stale", Task: "continue the plan", QueuedAt: time.Now(),
				MinPluginContract: api.DaemonAPIVersion()}},
	)
	rt := fake.NewRuntime()
	o := fakeRuntime(rt, &built{})
	logs := &syncBuffer{}

	d := startDaemonLogging(t, cfg, o, jsonLogger(logs))

	awaitHeldForTurn(t, logs, stale)

	if resumes := resumesOf(rt, current); len(resumes) != 0 {
		t.Fatalf("resumed %v, want the current-contract claim left alone", resumes)
	}
	if calls := rt.CallsOf("Spawn"); len(calls) != 0 {
		t.Fatalf("spawned %v, want nothing relaunched for the current-contract claim", calls)
	}
	if final := d.claim(current); final.Generation != 1 || !claimHeldIn(final, supervise.StateReady, d.stored(current)) {
		t.Fatalf("claim after the boot pass = %+v, want untouched", final)
	}
	if budgets := d.claim(current).Budgets; budgets.LaunchFailures != 0 || budgets.Deaths != 0 {
		t.Fatalf("budgets of the untouched claim = %+v, want zero", budgets)
	}
	lines := loggedLines(t, logs.String(), "supervise: the process speaks another plugin contract; relaunching it onto the current plugin")
	for _, line := range lines {
		if line["claim"] == string(current) {
			t.Fatalf("relaunch log line named the current-contract claim: %+v", line)
		}
	}
}

func TestBootLeavesALaunchingClaimToItsRegistration(t *testing.T) {
	t.Parallel()
	sup, rt := newPluginSupervisor(t, 24, true)
	project, _ := claim.ProjectToken("legion")
	token, _ := claim.NewToken(project, "LEGION-1", claim.RoleImplementer)
	c := supervise.Claim{
		Token: token, Project: project, Tree: "LEGION-1", Issue: "LEGION-1", Role: claim.RoleImplementer,
		Generation: 1, State: supervise.StateLaunching, PluginContract: 0, Locator: pluginTestLocator(token),
		Session: "ses_impl", SessionFile: "/sessions/impl.jsonl",
		Pending: &supervise.Delivery{ID: "outbox:waiting-for-boot", Task: "implement the plan",
			QueuedAt: time.Now(), MinPluginContract: 24},
	}
	if _, err := sup.restore(context.Background(), []supervise.Claim{c}); err != nil {
		t.Fatalf("restore: %v", err)
	}
	s := &supervision{log: quietLogger(), supervisor: sup, claims: []supervise.Claim{c}, plan: plan{pluginRelaunchable: true}}

	s.refreshStalePlugins(context.Background(), s.claims, "boot")

	m, ok := sup.Machine(token)
	if !ok {
		t.Fatal("the claim is not supervised")
	}
	testwait.Returns(t, "the machine's decisions in flight to end", m.Wait)
	if final := m.Claim(); final.Generation != 1 || final.State != supervise.StateLaunching {
		t.Fatalf("claim after the boot pass = %+v, want untouched", final)
	}
	if calls := rt.Methods(); len(calls) > 0 {
		t.Fatalf("asked the runtime %v, want nothing", calls)
	}
}

func TestBootTakesEveryClaimOutOfItsPluginRoundAndRefreshesTheLiveOne(t *testing.T) {
	t.Parallel()
	sup, rt := newPluginSupervisor(t, 24, true)
	project, _ := claim.ProjectToken("legion")
	live, _ := claim.NewToken(project, "LEGION-1", claim.RoleImplementer)
	queued, _ := claim.NewToken(project, "LEGION-1", claim.RoleTester)
	round := supervise.PluginRoundPrefix + "24"
	now := time.Now()
	inRound := func(token claim.Token, role claim.Role, state supervise.ClaimState, loc *runtime.Locator) supervise.Claim {
		return supervise.Claim{
			Token: token, Project: project, Tree: "LEGION-1", Issue: "LEGION-1", Role: role,
			Generation: 1, State: state, Session: "ses_" + string(role), SessionFile: "/sessions/" + string(role) + ".jsonl",
			PluginContract: 23, Locator: loc,
			UpdateRound: round, UpdateReasons: "plugin", UpdateOpenedAt: &now, UpdateSignalledAt: &now,
			Pending: &supervise.Delivery{ID: "outbox:" + string(token), Task: "implement the plan", QueuedAt: now,
				MinPluginContract: 24},
		}
	}
	working := inRound(live, claim.RoleImplementer, supervise.StateWorking, pluginTestLocator(live))
	working.LastTurnStart = now.Add(-time.Minute)
	claims := []supervise.Claim{working, inRound(queued, claim.RoleTester, supervise.StateQueued, nil)}
	passed := make(chan struct{})
	var passedOnce sync.Once
	letEndsGo := func() { passedOnce.Do(func() { close(passed) }) }
	t.Cleanup(letEndsGo)
	var mu sync.Mutex
	posts := 0
	sup.beforeDecision = func(token claim.Token, ev supervise.Event) {
		if _, ends := ev.(supervise.PodUpdateEnded); ends && token == live {
			<-passed
		}
		if _, stale := ev.(supervise.StalePlugin); stale && token == live {
			mu.Lock()
			posts++
			mu.Unlock()
		}
	}
	if _, err := sup.restore(context.Background(), claims); err != nil {
		t.Fatalf("restore: %v", err)
	}
	logs := &syncBuffer{}
	s := &supervision{log: jsonLogger(logs), supervisor: sup, claims: claims, plan: plan{pluginRelaunchable: true}}

	s.endPluginRounds(s.claims)
	s.refreshStalePlugins(context.Background(), s.claims, "boot")
	letEndsGo()

	for _, token := range []claim.Token{live, queued} {
		m, ok := sup.Machine(token)
		if !ok {
			t.Fatalf("%s is not supervised", token)
		}
		testwait.Eventually(t, "the end of "+string(token)+"'s plugin round", func() bool {
			return m.Claim().UpdateRound == ""
		})
		if c := m.Claim(); c.UpdateSignalledAt != nil || c.UpdateReasons != "" || c.UpdateOpenedAt != nil {
			t.Errorf("the claim of %s after the boot's end = %+v, want every field the round wrote cleared", token, c)
		}
		if c := m.Claim(); c.Pending == nil {
			t.Errorf("the claim of %s holds no task after the end, want the one the round was holding back", token)
		}
	}
	lines := loggedLines(t, logs.String(), "an earlier daemon left these claims in a plugin update round")
	if len(lines) != 1 || lines[0]["claims"] != float64(len(claims)) {
		t.Fatalf("the de-round pass logged %+v, want one line naming %d claims (log: %s)", lines, len(claims), logs.String())
	}
	handled := make(chan struct{})
	sup.drained(live, handled)
	testwait.ReceiveWithin(t, 30*time.Second, "the live claim's machine to take what the boot's passes posted", "a decision has not ended", handled)
	mu.Lock()
	got := posts
	mu.Unlock()
	if got != 1 {
		t.Fatalf("the refresh pass posted the live claim %d times, want once, behind its round's end", got)
	}
	if calls := resumesOf(rt, live); len(calls) != 0 {
		t.Fatalf("resumed the live claim %v mid-turn, want its relaunch held for the turn's end", calls)
	}

	m, _ := sup.Machine(live)
	if err := m.Handle(context.Background(), supervise.StreamTurnEnd{Claim: live}); err != nil {
		t.Fatalf("the turn ended: %v", err)
	}

	testwait.Eventually(t, "the stale-plugin relaunch of the live claim at its turn's end", func() bool {
		return len(resumesOf(rt, live)) == 1
	})
	testwait.Returns(t, "the live claim's machine's decisions in flight to end", m.Wait)
	if c := m.Claim(); c.State != supervise.StateLaunching {
		t.Fatalf("the live claim after its turn's end is %s, want %s", c.State, supervise.StateLaunching)
	}
	if calls := resumesOf(rt, queued); len(calls) != 0 {
		t.Fatalf("resumed the queued claim %v, want it left queued: it has no process to replace", calls)
	}
	q, _ := sup.Machine(queued)
	testwait.Returns(t, "the queued claim's machine's decisions in flight to end", q.Wait)
	if c := q.Claim(); c.State != supervise.StateQueued {
		t.Fatalf("the queued claim after the boot's two passes is %s, want %s", c.State, supervise.StateQueued)
	}
}

func TestBootLeavesAStaleClaimInATurnRunningAndTheEndAskedAfterItEndsIt(t *testing.T) {
	t.Parallel()
	sup, _ := newPluginSupervisor(t, 24, true)
	project, _ := claim.ProjectToken("legion")
	token, _ := claim.NewToken(project, "LEGION-1", claim.RoleImplementer)
	now := time.Now()
	c := supervise.Claim{
		Token: token, Project: project, Tree: "LEGION-1", Issue: "LEGION-1", Role: claim.RoleImplementer,
		Generation: 1, State: supervise.StateWorking, Session: "ses_impl", SessionFile: "/sessions/impl.jsonl",
		PluginContract: 1, Locator: pluginTestLocator(token), LastTurnStart: now.Add(-time.Minute),
		Pending: &supervise.Delivery{ID: "outbox:next-work", Task: "implement the plan", QueuedAt: now,
			MinPluginContract: 24},
	}
	var posts atomic.Int64
	sup.beforeDecision = func(_ claim.Token, ev supervise.Event) {
		if _, stale := ev.(supervise.StalePlugin); stale {
			posts.Add(1)
		}
	}
	if _, err := sup.restore(context.Background(), []supervise.Claim{c}); err != nil {
		t.Fatalf("restore: %v", err)
	}
	m, ok := sup.Machine(token)
	if !ok {
		t.Fatal("the claim is not supervised")
	}
	if err := m.Handle(context.Background(), supervise.RequestEnd{Claim: token}); !errors.Is(err, supervise.ErrInTurn) {
		t.Fatalf("end mid-turn = %v, want ErrInTurn", err)
	}
	s := &supervision{log: quietLogger(), supervisor: sup, claims: []supervise.Claim{c}, plan: plan{pluginRelaunchable: true}}

	s.refreshStalePlugins(context.Background(), s.claims, "boot")

	handled := make(chan struct{})
	sup.drained(token, handled)
	testwait.ReceiveWithin(t, 30*time.Second, "the claim's machine to take the boot pass's post", "a decision has not ended", handled)
	if got := posts.Load(); got != 1 {
		t.Fatalf("the boot pass posted the claim %d times, want once for its marked pending work", got)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", m.Wait)
	if held := m.Claim(); held.State != supervise.StateWorking {
		t.Fatalf("the claim after the boot pass = %s, want it left %s: its turn is not the boot pass's to cut",
			held.State, supervise.StateWorking)
	}

	if err := m.Handle(context.Background(), supervise.StreamTurnEnd{Claim: token}); err != nil {
		t.Fatalf("the turn ended: %v", err)
	}

	testwait.Returns(t, "the machine's decisions in flight to end", m.Wait)
	if err := m.Handle(context.Background(), supervise.RequestEnd{Claim: token}); err != nil {
		t.Fatalf("the end asked again after the turn = %v, want the session ended", err)
	}
	testwait.Eventually(t, "the end asked after the turn to end the stale claim", func() bool {
		return m.Claim().State == supervise.StateQueued
	})
	if final := m.Claim(); final.Budgets != (supervise.Budgets{}) || final.Session != "ses_impl" {
		t.Fatalf("the ended claim = budgets %+v on %q, want zero budgets and its session kept", final.Budgets, final.Session)
	}
}

func TestAKubernetesDaemonWithNoPluginSourceRelaunchesNothing(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	cfg := testConfig(t)
	cfg.PostgresDSN = pool.Config().ConnString()
	no := false
	rt := fake.NewRuntime()
	o := fakeRuntime(rt, &built{})
	o.pluginRelaunchable = &no
	logs := &syncBuffer{}
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	token, err := claim.NewToken(project, "LEGION-1", claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	putClaim(t, cfg, supervise.Claim{
		Token: token, Project: project, Tree: "LEGION-1", Issue: "LEGION-1", Role: claim.RoleImplementer,
		Generation: 1, State: supervise.StateReady, Session: "ses_impl", SessionFile: "/sessions/impl.jsonl",
		PluginContract: 1, Locator: pluginTestLocator(token),
	})
	floor := api.DaemonAPIVersion()
	if err := openOutboxStore(t, pool).PutDelivery(t.Context(), token, supervise.Delivery{
		ID: "outbox:marked-work", Task: "implement the plan", QueuedAt: time.Now(), MinPluginContract: floor,
	}); err != nil {
		t.Fatalf("record marked work: %v", err)
	}

	d := startDaemonLogging(t, cfg, o, jsonLogger(logs))

	lines := loggedLines(t, logs.String(), "supervise: the daemon cannot install a plugin that meets the claim's work")
	if len(lines) != 1 || lines[0]["claim"] != string(token) || lines[0]["registered"] != float64(1) || lines[0]["required"] != float64(floor) {
		t.Fatalf("the no-source log lines = %+v, want one naming %s with registered contract 1 and required contract %d", lines, token, floor)
	}
	if c := d.claim(token); c.Generation != 1 || !claimHeldIn(c, supervise.StateReady, d.stored(token)) || c.Budgets.LaunchFailures != 0 {
		t.Fatalf("the stale claim = %+v, want untouched and uncharged", c)
	}
	if c := storedClaim(t, cfg, token); c.Pending == nil || c.Pending.MinPluginContract != floor || !c.Pending.ConfirmedAt.IsZero() {
		t.Fatalf("the unavailable refresh consumed the marked work: %+v", c.Pending)
	}

	fresh := d.spawn(architect())
	launch := lastLaunch(t, rt, fresh)
	status, body := d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: launch.BootToken, SessionID: "ses_fresh", OmpSessionFile: "/sessions/fresh.jsonl", AgentID: "agent", PluginContract: 1,
	}, false)
	if status != http.StatusOK {
		t.Fatalf("a stale registration with no plugin source = %d %s, want 200 (accepted)", status, body)
	}
	if c := d.claim(fresh); c.PluginContract != 1 || c.Budgets.LaunchFailures != 0 {
		t.Fatalf("the freshly registered stale claim = %+v, want pluginContract 1 recorded and uncharged", c)
	}
}

func jsonLogger(buf *syncBuffer) *slog.Logger {
	return slog.New(slog.NewJSONHandler(buf, nil))
}

func TestAnUnmarkedWorkerRegistersAnOlderPluginWithoutRelaunching(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	rt := fake.NewRuntime()
	d := startDaemon(t, cfg, fakeRuntime(rt, &built{}))
	token := d.spawn(architect())
	launch := lastLaunch(t, rt, token)
	var original api.OperatorClaim
	testwait.Eventually(t, "the unmarked worker's launched process", func() bool {
		original = d.claim(token)
		return original.Locator != nil
	})

	status, body := d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: launch.BootToken, SessionID: "ses_architect", OmpSessionFile: "/sessions/architect.jsonl",
		AgentID: "agent", PluginContract: 1,
	}, false)
	c := d.claim(token)
	if status != http.StatusOK || c.Generation != original.Generation || c.Locator == nil ||
		original.Locator == nil || c.Locator.Incarnation != original.Locator.Incarnation || c.PluginContract != 1 ||
		len(resumesOf(rt, token)) != 0 {
		t.Fatalf("unmarked worker registration = %d %s, claim %+v; want the original process at contract 1", status, body, c)
	}
}

func wantStoppedBeforeResumed(t *testing.T, rt *fake.Runtime, stale runtime.Locator) {
	t.Helper()
	stopped, resumed := -1, -1
	for i, call := range rt.Calls() {
		switch {
		case stopped < 0 && call.Method == "Stop" && call.Locator.Claim == stale.Claim && call.Locator.Incarnation == stale.Incarnation:
			stopped = i
		case resumed < 0 && call.Method == "Resume" && call.Spec.Claim == stale.Claim:
			resumed = i
		}
	}
	if stopped < 0 || resumed < 0 || stopped > resumed {
		t.Fatalf("the runtime saw %v, want %s's process %s suspended before its claim's first resume", rt.Methods(), stale.Claim, stale.Incarnation)
	}
}

func TestAnUnmarkedControllerRegistersAnOlderPluginWithoutRelaunching(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	cfg.ControllerLaunch = config.ControllerLaunchDaemon
	rt := fake.NewRuntime()
	var record built
	d := startDaemon(t, cfg, fakeRuntime(rt, &record))
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	token := claim.ControllerToken(project)
	launch := controllerLaunched(t, rt, token)

	status, body := d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: launch.BootToken, SessionID: "ses_controller", OmpSessionFile: "/sessions/controller.jsonl",
		AgentID: "ses_controller", PluginContract: 1,
	}, false)

	c := d.claim(token)
	if status != http.StatusOK || c.Generation != launch.Generation || c.PluginContract != 1 || len(resumesOf(rt, token)) != 0 {
		t.Fatalf("unmarked controller registration = %d %s, claim %+v; want the original launch at contract 1", status, body, c)
	}
}

func TestARelaunchedProcessStillStaleIsChargedUntilWorkerDied(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	ctx := context.Background()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"}
	putOutboxIssue(t, pool, records, issue)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutPhase(ctx, tx, record.PhaseRow{Issue: issue.Key, Role: claim.RolePlanner, Claim: "planner", HandoffRecord: "plan-1", HandoffVersion: 1})
	}); err != nil {
		t.Fatal(err)
	}
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.PluginContract = 24
	sup.deps.PluginRelaunchable = true
	sup.deps.Limits.LaunchFailures = 2
	sup.deps.StepStands = (&workflowRuntime{pool: pool, records: records}).stepStands
	engine := workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	sup.OnDurableState((&workflowRuntime{pool: pool, records: records, handlers: []intake.Handler{engine}, log: quietLogger(), limits: sup.deps.Limits}).claimDurableState)
	planner, err := claim.NewToken("legion", issue.Key, claim.RolePlanner)
	if err != nil {
		t.Fatal(err)
	}
	machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: planner, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: claim.RolePlanner, State: supervise.StateQueued})
	if err != nil {
		t.Fatal(err)
	}
	conn := fake.NewConn()
	sup.deps.Conns.(*fake.Conns).Register(planner, conn)
	if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: planner}); err != nil {
		t.Fatalf("spawn the planner: %v", err)
	}

	register := func() error {
		return machine.Handle(ctx, supervise.RequestRegister{
			Claim: planner, Generation: machine.Claim().Generation, Session: "ses-plan", SessionFile: "/tmp/plan.jsonl",
			CapabilityHash: []byte("planner-capability"), PluginContract: 1,
		})
	}
	wantStale := func(err error) {
		t.Helper()
		var refusal claim.Refusal
		if !errors.As(err, &refusal) {
			t.Fatalf("register = %v, want the stale-plugin refusal", err)
		}
	}

	wantStale(register())
	if got := machine.Claim().State; got != supervise.StateLaunching {
		t.Fatalf("after the first stale registration the planner is %s, want launching", got)
	}
	wantStale(register())
	if got := machine.Claim().Budgets.LaunchFailures; got != 1 {
		t.Fatalf("launchFailures after the second stale registration = %d, want 1", got)
	}
	wantStale(register())
	failed := machine.Claim()
	if failed.State != supervise.StateFailed {
		t.Fatalf("after its relaunches ran out the planner is %s, want failed", failed.State)
	}
	if calls := rt.CallsOf("Resume"); len(calls) != 2 {
		t.Fatalf("Resume calls = %d, want 2: the first stale registration's uncharged relaunch and the second's charged one; the third's charge ends the claim in failed instead", len(calls))
	}

	died := record.Notice{Kind: "worker-died", Role: claim.RolePlanner, Phase: phase.Implementing,
		Reason: "the planner does not work LEGION-208's phase implementing; nothing is held",
		Failure: &record.NoticeFailure{Cause: string(supervise.CauseStalePlugin), Detail: failed.Failure,
			LaunchFailures: record.FailureBudget{Count: 2, Limit: 2}, Deaths: record.FailureBudget{Limit: 2},
			PromptFailures: record.FailureBudget{Limit: 2}, PromptRetires: record.FailureBudget{Limit: 2}}}
	var notices []record.OutboxPayload
	testwait.Eventually(t, "the architect to be told of the finished planner's failure", func() bool {
		notices = nil
		rows, err := pool.Query(ctx, "select id, kind, issue, payload from outbox where kind in ('notice', 'controller_notice') order by id")
		if err != nil {
			t.Fatalf("read the notice rows: %v", err)
		}
		defer rows.Close()
		for rows.Next() {
			var row record.OutboxRow
			if err := rows.Scan(&row.ID, &row.Kind, &row.Issue, &row.Payload); err != nil {
				t.Fatalf("scan a notice row: %v", err)
			}
			payload, err := record.DecodeOutboxPayload(row)
			if err != nil {
				t.Fatalf("decode notice row %d: %v", row.ID, err)
			}
			notices = append(notices, payload)
		}
		return len(notices) > 0
	})
	if len(notices) != 1 || !reflect.DeepEqual(notices[0], record.OutboxPayload(died)) {
		t.Fatalf("notices = %+v, want the one worker-died %+v", notices, died)
	}
}

func TestPrepareResolvesThePluginPairFromTheConfiguration(t *testing.T) {
	t.Parallel()
	t.Run("kubernetes, the file names a pair", func(t *testing.T) {
		cfg := kubernetesConfig(t, "https://127.0.0.1:1")
		cfg.EnvoyTokenFile = filepath.Join(t.TempDir(), "envoy-token")
		if err := os.WriteFile(cfg.EnvoyTokenFile, []byte("envoy-bearer\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg.NatsNkeySeedFile = testnkeys.SeedFile(t, testnkeys.UserSeed(t))
		cfg.Runtime.Kubernetes.Plugins = &config.PluginsConfig{PiLegion: "9.7.0", PiEnvoy: "9.6.1"}

		p, err := prepare(cfg, quietLogger(), overrides{environ: []string{}})
		if err != nil {
			t.Fatalf("prepare: %v", err)
		}
		want := &runtime.PluginInstall{PiLegion: "9.7.0", PiEnvoy: "9.6.1", Contract: api.DaemonAPIVersion()}
		if p.plugins == nil || *p.plugins != *want || p.pluginsSource != "legion.yaml" || !p.pluginRelaunchable {
			t.Fatalf("plugins = %+v, source %q, relaunchable %t; want %+v, \"legion.yaml\", true", p.plugins, p.pluginsSource, p.pluginRelaunchable, want)
		}
	})
	t.Run("kubernetes, the file names none", func(t *testing.T) {
		cfg := kubernetesConfig(t, "https://127.0.0.1:1")
		cfg.EnvoyTokenFile = filepath.Join(t.TempDir(), "envoy-token")
		if err := os.WriteFile(cfg.EnvoyTokenFile, []byte("envoy-bearer\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg.NatsNkeySeedFile = testnkeys.SeedFile(t, testnkeys.UserSeed(t))

		p, err := prepare(cfg, quietLogger(), overrides{environ: []string{}})
		if err != nil {
			t.Fatalf("prepare: %v", err)
		}
		if p.plugins != nil || p.pluginsSource != "" || p.pluginRelaunchable {
			t.Fatalf("plugins = %+v, source %q, relaunchable %t; want nil, \"\", false", p.plugins, p.pluginsSource, p.pluginRelaunchable)
		}
	})
}

func TestResolvedPlugins(t *testing.T) {
	t.Parallel()
	k9 := &config.PluginsConfig{PiLegion: "9.7.0", PiEnvoy: "9.6.1"}
	for _, tc := range []struct {
		name       string
		kubernetes *config.Kubernetes
		wantPair   *runtime.PluginInstall
		wantSource string
	}{
		{"tmux (no kubernetes block)", nil, nil, ""},
		{"kubernetes, no plugins", &config.Kubernetes{}, nil, ""},
		{"kubernetes, the file's pair", &config.Kubernetes{Plugins: k9}, &runtime.PluginInstall{PiLegion: "9.7.0", PiEnvoy: "9.6.1", Contract: api.DaemonAPIVersion()}, "legion.yaml"},
		{"kubernetes, the binary's pair", &config.Kubernetes{Plugins: k9, PluginsFromBinary: true}, &runtime.PluginInstall{PiLegion: "9.7.0", PiEnvoy: "9.6.1", Contract: api.DaemonAPIVersion()}, "binary"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.Config{Runtime: config.Runtime{Kubernetes: tc.kubernetes}}
			pair, source := ResolvedPlugins(cfg)
			if (pair == nil) != (tc.wantPair == nil) || (pair != nil && *pair != *tc.wantPair) || source != tc.wantSource {
				t.Fatalf("ResolvedPlugins = %+v, %q; want %+v, %q", pair, source, tc.wantPair, tc.wantSource)
			}
		})
	}
}

func TestLogPlugins(t *testing.T) {
	t.Parallel()
	var buf syncBuffer
	logPlugins(jsonLogger(&buf), &runtime.PluginInstall{PiLegion: "9.7.0", PiEnvoy: "9.6.1", Contract: api.DaemonAPIVersion()}, "legion.yaml")
	if got := buf.String(); !strings.Contains(got, `"msg":"daemon: stale-plugin relaunches install"`) || !strings.Contains(got, `"piLegion":"9.7.0"`) ||
		!strings.Contains(got, `"piEnvoy":"9.6.1"`) || !strings.Contains(got, `"source":"legion.yaml"`) {
		t.Fatalf("logPlugins with a pair wrote %q", got)
	}
	buf.Reset()
	const credential = "madeUpPluginUser0123:madeUpPluginPassword0123"
	privateURL := "https://" + credential + "@cache.example/pi-legion.tgz?X-Amz-Signature=madeUpSignature0123"
	logPlugins(jsonLogger(&buf), &runtime.PluginInstall{PiLegion: privateURL, PiEnvoy: "9.6.1", Contract: api.DaemonAPIVersion()}, "legion.yaml")
	got := buf.String()
	if want := `"piLegion":"` + api.PluginSourceOf(privateURL) + `"`; !strings.Contains(got, want) {
		t.Fatalf("logPlugins with a private tarball URL wrote %q, want %s, its piLegion as the state shows it", got, want)
	}
	for _, secret := range []string{credential, "madeUpSignature0123"} {
		for i := 0; i+10 <= len(secret); i++ {
			if strings.Contains(got, secret[i:i+10]) {
				t.Fatalf("logPlugins with a private tarball URL wrote %q, which holds %q of its credential", got, secret[i:i+10])
			}
		}
	}
	buf.Reset()
	logPlugins(jsonLogger(&buf), nil, "")
	if got := buf.String(); !strings.Contains(got, `"level":"WARN"`) || !strings.Contains(got, "this daemon knows no plugin versions to relaunch a stale process onto; set runtime.kubernetes.plugins") {
		t.Fatalf("logPlugins with no pair wrote %q", got)
	}
}
