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

// ownerStepsClientLive is one run: the rig over its issues, the checkout the client runs from, the
// tree and contract of the release before, which older-client-tree builds, and the home, the git
// and jj runner and, by issue, the working copy of the clones each completion reports from.
type ownerStepsClientLive struct {
	*ownerStepsRig
	root        string
	oldTree     string
	oldContract int
	home        string
	fixture     fixturegit.Runner
	workspaces  map[string]string
}

// clientOutcome is what one run of owner-steps-client.ts printed: the client's answer, or the
// class, status, code and message of what it threw, and the client's own calls.
type clientOutcome struct {
	OK      bool            `json:"ok"`
	Answer  json.RawMessage `json:"answer"`
	Error   string          `json:"error"`
	Status  int             `json:"status"`
	Code    string          `json:"code"`
	Message string          `json:"message"`
	Methods []string        `json:"methods"`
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

func TestOwnerStepsClientLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live).
	fixtureenv.Live(t)
	steps, err := planwords.ParseSteps(strings.Join(ownerStepsDefault, " "))
	if err != nil {
		t.Fatal(err)
	}
	proof := newLiveProof(t, "scripts/e2e/owner-steps-client.sh")
	// The plugin's client reads the state's settings with review_round_cap above 0, which the
	// loader's default always gives a deployment; the package's test config leaves the field 0, so
	// the run names the default the loader would.
	proof.cfg.ReviewRoundCap = config.DefaultReviewRoundCap
	l := newOwnerStepsClientLive(t, proof, 4, config.Project{DefaultSteps: steps})
	planned, returnRefused, stopped, older := l.issues[0].key, l.issues[1].key, l.issues[2].key, l.issues[3].key
	l.note("Dispatch %s, project %s, issues %s, %s, %s and %s; daemon at %s (contract %d); client of %s",
		l.dispatch.base, l.cfg.Project, planned, returnRefused, stopped, older, l.d.base, api.DaemonAPIVersion(), l.root)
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
		outcome := l.client(l.root, tester, "handoff_complete", map[string]any{"summary": "a criterion fails", "verdict": "fail", "return_to": 1}, l.report(tester))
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
		outcome := l.client(l.root, tester, "handoff_complete", map[string]any{"summary": "a criterion fails", "verdict": "fail", "return_to": 2}, l.report(tester))
		if err := refused(outcome, http.StatusConflict, "RETURN_REFUSED"); err != nil {
			t.Fatalf("return_to 2, the tester's own place: %v", err)
		}
		if got := phase.Phase(l.d.state().Issues[returnRefused].Phase); got != phase.Testing {
			t.Fatalf("%s stands in %s after the refused return, want testing", returnRefused, got)
		}
		l.note("control: handoff_complete {verdict fail, return_to 2} %s; %s still stands in testing, so the check of client-return-to fails on it", outcome, returnRefused)
		taken = l.client(l.root, tester, "handoff_complete", map[string]any{"summary": "every criterion holds", "verdict": "pass"}, l.report(tester))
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
		late := l.client(l.oldTree, tester, "complete", map[string]any{"summary": "every criterion holds", "verdict": "pass"}, l.report(tester))
		if err := refused(late, http.StatusConflict, "TASK_STOPPED"); err != nil {
			t.Fatalf("the older tester's report of its stopped task: %v", err)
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
	// stopped task's report refused TASK_STOPPED, whose control is the pass just taken.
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
		outcome := l.client(l.root, tester, "handoff_complete", map[string]any{"summary": "every criterion holds", "verdict": "pass"}, l.report(tester))
		if err := refused(outcome, http.StatusConflict, "TASK_STOPPED"); err != nil {
			t.Fatalf("the stopped task's report: %v", err)
		}
		l.note("executePhaseOp handoff_complete of the stopped task's tester: %s", outcome)
		if err := refused(taken, http.StatusConflict, "TASK_STOPPED"); err == nil {
			t.Fatalf("control: the check of TASK_STOPPED passed on a report of a task nobody stopped, %s", taken)
		} else {
			l.note("control: the same check on %s's taken pass fails: %v", returnRefused, err)
		}
	})
}

// newOwnerStepsClientLive boots the owner's rig of proof over issues issues of one project, which
// runs as project says, on a Dispatch this checkout builds and a GitHub that serves liveRepo as a
// real bare repository (serveRepository). Before the boot each issue gets a commit on its branch
// there and a colocated jj clone at the path workspace.Location gives it, standing on that branch,
// so each pull request, handoff and completion of the run names that real commit.
func newOwnerStepsClientLive(t *testing.T, proof liveProof, issues int, project config.Project) *ownerStepsClientLive {
	t.Helper()
	root := liveCLICheckout(t)
	owner, name, _ := strings.Cut(liveRepo, "/")
	home := t.TempDir()
	origin := githubtest.GitRepository(t, owner, name, "main")
	l := &ownerStepsClientLive{
		root: root, home: home, fixture: fixturegit.Isolated(t, home),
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
	return l
}

func (l *ownerStepsClientLive) implement() {
	t := l.t
	t.Helper()
	c := l.worker(claim.RoleImplementer)
	c.take()
	body, err := json.Marshal(map[string]string{"title": c.issue, "head": claim.IssueBranch(c.issue), "base": "main", "body": "Dispatch: " + c.issue})
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequest(http.MethodPost, l.github.url+"/repos/"+liveRepo+"/pulls", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	if status, answer := l.send(request); status != http.StatusCreated {
		t.Fatalf("open %s's pull request = %d %s, want 201", c.issue, status, answer)
	}
	head := l.fixture.Run(l.workspaces[c.issue], "jj", "log", "-r", "@-", "--no-graph", "-T", "commit_id")
	id, version := l.writeHandoffBodyOf(c.issue, c.session, "implement", string(headBody(c.issue, "implement", head)))
	if status, answer := l.complete(c, api.HandoffCompleteRequest{
		Summary: "implemented", Commit: head, HandoffID: id, HandoffVersion: version,
	}); status != http.StatusOK {
		t.Fatalf("the implementer's completion of %s = %d %s, want 200", c.issue, status, answer)
	}
	c.endTurn()
	l.waitPhase(phase.Testing)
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
// tree, report as the pane's handoff record answers it. It answers what the script printed. The
// run, and with it the client's requests to the daemon, ends at replyContext's moment, so a daemon
// that never answers fails the test by name before Go's alarm.
func (l *ownerStepsClientLive) client(tree string, c *stepClaimant, call string, args, report map[string]any) clientOutcome {
	t := l.t
	t.Helper()
	request := map[string]any{
		"daemon": l.d.base,
		"claim": map[string]any{"sessionID": c.session, "tree": c.issue, "issue": c.issue, "role": string(c.role),
			"secret": c.secret, "claimToken": string(c.token), "generation": 1},
		"call": call,
		"args": args,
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
	cmd := exec.CommandContext(ctx, "bun", filepath.Join(l.root, "scripts/e2e/owner-steps-client.ts"))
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

// report is what c's pane's handoff record answers for its completion: a record of its phase
// written to Dispatch under its own session now.
func (l *ownerStepsClientLive) report(c *stepClaimant) map[string]any {
	l.t.Helper()
	word := map[claim.Role]string{claim.RoleTester: "test", claim.RoleImplementer: "implement"}[c.role]
	head := l.fixture.Run(l.workspaces[c.issue], "jj", "log", "-r", "@-", "--no-graph", "-T", "commit_id")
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
