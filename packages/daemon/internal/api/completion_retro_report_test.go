package api

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func retroOfAnEarlierRunAfterClose(t *testing.T, h *harness) (liveClaim, record.StepRef) {
	t.Helper()
	const key, task = "LEGION-208", "a"
	seedTaskPlan(t, h, key, taskStanding{task: task})
	seedIssueAt(t, h, key, phase.Done)
	worker := newLiveClaim(t, h, key, claim.RoleImplementer)
	generation := seedRetroAfterClose(t, h, key, worker.token, 0)
	ref := seedRetroStepRun(t, h, worker, generation, task, false)
	issue := readIssue(t, h, key)
	issue.Generation++
	h.recordIssue(*issue)
	worker.worksRetro(t, generation)
	return worker, ref
}

func TestTheClaimedRecordDescribesAnAfterCloseRetroWithoutChangingItsCompletionPhase(t *testing.T) {
	t.Parallel()
	h, _, _ := newEntryHarness(t)
	worker, ref := retroOfAnEarlierRunAfterClose(t, h)
	run := ref.Generation()
	handler := completionMetadataHandler(h, worker.issue)
	current := recordNaming(t, handler, "192.0.2.1:1", worker.issue, worker.token, DaemonAPIVersion())
	wantCompletionPhase(t, current, "")
	wantCompletionRetroReport(t, current, "true")
	if string(current["phase"]) != `"done"` {
		t.Fatalf("issue phase = %s, want done: no metadata changes the workflow standing", current["phase"])
	}

	legacy := recordNaming(t, handler, "192.0.2.1:1", worker.issue, worker.token, entryNumber(completionPhaseContract)-1)
	wantCompletionPhase(t, legacy, "")
	wantCompletionRetroReport(t, legacy, "")
	current = recordNaming(t, handler, "192.0.2.1:1", worker.issue, worker.token, DaemonAPIVersion())
	wantCompletionPhase(t, current, "")
	wantCompletionRetroReport(t, current, "true")

	if retro := runRetroRow(t, h, worker.issue, run); !retro.Open() {
		t.Fatalf("retro before the report = %+v, want it open", retro)
	}
	if got := ratedStepRecords(t, h, worker.issue); got != 0 {
		t.Fatalf("rated step records before the report = %d, want none", got)
	}
	assertIssuePhase(t, h, phase.Done)

	t.Run("the closed issue's current run", func(t *testing.T) {
		h, _, _ := newEntryHarness(t)
		const key, task = "LEGION-208", "a"
		seedTaskPlan(t, h, key, taskStanding{task: task})
		worker, run := newRetroAfterCloseClaim(t, h)
		seedRetroStepRun(t, h, worker, run, task, false)
		handler := completionMetadataHandler(h, key)
		body := recordNaming(t, handler, "192.0.2.1:1", key, worker.token, DaemonAPIVersion())
		wantCompletionPhase(t, body, "retro")
		wantCompletionRetroReport(t, body, "true")
	})
}
