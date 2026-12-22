//go:build e2e

// The live proof's driver of an owner's plan: the owner of an issue writes its plan.md through the
// real `dispatch` CLI and gives it to Legion with register_plan, and the whole daemon runs the steps
// that plan names, in the order it names them and no other, then the merge with the retro beside
// it, while an issue whose owner gives no plan runs the project's default steps.
// scripts/e2e/owner-steps.sh builds this driver with `-tags e2e` and owns the nats-server and the
// PostgreSQL it runs against.
//
// Nothing of the plan's path is stood in for. Dispatch is the real server this checkout builds
// (startHandoffDispatch), on a database of its own on LEGION_TEST_PG_DSN's server. The daemon is the
// whole daemon (run, through startDaemonLogging) with dispatch_url at that server, so register_plan
// reads the plan's version from Dispatch with the daemon's own client, and each step record goes
// through the daemon's outbox to the real route. The issues walk as the package's whole-daemon tests
// of an owner's plan walk them (ownerStepsRig, owner_steps_rig_test.go): each fact of GitHub reaches
// the daemon through its own reads of a fake GitHub API and its own intake, never through a write to
// its store. The owner writes with the real CLI under bun in its own session, and the reader of the
// steps is the same CLI as a person of the project, with the personal token Dispatch minted for that
// person (stepRecordsLive).
//
// What is stood in for lies outside the plan: GitHub's REST API (stepRecordsGitHub), the Apps'
// tokens, Envoy's listener, and the panes, which the package's fake runtime launches and the driver
// plays.
package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// ownerStepsPlan is the plan the owner of the driver's first issue gives: one task a, whose steps
// are the implementer and then the reviewer.
var ownerStepsPlan = []string{"implementer", "reviewer"}

// ownerStepsAnyOrder is the plan the owner of the driver's fifth issue gives: one task a whose
// tester runs after its reviewer, in another order than the default steps'.
var ownerStepsAnyOrder = []string{"implementer", "reviewer", "tester"}

// ownerStepsCompletionPlan is the plan the owners of the driver's sixth and seventh issues give:
// one task a, the implementer then the tester, so one call finishes the implementer's step and the
// step that waits on the pull request's checks is the tester's.
var ownerStepsCompletionPlan = []string{"implementer", "tester"}

// ownerStepsWaitingOn is what the tester of those issues declares it waits on, and
// ownerStepsWakeAhead how far ahead of the declaration its wake time stands: well beyond the run,
// so a wait that ends within it ended on CI and never on its own time.
const (
	ownerStepsWaitingOn = "the checks of the pull request"
	ownerStepsWakeAhead = 2 * time.Hour
)

// ownerStepsLive holds the daemon rig and the Dispatch CLI reader for the same issues.
type ownerStepsLive struct {
	*ownerStepsRig
	reads *stepRecordsLive
}

func TestOwnerStepsLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, in newOwnerStepsLive).
	l := newOwnerStepsLive(t, "scripts/e2e/owner-steps.sh", 8)
	planned, byDefault, rowsDeleted, unplanned, anyOrder := l.issues[0].key, l.issues[1].key, l.issues[2].key, l.issues[3].key, l.issues[4].key
	oneCall, unsettled := l.issues[5].key, l.issues[6].key
	retest := l.issues[7].key
	l.note("Dispatch %s (database of its own), project %s whose default repository is %s, issues %s, %s, %s, %s, %s, %s, %s and %s; daemon at dispatch_url %s",
		l.dispatch.base, l.cfg.Project, liveRepo, planned, byDefault, rowsDeleted, unplanned, anyOrder, oneCall, unsettled, retest, l.cfg.DispatchURL)
	var plan string
	l.check("plan-written", func() {
		l.on(planned)
		plan = l.planWritten(ownerStepsPlan)
	})
	l.check("plan-registered", func() { l.planRegistered(plan, ownerStepsPlan) })
	l.check("walk-implementer-reviewer", func() {
		if err := l.ownersPlanWalked(ownerStepsPlan); err != nil {
			l.t.Fatal(err)
		}
	})
	l.check("steps-read", func() { l.stepsRead(planned, "a", ownerStepsPlan) })
	l.check("walk-default-steps", func() {
		l.on(byDefault)
		l.walkDefault()
		if err := l.defaultRowsHold(); err != nil {
			l.t.Fatal(err)
		}
		l.stepsRead(byDefault, "default", ownerStepsDefault)
	})
	l.check("control-default-rows-deleted", func() {
		l.on(rowsDeleted)
		l.walkDefault()
		if err := l.defaultRowsHold(); err != nil {
			l.t.Fatalf("control: the default steps' rows on %s do not hold before deletion: %v", rowsDeleted, err)
		}
		l.deletePlanRows()
		l.note("deleted %s's rows from plan_steps, plan_tasks and issue_plans after its default walk and row check passed", rowsDeleted)
		err := l.defaultRowsHold()
		if want := rowsDeleted + "'s issue_plans rows are []"; err == nil || !strings.Contains(err.Error(), want) {
			l.t.Fatalf("control: the check of the default steps' rows on %s, whose rows were deleted, says %v, want it to say %q", rowsDeleted, err, want)
		}
		l.note("control: the check of the default steps' rows fails on %s: %v", rowsDeleted, err)
	})
	l.check("control-refused", func() {
		l.on(unplanned)
		l.refused()
	})
	l.check("control-no-plan-rows", func() {
		l.on(unplanned)
		l.noPlanRows()
	})
	l.check("control-tester-first", func() {
		l.on(anyOrder)
		l.note("register_plan of `tester implementer reviewer` on %s: 409 %s; %s holds no plan rows", anyOrder, strings.TrimSpace(l.testerFirstRefused()), anyOrder)
	})
	l.check("walk-any-order", func() {
		l.on(anyOrder)
		l.givePlan(ownerStepsAnyOrder...)
		l.openGate(phase.Implementing)
		l.walkSteps(ownerStepsAnyOrder)
		if err := l.launchedInOrder([]claim.Role{claim.RoleImplementer, claim.RoleReviewer, claim.RoleTester}); err != nil {
			l.t.Fatal(err)
		}
		l.note("%s walked implementing, reviewing, testing and merging, with its retro beside the merge, and left merging on its merge for verifying or done, launching its implementer, its reviewer and its tester in that order", anyOrder)
		l.stepsRead(anyOrder, "a", ownerStepsAnyOrder)
	})

	// The sixth issue: one call finishes its implementer's step, and its tester's declared wait on
	// the pull request's checks gives its admission slot back until CI settles.
	var completion api.HandoffCompleteRequest
	var implementer *stepClaimant
	var declared api.WaitView
	l.check("control-report-required", func() {
		l.on(oneCall)
		implementer = l.oneCallImplementer(ownerStepsCompletionPlan)
		completion = api.HandoffCompleteRequest{Summary: "implemented", Commit: stepRecordsHead,
			Report: ownerStepsReport(oneCall, stepRecordsHead, "the empty list is covered")}
		reportless := completion
		reportless.Report = ""
		status, body := l.complete(implementer, reportless)
		refusedCompletion(t, fmt.Sprintf("the implementer's completion of %s with no report", oneCall), status, body, http.StatusBadRequest, "HANDOFF_REPORT_REQUIRED")
		if got := l.d.state().Issues[oneCall].Phase; got != phase.Implementing {
			t.Fatalf("control: %s stands in %s after the refused completion, want implementing", oneCall, got)
		}
		if launches := l.launchesOfRole(claim.RoleTester); len(launches) != 0 {
			t.Fatalf("control: %s's tester was launched %v on a refused completion, want never", oneCall, launches)
		}
		_, err := l.handoffRecorded(oneCall, "implement", implementer.session, completion.Report)
		if err == nil {
			t.Fatalf("control: the check of the record passed on %s, whose completion was refused", oneCall)
		}
		l.note("control: the implementer's completion of %s with no report: %d %s; it stands in implementing, no tester was launched, and the record check fails: %v",
			oneCall, status, strings.TrimSpace(body), err)
	})
	l.check("one-call-completion", func() {
		if status, body := l.complete(implementer, completion); status != http.StatusOK {
			t.Fatalf("the implementer's one call finishing its step of %s = %d %s, want 200", oneCall, status, body)
		}
		implementer.endTurn()
		l.waitPhase(phase.Testing)
		record, err := l.handoffRecorded(oneCall, "implement", implementer.session, completion.Report)
		if err != nil {
			t.Fatal(err)
		}
		printed, code := l.reads.cli("handoff-read", "--issue", oneCall, "--phase", "implement")
		if code != 0 {
			t.Fatalf("`dispatch handoff-read --issue %s --phase implement` as the person exited %d: %s", oneCall, code, printed)
		}
		for _, want := range []string{fmt.Sprintf("version %d (id %s)", record.Version, record.ID), "session " + implementer.session, completion.Report} {
			if !strings.Contains(printed, want) {
				t.Fatalf("`dispatch handoff-read --issue %s --phase implement` printed\n%s\nwant it to hold %q", oneCall, printed, want)
			}
		}
		prompt := l.worker(claim.RoleTester).take()
		for _, want := range []string{completion.Report, fmt.Sprintf("implement version %d", record.Version),
			string(claim.RoleImplementer), implementer.session, "Handoff commit: " + stepRecordsHead} {
			if !strings.Contains(prompt.Message, want) {
				t.Fatalf("the task %s's tester was given is\n%s\nwant it to carry %q", oneCall, prompt.Message, want)
			}
		}
		l.note("one handoff_complete carrying its report finished %s's implementing step: the daemon wrote the implement record %s version %d under the implementer's session %s, `dispatch handoff-read` prints it back to the person, and the tester's task carries that report with its author, version and head",
			oneCall, record.ID, record.Version, implementer.session)
	})
	l.check("control-retry-changed", func() {
		status, body := l.complete(implementer, completion)
		refusedCompletion(t, fmt.Sprintf("the implementer's completion of %s sent again", oneCall), status, body, http.StatusConflict, "HANDOFF_ALREADY_RECORDED")
		changed := completion
		changed.Report = ownerStepsReport(oneCall, stepRecordsHead, "reworded")
		changedStatus, changedBody := l.complete(implementer, changed)
		refusedCompletion(t, fmt.Sprintf("the implementer's completion of %s sent again with another report", oneCall), changedStatus, changedBody, http.StatusConflict, "HANDOFF_RETRY_CHANGED")
		if _, err := l.handoffRecorded(oneCall, "implement", implementer.session, completion.Report); err != nil {
			t.Fatalf("after the two retries, %s's implement record is not the one the first call wrote: %v", oneCall, err)
		}
		if _, err := l.handoffRecorded(oneCall, "implement", implementer.session, changed.Report); err == nil {
			t.Fatalf("control: the check of the record passed on the changed report, which Dispatch refused")
		}
		l.note("control: the same completion again: %d %s; with another report: %d %s; %s holds the one record the first call wrote",
			status, strings.TrimSpace(body), changedStatus, strings.TrimSpace(changedBody), oneCall)
	})
	l.check("control-slot-held-without-wait", func() {
		if err := l.holdsNoSlot(oneCall); err == nil {
			t.Fatalf("control: the check of the slot passed on %s before its tester declared a wait", oneCall)
		} else {
			l.note("control: %s holds its admission slot before the wait: %v", oneCall, err)
		}
	})
	l.check("declared-wait-gives-slot", func() {
		tester := l.worker(claim.RoleTester)
		declared = l.declareWait(tester, ownerStepsWaitingOn, ownerStepsWakeAhead)
		tester.endTurn()
		l.awaitNoSlot(oneCall, declared)
		l.note("%s's tester declared the wait %s on %q until %s: %s holds no admission slot, and the state names that wait",
			oneCall, declared.ID, declared.WaitingOn, declared.WakeAt.Format(time.RFC3339), oneCall)
	})
	l.check("ci-settles-the-wait", func() {
		l.on(oneCall)
		tester := l.worker(claim.RoleTester)
		l.publishSettlementOf(l.number, stepRecordsHead, 1, []string{"unit"}, nil)
		told := l.awaitSettlementTold(tester, l.number)
		news := l.waitNews(tester, declared.ID)
		if !news.Ended {
			t.Fatalf("the news report of %s's wait %s answered %+v, want the wait ended", oneCall, declared.ID, news)
		}
		l.awaitSlot(oneCall)
		if !time.Now().Before(declared.WakeAt) {
			t.Fatalf("the wait of %s ended at or after its wake time %s, so its end says nothing of CI", oneCall, declared.WakeAt.Format(time.RFC3339))
		}
		l.note("CI settled on %s's pull request and %s's tester was told %q, well before the wait's time %s; the wait ended and %s holds its admission slot again",
			oneCall, oneCall, told.Payload, declared.WakeAt.Format(time.RFC3339), oneCall)
	})
	l.check("control-ci-unsettled-keeps-the-wait", func() {
		l.on(unsettled)
		waiter := l.oneCallImplementer(ownerStepsCompletionPlan)
		if status, body := l.complete(waiter, api.HandoffCompleteRequest{Summary: "implemented", Commit: stepRecordsHead,
			Report: ownerStepsReport(unsettled, stepRecordsHead, "the work this issue reports")}); status != http.StatusOK {
			t.Fatalf("the implementer's one call finishing its step of %s = %d %s, want 200", unsettled, status, body)
		}
		waiter.endTurn()
		l.waitPhase(phase.Testing)
		tester := l.worker(claim.RoleTester)
		tester.take()
		standing := l.declareWait(tester, ownerStepsWaitingOn, ownerStepsWakeAhead)
		tester.endTurn()
		l.awaitNoSlot(unsettled, standing)
		// Its CI settles nowhere: the step watches liveSettle for the message that must not come.
		time.Sleep(liveSettle)
		if told := l.settlementTold(tester, l.number); len(told) != 0 {
			t.Fatalf("control: %s's tester was told %v while its CI has not settled, want nothing", unsettled, told)
		}
		if stands := l.standingWait(unsettled); stands == nil || stands.ID != standing.ID {
			t.Fatalf("control: the wait of %s reads %+v, want %s standing while its CI has not settled", unsettled, stands, standing.ID)
		}
		if err := l.holdsNoSlot(unsettled); err != nil {
			t.Fatalf("control: %s holds an admission slot while its worker's wait stands: %v", unsettled, err)
		}
		if !time.Now().Before(standing.WakeAt) {
			t.Fatalf("control: the run reached the wake time %s of %s's wait, so the case says nothing of a worker woken before it", standing.WakeAt.Format(time.RFC3339), unsettled)
		}
		l.note("control: %s's tester, whose CI has not settled, was told nothing in %s and is not woken before its wake time %s: its wait %s stands and %s holds no admission slot",
			unsettled, liveSettle, standing.WakeAt.Format(time.RFC3339), standing.ID, unsettled)
	})
	l.check("acceptance-wait-returns-to-testing", func() {
		l.on(retest)
		l.returnAcceptanceAtMovedHead()
	})
}

func (l *ownerStepsLive) returnAcceptanceAtMovedHead() {
	t := l.t
	t.Helper()
	steps := []string{"implementer", "tester", "reviewer", "acceptance:owner"}
	l.planRegistered(l.planWritten(steps), steps)
	l.openGate(phase.Implementing)
	l.runStep("implementer", answerPass, phase.Testing)
	l.test()
	l.review("APPROVED", phase.Accepting)

	movedHead := stepCommitsTested
	movedAt := time.Now().UTC().Truncate(time.Second)
	l.github.mu.Lock()
	pull := l.github.find(l.number)
	if pull == nil {
		l.github.mu.Unlock()
		t.Fatalf("the implementer never opened pull request %d", l.number)
	}
	pull.head, pull.updated = movedHead, movedAt
	l.github.mu.Unlock()
	l.publishSynchronizeOf(l.number, l.key, movedHead, "main", l.title(), movedAt)
	if recorded := linkedRow(t, l.st.Pool(), liveRepo, l.number); recorded == nil ||
		recorded.State != record.PullRequestOpen || recorded.HeadSHA != movedHead {
		t.Fatalf("pull request %d after synchronize = %+v; want it open at %s", l.number, recorded, movedHead)
	}

	signOff := func() {
		owner := l.worker(claim.RoleArchitect)
		owner.ownTurn()
		if status, body := l.d.request(http.MethodPost, "/legion/v1/signoff", api.SignOffRequest{
			GrantID: owner.grant(), Issue: l.key, Task: "a",
		}, false); status != http.StatusOK {
			t.Fatalf("sign-off of %s = %d %s, want 200", l.key, status, body)
		}
	}
	l.waitPhase(phase.Accepting)
	signOff()
	task := func() record.PlanTask {
		t.Helper()
		p := l.storedPlan(l.key, 1)
		if p == nil || !p.TaskAttestations {
			t.Fatal("the running plan has no attestation gate")
		}
		a, ok := p.TaskOf("a")
		if !ok {
			t.Fatal("the running plan no longer contains task a")
		}
		return a
	}
	waiting := task()
	if waiting.Place.Position != 4 || waiting.StepWait != record.StepWaitAttestation || waiting.JoinedHead != stepRecordsHead {
		t.Fatalf("after signing off %s's old evidence: task %+v; want acceptance waiting on attestation", l.key, waiting)
	}
	checkMergeRun := func(want bool) {
		t.Helper()
		var started bool
		if err := l.st.Pool().QueryRow(t.Context(), `select exists (
			select 1 from step_starts where issue = $1 and kind = 'merge'
		)`, l.key).Scan(&started); err != nil || started != want {
			t.Fatalf("merge run exists = %v, read error = %v; want %v", started, err, want)
		}
	}
	l.waitSteps("the first acceptance to close in Dispatch", func(read stepRecordsRead) error {
		first := read.find("step", 4, 1)
		if first.Task != "a" || first.EndedAt == nil {
			return fmt.Errorf("first acceptance record = %+v; want a closed run", first)
		}
		return nil
	})
	checkMergeRun(false)
	l.note("%s's pull request %d moved from %s to %s during acceptance; sign-off left it waiting for attestation, with no merger",
		l.key, l.number, stepRecordsHead, movedHead)

	owner := l.worker(claim.RoleArchitect)
	owner.ownTurn()
	if status, body := l.d.request(http.MethodPost, "/legion/v1/phase/backward", api.PhaseBackwardRequest{
		GrantID: owner.grant(), Issue: l.key, Task: "a", To: phase.Testing, Reason: "Run the checks on the current pull request head.",
	}, false); status != http.StatusOK {
		t.Fatalf("architect's backward move of %s = %d %s, want 200", l.key, status, body)
	}
	l.waitPhase(phase.Testing)
	returned := task()
	if returned.StepWait != record.StepWaitNone || returned.Place.Position != 2 ||
		returned.BranchOf(l.key) != waiting.BranchOf(l.key) || returned.PlanVersion != waiting.PlanVersion {
		t.Fatalf("after return: task %+v; want the same branch and plan at testing with no wait", returned)
	}
	waitStartedAt := func(kind string, step, attempt int, head string) {
		t.Helper()
		l.waitSteps(fmt.Sprintf("%s %d run %d at %s", kind, step, attempt, head), func(read stepRecordsRead) error {
			run := read.find(kind, step, attempt)
			if run.Task != "a" || run.StartedAt == nil || run.StartCommit == nil || *run.StartCommit != head {
				return fmt.Errorf("Dispatch has record %+v; want task a's run at %s", run, head)
			}
			return nil
		})
	}
	tester := l.worker(claim.RoleTester)
	tester.take()
	waitStartedAt("step", 2, 2, movedHead)
	reviewer := l.worker(claim.RoleReviewer)
	previous := l.d.claim(reviewer.token).Generation
	l.finish(tester, "test", testCompletion(movedHead), phase.Reviewing)
	resumed := l.awaitResumePast(reviewer.token, previous)
	l.awaitActualLaunch(reviewer.token, resumed)
	reviewer.closeConn()
	reviewer.relaunched()
	reviewer.take()
	waitStartedAt("step", 3, 2, movedHead)
	l.approveAt(reviewer, l.number, movedHead)
	l.finish(reviewer, "review", api.HandoffCompleteRequest{Summary: "Reviewed the current head.", Commit: movedHead}, phase.Accepting)
	checkMergeRun(false)

	signOff()
	l.waitPhase(phase.Merging)
	l.worker(claim.RoleMerger).take()
	waitStartedAt("step", 4, 2, movedHead)
	waitStartedAt("merge", 0, 1, movedHead)
	checkMergeRun(true)
	l.note("%s returned to testing without a new branch or plan; the tester and reviewer passed %s, and only its fresh sign-off started the merger", l.key, movedHead)
}

// newOwnerStepsLive is the run a live driver of an owner's plan makes around its checks: the broker
// the script names (or a skip naming script), the checkout its script runs from and bun on PATH
// (liveCLICheckout), the rig over issues issues on a Dispatch this checkout builds, and the person's
// CLI with a personal token Dispatch minted for that person.
func newOwnerStepsLive(t *testing.T, script string, issues int) *ownerStepsLive {
	t.Helper()
	fixtureenv.Live(t)
	proof := newLiveProof(t, script)
	root := liveCLICheckout(t)
	rig := newOwnerStepsRig(t, proof, startHandoffDispatch(t, root).scratchDispatch, issues, config.Project{})
	l := &ownerStepsLive{ownerStepsRig: rig, reads: &stepRecordsLive{stepRecordsRig: rig.stepRecordsRig, root: root, cliHome: t.TempDir()}}
	l.reads.mintReader("owner-steps-reader")
	return l
}

// check runs one of a live proof's checks between its `== <name>` line and its one line of outcome,
// `ok <name> (<s>s)`, or `FAIL <name> (<s>s)` when the check failed the test, which ends the run.
func (p *liveProof) check(name string, body func()) {
	p.t.Helper()
	started := time.Now()
	fmt.Printf("== %s\n", name)
	defer func() {
		if p.t.Failed() {
			fmt.Printf("FAIL %s (%ds)\n", name, int(time.Since(started).Seconds()))
		}
	}()
	body()
	if p.t.Failed() {
		p.t.FailNow()
	}
	fmt.Printf("ok %s (%ds)\n", name, int(time.Since(started).Seconds()))
}

// issueDocument is one document of an issue's own read of its documents
// (GET /api/v1/issues/{key}/summary).
type issueDocument struct {
	ID            string `json:"id"`
	Slug          string `json:"slug"`
	LatestVersion int    `json:"latest_version"`
}

// architectWritesPlan runs the owner's session, the architect's claim of the walk's issue, through
// the real `dispatch artifact --issue <KEY> --name plan.md --content <content>` of the CLI checkout
// root, with cliHome as the command's home. It answers what the command printed, its exit code,
// and the documents the issue's own read lists after it.
func (r *ownerStepsRig) architectWritesPlan(root, cliHome, content string) (string, int, []issueDocument) {
	t := r.t
	t.Helper()
	owner := r.worker(claim.RoleArchitect)
	shell := cliShell{t: t, dir: cliHome, session: owner.session, base: r.dispatch.base, token: r.dispatch.token}
	out, code := shell.bun(nil, dispatchCLI(root), "artifact", "--issue", r.key, "--name", "plan.md", "--content", content)
	var summary struct {
		Documents []issueDocument `json:"documents"`
	}
	if err := r.personRead("/api/v1/issues/"+r.key+"/summary", &summary); err != nil {
		t.Fatalf("read the documents of %s: %v", r.key, err)
	}
	return string(out.stdout) + string(out.stderr), code, summary.Documents
}

// planWrittenAt fails the test unless an architectWritesPlan wrote plan.md: the command exited 0
// and printed the document's reference `dispatch://<KEY>/artifact/plan-md`, the issue lists one
// document of that slug, and the daemon's own client reads it back at version 1 as one plan_task
// block task holding attributes. It answers the document's id, which register_plan takes.
func (r *ownerStepsRig) planWrittenAt(printed string, code int, documents []issueDocument, task string, attributes map[string]string) string {
	t := r.t
	t.Helper()
	if ref := "dispatch://" + r.key + "/artifact/plan-md"; code != 0 || !strings.Contains(printed, ref) {
		t.Fatalf("`dispatch artifact --issue %s --name plan.md` exited %d and printed %q, want 0 and the reference %s", r.key, code, printed, ref)
	}
	id := ""
	for _, document := range documents {
		if document.Slug == "plan-md" {
			if id != "" || document.LatestVersion != 1 {
				t.Fatalf("the documents of %s are %+v, want one plan-md at version 1", r.key, documents)
			}
			id = document.ID
		}
	}
	if id == "" {
		t.Fatalf("the documents of %s are %+v, want one of the slug plan-md", r.key, documents)
	}
	read, err := dispatch.New(r.dispatch.base, dispatch.BearerTransport(r.dispatch.token, nil)).PlanDocument(context.Background(), id, 1)
	if err != nil {
		t.Fatalf("read %s at version 1 as the daemon: %v", id, err)
	}
	if read.ArtifactID != id || read.IssueKey != r.key || read.Version != 1 || len(read.Blocks) != 1 ||
		read.Blocks[0].Type != "plan_task" || read.Blocks[0].ID != task {
		t.Fatalf("%s at version 1 reads %+v, want one plan_task block %s on %s", id, read, task, r.key)
	}
	for name, want := range attributes {
		if got := read.Blocks[0].Attributes[name]; got != want {
			t.Fatalf("%s at version 1 gives block %s %s %q, want %q", id, task, name, got, want)
		}
	}
	return id
}

// planTaken is register_plan of plan at version 1 under the architect's claim grant: 200, the plan
// at version 1 with one task naming steps, which the daemon's plan rows record. It answers the
// answer's body.
func (r *ownerStepsRig) planTaken(plan, task string, steps []string) string {
	t := r.t
	t.Helper()
	status, body := r.registerPlan(plan, 1)
	if status != http.StatusOK {
		t.Fatalf("register_plan of %s version 1 = %d %s, want 200", plan, status, body)
	}
	var taken api.PlanRegisterResponse
	decodeInto(t, "the answer of register_plan", body, &taken)
	if taken.Plan.Version != 1 || len(taken.Plan.Tasks) != 1 || taken.Plan.Tasks[0].ID != task ||
		!slices.Equal(taken.Plan.Tasks[0].Steps, steps) || r.planRows() == 0 {
		t.Fatalf("register_plan answered %s, want version 1 with one task %s naming %v, recorded", body, task, steps)
	}
	return strings.TrimSpace(body)
}

// planWritten is the owner's session writing plan.md on the issue with one block
// `:::plan_task{#a steps="<steps>"}` (architectWritesPlan, planWrittenAt). It answers the
// document's id.
func (l *ownerStepsLive) planWritten(steps []string) string {
	l.t.Helper()
	want := strings.Join(steps, " ")
	printed, code, documents := l.architectWritesPlan(l.reads.root, l.reads.cliHome, planOf(steps...))
	id := l.planWrittenAt(printed, code, documents, "a", map[string]string{"steps": want})
	l.note("the owner's session %s wrote plan.md (%s) on %s with `dispatch artifact`; version 1 reads one plan_task block a, steps %q", l.worker(claim.RoleArchitect).session, id, l.key, want)
	return id
}

// planRegistered is the owner giving version 1 of plan, before the gate opens (planTaken).
func (l *ownerStepsLive) planRegistered(plan string, steps []string) {
	t := l.t
	t.Helper()
	if got := string(l.d.state().Issues[l.key].Phase); got != string(phase.Admitted) {
		t.Fatalf("%s stands in %s when its owner gives its plan, want admitted, before its gate opens", l.key, got)
	}
	l.note("POST /legion/v1/plans/register with the architect's grant, version 1: 200 %s", l.planTaken(plan, "a", steps))
}

// ownersPlanWalked is walk-implementer-reviewer: the issue's gate opens, and it walks the steps of
// its owner's plan (steps), then its merge with its retro beside it, which takes it to verifying or
// on to done, with no planner and no tester launched at any point. The error names what does not
// hold.
func (l *ownerStepsLive) ownersPlanWalked(steps []string) error {
	l.t.Helper()
	first := l.firstStep()
	if want := stepPhase(l.t, steps[0]); first != want {
		return fmt.Errorf("%s's gate opened and its first step is %s, want %s, the first step of its owner's plan (planner launched %v)",
			l.key, first, want, l.launchesOfRole(claim.RolePlanner))
	}
	l.walkSteps(steps)
	for _, role := range []claim.Role{claim.RolePlanner, claim.RoleTester} {
		if launches := l.launchesOfRole(role); len(launches) != 0 {
			return fmt.Errorf("%s's %s was launched %v on the plan %v, want never", l.key, role, launches, steps)
		}
	}
	l.note("%s walked %s, then merging with its retro beside it, and left merging on its merge; no planner and no tester was launched", l.key, strings.Join(steps, ", "))
	return nil
}

// stepsRead runs `dispatch steps --issue <issue>` as the person and holds that it prints task's
// steps, each step of steps at its place, then the merge and the retro, which its last step's pass
// starts together, each ended passed, and no other run.
func (l *ownerStepsLive) stepsRead(issue, task string, steps []string) {
	t := l.t
	t.Helper()
	l.on(issue)
	var want []stepWant
	types := map[string]string{"planner": "planning", "implementer": "implementation", "tester": "testing", "reviewer": "review", "acceptance:owner": "review"}
	for place, step := range steps {
		role, _, _ := strings.Cut(step, ":")
		want = append(want, stepWant{kind: "step", step: place + 1, attempt: 1, role: role, typ: types[step], result: "passed"})
	}
	want = append(want, stepWant{kind: "merge", attempt: 1, role: "merger", result: "passed"},
		stepWant{kind: "retro", attempt: 1, role: "implementer", result: "passed"})
	var out string
	var err error
	// The records ride the outbox, so `dispatch steps` holds them a moment after the walk ends.
	for deadline := time.Now().Add(stepRecordsWait); ; time.Sleep(time.Second) {
		var code int
		out, code = l.reads.steps()
		if code != 0 {
			t.Fatalf("`dispatch steps --issue %s` exited %d: %s", issue, code, out)
		}
		if err = taskLinesHold(issue, out, task, want); err == nil || time.Now().After(deadline) {
			break
		}
	}
	if err != nil {
		t.Fatalf("`dispatch steps --issue %s` printed\n%s\nand the read does not hold task %s's walk: %v", issue, out, task, err)
	}
	l.note("`dispatch steps --issue %s` as the person, exit 0:", issue)
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		l.note("  %s", line)
	}
}

// taskLinesHold says whether out, what `dispatch steps --issue <issue>` printed, holds a header of
// one task and exactly the runs of want, each of task, ended with its result and with an agent. The
// line of the task's needs and planned steps before its runs is no run, and parseSteps passes it
// over.
func taskLinesHold(issue, out, task string, want []stepWant) error {
	printed, err := parseSteps(issue, out)
	if err != nil {
		return err
	}
	for _, w := range want {
		got := findLine(printed.lines, w)
		switch {
		case got.text == "":
			return fmt.Errorf("no line of %s", lineName(w))
		case got.task != task || got.role != w.role || got.typ != printedType(w) || got.agent == "-":
			return fmt.Errorf("%s prints %q: want task %s, role %s, type %s and an agent", lineName(w), got.text, task, w.role, printedType(w))
		case !printedMoment(got.ended) || got.result != w.result:
			return fmt.Errorf("%s prints %q: want an end and result %s", lineName(w), got.text, w.result)
		}
	}
	if len(printed.lines) != len(want) || printed.tasks != 1 {
		return fmt.Errorf("the header says %d steps in %d tasks and %d lines follow it, want %d steps in 1 tasks", printed.steps, printed.tasks, len(printed.lines), len(want))
	}
	return nil
}

// walkDefault is the walk of an issue whose owner gives no plan: its gate opens, and it walks the
// default steps, then its merge with its retro beside it, which takes it to verifying or on to done.
func (l *ownerStepsLive) walkDefault() {
	l.t.Helper()
	l.openGate(phase.Planning)
	l.walkSteps(ownerStepsDefault)
	l.note("%s, given no plan, walked planning, implementing, testing, then reviewing, accepting (the architect's sign-off) and merging, with its retro beside the merge, and left merging on its merge for verifying or done", l.key)
}

// defaultRowsHold says whether the walk's issue, merged, holds the rows of the default steps: one
// plan version 0 of the source default, its task default done, a plan_steps row at each place 1 to
// 5 naming the role of that default step, and one start of each in step_starts. The error names the
// first that does not hold.
func (l *ownerStepsLive) defaultRowsHold() error {
	t := l.t
	t.Helper()
	ctx := context.Background()
	pool := l.st.Pool()
	var versions []string
	rows, err := pool.Query(ctx, "select version || ' ' || source from issue_plans where issue = $1 order by version", l.key)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			t.Fatal(err)
		}
		versions = append(versions, v)
	}
	rows.Close()
	if !slices.Equal(versions, []string{"0 default"}) {
		return fmt.Errorf("%s's issue_plans rows are %v, want one version 0 of the source default", l.key, versions)
	}
	var state string
	if err := pool.QueryRow(ctx, "select state from plan_tasks where issue = $1 and task = 'default'", l.key).Scan(&state); err != nil {
		return fmt.Errorf("%s has no plan_tasks row of the task default: %v", l.key, err)
	}
	if state != "done" {
		return fmt.Errorf("%s's task default is %s, want done", l.key, state)
	}
	var places []string
	rows, err = pool.Query(ctx, "select position || ' ' || role from plan_steps where issue = $1 and task = 'default' order by position", l.key)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			t.Fatal(err)
		}
		places = append(places, p)
	}
	rows.Close()
	if want := []string{"1 planner", "2 implementer", "3 tester", "4 reviewer", "5 acceptance"}; !slices.Equal(places, want) {
		return fmt.Errorf("%s's plan_steps of task default are %v, want %v", l.key, places, want)
	}
	starts := l.stepStarts()
	for place := 1; place <= len(ownerStepsDefault); place++ {
		prefix := fmt.Sprintf("default step %d starts 1 ", place)
		if !slices.ContainsFunc(starts, func(s string) bool { return strings.HasPrefix(s, prefix) }) {
			return fmt.Errorf("%s's step starts are %v, want task default's step %d started once", l.key, starts, place)
		}
	}
	l.note("%s holds issue_plans %v, task default done, plan_steps %v, and one start of each step", l.key, versions, places)
	return nil
}

// refused is control-refused: a plan whose task a names `implementer checker` is refused 409
// PLAN_REFUSED with the refusal of a role nobody defines, naming task a, and records nothing.
func (l *ownerStepsLive) refused() {
	t := l.t
	t.Helper()
	plan := l.document("checker-plan.md", planOf("implementer", "checker"))
	status, body := l.registerPlan(plan, 1)
	var refusal api.PlanRefusal
	if status == http.StatusConflict {
		decodeInto(t, "the refusal of register_plan", body, &refusal)
	}
	want := api.PlanReason{Task: "a", Reason: "step 2 of task a names the role checker, which neither Legion, the plan nor the repository's .legion/roles defines."}
	if status != http.StatusConflict || refusal.Code != "PLAN_REFUSED" || !slices.Contains(refusal.Reasons, want) {
		t.Fatalf("register_plan of the plan `implementer checker` = %d %s, want 409 PLAN_REFUSED with the reason %+v", status, body, want)
	}
	if rows := l.planRows(); rows != 0 {
		t.Fatalf("the refused plan left %d plan rows on %s, want none", rows, l.key)
	}
	l.note("register_plan of `implementer checker`: %d %s; %s holds no plan rows", status, strings.TrimSpace(body), l.key)
}

// noPlanRows is control-no-plan-rows: the issue's owner gives the plan ownerStepsPlan, and its rows
// in plan_steps, plan_tasks and issue_plans, at every generation, are deleted from the daemon's
// store before its gate opens. It starts a planner, and the check of walk-implementer-reviewer must
// say so.
func (l *ownerStepsLive) noPlanRows() {
	t := l.t
	t.Helper()
	l.givePlan(ownerStepsPlan...)
	l.deletePlanRows()
	l.note("gave %s the plan %v and deleted its rows from plan_steps, plan_tasks and issue_plans before its gate opened", l.key, ownerStepsPlan)
	err := l.ownersPlanWalked(ownerStepsPlan)
	if err == nil || !strings.Contains(err.Error(), "first step is planning") {
		t.Fatalf("control: the check of the walk of %s, whose plan rows were deleted, says %v, want it to name planning as its first step", l.key, err)
	}
	l.awaitLaunch(l.token(claim.RolePlanner))
	l.note("control: %s started a planner, and the walk's check fails: %v", l.key, err)
}

// decodeInto decodes body into into, failing the test with what it decoded.
func decodeInto(t *testing.T, what, body string, into any) {
	t.Helper()
	if err := json.Unmarshal([]byte(body), into); err != nil {
		t.Fatalf("decode %s %q: %v", what, body, err)
	}
}

// ownerStepsReport is the implementer's handoff report of issue: one JSON object naming the head
// the work it reports was done against, with the spacing, the line break and the key order a
// re-encoding would lose, so a record read back byte for byte proves the daemon wrote what the
// completion carried. note tells one report of another.
func ownerStepsReport(issue, head, note string) string {
	return fmt.Sprintf("{ \"schemaVersion\": 1,\n  \"phase\": \"implement\", \"issue\": %q,\n  \"head\": %q, \"note\": %q }", issue, head, note)
}

// oneCallImplementer gives the walk's issue the plan steps, opens its gate, lists its pull request
// on GitHub as the implementer's completion needs it, and answers its implementer in the turn its
// first task started.
func (l *ownerStepsLive) oneCallImplementer(steps []string) *stepClaimant {
	l.t.Helper()
	l.givePlan(steps...)
	l.openGate(phase.Implementing)
	if !l.github.opened(l.number) {
		l.github.open(claim.IssueBranch(l.key), l.number)
	}
	c := l.worker(claim.RoleImplementer)
	c.take()
	return c
}

// refusedCompletion fails the test unless status and body are the refusal status with code, what
// naming the call in the failure.
func refusedCompletion(t *testing.T, what string, status int, body string, want int, code string) {
	t.Helper()
	var refusal api.Failure
	if status == want {
		decodeInto(t, "the refusal of "+what, body, &refusal)
	}
	if status != want || refusal.Code != code {
		t.Fatalf("%s = %d %s, want %d %s", what, status, body, want, code)
	}
}

// ownerStepsHandoff is one handoff record of an issue as Dispatch answers it: its id, phase and
// version, which the issue's list carries, and its author, step session and body, which the record
// itself does.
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

// handoffRecorded is the one record of word Dispatch holds on issue, written under session with
// the body report, read as a person reads it: the issue's handoffs
// (GET /api/v1/issues/{key}/handoffs) narrowed to that word, then each of them read whole
// (GET /api/v1/handoffs/{id}). The error names what does not hold: no record, more than one, an
// author that is not that session, or a body that is not report byte for byte.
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

// declareWait is c declaring, through the route its `declare_wait` posts to, that it waits on
// waitingOn until ahead from now, and answers the declaration the daemon recorded.
func (l *ownerStepsLive) declareWait(c *stepClaimant, waitingOn string, ahead time.Duration) api.WaitView {
	t := l.t
	t.Helper()
	status, body := l.d.request(http.MethodPost, "/legion/v1/claims/wait", api.WaitRequest{
		ClaimToken: c.token, SessionID: c.session, Secret: c.secret, WaitingOn: waitingOn,
		WakeAt: time.Now().UTC().Add(ahead).Format(time.RFC3339)}, false)
	if status != http.StatusOK {
		t.Fatalf("the %s of %s declaring a wait on %q = %d %s, want 200", c.role, c.issue, waitingOn, status, body)
	}
	var answer api.WaitResponse
	decodeInto(t, "the answer of the wait declaration", string(body), &answer)
	if answer.Wait == nil || answer.Wait.ID == "" || answer.Wait.WaitingOn != waitingOn {
		t.Fatalf("the wait declaration of %s answered %s, want the declaration it recorded on %q", c.issue, body, waitingOn)
	}
	return *answer.Wait
}

// waitNews is c's session reporting the news that reached it, as its plugin reports it for the
// declaration id, and answers whether the daemon ended the wait on it.
func (l *ownerStepsLive) waitNews(c *stepClaimant, id string) api.WaitNewsResponse {
	t := l.t
	t.Helper()
	status, body := l.d.request(http.MethodPost, "/legion/v1/claims/wait-news", api.WaitNewsRequest{
		ClaimToken: c.token, SessionID: c.session, Secret: c.secret, WaitID: id}, false)
	if status != http.StatusOK {
		t.Fatalf("the news report of %s's wait %s = %d %s, want 200", c.issue, id, status, body)
	}
	var answer api.WaitNewsResponse
	decodeInto(t, "the answer of the news report", string(body), &answer)
	return answer
}

// holdsNoSlot is nil when the daemon's state holds no admission slot for key, and otherwise says
// which slot holders name it.
func (l *ownerStepsRig) holdsNoSlot(key string) error {
	l.t.Helper()
	if active := l.d.state().Admission.Active; slices.Contains(active, key) {
		return fmt.Errorf("the issues holding an admission slot are %v, and %s is among them", active, key)
	}
	return nil
}

// standingWait is the declared wait the state holds for key, nil for an issue whose worker holds
// none.
func (l *ownerStepsRig) standingWait(key string) *api.WaitView {
	l.t.Helper()
	for _, wait := range l.d.state().Issues[key].Waits {
		if wait != nil {
			return wait
		}
	}
	return nil
}

// awaitNoSlot waits for key to hold no admission slot while the state names declared as the wait
// its worker declared.
func (l *ownerStepsRig) awaitNoSlot(key string, declared api.WaitView) {
	t := l.t
	t.Helper()
	testwait.WithinPolling(t, stepRecordsWait, 200*time.Millisecond, key+" to give its admission slot back for its worker's declared wait "+declared.ID, func() bool {
		stands := l.standingWait(key)
		return l.holdsNoSlot(key) == nil && stands != nil && stands.ID == declared.ID
	})
}

// awaitSlot waits for key to hold an admission slot again with no declared wait standing, which is
// where the end of its worker's wait leaves it.
func (l *ownerStepsRig) awaitSlot(key string) {
	t := l.t
	t.Helper()
	testwait.WithinPolling(t, stepRecordsWait, 200*time.Millisecond, key+" to take its admission slot back once its worker's wait ended", func() bool {
		return l.holdsNoSlot(key) != nil && l.standingWait(key) == nil
	})
}

// settlementTold is every message the daemon has published to c's role topic that names the pull
// request numbered number of the run's repository, which is what a CI settlement tells the workers
// of its pull request.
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

// awaitSettlementTold waits for the daemon to tell c of the settlement of the pull request
// numbered number, and answers the first message it told.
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
