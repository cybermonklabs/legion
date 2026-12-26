//go:build e2e

package daemon

import (
	"encoding/json"
	"maps"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

func composedWholeIssueDelivery(t *testing.T) {
	f := newComposedOutside(t, "needs-whole-issue")
	producer := f.issue(f.home, "Original issue with two planned merges", "backlog", "")
	qualified := f.issue(f.other, "Only the declared task waits for whole delivery", "backlog", "")
	blocked := f.issue(f.other, "Issue blocker waits for the original whole delivery", "backlog", "")
	sibling := f.issue(f.other, "Sibling waits for the first named task", "backlog", "")
	unrelated := f.issue(f.home, "Protected delivery attributed to another issue", "backlog", "")
	f.readClose("verified-close-route", producer.Key)
	listener := f.deliveryListener()
	first := f.openDeliveryPull(listener, producer.Key, "first-protected-work", "main")
	second := f.openDeliveryPull(listener, producer.Key, "second-protected-work", "main")
	f.gitHome.Commit(t, "integration", map[string]string{"integration.txt": "temporary integration branch\n"}, "Create an intermediate integration branch")
	intermediate := f.openDeliveryPull(listener, producer.Key, "intermediate-work", "integration")
	wrongOwner := f.openDeliveryPull(listener, unrelated.Key, "unrelated-protected-work", "main")
	producerDoc := f.document(producer.Key, "first", "second")
	planned := func(id string, pull composedPull) map[string]any {
		task := composedOutsideTask(id)
		task["merges"], task["repository"], task["pull_request"] = true, composedSourceRepo, pull.number
		return task
	}
	f.ownerPlan("two-original-merges", producer.Key, producerDoc, 1, planned("first", first), planned("second", second))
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
	firstReport := f.report(a, report.Facts{Summary: "First original planned merge", Commit: first.head, Body: `{}`, PullRequest: first.result()})
	secondReport := f.report(b, report.Facts{Summary: "Second original planned merge", Commit: second.head, Body: `{}`, PullRequest: second.result()})

	assertHeld := func(label string, issues ...scratchIssue) {
		t.Helper()
		for _, issue := range issues {
			view := f.workflow(label+"-"+issue.Key, issue.Key)
			if slot := view.slot(t, "dependent"); slot.Ready || slot.Attempt != "" {
				t.Fatalf("%s released %s before its exact protected delivery: %+v", label, issue.Key, slot)
			}
			for _, call := range f.other.rt.Calls() {
				if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == issue.Key && call.Spec.Role == claim.RoleImplementer {
					t.Fatalf("%s launched the held implementation %s", label, call.Spec.Claim)
				}
			}
		}
	}
	assertHeld("reports-only", qualified, blocked, sibling)
	f.landDeliveryPull(listener, "intermediate", intermediate, false)
	assertHeld("intermediate-merge-only", qualified, blocked, sibling)
	f.landDeliveryPull(listener, "wrong-owner-protected", wrongOwner, true)
	assertHeld("protected-merge-of-another-issue", qualified, blocked, sibling)
	landedFirst := f.landDeliveryPull(listener, "first-protected", first, true)
	siblingWorker := f.worker(f.other, sibling.Key, claim.RoleImplementer)
	f.assertStart(siblingWorker, sibling.Key, f.workflow("first-task-dependent-start", sibling.Key).slot(t, "dependent"))
	assertHeld("one-protected-merge", qualified, blocked)
	landedSecond := f.landDeliveryPull(listener, "second-protected", second, true)
	qualifiedWorker := f.worker(f.other, qualified.Key, claim.RoleImplementer)
	blockedWorker := f.worker(f.other, blocked.Key, claim.RoleImplementer)
	for _, consumer := range []composedWorker{qualifiedWorker, blockedWorker} {
		view := f.workflow("whole-delivery-start-"+consumer.start.Issue, consumer.start.Issue)
		f.assertStart(consumer, view.Issue, view.slot(t, "dependent"))
		assertTwoFinalizations(t, view, consumer.start.Attempt, producer.Key, landedFirst, landedSecond)
	}
	if current := f.home.issue(producer.Key); current.Status == "done" {
		t.Fatal("whole-issue dependency proof requires the two protected finalizations to release work while the producer remains open")
	}
	documentConsumer := f.documentOnlyDependency()
	f.finish([]composedWorkerStart{a.start, b.start, independent.start, siblingWorker.start, qualifiedWorker.start, blockedWorker.start, documentConsumer.start},
		[]report.Receipt{firstReport, secondReport})
}

func (f *composedOutside) documentOnlyDependency() composedWorker {
	f.t.Helper()
	source := f.issue(f.home, "Document-only producer with no planned merges", "backlog", "")
	consumer := f.issue(f.other, "Document delivery waits for the original verified close", "backlog", "")
	verification := f.home.uploadDocument(source.Key, "verification.md",
		":::check{#document when=\"default_branch\"}\nThe default branch contains the handover document.\n:::\n")
	f.home.approve(verification)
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
	evidence := f.verifyClose(composedTeam{rig: f.home, issue: source.Key})
	worker := f.worker(f.other, consumer.Key, claim.RoleImplementer)
	view := f.workflow("document-consumer-after-verified-close", consumer.Key)
	f.assertStart(worker, consumer.Key, view.slot(f.t, "dependent"))
	assertComposedChildInput(f.t, view, worker, source.Key, evidence)
	return worker
}

func assertTwoFinalizations(t *testing.T, view composedOutsideWorkflow, attempt, producer string, first, second composedFinalization) {
	t.Helper()
	want := map[string]string{first.Evidence: first.Merge, second.Evidence: second.Merge}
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
		if len(run.Definition.Inputs) != 2 || len(want) != 2 || !maps.Equal(got, want) {
			t.Fatalf("whole-issue attempt has protected evidence %v, want %v", got, want)
		}
		return
	}
	t.Fatalf("UNKNOWN: Dispatch did not enumerate whole-issue consumer %s/%s", view.Issue, attempt)
}
