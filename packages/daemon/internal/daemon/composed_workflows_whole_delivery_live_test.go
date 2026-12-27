//go:build e2e

package daemon

import (
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func composedWholeIssueDelivery(t *testing.T) {
	if !t.Run("two-protected-merges", func(t *testing.T) {
		composedWholeIssueDeliveryAfter(t, "needs-whole-issue", false)
	}) {
		return
	}
	t.Run("plan-only-release", func(t *testing.T) {
		composedWholeIssueDeliveryAfter(t, "needs-plan-only-release", true)
	})
}

func composedWholeIssueDeliveryAfter(t *testing.T, name string, changePlan bool) {
	composedWholeIssueDeliveryWithIdentity(t, name, changePlan, 0)
}

func composedWholeIssueDeliveryWithIdentity(t *testing.T, name string, changePlan bool, repositoryID int64) {
	f := newComposedOutside(t, name)
	if repositoryID > 0 {
		f.serveDeliveryRepository(repositoryID)
	}
	producer := f.issue(f.home, "Original issue with two planned merges", "backlog", "")
	qualified := f.issue(f.other, "Only the declared task waits for whole delivery", "backlog", "")
	blocked := f.issue(f.other, "Issue blocker waits for the original whole delivery", "backlog", "")
	sibling := f.issue(f.other, "Sibling waits for the first named task", "backlog", "")
	unrelated := f.issue(f.home, "Protected delivery attributed to another issue", "backlog", "")
	f.readClose("verified-close-route", producer.Key)
	listener := f.deliveryListener()
	open := func(issue, branch, base string, publish bool) composedPull {
		pull := f.prepareDeliveryPull(issue, branch, base).withProviderIdentity(repositoryID)
		if publish {
			f.deliveryObservation(listener, "opened", pull, pull.object)
		}
		return pull
	}
	first := open(producer.Key, "first-protected-work", "main", repositoryID == 0)
	second := open(producer.Key, "second-protected-work", "main", true)
	f.gitHome.Commit(t, "integration", map[string]string{"integration.txt": "temporary integration branch\n"}, "Create an intermediate integration branch")
	intermediate := open(producer.Key, "intermediate-work", "integration", true)
	wrongOwner := open(unrelated.Key, "unrelated-protected-work", "main", true)
	producerDoc := f.document(producer.Key, "first", "second", "verification")
	verification := composedTaskAs("verification", "reviewer", "dispatch://"+unrelated.Key)
	planned := func(id string, pull composedPull) map[string]any {
		task := composedOutsideTask(id)
		task["merges"], task["repository"] = true, composedSourceRepo
		// Keep the first pull unassigned so the worker can report it before Dispatch observes it.
		if repositoryID == 0 || id != "first" {
			task["pull_request"] = pull.number
		}
		return task
	}
	f.selectAs("two-original-merges", composedTeam{rig: f.home}, producer.Key, uuid.NewString(), composedPlanBody("owner", producerDoc, 1, planned("first", first), planned("second", second), verification), http.StatusOK)
	consumer := composedTeam{rig: f.other}
	f.selectAs("whole-issue-task-dependency", consumer, qualified.Key, uuid.NewString(), composedPlanBody("owner",
		f.document(qualified.Key, "dependent", "independent"), 1,
		composedOutsideTask("dependent", "dispatch://"+producer.Key), composedTaskAs("independent", "tester")), http.StatusOK)
	f.selectAs("first-task-only-dependency", consumer, sibling.Key, uuid.NewString(), composedPlanBody("owner",
		f.document(sibling.Key, "dependent"), 1, composedOutsideTask("dependent", composedOutsideRef(producer.Key, "first"))), http.StatusOK)
	f.selectAs("blocked-issue-plan", consumer, blocked.Key, uuid.NewString(), composedPlanBody("default", "", 0, composedOutsideTask("dependent")), http.StatusOK)
	f.other.patch(blocked.Key, asPerson, map[string]any{"blocked_by": []string{producer.Key}})
	f.other.approve(blocked.PrimaryArtifactID)
	f.other.addLabel(blocked.Key, asPerson, "legion")
	var retake scratchIssue
	if changePlan {
		retake = f.issue(f.other, "Outside task that needs the current original delivery", "backlog", "")
		task := composedOutsideTask("dependent", "dispatch://"+producer.Key)
		task["repository"] = composedSourceRepo
		f.selectAs("outside-retake-plan", consumer, retake.Key, uuid.NewString(),
			composedPlanBody("owner", f.document(retake.Key, "dependent"), 1, task), http.StatusOK)
		f.other.approve(retake.PrimaryArtifactID)
	}
	f.home.boot()
	f.other.boot()
	f.admitWithApprovedSpec(f.home, producer)
	for _, issue := range []scratchIssue{qualified, sibling} {
		f.admitWithApprovedSpec(f.other, issue)
	}
	f.other.setStatus(blocked.Key, "todo")
	independent := f.worker(f.other, qualified.Key, claim.RoleTester)
	f.assertStart(independent, qualified.Key, f.workflow("independent-consumer", qualified.Key).slot(t, "independent"))
	a := f.worker(f.home, producer.Key, claim.RoleImplementer)
	b := f.worker(f.home, producer.Key, claim.RoleImplementer, a.start.Claim)
	view := f.workflow("original-merge-attempts", producer.Key)
	if view.slot(t, "first").Attempt != a.start.Attempt {
		a, b = b, a
	}
	f.assertStart(a, producer.Key, view.slot(t, "first"))
	f.assertStart(b, producer.Key, view.slot(t, "second"))
	firstFacts := report.Facts{Summary: "First original planned merge", Commit: first.head, Body: `{}`, PullRequest: first.result()}
	if repositoryID > 0 {
		f.proveDeliveryReportPending(first, a, firstFacts)
		f.pullObservations.Store(first.path(), first.object)
	}
	firstReport := f.report(a, firstFacts)
	if repositoryID > 0 {
		f.requirePendingDeliveryReceipt("before-finalization", firstReport, first)
	}
	secondReport := f.report(b, report.Facts{Summary: "Second original planned merge", Commit: second.head, Body: `{}`, PullRequest: second.result()})

	assertAdmission := func(label string, want bool) {
		t.Helper()
		raw := f.callWith(f.clients[f.other], label+"-admission-"+blocked.Key, http.MethodGet,
			"/api/v2/issues/"+blocked.Key+"/workflow", nil, http.StatusOK)
		var facts struct {
			Issue string                      `json:"issue"`
			State *dispatch.WorkflowAdmission `json:"admission"`
		}
		if err := json.Unmarshal(raw, &facts); err != nil || facts.Issue != blocked.Key || facts.State == nil {
			t.Fatalf("missing Dispatch admission facts for %s: %s (%v)", blocked.Key, raw, err)
		}
		var holdsSlot bool
		if err := f.other.pool.QueryRow(t.Context(), `select exists(select 1 from slots where issue = $1)`,
			blocked.Key).Scan(&holdsSlot); err != nil {
			t.Fatal(err)
		}
		if facts.State.Eligible != want || holdsSlot != want {
			t.Fatalf("Dispatch eligibility and daemon slot for %s: eligible=%t, slot=%t, want both %t",
				blocked.Key, facts.State.Eligible, holdsSlot, want)
		}
	}

	assertHeld := func(label string, issues ...scratchIssue) {
		t.Helper()
		for _, issue := range issues {
			view := f.workflow(label+"-"+issue.Key, issue.Key)
			if slot := view.slot(t, "dependent"); slot.Ready || slot.Attempt != "" {
				t.Fatalf("%s released %s before its exact protected delivery: %+v", label, issue.Key, slot)
			}
			for _, launch := range f.workerRuntimes[f.other].launchesFor(issue.Key) {
				if launch.spec.Role == claim.RoleImplementer {
					t.Fatalf("%s launched the held implementation %s", label, launch.spec.Claim)
				}
			}
		}
	}
	assertAdmission("reports-only", false)
	assertHeld("reports-only", qualified, blocked, sibling)
	f.landDeliveryPull(listener, "intermediate", intermediate, false)
	assertHeld("intermediate-merge-only", qualified, blocked, sibling)
	assertAdmission("intermediate-merge-only", false)
	f.landDeliveryPull(listener, "wrong-owner-protected", wrongOwner, true)
	assertHeld("protected-merge-of-another-issue", qualified, blocked, sibling)
	assertAdmission("protected-merge-of-another-issue", false)
	landedFirst := f.landDeliveryPull(listener, "first-protected", first, true)
	siblingWorker := f.worker(f.other, sibling.Key, claim.RoleImplementer)
	f.assertStart(siblingWorker, sibling.Key, f.workflow("first-task-dependent-start", sibling.Key).slot(t, "dependent"))
	assertHeld("one-protected-merge", qualified, blocked)
	assertAdmission("one-protected-merge", false)
	deliveries := []composedFinalization{landedFirst}
	if changePlan {
		team := f.planTeam(f.home, producer.Key)
		noMerge := planned("second", second)
		noMerge["merges"] = false
		body := composedPlanBody("owner", producerDoc, 1, planned("first", first), noMerge, verification)
		body["generation"] = 2
		f.selectAs("remove-outstanding-planned-merge", team, producer.Key, uuid.NewString(), body, http.StatusOK)
		if actual := f.gitHome.Head(t, "main"); actual != landedFirst.Merge {
			t.Fatalf("changing the plan also delivered another commit to main: %s", actual)
		}
	} else {
		deliveries = append(deliveries, f.landDeliveryPull(listener, "second-protected", second, true))
	}
	qualifiedWorker := f.worker(f.other, qualified.Key, claim.RoleImplementer)
	blockedWorker := f.worker(f.other, blocked.Key, claim.RoleImplementer)
	assertAdmission("whole-delivery", true)
	for _, consumer := range []composedWorker{qualifiedWorker, blockedWorker} {
		view := f.workflow("whole-delivery-start-"+consumer.start.Issue, consumer.start.Issue)
		f.assertStart(consumer, view.Issue, view.slot(t, "dependent"))
		assertWholeIssueFinalizations(t, view, consumer.start.Attempt, producer.Key, deliveries...)
	}
	if pending := f.workflow("producer-verification-still-waits", producer.Key).slot(t, "verification"); pending.Ready || pending.Attempt != "" {
		t.Fatalf("the producer's separate verification began before the unrelated issue was delivered: %+v", pending)
	}
	if current := f.home.issue(producer.Key); current.Status == "done" {
		t.Fatal("whole-issue delivery must release work while the producer remains open")
	}
	if repositoryID > 0 {
		// Positive counterpart of the waiting-child no-delivery read: the same attempt surface shows credit on this delivered source.
		credited := []string{a.start.Attempt}
		if !changePlan {
			credited = append(credited, b.start.Attempt)
		}
		requireStandaloneCreditVisible(f, "delivered-source-credit", producer.Key, credited...)
		f.requireDeliverySurvivesReplay(producer.Key, first, firstReport, firstFacts, a, siblingWorker, qualifiedWorker, blockedWorker)
	}
	starts := []composedWorkerStart{a.start, b.start, independent.start, siblingWorker.start, qualifiedWorker.start, blockedWorker.start}
	if !changePlan {
		starts = append(starts, f.documentOnlyDependency().start)
	} else {
		team := f.planTeam(f.home, producer.Key)
		f.retakeWithCurrentDelivery(team, retake.Key, landedFirst, func() composedFinalization {
			landed := f.landDeliveryPull(listener, "retake-new-protected", second, true)
			body := composedPlanBody("owner", producerDoc, 1, planned("first", first), planned("second", second), verification)
			body["generation"] = 3
			f.selectAs("retake-restore-second-planned-merge", team, producer.Key, uuid.NewString(), body, http.StatusOK)
			return landed
		})
	}
	f.finish(starts, []report.Receipt{firstReport, secondReport})
}

func (f *composedOutside) retakeWithCurrentDelivery(team composedTeam, issue string, first composedFinalization,
	changeDelivery func() composedFinalization,
) {
	t := f.t
	t.Helper()
	read := func(label string) dispatch.WorkflowTaskSlot {
		t.Helper()
		var snapshot dispatch.WorkflowSnapshot
		raw := f.call(label, http.MethodGet, "/api/v2/issues/"+issue+"/workflow", nil, http.StatusOK)
		if err := json.Unmarshal(raw, &snapshot); err != nil || snapshot.Issue != issue || len(snapshot.Tasks) != 1 {
			t.Fatalf("missing original outside task %s: %s (%v)", issue, raw, err)
		}
		return snapshot.Tasks[0]
	}
	previous := read("outside-dependency-before-change")
	if !previous.Ready || previous.Attempt != "" || len(previous.DependencyInputs) != 1 ||
		previous.DependencyInputs[0].Evidence != first.Evidence {
		t.Fatalf("the first protected delivery is not the original take basis: %+v", previous)
	}
	local := openOutboxStore(t, team.rig.pool)
	basis, err := json.Marshal(dispatch.TaskTake{
		TeamIssue: team.issue, Capability: &dispatch.TaskCapability{Repository: composedSourceRepo, Role: previous.Role},
		DependencyInputs: previous.DependencyInputs,
	})
	if err != nil {
		t.Fatal(err)
	}
	pending, err := local.ReserveOutsideTaskTake(t.Context(), team.issue, team.run, issue, previous.Key, previous.ReadinessRevision, string(basis))
	if err != nil || pending.RequestID == "" {
		t.Fatalf("reserve the original take before a reply: %+v, %v", pending, err)
	}
	second := changeDelivery()
	current := read("outside-dependency-after-change")
	if !current.Ready || current.Attempt != "" || current.ReadinessRevision != previous.ReadinessRevision ||
		len(current.DependencyInputs) != 2 {
		t.Fatalf("the foreign plan did not change only the take evidence: before %+v, after %+v", previous, current)
	}
	slot := f.workflow("outside-task-with-current-evidence", issue).slot(t, current.ID)
	status, raw, sends := f.requestDaemonTake("outside-original-pending-take", team, issue, slot)
	if status == http.StatusOK || len(sends) != 1 || sends[0].Status != http.StatusConflict {
		t.Fatalf("the daemon did not settle the original stale take at Dispatch: HTTP %d %s, requests=%+v", status, raw, sends)
	}
	if old, err := local.ReserveOutsideTaskTake(t.Context(), team.issue, team.run, issue,
		previous.Key, previous.ReadinessRevision, string(basis)); !errors.Is(err, store.ErrTaskCustodyChanged) {
		t.Fatalf("the daemon can still send the refused evidence: %+v, %v", old, err)
	}
	accepted := f.requireDaemonTaskTake("outside-retake-with-current-evidence", team, issue, slot)
	view := f.workflow("outside-retake-receipt", issue)
	if held := view.slot(t, current.ID); held.Attempt != accepted.Attempt || held.TeamRun != team.run {
		t.Fatalf("the new take changed the original team or attempt: %+v", held)
	}
	assertWholeIssueFinalizations(t, view, accepted.Attempt, team.issue, first, second)
	status, raw, sends = f.requestDaemonTake("outside-same-evidence-replay", team, issue, slot)
	var replay api.TaskTakeResponse
	if status != http.StatusOK || json.Unmarshal(raw, &replay) != nil || replay != accepted ||
		len(sends) != 1 || sends[0].Status != http.StatusOK || sends[0].HeldAttempt != accepted.Attempt {
		t.Fatalf("same-evidence replay did not observe the existing attempt once: HTTP %d %s, requests=%+v", status, raw, sends)
	}
	composedCapture(t, f.name+"-outside-held-replay.json", map[string]any{
		"source_issue": accepted.Issue, "task": accepted.Task, "held_attempt": sends[0].HeldAttempt,
		"team_run": team.run, "upstream_requests": len(sends), "status": sends[0].Status,
	})
	after := f.workflow("outside-same-evidence-replay-custody", issue)
	if held := after.slot(t, current.ID); held.Key != accepted.Task || held.Attempt != accepted.Attempt ||
		held.TeamRun != team.run || len(after.Attempts) != len(view.Attempts) {
		t.Fatalf("observing the existing attempt changed its custody: %+v", held)
	}
	assertWholeIssueFinalizations(t, after, accepted.Attempt, team.issue, first, second)
}

func (f *composedOutside) documentOnlyDependency() composedWorker {
	f.t.Helper()
	source := f.issue(f.home, "Document-only producer with no planned merges", "backlog", "")
	consumer := f.issue(f.other, "Document delivery waits for the original verified close", "backlog", "")
	verification := f.home.uploadDocument(source.Key, "verification.md",
		":::check{#document when=\"default_branch\"}\nThe default branch contains the handover document.\n:::\n")
	f.home.approve(verification)
	doc := f.document(source.Key, "document")
	f.ownerPlan("document-producer-plan", source.Key, doc, 1, composedTaskAs("document", "tester"))
	f.admitWithApprovedSpec(f.home, source)
	f.selectAs("document-consumer-plan", composedTeam{rig: f.other}, consumer.Key, uuid.NewString(),
		composedPlanBody("default", "", 0, composedOutsideTask("dependent", "dispatch://"+source.Key)), http.StatusOK)
	f.admitWithApprovedSpec(f.other, consumer)
	revision := f.gitHome.Commit(f.t, "main", map[string]string{"handover.md": "# Original handover\n"}, "Deliver the document on the default branch")
	status, answer := dispatchAnswerWith(f.t, f.home.github, http.MethodGet, "/repos/"+composedSourceRepo+"/git/trees/"+revision,
		nil, func(*http.Request) {})
	var tree struct {
		Tree []struct {
			Path string `json:"path"`
		} `json:"tree"`
	}
	if status != http.StatusOK || json.Unmarshal(answer, &tree) != nil {
		f.t.Fatalf("read the exact document commit: HTTP %d %s", status, answer)
	}
	var found bool
	for _, entry := range tree.Tree {
		found = found || entry.Path == "handover.md"
	}
	if !found {
		f.t.Fatal("the original document is absent from the recorded default-branch commit")
	}
	status, answer = dispatchAnswerAs(f.t, f.board.base, http.MethodPost, "/api/v1/issues/"+source.Key+"/results",
		map[string]any{"check": "document", "verdict": "pass", "commit": revision, "observed": "handover.md is in the recorded default-branch Git tree"}, asPerson)
	if status != http.StatusCreated || !json.Valid(answer) {
		f.t.Fatalf("record the observed document check: HTTP %d %s", status, answer)
	}
	composedCapture(f.t, f.name+"-document-result.json", json.RawMessage(answer))
	before := f.readClose("document-check-passing-before-close", source.Key)
	if before.State != "open" || len(before.Blockers) != 0 {
		f.t.Fatalf("the current document proof does not satisfy the verified-close basis: %+v", before)
	}
	if slot := f.workflow("document-consumer-before-close", consumer.Key).slot(f.t, "dependent"); slot.Ready || slot.Attempt != "" {
		f.t.Fatal("the document pass alone released its whole-issue dependent")
	}
	evidence := f.verifyRootClose(f.planTeam(f.home, source.Key))
	worker := f.worker(f.other, consumer.Key, claim.RoleImplementer)
	view := f.workflow("document-consumer-after-verified-close", consumer.Key)
	f.assertStart(worker, consumer.Key, view.slot(f.t, "dependent"))
	assertComposedChildInput(f.t, view, worker, source.Key, evidence)
	return worker
}

func assertWholeIssueFinalizations(t *testing.T, view composedOutsideWorkflow, attempt, producer string, finalizations ...composedFinalization) {
	t.Helper()
	t.Log("CAPACITY_NOTICE_ASSERT assertWholeIssueFinalizations")
	want := make(map[string]string, len(finalizations))
	for _, finalization := range finalizations {
		want[finalization.Evidence] = finalization.Merge
	}
	for _, raw := range view.Attempts {
		var run struct {
			ID         string `json:"id"`
			Definition struct {
				Inputs []struct {
					Evidence   string `json:"evidence"`
					Issue      string `json:"issue"`
					Repository string `json:"repository"`
					Revision   string `json:"revision"`
				} `json:"dependency_inputs"`
			} `json:"definition"`
		}
		if err := json.Unmarshal(raw, &run); err != nil {
			t.Fatal(err)
		}
		if run.ID != attempt {
			continue
		}
		got := map[string]string{}
		for _, input := range run.Definition.Inputs {
			if input.Issue != producer || input.Repository != composedSourceRepo {
				t.Fatalf("protected delivery input used non-original issue or repository: %+v", input)
			}
			got[input.Evidence] = input.Revision
		}
		if len(run.Definition.Inputs) != len(finalizations) || !maps.Equal(got, want) {
			t.Fatalf("whole-issue attempt has protected evidence %v, want %v", got, want)
		}
		return
	}
	t.Fatalf("UNKNOWN: Dispatch did not enumerate whole-issue consumer %s/%s", view.Issue, attempt)
}
