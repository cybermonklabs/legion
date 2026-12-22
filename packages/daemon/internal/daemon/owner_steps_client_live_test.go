//go:build e2e

// The live proof of the owner's plan through the plugin's own daemon client: the calls the `legion`
// tool makes for register_plan, stop_task and handoff_complete, made by createLegionDaemonClient
// (packages/pi-shared/src/daemon-client.ts) under bun, with grants minted by mintClaimGrant and the
// completion sent by the phase op itself (executePhaseOp, legion-phase-ops.ts), against the whole
// daemon booted as the owner's steps driver boots it (newOwnerStepsRig over a Dispatch this
// checkout builds). scripts/e2e/owner-steps-client.sh builds this driver with `-tags e2e`; each
// call is one run of scripts/e2e/owner-steps-client.ts, which prints what the client answered or
// threw.
//
// A second client is the plugin of the release before, which the driver builds itself
// (olderClient): the newest commit of main's first-parent line whose daemon API contract is below
// this one's, taken with `git archive` and given its own `bun install`. Its tester registers at this
// daemon's contract, the store records the claim at that tree's contract before a restart, and the
// tester reads the answers of this daemon through that tree's client and schemas. Which commit that
// is follows main's contract and this checkout's, so what its client must have and what the daemon
// must serve it are read from the contract its own tree declares, never from a contract this file
// names for it.
//
// Each host's own `legion` tool and phase reminder finish a step with one call and declare a wait
// on CI, over an issue of the host's own (hostChecks): Oh My Pi's (createLegionTool,
// packages/pi-legion/src/tools.ts, with pi-shared's createPhaseReminder) and Claude Code's
// (answerLegionTool, packages/claude-envoy/src/legion-tool.ts, with createPhaseHookEndpoint). Both
// run the same phase op, and differ in their tool entry and in how their reminder keeps the wait
// and reports news on it, so owner-steps-client.ts runs either by its host argument.
//
// Each check prints `== <name>`, what the client answered, and `ok <name>`; each control runs the
// same check's predicate on an answer it must refuse, and fails the run unless it does.
package daemon

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/hosttool"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// clientPlan is the plan every issue of the run is given: one task a, the implementer then the
// tester, so a failed tester's returnTo has an earlier step to name.
var clientPlan = []string{"implementer", "tester"}

// ownerStepsClientLive is one run: the rig over its issues, the person's CLI over the same rig
// (reads), the checkout the client runs from and the bun that runs it, the tree and contract of
// the release before, which older-client-tree builds, and the home, the git and jj runner and, by
// issue, the working copy of the clones each completion reports from.
type ownerStepsClientLive struct {
	*ownerStepsRig
	reads       *stepRecordsLive
	root        string
	bun         string
	oldTree     string
	oldContract int
	home        string
	fixture     fixturegit.Runner
	workspaces  map[string]string
}

// clientHosts are the hosts whose own `legion` tool and phase reminder the run drives, each over
// an issue of its own, after the four the plugin's client walks.
var clientHosts = []string{"omp", "claude"}

// clientOutcome is what one run of owner-steps-client.ts printed: the client's answer, or the
// class, status, code and message of what it threw, the client's own calls, and each answer the
// daemon gave the host's wait-news reports (Told).
type clientOutcome struct {
	OK      bool              `json:"ok"`
	Answer  json.RawMessage   `json:"answer"`
	Error   string            `json:"error"`
	Status  int               `json:"status"`
	Code    string            `json:"code"`
	Message string            `json:"message"`
	Methods []string          `json:"methods"`
	Told    []json.RawMessage `json:"told"`
}

func (o clientOutcome) String() string {
	if o.OK {
		return "answered " + string(o.Answer)
	}
	return fmt.Sprintf("threw %s %d %s: %s", o.Error, o.Status, o.Code, o.Message)
}

// heldOlder is nil when outcome, the state read of the release before's client of an issue held
// task-stopped, is what that release can read: its own schema parsed the body (the read answered)
// and the issue is in it held from testing. A release below api.OwnerPlanContract must also be
// served neither a holdReason nor a row of admission.held naming a reason that arrived at that
// contract, which it does not know: the daemon serves such a caller the issue with no holdReason
// and the row as unclassified (api's withoutUnadmittedHoldReason and withoutUnadmittedHeldWords).
func heldOlder(outcome clientOutcome, contract int) error {
	if !outcome.OK {
		return fmt.Errorf("it %s; the release before's own schema must parse what this daemon serves it", outcome)
	}
	var read struct {
		Issue *struct {
			HoldReason string `json:"holdReason"`
			HeldFrom   string `json:"heldFrom"`
		} `json:"issue"`
		Held []struct {
			Reason string `json:"reason"`
		} `json:"held"`
	}
	if err := json.Unmarshal(outcome.Answer, &read); err != nil {
		return fmt.Errorf("decode its answer %s: %w", outcome.Answer, err)
	}
	if read.Issue == nil || read.Issue.HeldFrom != string(phase.Testing) {
		return fmt.Errorf("it answered %s, want the issue held from testing", outcome.Answer)
	}
	if contract >= api.OwnerPlanContract {
		return nil
	}
	if reason := read.Issue.HoldReason; reason == string(record.HoldTaskStopped) || reason == string(record.HoldForChildren) {
		return fmt.Errorf("it answered %s: holdReason %q arrived at contract %d, which contract %d does not know", outcome.Answer, reason, api.OwnerPlanContract, contract)
	}
	for _, row := range read.Held {
		if row.Reason == string(record.HeldTaskStopped) || row.Reason == string(record.HeldChildrenBeforeRetro) {
			return fmt.Errorf("it answered %s: the held word %q arrived at contract %d, which contract %d does not know", outcome.Answer, row.Reason, api.OwnerPlanContract, contract)
		}
	}
	return nil
}

// stoppedReportRefused is nil when outcome is the refusal of a report of a task its owner stopped:
// the stop holds issue, and the workflow core keeps no stopped state and reads a held task as a
// phase no role works, so the report is refused 409 HANDOFF_NOT_CURRENT_PHASE naming the phase
// held of issue (api's OwnerPlanContract entry).
func stoppedReportRefused(outcome clientOutcome, issue string) error {
	if err := refused(outcome, http.StatusConflict, "HANDOFF_NOT_CURRENT_PHASE"); err != nil {
		return err
	}
	if want := fmt.Sprintf("does not run phase %s of %s", phase.Held, issue); !strings.Contains(outcome.Message, want) {
		return fmt.Errorf("the client %s, want the refusal to say it %s", outcome, want)
	}
	return nil
}

//nolint:paralleltest // it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live).
func TestOwnerStepsClientLive(t *testing.T) {
	fixtureenv.Live(t)
	steps, err := planwords.ParseSteps(strings.Join(ownerStepsDefault, " "))
	if err != nil {
		t.Fatal(err)
	}
	proof := newLiveProof(t, "scripts/e2e/owner-steps-client.sh")
	l := newOwnerStepsClientLive(t, proof, 4+len(clientHosts), config.Project{DefaultSteps: steps})
	planned, returnRefused, stopped, older := l.issues[0].key, l.issues[1].key, l.issues[2].key, l.issues[3].key
	l.note("Dispatch %s, project %s, issues %s, %s, %s and %s, and for the hosts %v %s and %s; daemon at %s (contract %d); client of %s",
		l.dispatch.base, l.cfg.Project, planned, returnRefused, stopped, older, clientHosts, l.issues[4].key, l.issues[5].key,
		l.d.base, api.DaemonAPIVersion(), l.root)
	l.check("older-client-tree", l.olderClient)

	// register_plan with the architect's grant, and its control: the same call naming a version
	// Dispatch does not hold must fail the same check.
	var plan string
	var architectRegistered clientOutcome
	l.check("control-client-plan-version-absent", func() {
		l.on(planned)
		plan = l.document("plan.md", planOf(clientPlan...))
		outcome := l.client(l.root, l.worker(claim.RoleArchitect), "register_plan", map[string]any{"issue": planned, "artifactId": plan, "version": 2}, nil)
		l.note("register_plan of version 2, which Dispatch does not hold, with the architect's grant: %s", outcome)
		err := planTaken(outcome, clientPlan)
		if err == nil {
			t.Fatalf("control: the check of register_plan passed on %s", outcome)
		}
		l.note("control: the check fails: %v", err)
	})
	l.check("client-register-plan", func() {
		architectRegistered = l.client(l.root, l.worker(claim.RoleArchitect), "register_plan", map[string]any{"issue": planned, "artifactId": plan, "version": 1}, nil)
		if err := planTaken(architectRegistered, clientPlan); err != nil {
			t.Fatal(err)
		}
		l.note("planRegister with the architect's grant (mintClaimGrant), version 1: %s", architectRegistered)
	})

	// A phase worker's grant is refused ARCHITECT_REQUIRED on both routes; the control is the
	// architect's grant on the same call, which the same check must not pass.
	l.check("client-phase-worker-refused", func() {
		l.openGate(phase.Implementing)
		implementer := l.worker(claim.RoleImplementer)
		register := l.client(l.root, implementer, "register_plan", map[string]any{"issue": planned, "artifactId": plan, "version": 1}, nil)
		stop := l.client(l.root, implementer, "stop_task", map[string]any{"issue": planned, "task": "a"}, nil)
		for what, outcome := range map[string]clientOutcome{"register_plan": register, "stop_task": stop} {
			if err := refused(outcome, http.StatusForbidden, "ARCHITECT_REQUIRED"); err != nil {
				t.Fatalf("%s with the implementer's grant: %v", what, err)
			}
			l.note("%s with the implementer's grant: %s", what, outcome)
		}
		if err := refused(architectRegistered, http.StatusForbidden, "ARCHITECT_REQUIRED"); err == nil {
			t.Fatalf("control: the check of ARCHITECT_REQUIRED passed on the architect's own register_plan, %s", architectRegistered)
		} else {
			l.note("control: the same check on the architect's register_plan fails: %v", err)
		}
	})

	// handoff_complete with returnTo from a failed tester returns the task to that step.
	l.check("client-return-to", func() {
		l.implement()
		tester := l.worker(claim.RoleTester)
		tester.take()
		outcome := l.client(l.root, tester, "handoff_complete", map[string]any{"summary": "a criterion fails", "verdict": "fail", "return_to": 1, "report": l.report(tester)}, nil)
		if !outcome.OK {
			t.Fatalf("the tester's handoff_complete with verdict fail and return_to 1 %s, want it taken", outcome)
		}
		tester.endTurn()
		l.waitPhase(phase.Implementing)
		if starts := l.stepStarts(); !slices.ContainsFunc(starts, func(s string) bool { return strings.HasPrefix(s, "a step 1 starts 2 ") }) {
			t.Fatalf("%s's step starts after the return are %v, want task a's step 1 started a second time", planned, starts)
		}
		l.note("executePhaseOp handoff_complete {verdict fail, return_to 1} by the tester: %s; %s stands in implementing, task a's step 1 started again (%v)",
			outcome, planned, l.stepStarts())
	})

	// The control of returnTo: a place that is not earlier in the task is refused, so the field
	// reaches the daemon; and the tester's pass after it is taken, the answer TASK_STOPPED's check
	// must refuse.
	var taken clientOutcome
	l.check("control-client-return-to-refused", func() {
		l.on(returnRefused)
		l.givePlan(clientPlan...)
		l.openGate(phase.Implementing)
		l.implement()
		tester := l.worker(claim.RoleTester)
		tester.take()
		outcome := l.client(l.root, tester, "handoff_complete", map[string]any{"summary": "a criterion fails", "verdict": "fail", "return_to": 2, "report": l.report(tester)}, nil)
		if err := refused(outcome, http.StatusConflict, "RETURN_REFUSED"); err != nil {
			t.Fatalf("return_to 2, the tester's own place: %v", err)
		}
		if got := phase.Phase(l.d.state().Issues[returnRefused].Phase); got != phase.Testing {
			t.Fatalf("%s stands in %s after the refused return, want testing", returnRefused, got)
		}
		l.note("control: handoff_complete {verdict fail, return_to 2} %s; %s still stands in testing, so the check of client-return-to fails on it", outcome, returnRefused)
		taken = l.client(l.root, tester, "handoff_complete", map[string]any{"summary": "every criterion holds", "verdict": "pass", "report": l.report(tester)}, nil)
		if !taken.OK {
			t.Fatalf("the tester's pass after the refused return %s, want it taken", taken)
		}
		tester.endTurn()
		l.waitPhase(phase.Merging)
		l.note("the tester's pass after it: %s; %s reached merging, with its retro beside the merge", taken, returnRefused)
	})

	// The plugin of the release before. This daemon refuses a pane's first registration at any
	// contract but its own (claim.StalePluginContract), and relaunches onto the current plugin a
	// pane that speaks another contract once its turn ends after a boot and the pane has reported
	// that it runs nothing (supervise's plugin-refresh wake, ReplacementHold). So a pane of the
	// release before meets this daemon only as a pane registered under that release that outlives
	// the upgrade, within the turn it was in: the tester registers and takes its task, its claim's
	// recorded contract is set to the release before's while no daemon runs, as that release left
	// it, and within that one turn its client, of that release's tree, reads this daemon's answers.
	// The daemon serves each client the shape of the contract its request states (api's
	// shapeAnswer and valueStrips), so its read of the issue held task-stopped must parse in its own
	// schema (heldOlder). What else the case holds that release to follows from its contract alone:
	// planRegister and taskStop arrived at api.OwnerPlanContract, so its client has them exactly
	// when it speaks that contract or a later one, and a release below it reads an issue's
	// holdReason with the one value `escalated` and must carry no hold reason that contract added.
	// Within the turn its own registration at its contract is taken, since the relaunch waits for
	// the turn's end.
	l.check("older-client-reads", func() {
		l.on(older)
		l.givePlan(clientPlan...)
		l.openGate(phase.Implementing)
		l.implement()
		tester := l.worker(claim.RoleTester)
		tester.take()
		l.restartWith(func() {
			l.exec("update claims set plugin_contract = $1 where token = $2", l.oldContract, string(tester.token))
		})
		if got := l.d.claim(tester.token).PluginContract; got != l.oldContract {
			t.Fatalf("the older tester's claim records plugin contract %d after the restart, want %d", got, l.oldContract)
		}
		l.note("%s's tester registered, and its claim's plugin_contract set to %d before a restart: the daemon holds contract %d for it", older, l.oldContract, l.oldContract)
		// A plugin before contract entry 20261130025255 presents no credential on its state read,
		// which this daemon refuses: such a plugin moves onto this one's, an Oh My Pi role's by a
		// relaunch and a Claude Code role's by the floor's round over its pod. A plugin from that
		// entry on presents its claim's own credential itself. So whether the release before's read,
		// as its own client makes it, is refused or served follows from that release's contract.
		// The driver lays the claim's own credential on the reads below where the client presents
		// none, so that release's schemas still read what this daemon serves its contract.
		credential := contractEntryNumber(t, "state-read-credential")
		bare := l.client(l.oldTree, tester, "state", map[string]any{"issue": older, "project": l.cfg.Project, "bare": true}, nil)
		if l.oldContract >= credential {
			if !bare.OK {
				t.Fatalf("the contract %d client's state read as it makes it %s, want it served: a client from contract %d on presents its claim's credential", l.oldContract, bare, credential)
			}
			l.note("contract %d client state() as it makes it, presenting its claim's credential (contract %d on): %s", l.oldContract, credential, bare)
		} else {
			if err := refused(bare, http.StatusForbidden, ""); err != nil {
				t.Fatalf("the older client's state read with no credential: %v", err)
			}
			l.note("contract %d client state() with no credential: %s", l.oldContract, bare)
		}
		state := l.client(l.oldTree, tester, "state", map[string]any{"issue": older, "project": l.cfg.Project}, nil)
		if !state.OK {
			t.Fatalf("the older client's state read of %s, which stands on plan rows in testing, %s", older, state)
		}
		l.note("contract %d client's methods: %v", l.oldContract, state.Methods)
		planRoutes := l.oldContract >= api.OwnerPlanContract
		for _, route := range []string{"planRegister", "taskStop"} {
			if has := slices.Contains(state.Methods, route); has != planRoutes {
				t.Fatalf("the contract %d client has %s: %t, want %t, since the route arrived at contract %d", l.oldContract, route, has, planRoutes, api.OwnerPlanContract)
			}
		}
		l.note("contract %d client state(): %s", l.oldContract, state)
		stop := l.client(l.root, l.worker(claim.RoleArchitect), "stop_task", map[string]any{"issue": older, "task": "a"}, nil)
		if err := stopTaken(stop); err != nil {
			t.Fatal(err)
		}
		l.waitHeld(older, "task-stopped")
		// A plugin below the one-call completion names the record its worker wrote, which this
		// daemon refuses before it reads the task; from that entry on, the report goes in the call.
		late := l.client(l.oldTree, tester, "complete", map[string]any{"summary": "every criterion holds", "verdict": "pass"}, l.olderReport(tester))
		lateErr := stoppedReportRefused(late, older)
		if l.oldContract < api.DaemonAPIOneCallCompletion() {
			lateErr = refused(late, http.StatusBadRequest, "HANDOFF_RECORD_RETIRED")
		}
		if lateErr != nil {
			t.Fatalf("the older tester's report of its stopped task: %v", lateErr)
		}
		l.note("contract %d client handoffComplete after the owner's stop: %s", l.oldContract, late)
		head := l.client(l.root, tester, "state", map[string]any{"issue": older, "project": l.cfg.Project}, nil)
		l.note("this contract's client state() of the held issue: %s", head)
		heldState := l.client(l.oldTree, tester, "state", map[string]any{"issue": older, "project": l.cfg.Project}, nil)
		if err := heldOlder(heldState, l.oldContract); err != nil {
			t.Fatalf("the contract %d client's state read of %s, held task-stopped: %v", l.oldContract, older, err)
		}
		l.note("contract %d client state() of the held issue, shaped by the daemon to the contract the client states: %s", l.oldContract, heldState)
		// The pane's own boot token and session, as it registered before the restart (a new session
		// on that boot token is refused for that before its contract is read); the daemon that runs
		// now launched nothing for it (each boot gets a fresh fake runtime). The pane is still in its
		// turn, so the daemon holds the relaunch for that turn's end and takes the registration
		// meanwhile (supervise's staleRegistration): it answers 200 with a new secret, which the
		// client's own schema requires of the answer and whose hash the store then holds, launches
		// nothing and charges nothing, and the claim stays at its launch's generation.
		capability := func() []byte {
			held, found, err := l.st.ReadClaim(t.Context(), tester.token)
			if err != nil || !found {
				t.Fatalf("read the claim %s: found %t, %v", tester.token, found, err)
			}
			return held.CapabilityHash
		}
		before, hashed := l.d.claim(tester.token), capability()
		registered := l.client(l.oldTree, tester, "register", map[string]any{"bootToken": tester.bootToken, "sessionId": tester.session,
			"ompSessionFile": "/sessions/" + tester.session + ".jsonl", "agentId": tester.session, "pluginContract": l.oldContract}, nil)
		if !registered.OK {
			t.Fatalf("the contract %d client's own registration in its turn %s, want it taken with a new secret", l.oldContract, registered)
		}
		var answer claim.RegisterResponse
		if err := json.Unmarshal(registered.Answer, &answer); err != nil {
			t.Fatalf("decode the contract %d client's registration %s: %v", l.oldContract, registered.Answer, err)
		}
		after := l.d.claim(tester.token)
		if answer.Role != claim.RoleTester || answer.Generation != before.Generation || after.Generation != before.Generation {
			t.Fatalf("the contract %d client's registration answered the %s at generation %d, and the claim stands at generation %d; want the tester at its launch's generation %d",
				l.oldContract, answer.Role, answer.Generation, after.Generation, before.Generation)
		}
		if stored := capability(); bytes.Equal(stored, hashed) || !bytes.Equal(stored, capabilityOf(answer.Secret)) {
			t.Fatalf("the store holds the capability hash %x of %s (%x before the contract %d client's registration), want the hash of the secret that registration was given",
				stored, tester.token, hashed, l.oldContract)
		}
		if launches := launchesSince(l.rt, tester.token, 0); len(launches) != 0 || after.Budgets != before.Budgets || after.State != before.State {
			t.Fatalf("after the contract %d client's registration in its turn the daemon launched %s %d times, its budgets read %+v (were %+v) and it is %s (was %s); want no launch, no charge and the claim as it was",
				l.oldContract, tester.token, len(launches), after.Budgets, before.Budgets, after.State, before.State)
		}
		l.note("contract %d client register() at its own contract, in its turn: %s; the claim %s at generation %d with a new secret stored, no launch and no charge: its relaunch waits for the turn's end",
			l.oldContract, registered, after.State, after.Generation)
	})

	// stop_task with the architect's grant, its control (a task the plan does not hold), and the
	// stopped task's report refused as a report of the phase held, whose control is the pass just
	// taken.
	l.check("client-stop-task", func() {
		l.on(stopped)
		l.givePlan(clientPlan...)
		l.openGate(phase.Implementing)
		l.implement()
		l.worker(claim.RoleTester).take()
		absent := l.client(l.root, l.worker(claim.RoleArchitect), "stop_task", map[string]any{"issue": stopped, "task": "zz"}, nil)
		if err := stopTaken(absent); err == nil {
			t.Fatalf("control: the check of stop_task passed on the task zz, %s", absent)
		} else {
			l.note("control: stop_task of task zz %s; the check fails: %v", absent, err)
		}
		outcome := l.client(l.root, l.worker(claim.RoleArchitect), "stop_task", map[string]any{"issue": stopped, "task": "a"}, nil)
		if err := stopTaken(outcome); err != nil {
			t.Fatal(err)
		}
		l.waitHeld(stopped, "task-stopped")
		l.note("taskStop of task a with the architect's grant: %s; %s stands held, holdReason task-stopped", outcome, stopped)
	})
	l.check("client-stopped-report-refused", func() {
		tester := l.worker(claim.RoleTester)
		outcome := l.client(l.root, tester, "handoff_complete", map[string]any{"summary": "every criterion holds", "verdict": "pass", "report": l.report(tester)}, nil)
		if err := stoppedReportRefused(outcome, stopped); err != nil {
			t.Fatalf("the stopped task's report: %v", err)
		}
		l.note("executePhaseOp handoff_complete of the stopped task's tester: %s", outcome)
		if err := stoppedReportRefused(taken, returnRefused); err == nil {
			t.Fatalf("control: the check of the stopped task's report passed on a report of a task nobody stopped, %s", taken)
		} else {
			l.note("control: the same check on %s's taken pass fails: %v", returnRefused, err)
		}
	})

	for place, host := range clientHosts {
		l.hostChecks(host, l.issues[4+place].key)
	}
}

// newOwnerStepsClientLive boots the owner's rig of proof over issues issues of one project, which
// runs as project says, on a Dispatch this checkout builds and a GitHub that serves liveRepo as a
// real bare repository (serveRepository), with the person's CLI over the same rig (reads). Before
// the boot each issue gets a commit on its branch there and a colocated jj clone at the path
// workspace.Location gives it, standing on that branch, so each pull request, handoff and
// completion of the run names that real commit.
func newOwnerStepsClientLive(t *testing.T, proof liveProof, issues int, project config.Project) *ownerStepsClientLive {
	t.Helper()
	root := liveCLICheckout(t)
	owner, name, _ := strings.Cut(liveRepo, "/")
	home := t.TempDir()
	origin := githubtest.GitRepository(t, owner, name, "main")
	bun, err := hosttool.Path("bun")
	if err != nil {
		t.Fatal(err)
	}
	l := &ownerStepsClientLive{
		root: root, bun: bun, home: home, fixture: fixturegit.Isolated(t, home),
		workspaces: map[string]string{},
	}
	rig := seededOwnerStepsRig(t, proof, startHandoffDispatch(t, root).scratchDispatch, issues, project, newStepRecordsGitHub(t))
	l.ownerStepsRig = rig
	rig.github.serveRepository(origin)
	for _, issue := range rig.issues {
		branch := claim.IssueBranch(issue.key)
		head := origin.Commit(t, branch, map[string]string{"implementation.txt": issue.key + "\n"}, "implement "+issue.key)
		located, err := workspace.Location(rig.cfg.StateDir, ghrepo.MustParse(liveRepo), issue.key)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(located.Dir), 0o700); err != nil {
			t.Fatal(err)
		}
		l.fixture.Run(home, "jj", "git", "clone", "--colocate", origin.Dir(), located.Dir)
		l.fixture.Run(located.Dir, "jj", "bookmark", "track", branch+"@origin")
		l.fixture.Run(located.Dir, "jj", "new", branch+"@origin")
		l.workspaces[issue.key] = located.Dir
		l.note("%s's isolated working copy %s stands on %s at %s@origin", issue.key, located.Dir, head, branch)
	}
	rig.boot()
	rig.registerArchitects()
	l.reads = &stepRecordsLive{stepRecordsRig: rig.stepRecordsRig, root: root, cliHome: t.TempDir()}
	l.reads.mintReader("owner-steps-client-reader")
	return l
}

// implement is the implementer of the walk's issue taking its task, opening its pull request and
// finishing its step with one completion carrying its report.
func (l *ownerStepsClientLive) implement() {
	t := l.t
	t.Helper()
	c := l.worker(claim.RoleImplementer)
	c.take()
	l.openPullRequest(c.issue)
	head := l.standing(c.issue)
	if status, answer := l.complete(c, api.HandoffCompleteRequest{
		Summary: "implemented", Commit: head, Report: string(headBody(c.issue, "implement", head)),
	}); status != http.StatusOK {
		t.Fatalf("the implementer's completion of %s = %d %s, want 200", c.issue, status, answer)
	}
	c.endTurn()
	l.waitPhase(phase.Testing)
}

// openPullRequest opens issue's pull request from its branch onto main on the served repository,
// as the implementer opens it, and answers its number.
func (l *ownerStepsClientLive) openPullRequest(issue string) int {
	t := l.t
	t.Helper()
	body, err := json.Marshal(map[string]string{"title": issue, "head": claim.IssueBranch(issue), "base": "main", "body": "Dispatch: " + issue})
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequest(http.MethodPost, l.github.url+"/repos/"+liveRepo+"/pulls", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	status, answer := l.send(request)
	if status != http.StatusCreated {
		t.Fatalf("open %s's pull request = %d %s, want 201", issue, status, answer)
	}
	var opened struct {
		Number int `json:"number"`
	}
	if err := json.Unmarshal(answer, &opened); err != nil || opened.Number == 0 {
		t.Fatalf("GitHub answered the pull request of %s with %s, no number (%v)", issue, answer, err)
	}
	return opened.Number
}

// standing is the commit issue's working copy stands on, `@-`, which its branch carries at origin.
func (l *ownerStepsClientLive) standing(issue string) string {
	l.t.Helper()
	return l.fixture.Run(l.workspaces[issue], "jj", "log", "-r", "@-", "--no-graph", "-T", "commit_id")
}

// hostChecks drives issue through host's own `legion` tool and phase reminder
// (owner-steps-client.ts's `tool` and `news`): its implementer finishes its step with one call
// carrying its report, and its tester declares a wait on CI. Each check stands beside the control
// that must fail it:
//   - control-<host>-report-required: the implementer's handoff_complete with no report is refused
//     for want of it, the issue stands in implementing, no tester is launched, and the record check
//     of <host>-one-call-completion fails;
//   - <host>-one-call-completion: the same call with its report is taken; Dispatch holds one
//     implement record, written under the implementer's session, whose body is that report byte for
//     byte, `dispatch handoff-read` prints it to the person, and the tester's task carries it with
//     its author, the record's version and the head;
//   - control-<host>-retry-changed: the same call again is refused 409 HANDOFF_ALREADY_RECORDED,
//     with another report 409 HANDOFF_RETRY_CHANGED, and the one record stands;
//   - control-<host>-slot-held-without-wait: before the tester's wait the slot check fails;
//   - <host>-declared-wait-gives-slot: the tester's declare_wait on the pull request's checks, with
//     a wake time two hours out, gives the admission slot back while the state names the wait;
//   - control-<host>-ci-unsettled-keeps-the-wait: for liveSettle with CI unsettled the tester is
//     told nothing, its wait stands, the issue holds no slot and the wake time is ahead;
//   - <host>-ci-settles-the-wait: the fake GitHub's settlement is told on the tester's role topic,
//     the host's reminder reports that news on the wait, the daemon answers it ended, and the issue
//     takes its slot back before the wake time.
func (l *ownerStepsClientLive) hostChecks(host, issue string) {
	t := l.t
	t.Helper()
	tool := func(c *stepClaimant, input map[string]any) clientOutcome {
		t.Helper()
		return l.client(l.root, c, "tool", map[string]any{"host": host, "input": input}, nil)
	}
	completion := func(report string) map[string]any {
		input := map[string]any{"op": "handoff_complete", "summary": "implemented"}
		if report != "" {
			input["report"] = report
		}
		return input
	}
	var implementer, tester *stepClaimant
	var number int
	var head, report string
	l.check("control-"+host+"-report-required", func() {
		l.on(issue)
		l.givePlan(clientPlan...)
		l.openGate(phase.Implementing)
		implementer = l.worker(claim.RoleImplementer)
		implementer.take()
		number = l.openPullRequest(issue)
		head = l.standing(issue)
		report = ownerStepsReport(issue, head, "finished through the "+host+" tool")
		outcome := tool(implementer, completion(""))
		if outcome.OK || (outcome.Code != "HANDOFF_REPORT_REQUIRED" && !strings.Contains(outcome.Message, "call handoff_complete again with `report`")) {
			t.Fatalf("control: the %s tool's handoff_complete of %s with no report %s, want it refused for want of its report", host, issue, outcome)
		}
		if got := phase.Phase(l.d.state().Issues[issue].Phase); got != phase.Implementing {
			t.Fatalf("control: %s stands in %s after the refused completion, want implementing", issue, got)
		}
		if launches := l.launchesOfRole(claim.RoleTester); len(launches) != 0 {
			t.Fatalf("control: %s's tester was launched %v on a refused completion, want never", issue, launches)
		}
		_, err := l.handoffRecorded(issue, "implement", implementer.session, report)
		if err == nil {
			t.Fatalf("control: the check of the record passed on %s, whose completion was refused", issue)
		}
		l.note("control: the %s tool's handoff_complete of %s with no report %s; it stands in implementing, no tester was launched, and the record check fails: %v",
			host, issue, outcome, err)
	})
	l.check(host+"-one-call-completion", func() {
		outcome := tool(implementer, completion(report))
		if !outcome.OK {
			t.Fatalf("the %s tool's one handoff_complete finishing %s's implementing step %s, want it taken", host, issue, outcome)
		}
		implementer.endTurn()
		l.waitPhase(phase.Testing)
		record, err := l.handoffRecorded(issue, "implement", implementer.session, report)
		if err != nil {
			t.Fatal(err)
		}
		printed, code := l.reads.cli("handoff-read", "--issue", issue, "--phase", "implement")
		if code != 0 {
			t.Fatalf("`dispatch handoff-read --issue %s --phase implement` as the person exited %d: %s", issue, code, printed)
		}
		for _, want := range []string{fmt.Sprintf("version %d (id %s)", record.Version, record.ID), "session " + implementer.session, report} {
			if !strings.Contains(printed, want) {
				t.Fatalf("`dispatch handoff-read --issue %s --phase implement` printed\n%s\nwant it to hold %q", issue, printed, want)
			}
		}
		tester = l.worker(claim.RoleTester)
		prompt := tester.take()
		for _, want := range []string{report, fmt.Sprintf("implement version %d", record.Version),
			string(claim.RoleImplementer), implementer.session, "Handoff commit: " + head} {
			if !strings.Contains(prompt.Message, want) {
				t.Fatalf("the task %s's tester was given is\n%s\nwant it to carry %q", issue, prompt.Message, want)
			}
		}
		l.note("the %s tool's one handoff_complete carrying its report %s: the daemon wrote %s's implement record %s version %d under the implementer's session %s with that report byte for byte, `dispatch handoff-read` prints it to the person, and the tester's task carries it with its author, version and head %s",
			host, outcome, issue, record.ID, record.Version, implementer.session, head)
	})
	l.check("control-"+host+"-retry-changed", func() {
		again := tool(implementer, completion(report))
		if err := toolRefused(again, http.StatusConflict, "HANDOFF_ALREADY_RECORDED"); err != nil {
			t.Fatalf("the %s tool's completion of %s sent again: %v", host, issue, err)
		}
		changed := ownerStepsReport(issue, head, "reworded through the "+host+" tool")
		other := tool(implementer, completion(changed))
		if err := toolRefused(other, http.StatusConflict, "HANDOFF_RETRY_CHANGED"); err != nil {
			t.Fatalf("the %s tool's completion of %s sent again with another report: %v", host, issue, err)
		}
		if _, err := l.handoffRecorded(issue, "implement", implementer.session, report); err != nil {
			t.Fatalf("after the two retries, %s's implement record is not the one the first call wrote: %v", issue, err)
		}
		if _, err := l.handoffRecorded(issue, "implement", implementer.session, changed); err == nil {
			t.Fatalf("control: the check of the record passed on the changed report, which Dispatch refused")
		}
		l.note("control: the %s tool's same completion again %s; with another report %s; %s holds the one record the first call wrote", host, again, other, issue)
	})
	var declared api.WaitView
	l.check("control-"+host+"-slot-held-without-wait", func() {
		if err := l.holdsNoSlot(issue); err == nil {
			t.Fatalf("control: the check of the slot passed on %s before its tester declared a wait", issue)
		} else {
			l.note("control: %s holds its admission slot before the wait: %v", issue, err)
		}
	})
	l.check(host+"-declared-wait-gives-slot", func() {
		outcome := tool(tester, map[string]any{"op": "declare_wait", "waiting_on": ownerStepsWaitingOn,
			"wake_at": time.Now().UTC().Add(ownerStepsWakeAhead).Format(time.RFC3339)})
		if !outcome.OK {
			t.Fatalf("the %s tool's declare_wait of %s's tester %s, want it taken", host, issue, outcome)
		}
		var answer api.WaitResponse
		decodeInto(t, "the "+host+" tool's answer of declare_wait", string(outcome.Answer), &answer)
		if answer.Wait == nil || answer.Wait.ID == "" || answer.Wait.WaitingOn != ownerStepsWaitingOn {
			t.Fatalf("the %s tool's declare_wait answered %s, want the declaration recorded on %q", host, outcome.Answer, ownerStepsWaitingOn)
		}
		declared = *answer.Wait
		tester.endTurn()
		l.awaitNoSlot(issue, declared)
		l.note("%s's tester declared through the %s tool the wait %s on %q until %s: %s holds no admission slot, and the state names that wait",
			issue, host, declared.ID, declared.WaitingOn, declared.WakeAt.Format(time.RFC3339), issue)
	})
	l.check("control-"+host+"-ci-unsettled-keeps-the-wait", func() {
		time.Sleep(liveSettle)
		if told := l.settlementTold(tester, number); len(told) != 0 {
			t.Fatalf("control: %s's tester was told %v while its CI has not settled, want nothing", issue, told)
		}
		if stands := l.standingWait(issue); stands == nil || stands.ID != declared.ID {
			t.Fatalf("control: the wait of %s reads %+v, want %s standing while its CI has not settled", issue, stands, declared.ID)
		}
		if err := l.holdsNoSlot(issue); err != nil {
			t.Fatalf("control: %s holds an admission slot while its worker's wait stands: %v", issue, err)
		}
		if !time.Now().Before(declared.WakeAt) {
			t.Fatalf("control: the run reached the wake time %s of %s's wait, so the case says nothing of a worker woken before it", declared.WakeAt.Format(time.RFC3339), issue)
		}
		l.note("control: %s's tester, whose CI has not settled, was told nothing in %s and is not woken before its wake time %s: its wait %s stands and %s holds no admission slot",
			issue, liveSettle, declared.WakeAt.Format(time.RFC3339), declared.ID, issue)
	})
	l.check(host+"-ci-settles-the-wait", func() {
		l.publishSettlementOf(number, head, 1, []string{"unit"}, nil)
		told := l.awaitSettlementTold(tester, number)
		news := l.client(l.root, tester, "news", map[string]any{"host": host, "deliveryKey": told.DedupeKey}, nil)
		if !news.OK || len(news.Told) != 1 {
			t.Fatalf("the %s reminder's report of the news %q on %s's wait %s, want one answer of the daemon's", host, told.DedupeKey, issue, news)
		}
		var ended api.WaitNewsResponse
		decodeInto(t, "the daemon's answer to the "+host+" reminder's news report", string(news.Told[0]), &ended)
		if !ended.Ended {
			t.Fatalf("the daemon answered the %s reminder's news report on %s's wait %s with %s, want the wait ended", host, issue, declared.ID, news.Told[0])
		}
		l.awaitSlot(issue)
		if !time.Now().Before(declared.WakeAt) {
			t.Fatalf("the wait of %s ended at or after its wake time %s, so its end says nothing of CI", issue, declared.WakeAt.Format(time.RFC3339))
		}
		l.note("CI settled on %s's pull request %s#%d and its tester was told %q (key %s); the %s reminder reported that news on the wait %s, the daemon answered %s, well before the wait's time %s, and %s holds its admission slot again",
			issue, liveRepo, number, told.Payload, told.DedupeKey, host, declared.ID, news.Told[0], declared.WakeAt.Format(time.RFC3339), issue)
	})
}

// contractScript prints a commit's daemon API contract: the `const DaemonAPIVersion` of version.go
// at a commit before the entries, the frozen list's greatest number plus the count of entry
// fixtures at one after them.
const contractScript = "scripts/daemon-contract.sh"

// olderClient builds the plugin of the release before: the commit releaseBefore names, taken with
// `git archive` into a directory of the run's own and given node_modules of its own with
// `bun install --frozen-lockfile --ignore-scripts`, as busy-relaunch-delivery.sh builds its base
// tree.
func (l *ownerStepsClientLive) olderClient() {
	t := l.t
	t.Helper()
	commit, contract, ref := l.releaseBefore()
	archive := filepath.Join(t.TempDir(), "release-before.tar")
	l.run(l.root, "git", "archive", "-o", archive, commit)
	tree := t.TempDir()
	l.run(tree, "tar", "-xf", archive)
	l.run(tree, "bun", "install", "--frozen-lockfile", "--ignore-scripts")
	l.oldTree, l.oldContract = tree, contract
	l.note("the plugin of the release before: %s (%s), at contract %d, the newest commit below contract %d on the first-parent line of %s; its tree in %s with its own bun install",
		commit, l.run(l.root, "git", "log", "-1", "--format=%cs %s", commit), contract, api.DaemonAPIVersion(), ref, tree)
}

// releaseBefore answers the newest commit of main's first-parent line whose daemon API contract is
// below this daemon's, its contract, and the ref the walk read main from. That is the release before
// this checkout's contract: in a run of a pull request that changes the contract, the main it merges
// into; in a run of one that keeps main's contract, and on main, the commit before the last change of
// the contract. main is refs/remotes/origin/main, whose whole history
// scripts/e2e/owner-steps-client.sh fetched without blobs, with HEAD's, before it took this
// driver's merge order: a shallow clone, as CI's checkout is, holds neither, and how far back the
// last change of the contract is depends on how long main has kept it, which no depth bounds.
func (l *ownerStepsClientLive) releaseBefore() (string, int, string) {
	t := l.t
	t.Helper()
	const ref = "refs/remotes/origin/main"
	if err := exec.Command("git", "-C", l.root, "rev-parse", "--verify", "--quiet", ref).Run(); err != nil {
		t.Fatalf("this checkout holds no %s: scripts/e2e/owner-steps-client.sh fetches it before it builds this driver (%v)", ref, err)
	}
	for commit := range strings.FieldsSeq(l.run(l.root, "git", "rev-list", "--first-parent", ref)) {
		if contract := l.contractAt(commit); contract < api.DaemonAPIVersion() {
			return commit, contract, ref
		}
	}
	t.Fatalf("no commit of %s's first-parent line declares a daemon API contract below %d", ref, api.DaemonAPIVersion())
	return "", 0, ""
}

// contractAt is the daemon API contract of commit, as contractScript prints it.
func (l *ownerStepsClientLive) contractAt(commit string) int {
	l.t.Helper()
	printed := l.run(l.root, "bash", contractScript, commit)
	contract, err := strconv.Atoi(printed)
	if err != nil {
		l.t.Fatalf("%s %s printed %q, not one integer", contractScript, commit, printed)
	}
	return contract
}

// run runs name with args in dir and answers its output with surrounding space trimmed; a failure
// fails the test with what the command wrote to stderr.
func (l *ownerStepsClientLive) run(dir, name string, args ...string) string {
	l.t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		l.t.Fatalf("%s %s in %s: %v; stderr %q", name, strings.Join(args, " "), dir, err, stderr.String())
	}
	return strings.TrimSpace(string(out))
}

// client runs owner-steps-client.ts once: call with args as c's session, the client imported from
// tree, report the fields `complete` sends beside its summary, and the host's reminder record kept
// in a directory of c's session alone. It answers what the script printed. The run, and with it
// the client's requests to the daemon, ends at replyContext's moment, so a daemon that never
// answers fails the test by name before Go's alarm.
func (l *ownerStepsClientLive) client(tree string, c *stepClaimant, call string, args, report map[string]any) clientOutcome {
	t := l.t
	t.Helper()
	request := map[string]any{
		"daemon": l.d.base,
		"claim": map[string]any{"sessionID": c.session, "tree": c.issue, "issue": c.issue, "role": string(c.role),
			"secret": c.secret, "claimToken": string(c.token), "generation": 1},
		"call":  call,
		"args":  args,
		"state": filepath.Join(l.home, "hosts", c.session),
	}
	if report != nil {
		request["report"] = report
	}
	encoded, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := replyContext(t)
	defer cancel()
	cmd := exec.CommandContext(ctx, l.bun, filepath.Join(l.root, "scripts/e2e/owner-steps-client.ts"))
	cmd.Dir = l.workspaces[c.issue]
	cmd.Env = append(slices.Clone(l.fixture.Env),
		"ENVOY_CONFIG_FILE="+filepath.Join(l.home, "envoy.json"),
		"DISPATCH_STATE_DIR="+filepath.Join(l.home, "dispatch-state"),
		"DISPATCH_HOST=omp", "DISPATCH_SESSION_ID="+c.session,
		"DISPATCH_URL="+l.dispatch.base, "DISPATCH_TOKEN="+l.dispatch.token,
		"LEGION_ISSUE="+c.issue, "LEGION_WORKSPACE="+l.workspaces[c.issue],
		"OWNER_STEPS_CLIENT_REQUEST="+string(encoded), "OWNER_STEPS_CLIENT_ROOT="+tree)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("bun owner-steps-client.ts %s (client of %s): %v (replyContext: %v); stdout %q; stderr %q", call, tree, err, ctx.Err(), out, stderr.String())
	}
	var last string
	for scanner := bufio.NewScanner(bytes.NewReader(out)); scanner.Scan(); {
		if line := strings.TrimSpace(scanner.Text()); strings.HasPrefix(line, "{") {
			last = line
		}
	}
	var outcome clientOutcome
	if err := json.Unmarshal([]byte(last), &outcome); err != nil {
		t.Fatalf("decode what owner-steps-client.ts %s printed, %q: %v (stderr %q)", call, out, err, stderr.String())
	}
	return outcome
}

// report is c's handoff report of its phase, naming the commit its working copy stands on as its
// head, which its completion carries.
func (l *ownerStepsClientLive) report(c *stepClaimant) string {
	l.t.Helper()
	word := map[claim.Role]string{claim.RoleTester: "test", claim.RoleImplementer: "implement"}[c.role]
	return string(headBody(c.issue, word, l.standing(c.issue)))
}

// olderReport is what the client of the release before sends beside its summary: below
// api.DaemonAPIOneCallCompletion the record its worker wrote to Dispatch under its own session,
// by id and version, and from that entry on the report itself.
func (l *ownerStepsClientLive) olderReport(c *stepClaimant) map[string]any {
	l.t.Helper()
	head := l.standing(c.issue)
	if l.oldContract >= api.DaemonAPIOneCallCompletion() {
		return map[string]any{"commit": head, "report": l.report(c)}
	}
	word := map[claim.Role]string{claim.RoleTester: "test", claim.RoleImplementer: "implement"}[c.role]
	id, version := l.writeHandoffBodyOf(c.issue, c.session, word, string(headBody(c.issue, word, head)))
	return map[string]any{"commit": head, "handoffId": id, "handoffVersion": version}
}

// waitHeld waits for key to stand held with holdReason reason in the state this contract serves.
func (l *ownerStepsClientLive) waitHeld(key, reason string) {
	l.t.Helper()
	l.waitPhaseOf(key, phase.Held)
	if got := l.d.state().Issues[key].HoldReason; got != reason {
		l.t.Fatalf("%s stands held for %q, want %q", key, got, reason)
	}
}

// planTaken says whether outcome is register_plan's 200 with version 1 and one task a naming steps.
func planTaken(outcome clientOutcome, steps []string) error {
	if !outcome.OK {
		return fmt.Errorf("register_plan %s, want 200 with the plan", outcome)
	}
	var answer api.PlanRegisterResponse
	if err := json.Unmarshal(outcome.Answer, &answer); err != nil {
		return fmt.Errorf("decode register_plan's answer %s: %v", outcome.Answer, err)
	}
	if answer.Plan.Version != 1 || len(answer.Plan.Tasks) != 1 || answer.Plan.Tasks[0].ID != "a" || !slices.Equal(answer.Plan.Tasks[0].Steps, steps) {
		return fmt.Errorf("register_plan answered %s, want version 1 with one task a naming %v", outcome.Answer, steps)
	}
	return nil
}

// stopTaken says whether outcome is stop_task's 200 `{}`.
func stopTaken(outcome clientOutcome) error {
	if !outcome.OK || strings.TrimSpace(string(outcome.Answer)) != "{}" {
		return fmt.Errorf("stop_task %s, want 200 {}", outcome)
	}
	return nil
}

// refused says whether outcome is the client's LegionDaemonApiError with status and code.
func refused(outcome clientOutcome, status int, code string) error {
	if outcome.OK || outcome.Error != "LegionDaemonApiError" || outcome.Status != status || outcome.Code != code {
		return fmt.Errorf("the client %s, want LegionDaemonApiError %d %s", outcome, status, code)
	}
	return nil
}

// toolRefused says whether outcome is a host tool's refusal with the daemon's status and code. The
// Claude Code tool throws the client's LegionDaemonApiError; the Oh My Pi tool answers the refusal
// as its result's text, whose status and code owner-steps-client.ts reads back, so the class is
// not held here.
func toolRefused(outcome clientOutcome, status int, code string) error {
	if outcome.OK || outcome.Status != status || outcome.Code != code {
		return fmt.Errorf("the tool %s, want a refusal %d %s", outcome, status, code)
	}
	return nil
}
