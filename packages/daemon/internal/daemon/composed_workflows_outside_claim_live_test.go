//go:build e2e

package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const composedOutsideClaimCase = "outside-claim"

type composedClaimLaunch struct {
	Number    uint64            `json:"number"`
	Session   string            `json:"session"`
	Agent     string            `json:"agent_key"`
	Placement *report.Placement `json:"placement"`
}

type composedClaimAttempt struct {
	ID          string                `json:"id"`
	TaskKey     string                `json:"task_key"`
	TeamIssue   string                `json:"team_issue"`
	TeamRun     string                `json:"team_run"`
	Current     bool                  `json:"current"`
	PassStands  bool                  `json:"pass_stands"`
	Report      *report.Receipt       `json:"report"`
	Inputs      []composedReviewInput `json:"inputs"`
	Independent []string              `json:"independent_for"`
	Launches    []composedClaimLaunch `json:"launches"`
}

type composedClaimSlot struct {
	ID        string     `json:"id"`
	Key       string     `json:"key"`
	Attempt   string     `json:"attempt"`
	TeamRun   string     `json:"team_run"`
	ClosedAt  *time.Time `json:"closed_at"`
	Cancelled bool       `json:"cancelled"`
}

type composedClaimStory struct {
	t           *testing.T
	f           *composedOutside
	contributor composedTeam
	released    composedTeam
	source      composedTeam
	local       *store.Store
	starts      []composedWorkerStart
	receipts    []report.Receipt
}

// TestComposedOutsideTaskClaimLive runs one story on a real Dispatch, two daemons of two projects and
// their controlled worker runtimes. A contributor races the source team for an original task that its
// own work needs while the source's plan holder keeps its own worker running. The contributor runs
// that task once; a team that released its plan custody and a session without the launch cannot
// report for it; the contributor cannot replace the source's plan; it runs a backlogged source's task
// without admitting that source; it reaches a child of its own approved issue only after the child's
// own approval and never without execution access; and its dependent consumes the original result
// with its author, revision and attestation.
//
//nolint:paralleltest // The composed driver owns the NATS server and evidence directory.
func TestComposedOutsideTaskClaimLive(t *testing.T) {
	if os.Getenv(liveNATSURLEnv) == "" && !slices.Contains(strings.Split(os.Getenv("LEGION_E2E_COMPOSED_CASES"), ","), composedOutsideClaimCase) {
		t.Skip("select the composed workflow case or run scripts/e2e/composed-workflows.sh")
	}
	if os.Getenv("LEGION_E2E_COMPOSED_EVIDENCE") == "" {
		evidence := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
		if evidence == "" {
			evidence = t.TempDir()
		}
		t.Setenv("LEGION_E2E_COMPOSED_EVIDENCE", evidence)
	}
	f := newComposedOutside(t, composedOutsideClaimCase)
	f.sourceApp()
	listener := f.deliveryListener()
	f.home.boot()
	f.other.boot()
	s := &composedClaimStory{t: t, f: f, local: openOutboxStore(t, f.home.pool)}
	s.contributor = f.team(f.other, "Contributor whose own work waits on an original source task")
	s.source = f.team(f.home, "Source whose plan holder keeps its own work running")
	if !s.part("teams-in-two-projects-share-no-parent", s.twoProjects) {
		return
	}
	first := f.publishPlan("source-first-plan-published", s.source, s.source.issue,
		composedPlanMarkdown("unrelated")+composedCheckMarkdown(s.source.issue, "unrelated-check", "unrelated"))
	f.selectAs("source-first-plan", s.source, s.source.issue, uuid.NewString(),
		composedPlanBody("owner", first, 1, composedOutsideTask("unrelated"), composedCheckingTask("unrelated-check", "unrelated")), http.StatusOK)
	unrelated := f.worker(f.home, s.source.issue, claim.RoleImplementer)
	f.assertStart(unrelated, s.source.issue, f.workflow("unrelated-started", s.source.issue).slot(t, "unrelated"))
	s.starts = append(s.starts, unrelated.start)
	s.released = s.waitingTeam("Second contributor whose plan custody is later released")
	pull := f.openDeliveryPull(listener, s.source.issue, claim.IssueBranch(s.source.issue), "main")
	f.waitPullHead(s.source.issue, pull)
	head := pull.head

	f.home.d.stop()
	sourceMarkdown := composedPlanMarkdown("unrelated", "contribution", "remaining", "spare") +
		composedCheckMarkdown(s.source.issue, "unrelated-check", "unrelated") + composedCheckMarkdown(s.source.issue, "own-check", "contribution") +
		composedCheckMarkdown(s.source.issue, "remaining-check", "remaining") + composedCheckMarkdown(s.source.issue, "spare-check", "spare")
	second, secondVersion := s.republish("source-second-plan-published", s.source, s.source.issue, sourceMarkdown)
	sourcePlan := uuid.NewString()
	sourceTasks := func() []map[string]any {
		merging := composedOutsideTask("contribution")
		merging["repository"], merging["pull_request"], merging["merges"] = composedSourceRepo, pull.number, true
		return []map[string]any{composedOutsideTask("unrelated"), merging, composedOutsideTask("remaining"), composedOutsideTask("spare"),
			composedCheckingTask("unrelated-check", "unrelated"), composedCheckingTask("own-check", "contribution"),
			composedCheckingTask("remaining-check", "remaining"), composedCheckingTask("spare-check", "spare")}
	}
	body := composedPlanBody("owner", second, secondVersion, sourceTasks()...)
	body["generation"] = 2
	f.selectAs("source-second-plan", s.source, s.source.issue, sourcePlan, body, http.StatusOK)
	offered := f.workflow("source-task-offered", s.source.issue)
	if kept := offered.slot(t, "unrelated"); kept.Attempt != unrelated.start.Attempt {
		t.Fatalf("UNKNOWN: the source's second plan replaced the running unrelated attempt %s with %+v", unrelated.start.Attempt, kept)
	}
	task, spare, left := offered.slot(t, "contribution"), offered.slot(t, "spare"), offered.slot(t, "remaining")
	if !task.Ready || task.Attempt != "" || !spare.Ready || spare.Attempt != "" {
		t.Fatalf("UNKNOWN: the original tasks must be ready and unheld before the race: %+v %+v", task, spare)
	}
	consumer := ":::plan_task{#independent role=\"tester\" merges=\"false\"}\nCheck independently.\n:::\n\n" +
		fmt.Sprintf(":::plan_task{#dependent role=\"joiner\" merges=\"false\" needs=%q}\nContinue after the original result.\n:::\n\n",
			composedOutsideRef(s.source.issue, "contribution")) +
		composedCheckMarkdown(s.contributor.issue, "dependent-check", "dependent")
	f.requireDaemonPlanSelection("consumer-selected", s.contributor, s.contributor.issue,
		f.publishPlan("consumer-published", s.contributor, s.contributor.issue, consumer))
	independent := f.worker(f.other, s.contributor.issue, claim.RoleTester)
	s.starts = append(s.starts, independent.start)

	reserved, err := s.local.ReserveTaskTake(t.Context(), s.source.issue, task.Key, task.ReadinessRevision)
	if err != nil {
		t.Fatal(err)
	}
	answers := f.raceInOrder(s.source.issue,
		composedRacer{name: "contributor", client: f.clients[f.other], path: composedTakePath(s.source.issue, task.Key),
			body: s.contributor.takeOf(s.source.issue, composedSourceRepo, "implementer", task.ReadinessRevision)},
		composedRacer{name: "source team", client: f.clients[f.home], path: composedTakePath(s.source.issue, task.Key),
			body: map[string]any{"team_run": reserved.TeamRun, "request_id": reserved.RequestID, "readiness_revision": reserved.ReadinessRevision}})
	var sourceGrant composedGrant
	if answers[1].status == http.StatusOK && json.Unmarshal(answers[1].body, &sourceGrant) == nil && sourceGrant.Attempt != "" {
		err = s.local.RecordTaskTake(t.Context(), reserved, sourceGrant.Attempt)
	} else {
		err = s.local.RefuseTaskTake(t.Context(), reserved)
	}
	if err != nil {
		t.Fatal(err)
	}
	var grant composedGrant
	if !s.part("raced-take-grants-one-team-one-attempt", func() {
		winner, held := oneTakeHolds(f.t, answers)
		if winner.name != "contributor" || held.TeamRun != s.contributor.run {
			f.t.Fatalf("the contributor's take, queued first, lost the original task to the %s: %+v", winner.name, held)
		}
		grant = held
		view := f.workflow("raced-task-held", s.source.issue)
		if slot := view.slot(f.t, "contribution"); slot.Attempt != grant.Attempt || slot.TeamRun != s.contributor.run {
			f.t.Fatalf("the original task is held by %+v, want the contributor's grant %+v", slot, grant)
		}
		var attempts []string
		for _, attempt := range composedClaimAttempts(f.t, view) {
			if attempt.TaskKey == task.Key {
				attempts = append(attempts, attempt.ID)
			}
		}
		if len(attempts) != 1 || attempts[0] != grant.Attempt {
			f.t.Fatalf("the raced task has attempts %v, want the one grant %s", attempts, grant.Attempt)
		}
	}) {
		return
	}
	sparing := f.takeFor("released-team-take", s.released, s.source.issue, spare.Key, composedSourceRepo, "implementer", spare.ReadinessRevision, http.StatusOK)
	f.home.restart()
	work := f.workerFor(f.other, s.source.issue, claim.RoleImplementer, task.Key)
	spared := f.workerFor(f.other, s.source.issue, claim.RoleImplementer, spare.Key)
	remaining := f.workerFor(f.home, s.source.issue, claim.RoleImplementer, left.Key)
	s.starts = append(s.starts, work.start, spared.start, remaining.start)
	if !s.part("source-worker-and-manager-keep-their-claims", func() {
		view := f.workflow("source-after-race", s.source.issue)
		f.assertStart(work, s.source.issue, view.slot(f.t, "contribution"))
		if executing, ok := work.start.Claim.Issue(); !ok || executing != s.contributor.issue || work.start.Attempt != grant.Attempt {
			f.t.Fatalf("the contributor's process received %+v for the grant %+v", work.start, grant)
		}
		if kept := view.slot(f.t, "unrelated"); kept.Attempt != unrelated.start.Attempt || kept.TeamRun != s.source.run {
			f.t.Fatalf("the take of the original task moved the unrelated source task from attempt %s to %+v", unrelated.start.Attempt, kept)
		}
		if ticks, running, err := startTicks(unrelated.start.PID); err != nil || !running || ticks != unrelated.start.StartTicks {
			f.t.Fatalf("the take of the original task stopped the unrelated source worker %d: ticks %d, running %t (%v)", unrelated.start.PID, ticks, running, err)
		}
		if view.PlanTask == nil || view.PlanTask.Attempt != s.source.attempt || view.PlanTask.TeamRun != s.source.run || view.Plan == nil || view.Plan.ID != sourcePlan {
			f.t.Fatalf("the take of the original task moved the source's plan holder or plan: holder %+v, plan %+v", view.PlanTask, view.Plan)
		}
		if _, pending, err := s.local.PendingTaskTake(f.t.Context(), s.source.issue, task.Key); err != nil || pending {
			f.t.Fatalf("the source daemon still holds a pending take of the original task: %t (%v)", pending, err)
		}
		launched := s.launchesOf(s.source.issue, task.Key, claim.RoleImplementer)
		composedCapture(f.t, f.name+"-original-task-launches.json", map[string]any{"source": len(launched[f.home]), "contributor": len(launched[f.other])})
		if len(launched[f.home]) != 0 || len(launched[f.other]) != 1 || launched[f.other][0].spec.Claim != work.start.Claim ||
			launched[f.other][0].attempt != grant.Attempt {
			f.t.Fatalf("the original task must have one execution, by the contributor: source %d, contributor %d", len(launched[f.home]), len(launched[f.other]))
		}
		if spared.start.Attempt != sparing.Attempt {
			f.t.Fatalf("the second contributor's process received %+v for the grant %+v", spared.start, sparing)
		}
		f.assertStart(remaining, s.source.issue, view.slot(f.t, "remaining"))
		if view.slot(f.t, "remaining").TeamRun != s.source.run {
			f.t.Fatalf("the source's manager did not schedule its own remaining work after the take: %+v", view.slot(f.t, "remaining"))
		}
	}) {
		return
	}

	f.other.d.stop()
	f.releasePlan("released-team-release", s.released, s.released.issue)
	late := s.refusedReport(spared, report.Facts{Summary: "Spare work after the team released its plan", Commit: head, Body: `{}`})
	f.other.restart()
	f.home.d.stop()
	unassigned := f.registerRole(f.other, "composed-unassigned-"+uuid.NewString(), 1)
	result := f.submitWorkerReport(work, composedWorkerReportInput{
		Facts:        report.Facts{Summary: "Contribution to " + s.source.issue, Commit: head, Body: `{}`, PullRequest: pull.result()},
		OtherSession: unassigned.session, OtherSubject: unassigned.subject, OtherKeyDir: unassigned.keyDir, ExpectClosedStream: true,
	})
	s.receipts = append(s.receipts, result)
	f.other.d.stop()
	author := s.authorPass(work, pull)
	f.other.restart()
	f.home.restart()
	if !s.part("report-without-the-current-claim-is-refused", func() {
		if late.Receipt != nil {
			f.t.Fatalf("the report of a team that released its plan custody was accepted: status=%d receipt %s", late.Refusal.Status, late.Receipt.ID)
		}
		if late.Refusal == nil || late.Refusal.Status != http.StatusConflict || late.Refusal.Code != "RUN_REPORT_CONFLICT" {
			f.t.Fatalf("the report of a team that released its plan custody got %+v, want a conflict", late.Refusal)
		}
		if stored := s.storedReports(s.source.issue, spared.start.Attempt); stored != 0 {
			f.t.Fatalf("the refused report of the released team left %d stored reports", stored)
		}
		for _, attempt := range composedClaimAttempts(f.t, f.workflow("released-team-after-refusal", s.source.issue)) {
			if attempt.ID == spared.start.Attempt && attempt.Report != nil {
				f.t.Fatalf("the refused report of the released team is on its attempt: %+v", attempt.Report)
			}
		}
		f.completed("original-report", s.source.issue, work, result)
	}) {
		return
	}
	if !s.part("contributor-cannot-replace-the-source-plan", func() {
		replacement := composedPlanBody("owner", second, secondVersion, composedOutsideTask("contribution"))
		replacement["generation"] = 3
		s.contributor.planWriteFields(replacement)
		f.callWith(f.clients[f.other], "contributor-plan-write", http.MethodPut, "/api/v2/issues/"+s.source.issue+"/plans/"+uuid.NewString(),
			replacement, http.StatusForbidden, http.StatusConflict)
		view := f.workflow("source-plan-standing", s.source.issue)
		if view.Plan == nil || view.Plan.ID != sourcePlan || len(view.Plan.Tasks) != 8 {
			f.t.Fatalf("the contributor changed the source's selected plan %s: %+v", sourcePlan, view.Plan)
		}
		if slot := view.slot(f.t, "contribution"); slot.Attempt != grant.Attempt || slot.TeamRun != s.contributor.run {
			f.t.Fatalf("the refused plan write changed the contributor's execution grant: %+v", slot)
		}
		if open := s.slotOf("source-remaining-open", s.source.issue, "remaining"); open.ClosedAt != nil || open.Cancelled {
			f.t.Fatalf("the source's remaining work must stay open for the source: %+v", open)
		}
		if current := f.home.issue(s.source.issue); current.Status == "done" || current.Parent != nil {
			f.t.Fatalf("the contributor closed or reparented the source issue: %+v", current)
		}
	}) {
		return
	}

	backlog := f.issue(f.home, "Approved backlog source with work left open", "backlog", "")
	f.holdSpec(backlog)
	backlogPlan := f.ownerPlan("backlog-plan", backlog.Key, f.document(backlog.Key, "offered", "kept"), 1,
		composedOutsideTask("offered"), composedOutsideTask("kept", "offered"))
	f.home.approve(backlog.PrimaryArtifactID)
	backlog = f.home.issue(backlog.Key)
	admissionBefore := s.admission("backlog-before-take", backlog.Key)
	messagesBefore := f.architectMessages()
	taken := f.requireDaemonTaskTake("backlog-take", s.contributor, backlog.Key, f.workflow("backlog-approved", backlog.Key).slot(t, "offered"))
	backlogWork := f.worker(f.other, backlog.Key, claim.RoleImplementer)
	s.starts = append(s.starts, backlogWork.start)
	if !s.part("backlog-source-task-starts-without-source-admission", func() {
		f.sourceUnchanged(backlog)
		started := f.workflow("backlog-started", backlog.Key)
		f.assertStart(backlogWork, backlog.Key, started.slot(f.t, "offered"))
		if backlogWork.start.Attempt != taken.Attempt {
			f.t.Fatalf("the backlog task started attempt %s, want the take's %s", backlogWork.start.Attempt, taken.Attempt)
		}
		var after map[string]any
		admitted := testwait.Holds(3*time.Second, testwait.Poll, func() bool {
			after = s.admission("backlog-after-take", backlog.Key)
			return fmt.Sprint(after) != fmt.Sprint(admissionBefore)
		})
		composedCapture(f.t, f.name+"-backlog-admission.json", map[string]any{"before": admissionBefore, "after": after})
		if admitted {
			f.t.Fatalf("the take gave the backlogged source an admission: before %v, after %v", admissionBefore, after)
		}
		if started.Plan == nil || started.Plan.ID != backlogPlan {
			f.t.Fatalf("the take changed the backlogged source's plan: %+v", started.Plan)
		}
		for _, launch := range f.workerRuntimes[f.home].launchesFor(backlog.Key) {
			f.t.Fatalf("the take started a source agent on the backlogged issue: %s", launch.spec.Claim)
		}
		for role, kinds := range f.architectMessages() {
			if strings.Contains(role, strings.ToLower(backlog.Key)) && fmt.Sprint(kinds) != fmt.Sprint(messagesBefore[role]) {
				f.t.Fatalf("the take gave the backlogged source's architect a turn: %s received %v", role, kinds)
			}
		}
	}) {
		return
	}

	parent := f.other.issue(s.contributor.issue)
	f.holdSpecIn(f.other, parent)
	pending := f.issue(f.home, "Child whose changed scope still needs its own approval", "backlog", s.contributor.issue)
	f.holdSpec(pending)
	f.selectPlan("pending-child-plan", pending.Key, uuid.NewString(), composedPlanBody("default", "", 0, composedOutsideTask("work")))
	denied := f.issue(f.home, "Approved child whose repository the contributor cannot use", "backlog", s.contributor.issue)
	f.holdSpec(denied)
	f.home.approve(denied.PrimaryArtifactID)
	f.selectPlan("denied-child-plan", denied.Key, uuid.NewString(), composedPlanBody("default", "", 0, composedOutsideTask("work")))
	pendingTask := f.workflow("pending-child", pending.Key).slot(t, "work")
	deniedTask := f.workflow("denied-child", denied.Key).slot(t, "work")
	f.callWith(f.clients[f.other], "pending-child-take", http.MethodPost, composedTakePath(pending.Key, pendingTask.Key),
		s.contributor.takeOf(pending.Key, composedSourceRepo, "implementer", pendingTask.ReadinessRevision), http.StatusOK, http.StatusConflict)
	f.callWith(f.clients[f.other], "denied-child-take", http.MethodPost, composedTakePath(denied.Key, deniedTask.Key),
		s.contributor.takeOf(denied.Key, "example-org/contributor", "implementer", deniedTask.ReadinessRevision), http.StatusOK, http.StatusForbidden)
	if !s.part("child-rows-wait-for-their-own-conditions", func() {
		approved := f.other.d.state().Issues[s.contributor.issue].DesignGate
		if approved == nil || approved.ApprovedVersion == nil {
			f.t.Fatalf("the contributor's own issue %s has no approved spec: %+v", s.contributor.issue, approved)
		}
		for _, child := range []scratchIssue{pending, denied} {
			if read := f.home.issue(child.Key); read.Parent == nil || *read.Parent != s.contributor.issue {
				f.t.Fatalf("%s is not a child of the contributor's approved issue %s: %+v", child.Key, s.contributor.issue, read)
			}
		}
		s.neverStarted("pending-child-before-approval", pending.Key)
		s.neverStarted("denied-child-without-access", denied.Key)
		f.sourceUnchanged(pending)
		f.sourceUnchanged(denied)
	}) {
		return
	}
	f.home.approve(pending.PrimaryArtifactID)
	approvedTask := f.workflow("pending-child-approved", pending.Key).slot(t, "work")
	f.takeFor("approved-child-take", s.contributor, pending.Key, approvedTask.Key, composedSourceRepo, "implementer", approvedTask.ReadinessRevision, http.StatusOK)
	child := f.worker(f.other, pending.Key, claim.RoleImplementer)
	s.starts = append(s.starts, child.start)
	if !s.part("only-the-authorized-child-runs", func() {
		f.assertStart(child, pending.Key, f.workflow("approved-child-started", pending.Key).slot(f.t, "work"))
		s.neverStarted("denied-child-after-approval", denied.Key)
	}) {
		return
	}

	dependent := f.worker(f.other, s.contributor.issue, claim.RoleImplementer)
	s.starts = append(s.starts, dependent.start)
	if !s.part("original-result-reaches-the-dependent", func() {
		view := f.workflow("source-after-result", s.source.issue)
		var original, own *composedClaimAttempt
		for _, attempt := range composedClaimAttempts(f.t, view) {
			switch attempt.ID {
			case work.start.Attempt:
				original = &attempt
			case author.attempt:
				own = &attempt
			}
		}
		if original == nil || original.TeamIssue != s.contributor.issue || original.TeamRun != s.contributor.run || original.Report == nil ||
			original.Report.ID != result.ID || original.Report.Session != work.start.Session || original.Report.Commit != head ||
			!slices.ContainsFunc(original.Launches, func(l composedClaimLaunch) bool {
				return l.Number == work.start.Launch && l.Session == work.start.Session
			}) {
			f.t.Fatalf("Dispatch did not keep the contributor's original report %s by session %s at %s: %+v", result.ID, work.start.Session, head, original)
		}
		if own == nil || own.Report == nil || own.Report.ID != author.receipt.ID || own.Report.Commit != head ||
			!slices.Contains(own.Inputs, composedReviewInput{Attempt: work.start.Attempt, Attests: true}) {
			f.t.Fatalf("Dispatch did not keep the attestation %s of the original attempt %s at %s: %+v", author.receipt.ID, work.start.Attempt, head, own)
		}
		consumed := f.workflow("consumer-after-result", s.contributor.issue)
		f.assertStart(dependent, s.contributor.issue, consumed.slot(f.t, "dependent"))
		f.assertDependencyInput(consumed, dependent.start.Attempt, s.source.issue, work.start.Attempt, composedSourceRepo, head)
		if consumed.slot(f.t, "independent").Attempt != independent.start.Attempt {
			f.t.Fatal("the original result changed the consumer's independent attempt")
		}
	}) {
		return
	}
	if !s.part("author-pass-does-not-open-the-merge", func() {
		if merger := s.mergerStarted(3 * time.Second); merger != "" {
			f.t.Fatalf("the merge route opened on the author's own pass at %s alone: %s", head, merger)
		}
		var own *composedClaimAttempt
		for _, attempt := range composedClaimAttempts(f.t, f.workflow("merge-after-author-pass", s.source.issue)) {
			if attempt.ID == author.attempt {
				own = &attempt
			}
		}
		if own == nil || !own.PassStands || own.Report == nil || own.Report.Verdict != "pass" || own.Report.Session != author.session ||
			!slices.ContainsFunc(own.Launches, func(l composedClaimLaunch) bool { return l.Session == author.session && l.Agent == author.agent }) {
			f.t.Fatalf("Dispatch did not record the author's pass by session %s and agent %s: %+v", author.session, author.agent, own)
		}
		if slices.Contains(own.Independent, task.Key) {
			f.t.Fatalf("the author's own pass at %s counts as independent evidence for %s: %v", head, task.Key, own.Independent)
		}
	}) {
		return
	}

	third, thirdVersion := s.republish("source-third-plan-published", s.source, s.source.issue,
		sourceMarkdown+composedCheckMarkdown(s.source.issue, "check", "contribution"))
	thirdBody := composedPlanBody("owner", third, thirdVersion, append(sourceTasks(), composedCheckingTask("check", "contribution"))...)
	thirdBody["generation"] = 3
	f.selectAs("source-third-plan", s.source, s.source.issue, uuid.NewString(), thirdBody, http.StatusOK)
	checker := f.workerFor(f.home, s.source.issue, claim.RoleTester, f.workflow("source-check-added", s.source.issue).slot(t, "check").Key)
	attestation := f.report(checker, report.Facts{Summary: "The contribution passes at its revision", Commit: head, Verdict: "pass", Body: `{}`})
	merger := f.worker(f.home, s.source.issue, claim.RoleMerger)
	s.starts = append(s.starts, checker.start, merger.start)
	s.receipts = append(s.receipts, attestation)
	if !s.part("independent-pass-opens-the-merge-at-the-same-revision", func() {
		view := f.workflow("merge-after-independent-pass", s.source.issue)
		var check, merging *composedClaimAttempt
		for _, attempt := range composedClaimAttempts(f.t, view) {
			switch attempt.ID {
			case checker.start.Attempt:
				check = &attempt
			case merger.start.Attempt:
				merging = &attempt
			}
		}
		if check == nil || !check.PassStands || check.Report == nil || check.Report.ID != attestation.ID || check.Report.Commit != head ||
			!slices.Contains(check.Inputs, composedReviewInput{Attempt: work.start.Attempt, Attests: true}) {
			f.t.Fatalf("Dispatch did not keep the independent pass %s of the original attempt %s at %s: %+v", attestation.ID, work.start.Attempt, head, check)
		}
		if !slices.Contains(check.Independent, task.Key) {
			f.t.Fatalf("the source tester's pass at %s does not count as independent evidence for %s: %v", head, task.Key, check.Independent)
		}
		if merging == nil || !strings.HasPrefix(merging.TaskKey, "generated/merger/") {
			f.t.Fatalf("the merge route did not open a merger for the original task: %+v", merging)
		}
		for _, input := range []string{work.start.Attempt, author.attempt, checker.start.Attempt} {
			if !slices.ContainsFunc(merging.Inputs, func(in composedReviewInput) bool { return in.Attempt == input }) {
				f.t.Fatalf("the merger of %s does not take attempt %s as its input: %+v", task.Key, input, merging.Inputs)
			}
		}
		if !slices.ContainsFunc(merging.Launches, func(l composedClaimLaunch) bool {
			return l.Number == merger.start.Launch && l.Placement != nil && l.Placement.PullRequest == pull.number && l.Placement.Revision == head
		}) {
			f.t.Fatalf("the merger did not launch on %s#%d at %s: %+v", composedSourceRepo, pull.number, head, merging.Launches)
		}
	}) {
		return
	}
	landed := f.landDeliveryPull(listener, "original-merge", pull, true)
	s.receipts = append(s.receipts, f.report(merger, report.Facts{Summary: "The original contribution is merged", Commit: head,
		PullRequest: &report.ResultPullRequest{Repository: composedSourceRepo, Number: pull.number, MergeCommit: landed.Merge}}))
	f.finish(s.starts, s.receipts)
}

func composedClaimAttempts(t *testing.T, view composedOutsideWorkflow) []composedClaimAttempt {
	t.Helper()
	attempts := make([]composedClaimAttempt, 0, len(view.Attempts))
	for _, raw := range view.Attempts {
		var attempt composedClaimAttempt
		if err := json.Unmarshal(raw, &attempt); err != nil {
			t.Fatalf("decode an attempt of %s: %v", view.Issue, err)
		}
		attempts = append(attempts, attempt)
	}
	return attempts
}

func (s *composedClaimStory) part(name string, check func()) bool {
	return s.t.Run(name, func(t *testing.T) {
		top := s.f.t
		s.f.t = t
		defer func() { s.f.t = top }()
		check()
	})
}

func (s *composedClaimStory) twoProjects() {
	f := s.f
	if f.home.cfg.Project == f.other.cfg.Project {
		f.t.Fatal("the two teams share one project")
	}
	source, contributor := f.home.issue(s.source.issue), f.other.issue(s.contributor.issue)
	if source.Parent != nil || contributor.Parent != nil {
		f.t.Fatalf("the two teams' issues must need no common parent: source %+v, contributor %+v", source, contributor)
	}
	view := f.workflow("source-holder", s.source.issue)
	if view.PlanTask == nil || view.PlanTask.Attempt != s.source.attempt || view.PlanTask.TeamRun != s.source.run {
		f.t.Fatalf("the source has no current plan holder of its own team: %+v", view.PlanTask)
	}
	for key, rig := range map[string]*personHandoverRig{s.source.issue: f.home, s.contributor.issue: f.other} {
		if !slices.Contains(rig.d.state().Admission.Active, key) {
			f.t.Fatalf("%s is not admitted by its own daemon", key)
		}
	}
}

func (s *composedClaimStory) launchStore(rig *personHandoverRig) *store.Store {
	built := s.f.streams[rig]
	built.mu.Lock()
	defer built.mu.Unlock()
	return built.store
}

func (s *composedClaimStory) waitingTeam(title string) composedTeam {
	f := s.f
	f.t.Helper()
	team := f.team(f.other, title)
	planner := f.workflow("waiting-team-planner", team.issue).slot(f.t, "planner")
	launches := s.launchStore(f.other)
	started := testwait.Until(f.t, "the default planner launch of "+team.issue, func() (store.SavedTaskLaunch, bool) {
		launch, found, err := launches.LatestTaskLaunch(f.t.Context(), team.issue, planner.Key, planner.Attempt)
		if err != nil {
			f.t.Fatal(err)
		}
		return launch, found && launch.ProcessGeneration != 0 && launch.ProcessLocator != nil
	})
	markdown := fmt.Sprintf(":::plan_task{#later role=\"implementer\" merges=\"false\" needs=%q}\nContinue after the source's unrelated work.\n:::\n\n", composedOutsideRef(s.source.issue, "unrelated")) +
		composedCheckMarkdown(team.issue, "later-check", "later")
	f.requireDaemonPlanSelection("waiting-team-plan", team, team.issue, f.publishPlan("waiting-team-plan-published", team, team.issue, markdown))
	testwait.WithinPolling(f.t, 30*time.Second, testwait.Poll, "the end of the default planner launch of "+team.issue, func() bool {
		ended, err := launches.ReadTaskLaunch(f.t.Context(), started.TaskLaunch, started.TeamRun)
		if err != nil {
			f.t.Fatal(err)
		}
		return ended.EndedAt != nil
	})
	return team
}

func (s *composedClaimStory) launchesOf(issue, task string, role claim.Role) map[*personHandoverRig][]composedLaunch {
	found := map[*personHandoverRig][]composedLaunch{}
	for _, rig := range []*personHandoverRig{s.f.home, s.f.other} {
		for _, launch := range s.f.workerRuntimes[rig].launchesFor(issue) {
			if launch.spec.Role == role && (task == "" || launch.task == task) {
				found[rig] = append(found[rig], launch)
			}
		}
	}
	return found
}

func (s *composedClaimStory) neverStarted(label, issue string) {
	f := s.f
	f.t.Helper()
	slot := f.workflow(label, issue).slot(f.t, "work")
	if slot.Attempt != "" {
		if testwait.Holds(10*time.Second, testwait.Poll, func() bool { return len(s.launchesOf(issue, slot.Key, claim.RoleImplementer)[f.other]) > 0 }) {
			f.t.Fatalf("%s: the contributor's task on %s started before its own conditions held: attempt %s, launch %s",
				label, issue, slot.Attempt, s.launchesOf(issue, slot.Key, claim.RoleImplementer)[f.other][0].spec.Claim)
		}
		f.t.Fatalf("%s: the contributor holds %s's task as attempt %s before its own conditions held", label, issue, slot.Attempt)
	}
	for rig, launched := range s.launchesOf(issue, "", claim.RoleImplementer) {
		f.t.Fatalf("%s: %s started %s on %s before its own conditions held", label, rig.cfg.Project, launched[0].spec.Claim, issue)
	}
}

func (s *composedClaimStory) admission(label, issue string) map[string]any {
	f := s.f
	f.t.Helper()
	state := f.home.d.state()
	run, err := s.local.TaskTeamRun(f.t.Context(), issue)
	if err != nil {
		f.t.Fatal(err)
	}
	view := f.workflow(label, issue)
	holder := ""
	if view.PlanTask != nil {
		holder = view.PlanTask.Attempt + "/" + view.PlanTask.TeamRun
	}
	var slotted bool
	var slots int
	if err := f.home.pool.QueryRow(f.t.Context(), `select exists (select 1 from slots where issue = $1) or
		exists (select 1 from admission_slot_reservations where issue = $1), (select count(*) from slots)`, issue).Scan(&slotted, &slots); err != nil {
		f.t.Fatal(err)
	}
	return map[string]any{
		"active": slices.Contains(state.Admission.Active, issue), "waiting": slices.Contains(state.Admission.Waiting, issue),
		"tree": slices.Contains(state.Admission.Trees, issue), "team_run": run, "plan_holder": holder,
		"admitted": len(state.Admission.Active), "slot": slotted, "slots": slots,
	}
}

func (s *composedClaimStory) slotOf(label, issue, id string) composedClaimSlot {
	f := s.f
	f.t.Helper()
	var view struct {
		Tasks []composedClaimSlot `json:"tasks"`
	}
	answer := f.call(label, http.MethodGet, "/api/v2/issues/"+issue+"/workflow", nil, http.StatusOK)
	if err := json.Unmarshal(answer, &view); err != nil {
		f.t.Fatalf("decode %s's tasks: %v", issue, err)
	}
	for _, slot := range view.Tasks {
		if slot.ID == id {
			return slot
		}
	}
	f.t.Fatalf("%s has no task %s: %s", issue, id, answer)
	return composedClaimSlot{}
}

func (s *composedClaimStory) refusedReport(w composedWorker, facts report.Facts) composedWorkerMessage {
	f := s.f
	f.t.Helper()
	if err := w.input.Encode(composedWorkerReportInput{Facts: facts, ExpectRefusal: true}); err != nil {
		f.t.Fatal(err)
	}
	message := w.read(f.t)
	if message.Refusal == nil {
		f.t.Fatalf("UNKNOWN: the worker %s did not return the answer to its report", w.start.Session)
	}
	composedCapture(f.t, f.name+"-released-team-report.json", message)
	return message
}

func (s *composedClaimStory) storedReports(issue, run string) int {
	f := s.f
	f.t.Helper()
	db, err := pgx.Connect(f.t.Context(), f.board.database)
	if err != nil {
		f.t.Fatal(err)
	}
	defer db.Close(f.t.Context())
	var count int
	if err := db.QueryRow(f.t.Context(), `select count(*) from workflow_run_reports where issue_key = $1 and run_id = $2::uuid`, issue, run).Scan(&count); err != nil {
		f.t.Fatal(err)
	}
	return count
}

func (s *composedClaimStory) republish(label string, team composedTeam, issue, markdown string) (string, int) {
	f := s.f
	f.t.Helper()
	client, session := f.architectClient(team)
	answer := f.callWith(client, label, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", map[string]any{
		"name": "plan.md", "content": markdown, "actor": map[string]string{"kind": "session", "id": session},
		"precondition": map[string]string{"document": f.home.documentToken(issue, "plan.md")},
	}, http.StatusCreated)
	var uploaded struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	if err := json.Unmarshal(answer, &uploaded); err != nil || uploaded.Artifact.ID == "" {
		f.t.Fatalf("the holder's new plan document wrote no artifact: %s (%v)", answer, err)
	}
	status, text := dispatchAnswerAs(f.t, f.home.baseURL, http.MethodGet, "/api/v1/issues/"+issue+"/artifacts/plan.md/text", nil, asSession)
	var read struct {
		Version *int `json:"version"`
	}
	if status != http.StatusOK || json.Unmarshal(text, &read) != nil || read.Version == nil {
		f.t.Fatalf("read the version of the holder's new plan document: HTTP %d %s", status, text)
	}
	return uploaded.Artifact.ID, *read.Version
}

type composedAuthorPass struct {
	attempt, session, agent string
	receipt                 report.Receipt
}

func (s *composedClaimStory) authorPass(work composedWorker, pull composedPull) composedAuthorPass {
	f := s.f
	f.t.Helper()
	pass := composedAuthorPass{}
	for _, attempt := range composedClaimAttempts(f.t, f.workflow("author-launch", s.source.issue)) {
		for _, launch := range attempt.Launches {
			if attempt.ID == work.start.Attempt && launch.Number == work.start.Launch && launch.Session == work.start.Session {
				pass.agent = launch.Agent
			}
		}
	}
	if pass.agent == "" {
		f.t.Fatalf("UNKNOWN: Dispatch names no agent for the author's launch %d of %s", work.start.Launch, work.start.Attempt)
	}
	testwait.WithinPolling(f.t, 10*time.Second, testwait.Poll, "the source's own check of the original result to be ready", func() bool {
		return f.workflow("own-check-ready", s.source.issue).slot(f.t, "own-check").Ready
	})
	own := f.workflow("own-check-offered", s.source.issue).slot(f.t, "own-check")
	grant := f.takeFor("own-check-take", s.contributor, s.source.issue, own.Key, composedSourceRepo, "tester", own.ReadinessRevision, http.StatusOK)
	own = f.workflow("own-check-taken", s.source.issue).slot(f.t, "own-check")
	role := f.registerRole(f.other, "composed-author-"+uuid.NewString(), 1)
	binding := uuid.NewString()
	f.callWith(f.clients[f.other], "own-check-launch", http.MethodPut,
		"/api/v2/issues/"+s.source.issue+"/runs/"+grant.Attempt+"/launches/1?report_write_route="+report.DurableWriteRoute,
		report.Binding{BindingID: binding, TeamRun: s.contributor.run, AgentKey: pass.agent, ReadinessRevision: own.ReadinessRevision,
			Session: role.session, Repository: composedSourceRepo, Revision: pull.head, PullRequest: pull.number}, http.StatusOK)
	transport, err := composedRoleTransport(f.broker.URL, role.session, getenvOf(map[string]string{
		cipherclient.IdentityVar:         cipherclient.IdentityKubernetes,
		cipherclient.MachineTokenFileVar: role.subject, cipherclient.KeyDirVar: role.keyDir,
	}))
	if err != nil {
		f.t.Fatal(err)
	}
	answer := f.callKeyedWith(&http.Client{Transport: transport, Timeout: 30 * time.Second}, "own-check-report", http.MethodPut,
		"/api/v2/issues/"+s.source.issue+"/runs/"+grant.Attempt+"/reports", uuid.NewString(), report.Submission{Launch: 1, BindingID: binding,
			Facts: report.Facts{Summary: "The author passes its own contribution", Verdict: "pass", Commit: pull.head, Body: `{}`}}, http.StatusOK)
	if err := json.Unmarshal(answer, &pass.receipt); err != nil || pass.receipt.ID == "" {
		f.t.Fatalf("the author's own pass returned no receipt: %s (%v)", answer, err)
	}
	pass.attempt, pass.session = grant.Attempt, role.session
	return pass
}

func (s *composedClaimStory) mergerStarted(within time.Duration) string {
	f := s.f
	f.t.Helper()
	var started string
	testwait.Holds(within, testwait.Poll, func() bool {
		for rig, launched := range s.launchesOf(s.source.issue, "", claim.RoleMerger) {
			started = fmt.Sprintf("%s launched %s", rig.cfg.Project, launched[0].spec.Claim)
			return true
		}
		for _, slot := range f.workflow("merge-duty", s.source.issue).Tasks {
			if strings.HasPrefix(slot.Key, "generated/merger/") && (slot.Ready || slot.Attempt != "") {
				started = fmt.Sprintf("the merger %s is ready or held: %+v", slot.Key, slot)
				return true
			}
		}
		return false
	})
	return started
}

func (f *composedOutside) waitPullHead(issue string, pull composedPull) {
	f.t.Helper()
	db, err := pgx.Connect(f.t.Context(), f.board.database)
	if err != nil {
		f.t.Fatal(err)
	}
	defer db.Close(f.t.Context())
	testwait.WithinPolling(f.t, 20*time.Second, testwait.Poll, "Dispatch to attribute the opened pull to "+issue, func() bool {
		var stored bool
		if err := db.QueryRow(f.t.Context(), `select exists (
			select 1 from pull_request_heads where lower(repo) = $1 and number = $2 and head_sha = $3 and state = 'open' and issue_key = $4
		)`, composedSourceRepo, pull.number, pull.head, issue).Scan(&stored); err != nil {
			f.t.Fatal(err)
		}
		return stored
	})
}
