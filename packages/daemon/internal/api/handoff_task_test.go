package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func implementerAtWork(t *testing.T, task string) (*harness, *factRecorder, liveClaim) {
	t.Helper()
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	seedIssueAt(t, h, "LEGION-208", phase.Implementing)
	implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
	implementer.worksTask(t, supervise.RequestDeliver{ID: task, Task: "Implement LEGION-208.", Phase: phase.Implementing,
		Generation: issueGeneration(t, h, "LEGION-208")})
	if !machineOf(t, implementer).Claim().OwesReportOn(task) {
		t.Fatalf("control: the implementer holds %+v, want a report owed on %s", implementer.claimNow(t).Pending, task)
	}
	return h, facts, implementer
}

func TestACompletionThatNamesAnotherTaskIsRefusedBeforeAnyEffect(t *testing.T) {
	t.Parallel()
	h, facts, implementer := implementerAtWork(t, "outbox:42")
	written := implementer.report("implement", 1)
	complete := func(delivery string) (int, string) {
		t.Helper()
		recorder := h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), DeliveryID: delivery, Summary: "implemented",
			Commit: headSHA, Report: written})
		return recorder.Code, recorder.Body.String()
	}

	before := len(facts.recorded())
	if code, body := complete("outbox:41"); code != http.StatusConflict || !strings.Contains(body, "HANDOFF_TASK_NOT_CURRENT") {
		t.Fatalf("a completion of another task = %d %s, want 409 HANDOFF_TASK_NOT_CURRENT", code, body)
	}
	if after := facts.recorded(); len(after) != before || !machineOf(t, implementer).Claim().OwesReportOn("outbox:42") {
		t.Fatalf("the refused completion recorded %v, or ended the current task", after[before:])
	}

	code, body := complete("outbox:42")
	if code != http.StatusOK || len(facts.recorded()) == before {
		t.Fatalf("the completion of the current task = %d %s and recorded %d facts, want 200 and its fact", code, body, len(facts.recorded())-before)
	}
	if code, body := complete("outbox:42"); code != http.StatusConflict || !strings.Contains(body, "HANDOFF_ALREADY_RECORDED") {
		t.Errorf("a repeat of that completion = %d %s, want 409 HANDOFF_ALREADY_RECORDED, as with no delivery id", code, body)
	}
}

func TestACompletionThatNamesNoTaskIsTakenAsAnOlderPluginSendsIt(t *testing.T) {
	t.Parallel()
	h, _, implementer := implementerAtWork(t, "outbox:42")
	recorder := h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "implemented", Commit: headSHA,
		Report: implementer.report("implement", 1)})
	if recorder.Code != http.StatusOK {
		t.Fatalf("a completion with no delivery id = %d %s, want 200", recorder.Code, recorder.Body)
	}
}
