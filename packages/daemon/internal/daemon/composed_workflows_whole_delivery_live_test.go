//go:build e2e

package daemon

import (
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/store"
)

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
	hasHandover := func(revision string) bool {
		status, answer := dispatchAnswerWith(f.t, f.home.github, http.MethodGet, "/repos/"+composedSourceRepo+"/git/trees/"+revision,
			nil, func(*http.Request) {})
		var tree struct {
			Tree []struct {
				Path string `json:"path"`
			} `json:"tree"`
		}
		if status != http.StatusOK || json.Unmarshal(answer, &tree) != nil {
			f.t.Fatalf("read the document tree at %s: HTTP %d %s", revision, status, answer)
		}
		for _, entry := range tree.Tree {
			if entry.Path == "handover.md" {
				return true
			}
		}
		return false
	}
	previous := f.gitHome.Head(f.t, "main")
	revision := f.gitHome.Commit(f.t, "main", map[string]string{"handover.md": "# Original handover\n"}, "Deliver the document on the default branch")
	if hasHandover(previous) {
		f.t.Fatalf("negative control: handover.md is already in the tree before the document commit at %s", previous)
	}
	if !hasHandover(revision) {
		f.t.Fatal("the original document is absent from the recorded default-branch commit")
	}
	status, answer := dispatchAnswerAs(f.t, f.board.base, http.MethodPost, "/api/v1/issues/"+source.Key+"/results",
		map[string]any{
			"check": "document", "verdict": "pass", "commit": revision,
			"observed":         "handover.md is in the recorded default-branch Git tree",
			"negative_control": "The same tree lookup at the preceding commit " + previous + " found no handover.md.",
		}, asPerson)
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
