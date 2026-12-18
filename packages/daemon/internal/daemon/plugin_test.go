package daemon

// A process on a plugin contract this daemon does not speak — re-adopted at boot on another
// contract (or none), or registering stale after its own relaunch — is relaunched onto the current
// plugin and, for a registration, refused in words. The boot tests that pin the contract comparison
// itself (relaunched onto another contract, or left alone on the daemon's own) boot the real daemon
// (startDaemonLogging) over claims seeded in the store first (seedWorkflowTree): what they pin is
// what the daemon's own boot does with claims it loaded from the store itself, not a bare
// supervisor's. The still-launching and held-suspension boot cases drive refreshStalePlugins
// directly over a bare supervisor (no store, no HTTP) instead: the same construction outbox_test.go's
// newOutboxSupervisor uses, since what they pin needs no store round-trip. The registration tests
// drive the real HTTP route, since what they pin is the 409 body an agent and an operator read.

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
	"strconv"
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
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnkeys"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// newPluginSupervisor is a bare supervisor over the fake runtime, deps set for the stale-plugin
// trigger: contract is the daemon's own (supervise.Deps.PluginContract) and relaunchable its
// PluginRelaunchable — the registration path's own switch (staleRegistration); the boot pass reads
// s.plan.pluginRelaunchable instead, which the boot tests below set on the bare *supervision they
// build around this supervisor. Its start moment is now (supervise.Deps.Started), so a claim seeded
// in a turn that began before it is one the machine holds a posted relaunch for.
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
		Started:            time.Now(),
	}
	t.Cleanup(sup.stop)
	return sup, rt
}

func pluginTestLocator(token claim.Token) *runtime.Locator {
	return &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: token, Incarnation: "4242:1", Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%1"}}
}

// The lines the stale-plugin lane writes of a claim: its relaunch as it is raised, and the
// relaunch it holds for the claim's turn to end.
const (
	staleRelaunchMessage = "supervise: the process speaks another plugin contract; relaunching it onto the current plugin"
	staleHoldMessage     = "supervise: the process speaks another plugin contract; its relaunch waits for the agent's turn to end"
)

// loggedOf is every line of the daemon's JSON log logs whose message is msg and whose claim is
// token.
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

// awaitHeldForTurn waits until token's machine holds its stale-plugin relaunch for the end of the
// turn it is in, which is what its machine decides of the boot pass's post, and answers the line.
func awaitHeldForTurn(t *testing.T, logs *syncBuffer, token claim.Token) map[string]any {
	t.Helper()
	var held []map[string]any
	testwait.Eventually(t, "the relaunch of "+string(token)+" to wait for its turn's end", func() bool {
		held = loggedOf(t, logs, staleHoldMessage, token)
		return len(held) > 0
	})
	return held[0]
}

// staleShim is the shim of a pane an earlier daemon launched, saying hello with bootToken over the
// worker stream of the daemon that built record, and answering the protocol's negotiation and the
// state probe on its own goroutine from then on, streaming while inTurn holds (shim.inTurn), which
// the turn's own agent_start and agent_end move.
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

// staleBoot is what a daemon on an earlier plugin contract left in the store for a boot on a new
// one (seedStaleBoot): on one tree, an idle claim, and a claim in a turn that began an hour before
// the boot with no task pending, each recording a live tmux process on plugin contract 0 and the
// boot token its pane's shim says hello with; and the project controller's claim, ready on
// contract 0.
type staleBoot struct {
	controller, idle, working       claim.Token
	idleBootToken, workingBootToken string
}

// seedStaleBoot seeds cfg's store with a staleBoot.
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
	// The controller's launch ran the rebuilt role profile, so the keeper finds no address of
	// another profile to repoint (controllerKeeper.compareProfile).
	putClaim(t, cfg, supervise.Claim{Token: seed.controller, Project: project, Role: claim.RoleController, Generation: 1,
		State: supervise.StateReady, Session: "ses_controller", SessionFile: filepath.Join(cfg.StateDir, "controller.jsonl"),
		PluginContract: 0, Locator: pluginTestLocator(seed.controller), LaunchProfile: runtime.RebuiltRoleProfile})
	return seed
}

// At a boot on a new plugin contract the daemon relaunches the controller it manages at once, holds
// the relaunch of a session in a turn that began before the boot for that turn's end, and
// relaunches no idle session: an idle session moves to the current plugin with the next task the
// daemon hands it. Driven through a real daemon boot over claims seeded in the store, read by the
// lines the relaunches write.
func TestABootOnANewContractRelaunchesTheControllerAndAWorkingSessionAtItsTurnsEndAndNoIdleSession(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	cfg := testConfig(t)
	cfg.PostgresDSN = pool.Config().ConnString()
	cfg.ControllerLaunch = config.ControllerLaunchDaemon
	seed := seedStaleBoot(t, cfg)
	rt := fake.NewRuntime()
	record := &built{}
	logs := &syncBuffer{}

	startDaemonLogging(t, cfg, fakeRuntime(rt, record), jsonLogger(logs))

	var controller []map[string]any
	testwait.Eventually(t, "the controller's relaunch at the boot", func() bool {
		controller = loggedOf(t, logs, staleRelaunchMessage, seed.controller)
		return len(controller) > 0
	})
	if len(controller) != 1 || controller[0]["trigger"] != "boot" {
		t.Fatalf("the controller's relaunch lines are %v, want one raised by the boot", controller)
	}
	if held := awaitHeldForTurn(t, logs, seed.working); held["trigger"] != "boot" {
		t.Fatalf("the working session's hold line is %v, want the boot's", held)
	}
	for _, token := range []claim.Token{seed.working, seed.idle} {
		if lines := loggedOf(t, logs, staleRelaunchMessage, token); len(lines) != 0 {
			t.Fatalf("the boot relaunched %s (%v), want only the controller relaunched at the boot", token, lines)
		}
	}

	staleShim(t, record, seed.workingBootToken, true).send(shimwire.AgentEnd{})

	testwait.Eventually(t, "the working session's relaunch at its turn's end", func() bool {
		return len(resumesOf(rt, seed.working)) == 1
	})
	if lines := loggedOf(t, logs, staleRelaunchMessage, seed.working); len(lines) != 1 || lines[0]["trigger"] != "boot" {
		t.Fatalf("the working session's relaunch lines are %v, want the one the boot's post held for its turn", lines)
	}
	if lines := loggedOf(t, logs, staleRelaunchMessage, seed.idle); len(lines) != 0 || len(resumesOf(rt, seed.idle)) != 0 {
		t.Fatalf("the idle session was relaunched (%v), want it left on its plugin until its next task", lines)
	}
}

// A daemon that leaves the controller to its operator (`controller: operator`) relaunches no
// session at a boot on a new contract: the controller's claim an earlier daemon left is stopped,
// the idle session waits for its next task, and the session in a turn waits for that turn's end.
func TestABootWithNoControllerOfItsOwnRelaunchesNoIdleSession(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	cfg := testConfig(t)
	cfg.PostgresDSN = pool.Config().ConnString()
	seed := seedStaleBoot(t, cfg)
	rt := fake.NewRuntime()
	logs := &syncBuffer{}

	d := startDaemonLogging(t, cfg, fakeRuntime(rt, &built{}), jsonLogger(logs))

	awaitHeldForTurn(t, logs, seed.working)
	if c := storedClaim(t, cfg, seed.controller); c.State != supervise.StateRetired {
		t.Fatalf("the controller's claim an earlier daemon left is %s, want it retired: this daemon runs no controller", c.State)
	}
	if lines := loggedLines(t, logs.String(), staleRelaunchMessage); len(lines) != 0 {
		t.Fatalf("the boot relaunched %v, want no session relaunched", lines)
	}
	if resumes := rt.CallsOf("Resume"); len(resumes) != 0 {
		t.Fatalf("the boot resumed %v, want nothing", resumes)
	}
	if c := d.claim(seed.idle); c.State != string(supervise.StateIdle) || c.Generation != 1 {
		t.Fatalf("the idle session is %s at generation %d, want it left idle at 1", c.State, c.Generation)
	}
}

// A turn an Envoy message starts on an idle stale session after the boot runs on the old plugin: a
// sweep while it runs posts nothing for it, since the turn began after the daemon started and
// carries no task, and its end relaunches nothing. The session moves to the current plugin with
// its next task.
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

	awaitHeldForTurn(t, logs, seed.working)
	if lines := loggedOf(t, logs, staleRelaunchMessage, seed.idle); len(lines) != 0 {
		t.Fatalf("the boot relaunched the idle session (%v), want it left for its next task", lines)
	}
	sh := staleShim(t, record, seed.idleBootToken, false)
	sh.send(shimwire.AgentStart{})
	testwait.Eventually(t, "the message turn to put the idle session to work", func() bool {
		return d.claim(seed.idle).State == string(supervise.StateWorking)
	})
	swept := len(rt.CallsOf("ReconcileOrphans"))
	testwait.Eventually(t, "a whole sweep while the message turn runs", func() bool {
		return len(rt.CallsOf("ReconcileOrphans")) >= swept+2
	})

	sh.send(shimwire.AgentEnd{})

	testwait.Eventually(t, "the message turn's end", func() bool {
		return d.claim(seed.idle).State != string(supervise.StateWorking)
	})
	if c := d.claim(seed.idle); c.State != string(supervise.StateIdle) || c.Generation != 1 {
		t.Fatalf("after its message turn the session is %s at generation %d, want it idle at 1", c.State, c.Generation)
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

// A restart on the same build while an Envoy message's turn runs on a stale session: the new
// process's boot pass posts the session, since that turn began before this process started, and
// the turn's end relaunches it, as any turn in flight at a boot on a new contract is.
func TestARestartDuringAMessageTurnOnAStaleSessionRelaunchesItAtThatTurnsEnd(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	cfg := testConfig(t)
	cfg.PostgresDSN = pool.Config().ConnString()
	seed := seedStaleBoot(t, cfg)
	first := &built{}
	firstLogs := &syncBuffer{}
	d := startDaemonLogging(t, cfg, fakeRuntime(fake.NewRuntime(), first), jsonLogger(firstLogs))
	awaitHeldForTurn(t, firstLogs, seed.working)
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
	startDaemonLogging(t, cfg, fakeRuntime(rt, second), jsonLogger(logs))

	if held := awaitHeldForTurn(t, logs, seed.idle); held["trigger"] != "boot" {
		t.Fatalf("the restart's hold line of the session is %v, want the boot's", held)
	}
	if lines := loggedOf(t, logs, staleRelaunchMessage, seed.idle); len(lines) != 0 {
		t.Fatalf("the restart relaunched the session mid-turn (%v), want its relaunch held for the turn", lines)
	}

	staleShim(t, second, seed.idleBootToken, true).send(shimwire.AgentEnd{})

	testwait.Eventually(t, "the session's relaunch at its turn's end", func() bool {
		return len(resumesOf(rt, seed.idle)) == 1
	})
	if lines := loggedOf(t, logs, staleRelaunchMessage, seed.idle); len(lines) != 1 || lines[0]["trigger"] != "boot" {
		t.Fatalf("the session's relaunch lines are %v, want the one the restart's boot held for its turn", lines)
	}
}

// A claim re-adopted at boot in a turn that began before the boot, on another plugin contract than
// the daemon's own — recorded 0, as every claim is at the first boot on this release, or an
// earlier daemon's own number — is posted by the boot pass (refreshStalePlugins), and its machine
// holds the relaunch for the turn's end. That end relaunches it onto the current plugin, charged
// nothing, on its recorded session. Driven through a real daemon boot over claims seeded in the
// store (seedWorkflowTree), whose panes' shims end the turns.
//
// The fake runtime refuses a Resume over a previous process nothing stopped, as the tmux runtime's
// Resume does once its stop grace is spent (fake.Runtime.RefuseRunningPrevious): the relaunch
// replaces a process that still runs, so it stops that process before its start, and its first
// start comes up, charged no launch failure.
func TestRunRelaunchesAClaimInATurnOnAnotherPluginContractAtItsEndChargingNothing(t *testing.T) {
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
			BootTokenHash: supervise.HashBootToken(bootTokens[token])}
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
			return len(resumesOf(rt, token)) == 1 && loc != nil && loc.Incarnation != stale.Incarnation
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

// A boot relaunch the launch path itself refuses — a tree lifecycle cleanup already reserved, here
// — leaves the claim exactly as it found it: refreshPlugin's own checkLaunch runs before the Warn,
// the PluginRelaunchFor mark, and the turn's interruption, so the refused attempt changes nothing,
// and logs no relaunching line while the refusal lasts. The orphan sweep is the one periodic pass
// that already reads every claim, so once the refusal clears the claim relaunches at the next sweep
// without a restart. A current claim seeded beside it is never touched.
//
// The stale claim is the controller the daemon launches, which the pass relaunches where it finds
// it: an idle worker is relaunched by its next task and one in a turn at that turn's end
// (supervise.RelaunchesWithoutATask), so neither would ask the launch path at a sweep. Its launch
// ran the rebuilt role profile, so the controller's keeper asks no repoint of its own.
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

// A claim re-adopted at boot already on the daemon's own contract is left alone: nothing is
// relaunched, and no line is logged. Driven through a real daemon boot like the relaunch case above;
// a second seeded claim, in a turn on another contract that began before the boot, proves the boot
// pass ran at all once its relaunch is held for that turn, so the untouched claim's silence is not
// just a lucky race against a pass that never happened.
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
			PluginContract: api.DaemonAPIVersion(), Locator: pluginTestLocator(current)},
		supervise.Claim{Token: stale, Project: project, Tree: root, Issue: root, Role: claim.RoleImplementer,
			Generation: 1, State: supervise.StateWorking, Session: "ses_implementer", SessionFile: filepath.Join(cfg.StateDir, "implementer.jsonl"),
			PluginContract: 0, Locator: pluginTestLocator(stale), LastTurnStart: time.Now().Add(-time.Hour)},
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
	if final := d.claim(current); final.Generation != 1 || final.State != string(supervise.StateReady) {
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

// A claim still launching, its registration not yet arrived, is left to that registration: the
// boot pass never posts it the stale-plugin event, whatever its recorded contract.
func TestBootLeavesALaunchingClaimToItsRegistration(t *testing.T) {
	t.Parallel()
	sup, rt := newPluginSupervisor(t, 24, true)
	project, _ := claim.ProjectToken("legion")
	token, _ := claim.NewToken(project, "LEGION-1", claim.RoleImplementer)
	c := supervise.Claim{
		Token: token, Project: project, Tree: "LEGION-1", Issue: "LEGION-1", Role: claim.RoleImplementer,
		Generation: 1, State: supervise.StateLaunching, PluginContract: 0, Locator: pluginTestLocator(token),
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
	m.Wait()
	if final := m.Claim(); final.Generation != 1 || final.State != supervise.StateLaunching {
		t.Fatalf("claim after the boot pass = %+v, want untouched", final)
	}
	if calls := rt.Methods(); len(calls) > 0 {
		t.Fatalf("asked the runtime %v, want nothing", calls)
	}
}

// Every claim a previous daemon left in a plugin update round leaves it at this boot, whatever
// its state, and a live one the stale-plugin lane relaunches without a task — here one in a turn
// that began before this daemon started — is posted by the lane in that same pass (endPluginRounds,
// refreshStalePlugins), so its machine holds the relaunch for that turn's end. Nothing of this
// release opens a plugin round and nothing of it carries one — the sweep reads pod rounds alone
// (reconcilePodUpdates) — so a round left standing would hold the claim's next task behind it for
// as long as the claim lives.
//
// The two halves are one pass because the order of the posts decides them: the de-round pass
// runs first, one machine's inbox is FIFO (supervisor.inbox), and the refresh pass's skip is by
// round kind rather than by "in a round at all" (staleForTheLane, InPodRound), so the live claim
// is posted its StalePlugin behind its own end at this boot rather than a sweep later. The
// de-round pass reads the claims the boot restored, and the refresh pass reads each claim as its
// machine last published it, which shows the round until that machine has decided the end posted
// a moment before: both can read the round still standing, which is exactly why the skip has to
// be by kind. The live claim's feed holds its end until the refresh pass has posted, so this test
// reads the round standing at both passes every time.
//
// The suspended claim is driven beside it because the boot posts for every claim in a round,
// not only the live ones: its round is as durable as a live one's, and nothing but this end
// would ever take it off. It is left suspended, as the lane leaves every claim with no process
// to replace (supervise's refreshPlugin reads HoldsCapability).
//
// The negative controls are one each: the de-round pass dropped from supervision.start, which
// leaves both rounds standing, and the refresh pass's skip put back to `c.UpdateRound != ""`,
// which posts the live claim nothing, so its turn's end relaunches nothing. Both are read where
// this test asks for the round, the post and the resume.
func TestBootTakesEveryClaimOutOfItsPluginRoundAndRefreshesTheLiveOne(t *testing.T) {
	t.Parallel()
	sup, rt := newPluginSupervisor(t, 24, true)
	project, _ := claim.ProjectToken("legion")
	live, _ := claim.NewToken(project, "LEGION-1", claim.RoleImplementer)
	suspended, _ := claim.NewToken(project, "LEGION-1", claim.RoleTester)
	round := supervise.PluginRoundPrefix + "24"
	now := time.Now()
	inRound := func(token claim.Token, role claim.Role, state supervise.ClaimState, loc *runtime.Locator) supervise.Claim {
		return supervise.Claim{
			Token: token, Project: project, Tree: "LEGION-1", Issue: "LEGION-1", Role: role,
			Generation: 1, State: state, Session: "ses_" + string(role), SessionFile: "/sessions/" + string(role) + ".jsonl",
			PluginContract: 23, Locator: loc,
			// The round the earlier daemon opened and the worker answered, with the task the
			// claim was handed next waiting behind it.
			UpdateRound: round, UpdateReasons: "plugin", UpdateOpenedAt: &now, UpdateSignalledAt: &now,
			Pending: &supervise.Delivery{ID: "outbox:" + string(token), Task: "implement the plan", QueuedAt: now},
		}
	}
	// The live claim is in a turn that began before this daemon started; the suspended claim
	// records no process: a suspension lets its own go (supervise's letGo).
	working := inRound(live, claim.RoleImplementer, supervise.StateWorking, pluginTestLocator(live))
	working.LastTurnStart = now.Add(-time.Minute)
	claims := []supervise.Claim{working, inRound(suspended, claim.RoleTester, supervise.StateSuspended, nil)}
	// The live claim's end waits on its feed until the refresh pass has posted, so that pass reads
	// the round still standing on the claim as published (refreshStalePlugins, Published).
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
	s := &supervision{log: jsonLogger(logs), supervisor: sup, claims: claims, plan: plan{pluginRelaunchable: true, started: now}}

	s.endPluginRounds(s.claims)
	s.refreshStalePlugins(context.Background(), s.claims, "boot")
	letEndsGo()

	for _, token := range []claim.Token{live, suspended} {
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
	m.Wait()
	if c := m.Claim(); c.State != supervise.StateLaunching {
		t.Fatalf("the live claim after its turn's end is %s, want %s", c.State, supervise.StateLaunching)
	}
	if calls := resumesOf(rt, suspended); len(calls) != 0 {
		t.Fatalf("resumed the suspended claim %v, want it left suspended: it has no process to replace", calls)
	}
	sus, _ := sup.Machine(suspended)
	sus.Wait()
	if c := sus.Claim(); c.State != supervise.StateSuspended {
		t.Fatalf("the suspended claim after the boot's two passes is %s, want %s", c.State, supervise.StateSuspended)
	}
}

// A stale claim found in a task's turn that began before this daemon started, with a suspension
// held for that turn (the workflow asked to suspend it, and the machine is waiting for the turn to
// end), is posted by the boot pass and left running, and the turn's end runs that suspension
// rather than a relaunch: the process the relaunch would have replaced is stopped there anyway,
// charged nothing, and no pod is launched only to be suspended on the hold's own retry. The boot
// pass must not cut the turn to get there — a worker below the contract that introduced
// ready_for_update cannot be asked to push first, so what it had not pushed would go with the turn
// (supervise's holdStaleRelaunch).
func TestBootSuspendsAStaleClaimWhoseSuspensionIsHeldAtItsTurnsEnd(t *testing.T) {
	t.Parallel()
	sup, rt := newPluginSupervisor(t, 24, true)
	project, _ := claim.ProjectToken("legion")
	token, _ := claim.NewToken(project, "LEGION-1", claim.RoleImplementer)
	now := time.Now()
	c := supervise.Claim{
		Token: token, Project: project, Tree: "LEGION-1", Issue: "LEGION-1", Role: claim.RoleImplementer,
		Generation: 1, State: supervise.StateWorking, Session: "ses_impl", SessionFile: "/sessions/impl.jsonl",
		PluginContract: 1, Locator: pluginTestLocator(token), LastTurnStart: now.Add(-time.Minute),
		Pending: &supervise.Delivery{ID: "delivery-1", Task: "implement the plan", QueuedAt: now, DeliveredAt: now, ConfirmedAt: now},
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
	if err := m.Handle(context.Background(), supervise.RequestSuspend{Claim: token, By: supervise.SuspendedByOperator}); !errors.Is(err, supervise.ErrSuspendHeld) {
		t.Fatalf("suspend mid-turn = %v, want ErrSuspendHeld", err)
	}
	s := &supervision{log: quietLogger(), supervisor: sup, claims: []supervise.Claim{c}, plan: plan{pluginRelaunchable: true, started: now}}

	s.refreshStalePlugins(context.Background(), s.claims, "boot")

	handled := make(chan struct{})
	sup.drained(token, handled)
	testwait.ReceiveWithin(t, 30*time.Second, "the claim's machine to take the boot pass's post", "a decision has not ended", handled)
	if got := posts.Load(); got != 1 {
		t.Fatalf("the boot pass posted the claim %d times, want once: its turn began before the daemon started", got)
	}
	m.Wait()
	if held := m.Claim(); held.State != supervise.StateWorking {
		t.Fatalf("the claim after the boot pass = %s, want it left %s: its turn is not the boot pass's to cut",
			held.State, supervise.StateWorking)
	}

	if err := m.Handle(context.Background(), supervise.StreamTurnEnd{Claim: token}); err != nil {
		t.Fatalf("the turn ended: %v", err)
	}

	testwait.Eventually(t, "the held suspension to end the stale claim", func() bool {
		return m.Claim().State == supervise.StateSuspended
	})
	if final := m.Claim(); final.Budgets != (supervise.Budgets{}) {
		t.Fatalf("budgets after the held suspension ended the claim = %+v, want zero", final.Budgets)
	}
	if calls := rt.CallsOf("Resume"); len(calls) != 0 {
		t.Fatalf("resumed %v, want the held suspension to end it instead", calls)
	}
}

// A Kubernetes daemon that knows no plugin source to relaunch a stale process onto
// (PluginRelaunchable false) posts no stale-plugin event at boot — a stale claim is left running,
// unrelaunched, with one Error line naming the gap — and a stale registration is recorded and
// accepted rather than refused: the degraded mode that keeps the first boot on a release from
// burning every live claim's launch budget before an operator can set runtime.kubernetes.plugins.
// Driven through the supervision option directly (o.pluginRelaunchable): a real Kubernetes runtime
// needs a cluster this pod has none of.
func TestAKubernetesDaemonWithNoPluginSourceRelaunchesNothing(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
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

	d := startDaemonLogging(t, cfg, o, jsonLogger(logs))

	lines := loggedLines(t, logs.String(), "supervise: the process speaks another plugin contract, and this daemon knows no plugin versions to relaunch it onto")
	if len(lines) != 1 || lines[0]["pluginContract"] != float64(1) || lines[0]["daemonApiVersion"] != float64(api.DaemonAPIVersion()) {
		t.Fatalf("the no-source log lines = %+v, want one naming pluginContract 1 and daemonApiVersion %d", lines, api.DaemonAPIVersion())
	}
	if c := d.claim(token); c.Generation != 1 || c.State != string(supervise.StateReady) || c.Budgets.LaunchFailures != 0 {
		t.Fatalf("the stale claim = %+v, want untouched and uncharged", c)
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

// The boot's stale-plugin pass runs once the replay of the facts no daemon applied has finished,
// and the replay runs on a budget of its own because the boot's would end it (run). So the boot's
// budget can be spent by the time the pass reads the plan of a claim's issue, and the pass reads
// it on a context of its own (start). A daemon that cannot relaunch onto a plugin still writes
// its boot-only line for each stale claim an install would move: here a stale prober that the
// plan of its issue defines, so it runs on Oh My Pi, though the deployment's prober runs on Claude
// Code. The boot's budget is spent where the replay ends (settle), as a long replay spends it.
func TestTheBootsStalePluginPassReadsThePlanOnceTheBootsBudgetIsSpent(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	cfg := testConfig(t)
	cfg.PostgresDSN = pool.Config().ConnString()
	cfg.Runtime.Name = "kubernetes"
	cfg.Roles = []config.Role{{Name: "prober", Type: "testing", GitHubApp: config.RoleAppReview}}
	cfg.WorkerBackends = map[claim.Role]runtime.Backend{"prober": runtime.BackendClaude}
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	issue := cfg.Project + "-1"
	c := previousClaim(t, cfg, issue, issue, "prober", supervise.StateIdle)
	c.PluginContract, c.Locator = api.DaemonAPIVersion()-1, pluginTestLocator(c.Token)
	putPreviousRun(t, cfg, previousRun{issues: []record.Issue{runningRoot(issue, phase.Implementing)}, claims: []supervise.Claim{c}})
	st, err := store.Open(context.Background(), cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	putPlanRole(t, st, issue, record.PlanRole{Role: "prober", Type: "testing", Model: "prober-model", Prompt: "# Prober\n\nProbe the change."})

	supervising, stop := context.WithCancel(context.Background())
	rt := fake.NewRuntime()
	sup := newSupervisor(supervising, st, project, cfg.Project, t.TempDir(), quietLogger())
	sup.deps = supervise.Deps{
		Runtime: rt, Conns: fake.NewConns(), Store: st, Specs: outboxSpecs{}, Clock: stillClock{}, Log: quietLogger(),
		Limits:         supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2},
		Timeouts:       supervise.Timeouts{Boot: time.Second, RegistrationIntervals: 2, RPC: time.Second, Probe: time.Second, Stop: time.Second, LaunchBackoff: time.Millisecond},
		PluginContract: api.DaemonAPIVersion(),
		Worker:         func(ctx context.Context) context.Context { return pg.Worker(ctx, pg.ClassSupervise) },
	}
	listener, err := stream.Listen(supervising, "tcp://127.0.0.1:0",
		func(string) (claim.Token, uint64, bool, bool, error) { return "", 0, false, false, nil }, stream.Options{RPCTimeout: time.Second, Log: quietLogger()})
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	claims, err := st.EveryClaimOfProject(context.Background(), project)
	if err != nil {
		t.Fatalf("read the claims: %v", err)
	}
	logs := &syncBuffer{}
	s := &supervision{
		cfg: cfg, log: jsonLogger(logs), plan: plan{project: project, clock: stillClock{}, orphanSweep: time.Hour},
		stream: listener, runtime: rt, supervisor: sup, claims: claims,
		backends: roleBackends(cfg.BackendFor, planRoleOf(st)),
	}
	t.Cleanup(func() {
		stop()
		s.wg.Wait()
		sup.stop()
	})

	boot, spend := context.WithCancel(pg.Track(context.Background(), pg.ClassBoot))
	if err := s.start(boot, func() error { spend(); return nil }); err != nil {
		t.Fatalf("start: %v", err)
	}

	lines := loggedLines(t, logs.String(), supervise.NoPluginSourceMessage)
	if len(lines) != 1 || lines[0]["claim"] != string(c.Token) {
		t.Fatalf("the boot's no-source lines = %+v, want one naming %s, the prober its plan defines on Oh My Pi; the boot logged:\n%s",
			lines, c.Token, logs.String())
	}
}

// jsonLogger writes JSON lines to buf for a test to grep.
func jsonLogger(buf *syncBuffer) *slog.Logger {
	return slog.New(slog.NewJSONHandler(buf, nil))
}

// staleRegistrationGolden is internal/api's golden of the sentence a registration on an older
// plugin contract is refused with, its two contract numbers written {plugin} and {daemon}
// (TestAnIdleStaleSessionsCallsAreServedAndItsRegistrationIsRelaunched writes it).
var staleRegistrationGolden = filepath.Join("..", "api", "testdata", "stale-registration.txt")

// staleRegistrationSentence is that golden's sentence for a registration on contract plugin to
// this daemon.
func staleRegistrationSentence(t *testing.T, plugin int) string {
	t.Helper()
	held, err := os.ReadFile(staleRegistrationGolden)
	if err != nil {
		t.Fatalf("read %s: %v", staleRegistrationGolden, err)
	}
	return strings.NewReplacer("{plugin}", strconv.Itoa(plugin), "{daemon}", strconv.Itoa(api.DaemonAPIVersion())).
		Replace(strings.TrimSuffix(string(held), "\n"))
}

// wantStaleRegistration holds a registration's answer to the 409 whose one sentence is the
// golden's for contract plugin.
func wantStaleRegistration(t *testing.T, status int, body []byte, plugin int) {
	t.Helper()
	var refusal map[string]string
	if status != http.StatusConflict || json.Unmarshal(body, &refusal) != nil || len(refusal) != 1 {
		t.Fatalf("the registration on contract %d = %d %s, want 409 with one sentence", plugin, status, body)
	}
	if want := staleRegistrationSentence(t, plugin); refusal["error"] != want {
		t.Fatalf("the registration on contract %d is refused %q, want %q", plugin, refusal["error"], want)
	}
}

// A process that registers with a plugin contract the daemon does not speak is relaunched at once
// onto the current one — uncharged, the claim's first relaunch for this daemon's contract — and
// the registration itself is refused naming both contracts, the relaunch it starts now, and that a
// session on an older plugin that does not register again is served until its next task.
//
// The relaunch stops the process that registered before its start, which the fake waits out as
// the tmux runtime does (fake.Runtime.RefuseRunningPrevious), and the refusal goes out before
// that stop: the stop is held until the test has read the answer, so a refusal written only once
// the decision ended would come after it. A daemon that answers only then would hold the stop
// for ever, so the hold gives up after refusalWait and the test reads the order it saw.
func TestAStaleRegistrationIsRelaunchedAtOnceChargingNothing(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	rt := fake.NewRuntime()
	rt.RefuseRunningPrevious = true
	d := startDaemon(t, cfg, fakeRuntime(rt, &built{}))
	token := d.spawn(architect())
	launch := lastLaunch(t, rt, token)
	var registered runtime.Locator
	testwait.Eventually(t, "the spawned process", func() bool {
		loc := d.claim(token).Locator
		if loc != nil {
			registered = *loc
		}
		return loc != nil
	})
	answered := make(chan struct{})
	var stoppedAfterAnswer atomic.Bool
	rt.HoldSuspend(func(loc runtime.Locator) {
		if loc.Claim != token {
			return
		}
		select {
		case <-answered:
			stoppedAfterAnswer.Store(true)
		case <-time.After(refusalWait):
		}
	})

	status, body := d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: launch.BootToken, SessionID: "ses_architect", OmpSessionFile: "/sessions/architect.jsonl",
		AgentID: "agent", PluginContract: 1,
	}, false)
	close(answered)

	wantStaleRegistration(t, status, body, 1)
	testwait.Eventually(t, "the uncharged relaunch", func() bool {
		loc := d.claim(token).Locator
		return loc != nil && loc.Incarnation != registered.Incarnation
	})
	if !stoppedAfterAnswer.Load() {
		t.Fatal("the relaunch stopped the process that registered before the refusal reached it, want the refusal first")
	}
	if c := d.claim(token); c.Generation != 2 || c.State != string(supervise.StateLaunching) || c.Budgets.LaunchFailures != 0 {
		t.Fatalf("the claim after the first stale registration is %s at generation %d with budgets %+v, want launching at generation 2, charged nothing",
			c.State, c.Generation, c.Budgets)
	}
	if c := d.claim(token); c.PluginContract != 1 {
		t.Fatalf("recorded pluginContract = %d, want 1", c.PluginContract)
	}
	if resumes := resumesOf(rt, token); len(resumes) != 1 {
		t.Fatalf("resumed %+v, want one resume", resumes)
	}
	wantStoppedBeforeResumed(t, rt, registered)
}

// refusalWait is how long the stale registration's test holds the stop of the process that
// registered for the refusal to reach it: a refusal that goes out first lets the stop go at once,
// and one written only once the decision ended never comes while the stop is held.
const refusalWait = 10 * time.Second

// wantStoppedBeforeResumed fails the test unless rt was asked to Suspend stale before the first
// Resume of stale's claim: the relaunch of a process that still runs stops it before its start.
func wantStoppedBeforeResumed(t *testing.T, rt *fake.Runtime, stale runtime.Locator) {
	t.Helper()
	stopped, resumed := -1, -1
	for i, call := range rt.Calls() {
		switch {
		case stopped < 0 && call.Method == "Suspend" && call.Locator.Claim == stale.Claim && call.Locator.Incarnation == stale.Incarnation:
			stopped = i
		case resumed < 0 && call.Method == "Resume" && call.Spec.Claim == stale.Claim:
			resumed = i
		}
	}
	if stopped < 0 || resumed < 0 || stopped > resumed {
		t.Fatalf("the runtime saw %v, want %s's process %s suspended before its claim's first resume", rt.Methods(), stale.Claim, stale.Incarnation)
	}
}

// The daemon-launched controller's registration is covered the same way as any other claim's.
func TestAStaleControllerRegistrationIsRelaunchedAtOnce(t *testing.T) {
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

	wantStaleRegistration(t, status, body, 1)
	testwait.Eventually(t, "the controller's uncharged relaunch", func() bool {
		c := d.claim(token)
		return c.Generation == 2 && c.State == string(supervise.StateLaunching)
	})
	if c := d.claim(token); c.Budgets.LaunchFailures != 0 {
		t.Fatalf("the controller's first stale registration was charged: %+v", c.Budgets)
	}
}

// A relaunched process that registers still stale — its last relaunch was already made for this
// daemon's contract, and it still did not land on it — is charged as any launch failure is, and
// the claim fails once its launch budget runs out, ending in the worker-died notice the architect
// hears of any failed claim's death. Driven directly over the supervisor and the workflow's own
// terminal hook (outbox_test.go's newOutboxSupervisor and
// TestAFinishedWorkerThatDiesIsRelaunchedAndItsFailureHoldsNothing's own rig), rather than through
// the HTTP route the other registration tests use: the notice is the workflow's own reaction, which
// needs its real store and handlers, not the fake-runtime daemon's.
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
	engine := workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger())
	// The terminal hook carries the deployment's limits into the fact, as the boot's attach does
	// (workflowRuntime.attach), so the notice below names each count against its own limit.
	sup.OnDurableState((&workflowRuntime{pool: pool, records: records, handlers: []intake.Handler{engine}, log: quietLogger(), limits: sup.deps.Limits}).claimDurableState)
	planner, err := claim.NewToken("legion", issue.Key, claim.RolePlanner)
	if err != nil {
		t.Fatal(err)
	}
	machine, _, err := sup.Create(ctx, supervise.Claim{Token: planner, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: claim.RolePlanner, State: supervise.StateQueued}, "")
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

	// The notice names the failure as well as the death: stale_plugin, the sentence the
	// supervisor wrote, and the launch failures at the limit they ran out at, which is what says
	// this planner is not coming back of its own accord (record.NoticeFailure).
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

// prepare() resolves plan.plugins, plan.pluginsSource and plan.pluginRelaunchable from the
// configuration alone: the file's runtime.kubernetes.plugins when set ("legion.yaml"), nil and ""
// when it is not (the daemon knows no pair, and pluginRelaunchable is false under kubernetes);
// tmux is always relaunchable and resolves no pair at all, since the tmux runtime never installs
// one.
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

// ResolvedPlugins is nil, "" without the kubernetes block or without a pair, the file's pair with
// "legion.yaml", and, once main fills Plugins from the binary's linked pair (PluginsFromBinary),
// the same pair with "binary".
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

// logPlugins is the boot's one line: Info naming the pair and its source with a pair, Warn naming
// the gap without one. A source in URL form is logged as the state shows it (api.PluginSourceOf,
// read from the rule, never written out here): a made-up user name, password and signature in a
// private tarball URL's userinfo and query are not.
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
