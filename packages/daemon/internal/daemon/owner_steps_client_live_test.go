//go:build e2e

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
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

var clientPlan = []string{"implementer", "tester"}

const (
	ownerStepsWaitingOn = "the checks of the pull request"
	ownerStepsWakeAhead = 2 * time.Hour
)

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

var clientHosts = []string{"omp", "claude"}

type clientOutcome struct {
	OK      bool              `json:"ok"`
	Answer  json.RawMessage   `json:"answer"`
	Error   string            `json:"error"`
	Status  int               `json:"status"`
	Code    string            `json:"code"`
	Message string            `json:"message"`
	Methods []string          `json:"methods"`
	Told    []json.RawMessage `json:"told"`

	Contracts []string `json:"contracts"`
}

func (o clientOutcome) String() string {
	if o.OK {
		return "answered " + string(o.Answer)
	}
	return fmt.Sprintf("threw %s %d %s: %s", o.Error, o.Status, o.Code, o.Message)
}

func heldOlder(outcome clientOutcome, contract int) error {
	if !outcome.OK {
		return fmt.Errorf("it %s; the pinned client's own schema must parse what this daemon serves it", outcome)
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
		if row.Reason == string(record.HeldTaskStopped) || row.Reason == "children_before_retro" {
			return fmt.Errorf("it answered %s: the held word %q arrived at contract %d, which contract %d does not know", outcome.Answer, row.Reason, api.OwnerPlanContract, contract)
		}
	}
	return nil
}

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
		registered := l.client(l.oldTree, tester, "register", map[string]any{"bootToken": tester.bootToken, "sessionId": tester.session,
			"ompSessionFile": "/sessions/" + tester.session + ".jsonl", "agentId": tester.session, "pluginContract": l.oldContract}, nil)
		if want := fmt.Sprintf("speaks daemon API contract %d; this daemon requires %d", l.oldContract, api.DaemonAPIVersion()); registered.OK ||
			registered.Error != "LegionDaemonApiError" || registered.Status != http.StatusConflict || !strings.Contains(registered.Message, want) {
			t.Fatalf("the contract %d client's own registration %s, want LegionDaemonApiError 409 saying it %s", l.oldContract, registered, want)
		}
		l.note("contract %d client register() at its own contract: %s", l.oldContract, registered)
	})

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

func (l *ownerStepsClientLive) standing(issue string) string {
	l.t.Helper()
	return l.fixture.Run(l.workspaces[issue], "jj", "log", "-r", "@-", "--no-graph", "-T", "commit_id")
}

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
		var told []listenerPublish
		var stands *api.WaitView
		var slot error
		testwait.Holds(liveSettle, testwait.Poll, func() bool {
			told, stands, slot = l.settlementTold(tester, number), l.standingWait(issue), l.holdsNoSlot(issue)
			return len(told) != 0 || stands == nil || stands.ID != declared.ID || slot != nil || !time.Now().Before(declared.WakeAt)
		})
		if len(told) != 0 {
			t.Fatalf("control: %s's tester was told %v while its CI has not settled, want nothing", issue, told)
		}
		if stands == nil || stands.ID != declared.ID {
			t.Fatalf("control: the wait of %s reads %+v, want %s standing while its CI has not settled", issue, stands, declared.ID)
		}
		if slot != nil {
			t.Fatalf("control: %s holds an admission slot while its worker's wait stands: %v", issue, slot)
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

func (l *ownerStepsClientLive) olderClient() {
	t := l.t
	t.Helper()
	if !api.ContractOrderStamped() {
		t.Fatal("the older client requires the daemon's merge-order stamp")
	}
	const (
		pinnedFloorEntry = 20261218082828
		pinnedContract   = 371
	)
	floor, current := api.DaemonAPIFloor(), api.DaemonAPIVersion()
	if pinnedFloor, ok := api.ContractNumber(pinnedFloorEntry); !ok || floor != pinnedFloor {
		t.Fatalf("daemon API floor is contract %d, not the pinned floor entry %d; pin dispatch_owner_source in MODULE.bazel to the first main commit containing the new floor entry and update the fixture check", floor, pinnedFloorEntry)
	}
	tree := os.Getenv("LEGION_E2E_PREVIOUS_CLIENT")
	if !filepath.IsAbs(tree) {
		t.Fatal("LEGION_E2E_PREVIOUS_CLIENT must name the bundled client of the pinned commit")
	}
	printed := l.run(tree, "bash", "scripts/daemon-contract.sh")
	contract, err := strconv.Atoi(printed)
	if err != nil || contract != pinnedContract || contract < floor || contract >= current {
		t.Fatalf("pinned client reported contract %q, want contract %d (the first main build at or above floor %d and below daemon contract %d); check dispatch_owner_source in MODULE.bazel", printed, pinnedContract, floor, current)
	}
	l.oldTree, l.oldContract = tree, contract
	l.note("pinned plugin at contract %d, daemon at %d (pod floor %d)", contract, current, floor)
}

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
	program, contract := proofProgram(l.root, "owner-steps-client"), api.DaemonAPIVersion()
	if tree != l.root {
		program, contract = filepath.Join(tree, "owner-steps-client-earlier.js"), l.oldContract
	}
	ctx := testwait.Context(t)
	cmd := exec.CommandContext(ctx, l.bun, program)
	cmd.WaitDelay = time.Second
	cmd.Dir = l.workspaces[c.issue]
	cmd.Env = append(slices.Clone(l.fixture.Env),
		"ENVOY_CONFIG_FILE="+filepath.Join(l.home, "envoy.json"),
		"DISPATCH_STATE_DIR="+filepath.Join(l.home, "dispatch-state"),
		"DISPATCH_HOST=omp", "DISPATCH_SESSION_ID="+c.session,
		"DISPATCH_URL="+l.dispatch.base, "DISPATCH_TOKEN="+l.dispatch.token,
		"LEGION_ISSUE="+c.issue, "LEGION_WORKSPACE="+l.workspaces[c.issue],
		"OWNER_STEPS_CLIENT_REQUEST="+string(encoded))
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("bun %s %s: %v (testwait.Context: %v); stdout %q; stderr %q", program, call, err, ctx.Err(), out, stderr.String())
	}
	var last string
	for scanner := bufio.NewScanner(bytes.NewReader(out)); scanner.Scan(); {
		if line := strings.TrimSpace(scanner.Text()); strings.HasPrefix(line, "{") {
			last = line
		}
	}
	var outcome clientOutcome
	if err := json.Unmarshal([]byte(last), &outcome); err != nil {
		t.Fatalf("decode what bun %s %s printed, %q: %v (stderr %q)", program, call, out, err, stderr.String())
	}
	for _, stated := range outcome.Contracts {
		if stated != strconv.Itoa(contract) {
			t.Fatalf("bun %s %s stated the contract %s on a request, want its tree's, %d", program, call, stated, contract)
		}
	}
	return outcome
}

func (l *ownerStepsClientLive) report(c *stepClaimant) string {
	l.t.Helper()
	word := map[claim.Role]string{claim.RoleTester: "test", claim.RoleImplementer: "implement"}[c.role]
	return string(headBody(c.issue, word, l.standing(c.issue)))
}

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

func (l *ownerStepsClientLive) waitHeld(key, reason string) {
	l.t.Helper()
	l.waitPhaseOf(key, phase.Held)
	if got := l.d.state().Issues[key].HoldReason; got != reason {
		l.t.Fatalf("%s stands held for %q, want %q", key, got, reason)
	}
}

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

func stopTaken(outcome clientOutcome) error {
	if !outcome.OK || strings.TrimSpace(string(outcome.Answer)) != "{}" {
		return fmt.Errorf("stop_task %s, want 200 {}", outcome)
	}
	return nil
}

func refused(outcome clientOutcome, status int, code string) error {
	if outcome.OK || outcome.Error != "LegionDaemonApiError" || outcome.Status != status || outcome.Code != code {
		return fmt.Errorf("the client %s, want LegionDaemonApiError %d %s", outcome, status, code)
	}
	return nil
}

func toolRefused(outcome clientOutcome, status int, code string) error {
	if outcome.OK || outcome.Status != status || outcome.Code != code {
		return fmt.Errorf("the tool %s, want a refusal %d %s", outcome, status, code)
	}
	return nil
}

func ownerStepsReport(issue, head, note string) string {
	return fmt.Sprintf("{ \"schemaVersion\": 1,\n  \"phase\": \"implement\", \"issue\": %q,\n  \"head\": %q, \"note\": %q }", issue, head, note)
}

type ownerStepsHandoff struct {
	ID          string `json:"id"`
	Phase       string `json:"phase"`
	Version     int    `json:"version"`
	Body        string `json:"body"`
	StepSession string `json:"step_session"`
	Author      struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
	} `json:"author"`
}

func (l *ownerStepsRig) handoffRecorded(issue, word, session, report string) (ownerStepsHandoff, error) {
	t := l.t
	t.Helper()
	var listed []ownerStepsHandoff
	if err := l.personRead("/api/v1/issues/"+issue+"/handoffs", &listed); err != nil {
		t.Fatalf("read the handoffs of %s: %v", issue, err)
	}
	ofWord := slices.DeleteFunc(listed, func(record ownerStepsHandoff) bool { return record.Phase != word })
	if len(ofWord) != 1 {
		return ownerStepsHandoff{}, fmt.Errorf("%s holds %d %s records, want the one the completion wrote: %+v", issue, len(ofWord), word, ofWord)
	}
	var read ownerStepsHandoff
	if err := l.personRead("/api/v1/handoffs/"+ofWord[0].ID, &read); err != nil {
		t.Fatalf("read the %s record %s of %s: %v", word, ofWord[0].ID, issue, err)
	}
	if !writtenForStep(read.Author.Kind, read.Author.ID, read.StepSession, issue, session) {
		return ownerStepsHandoff{}, fmt.Errorf("%s's %s record %s was written by %+v for session %q, want %s for the session %s the claim registered",
			issue, word, read.ID, read.Author, read.StepSession, dispatch.DaemonSession(issue), session)
	}
	if read.Body != report {
		return ownerStepsHandoff{}, fmt.Errorf("%s's %s record %s holds the body %q, want the completion's report %q", issue, word, read.ID, read.Body, report)
	}
	return read, nil
}

func (l *ownerStepsRig) holdsNoSlot(key string) error {
	l.t.Helper()
	if active := l.d.state().Admission.Active; slices.Contains(active, key) {
		return fmt.Errorf("the issues holding an admission slot are %v, and %s is among them", active, key)
	}
	return nil
}

func (l *ownerStepsRig) standingWait(key string) *api.WaitView {
	l.t.Helper()
	for _, wait := range l.d.state().Issues[key].Waits {
		if wait != nil {
			return wait
		}
	}
	return nil
}

func (l *ownerStepsRig) awaitNoSlot(key string, declared api.WaitView) {
	t := l.t
	t.Helper()
	testwait.WithinPolling(t, stepRecordsWait, 200*time.Millisecond, key+" to give its admission slot back for its worker's declared wait "+declared.ID, func() bool {
		stands := l.standingWait(key)
		return l.holdsNoSlot(key) == nil && stands != nil && stands.ID == declared.ID
	})
}

func (l *ownerStepsRig) awaitSlot(key string) {
	t := l.t
	t.Helper()
	testwait.WithinPolling(t, stepRecordsWait, 200*time.Millisecond, key+" to take its admission slot back once its worker's wait ended", func() bool {
		return l.holdsNoSlot(key) != nil && l.standingWait(key) == nil
	})
}

func (l *ownerStepsRig) settlementTold(c *stepClaimant, number int) []listenerPublish {
	l.t.Helper()
	named := fmt.Sprintf("%s#%d", liveRepo, number)
	var told []listenerPublish
	for _, published := range l.notices.acceptedOn(notify.RoleTopicPrefix + string(c.token)) {
		if strings.Contains(published.Payload, named) {
			told = append(told, published)
		}
	}
	return told
}

func (l *ownerStepsRig) awaitSettlementTold(c *stepClaimant, number int) listenerPublish {
	t := l.t
	t.Helper()
	var told []listenerPublish
	testwait.WithinPolling(t, stepRecordsWait, 200*time.Millisecond, fmt.Sprintf("the settlement of %s#%d told to %s", liveRepo, number, c.token), func() bool {
		told = l.settlementTold(c, number)
		return len(told) > 0
	})
	return told[0]
}
