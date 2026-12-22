package api

import (
	"io"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// A tester's fail at the head moves its task back to implementing, which raises the task's pass,
// and the implementer completes again at that same head, with no new commit, so the task stands
// at the tester's step again. The tester's new fail there, naming no entry as the first did, is the
// first's key but for the pass, and it is taken: a completion at the step the task stands at is
// read under its own pass's key alone, never as the first sent again. The issue goes back to
// implementing, the tester's row names the new test record, and the new key is the one stored
// beside the first's.
func TestATestersNewFailAtTheSameHeadAfterItsReturnIsTaken(t *testing.T) {
	const issue = "LEGION-208"
	h := newWorkflowHandoffHarness(t, newHandoffGitHub(t), io.Discard)
	seedIssueAt(t, h, issue, phase.Testing)
	seedPullRequest(t, h, issue, headSHA)
	tester := newLiveClaim(t, h, issue, claim.RoleTester)
	fail := func(attempt int) HandoffCompleteRequest {
		return HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "A check fails.", Verdict: "fail", Commit: headSHA, Report: tester.report("test", attempt)}
	}
	completion(t, h.complete(fail(1)))
	assertIssuePhase(t, h, phase.Implementing)

	implementer := newLiveClaim(t, h, issue, claim.RoleImplementer)
	completion(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "implemented", Commit: headSHA,
		Report: implementer.report("implement", 1)}))
	assertIssuePhase(t, h, phase.Testing)
	before := completionKeys(t, h, issue)

	again := fail(2)
	completion(t, h.complete(again))
	assertIssuePhase(t, h, phase.Implementing)
	written := h.writtenRecord(again.Report)
	if row := phaseRowOf(t, h, issue, claim.RoleTester); row == nil || row.HandoffRecord != written.ID {
		t.Fatalf("the tester's row = %+v, want its new fail naming %s", row, written.ID)
	}
	if keys := completionKeys(t, h, issue); len(keys) != len(before)+1 {
		t.Fatalf("the completion keys after the new fail = %q, want those before it, %q, and the new fail's", keys, before)
	}
}

// A tester's pass moves its task on to reviewing, and the tester then sends a fail of the testing
// it left, whose pass the step already took. The route refuses it 409 HANDOFF_NOT_CURRENT_PHASE in
// the workflow core's words before it writes a test record, so the newest test record is still the
// pass's, at its version, and nothing else changes: no key is stored, the tester's row and the
// issue's phase stay as they were.
func TestATestersCompletionOfAStepItsTaskLeftWritesNoRecord(t *testing.T) {
	const issue = "LEGION-208"
	h := newWorkflowHandoffHarness(t, newHandoffGitHub(t), io.Discard)
	seedIssueAt(t, h, issue, phase.Testing)
	seedPullRequest(t, h, issue, headSHA)
	tester := newLiveClaim(t, h, issue, claim.RoleTester)
	report := tester.report("test", 1)
	req := HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "Every check ran.", Verdict: "pass", Commit: headSHA, Report: report}
	completion(t, h.complete(req))
	assertIssuePhase(t, h, phase.Reviewing)
	passed := h.writtenRecord(report)
	records := slices.Clone(h.handoffs.written)
	keys := completionKeys(t, h, issue)
	row := phaseRowOf(t, h, issue, claim.RoleTester)
	if row == nil || row.HandoffRecord != passed.ID {
		t.Fatalf("the tester's row = %+v, want its pass naming %s", row, passed.ID)
	}

	req.Verdict, req.GrantID = "fail", tester.grant(t)
	refusedSaying(t, h.complete(req), http.StatusConflict, "HANDOFF_NOT_CURRENT_PHASE",
		"the tester does not run phase reviewing of LEGION-208; this completion changed nothing")
	if !reflect.DeepEqual(h.handoffs.written, records) {
		t.Fatalf("the handoff records after the refusal = %+v, want those before it, %+v", h.handoffs.written, records)
	}
	if newest := h.handoffs.written[len(h.handoffs.written)-1].record; newest.ID != passed.ID || newest.Version != passed.Version {
		t.Fatalf("the newest handoff record = %+v, want the pass's, %s version %d", newest, passed.ID, passed.Version)
	}
	if after := completionKeys(t, h, issue); !slices.Equal(after, keys) {
		t.Fatalf("the completion keys after the refusal = %q, want those before it, %q", after, keys)
	}
	if after := phaseRowOf(t, h, issue, claim.RoleTester); after == nil || !reflect.DeepEqual(*after, *row) {
		t.Fatalf("the tester's row after the refusal = %+v, want it as it stood before, %+v", after, *row)
	}
	assertIssuePhase(t, h, phase.Reviewing)
}
