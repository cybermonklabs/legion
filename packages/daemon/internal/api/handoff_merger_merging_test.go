package api

import (
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// A merger whose claim has served no run completes the merge from its unread merging task while
// the issue still stands in merging, before GitHub's merge. The workflow takes it on the merger's
// row and keeps no receipt: it keeps one only for a completion it takes in verifying. The merge
// then moves the issue to verifying owing no merger completion, and the claim's next send drops the
// merging task. The same completion sent again comes from a claim that holds no task, and no record
// shows that the workflow took this completion in verifying: there is no receipt, and the row took
// its completion before the issue's entry into verifying. So the retry keeps the refusal of a claim
// that holds no task, HANDOFF_NO_RUN, word for word, and changes nothing.
func TestAMergersRetryOfACompletionAcceptedInMergingKeepsTheNoTaskRefusal(t *testing.T) {
	t.Parallel()
	h, handlers, _ := statusHarness(t)
	merger := unreadMergeTaskHeldAtTheMerge(t, h, 1)
	request := completedInMergingThenMerged(t, h, handlers, merger)
	dropTheMergeTaskAtTheNextSend(t, h, merger)
	if keys := apiMergerCompletions(t, h); spentInPhase(keys, phase.Verifying) {
		t.Fatalf("the merger's processed API completions = %v, want none sent in verifying: the claim sent its completion in merging alone", keys)
	}

	retryKeepsTheNoTaskRefusal(t, h, merger, request)
}

// The same merger completes the merge in merging, and after the merge, still holding its unread
// merging task, sends the same completion again. The workflow refuses that send
// HANDOFF_NOT_CURRENT_PHASE, since the issue owes no merger completion, and the refusal still
// spends the send's key: the fact intake marks a key processed before any handler runs. The
// claim's next send then drops the merging task, so the third send comes from a claim that holds no
// task. A spent key shows that a send reached the workflow, not that the workflow took it, so the
// third send keeps the refusal of a claim that holds no task, HANDOFF_NO_RUN, word for word, and
// changes nothing.
func TestAMergersThirdSendAfterARefusedRetryOfAMergingCompletionKeepsTheNoTaskRefusal(t *testing.T) {
	t.Parallel()
	h, handlers, _ := statusHarness(t)
	merger := unreadMergeTaskHeldAtTheMerge(t, h, 1)
	request := mergingCompletionRefusedInVerifying(t, h, handlers, merger)
	dropTheMergeTaskAtTheNextSend(t, h, merger)

	retryKeepsTheNoTaskRefusal(t, h, merger, request)
}

// The same history over a workflow from before the completion receipt (legacyMergerStore), which
// drops every receipt mark. It has none to drop here: the workflow keeps a receipt only for a
// completion it takes in verifying while the issue owes it, and it took this completion in merging
// and refused the send in verifying. The third send keeps the refusal of a claim that holds no
// task, HANDOFF_NO_RUN, word for word, and changes nothing.
func TestAMergersThirdSendAfterARefusedRetryOfALegacyMergingCompletionKeepsTheNoTaskRefusal(t *testing.T) {
	t.Parallel()
	h, handlers, legacy := legacyMergerHarness(t)
	merger := unreadMergeTaskHeldAtTheMerge(t, h, 1)
	request := mergingCompletionRefusedInVerifying(t, h, handlers, merger)
	if dropped := legacy.droppedMarks(); len(dropped) != 0 {
		t.Fatalf("the marks the legacy store dropped = %v, want none: the workflow keeps no receipt of a completion taken in merging or of a refused send", dropped)
	}
	dropTheMergeTaskAtTheNextSend(t, h, merger)

	retryKeepsTheNoTaskRefusal(t, h, merger, request)
	if dropped := legacy.droppedMarks(); len(dropped) != 0 {
		t.Fatalf("the marks the legacy store dropped after the third send = %v, want none", dropped)
	}
}

// completedInMergingThenMerged sends the merger's completion at defectHead from merger's claim,
// which holds its unread merging task (unreadMergeTaskHeldAtTheMerge), while statusRoot stands in
// merging, and fails the test unless the workflow takes it: the merger's row records it from that
// claim at that commit, and no receipt is kept. It then applies the merge (mergeThePullRequest) and
// fails the test unless statusRoot stands in verifying on generation 1 owing no merger completion,
// since the merger's row already records one. It answers the completion as it was sent.
func completedInMergingThenMerged(t *testing.T, h *harness, handlers []intake.Handler, merger liveClaim) HandoffCompleteRequest {
	t.Helper()
	if at := issuePhaseOf(t, h, statusRoot); at != phase.Merging {
		t.Fatalf("%s before the merger's completion stands in %s, want merging", statusRoot, at)
	}
	request := HandoffCompleteRequest{GrantID: merger.grant(t), Summary: "merged", Commit: defectHead}
	completion(t, h.complete(request))
	if row := phaseRowOf(t, h, statusRoot, claim.RoleMerger); row == nil || !row.Completed() || row.Claim != merger.token || row.HandoffCommit != defectHead {
		t.Fatalf("the merger's row after its completion in merging = %+v, want it to record the completion from %s at %s", row, merger.token, defectHead)
	}
	if found := mergerReceipt(t, h, merger); found != 0 {
		t.Fatalf("the merger's completion receipt after its completion in merging is of generation %d, want none", found)
	}
	mergeThePullRequest(t, h, handlers)
	if stored := readIssue(t, h, statusRoot); stored == nil || stored.Generation != 1 || stored.Phase != phase.Verifying || stored.MergerCompletionOwed {
		t.Fatalf("the record of %s after the merge = %+v, want it in verifying on generation 1, owing no merger completion", statusRoot, stored)
	}
	return request
}

// mergingCompletionRefusedInVerifying is completedInMergingThenMerged followed by the same
// completion sent again from merger's claim, which still holds its merging task, and fails the test
// unless the workflow refuses that send HANDOFF_NOT_CURRENT_PHASE with its key spent beside the
// merging completion's, and no receipt is kept. It answers the completion as it was first sent.
func mergingCompletionRefusedInVerifying(t *testing.T, h *harness, handlers []intake.Handler, merger liveClaim) HandoffCompleteRequest {
	t.Helper()
	request := completedInMergingThenMerged(t, h, handlers, merger)
	request.GrantID = merger.grant(t)
	refused(t, h.complete(request), http.StatusConflict, "HANDOFF_NOT_CURRENT_PHASE")
	if keys := apiMergerCompletions(t, h); !spentInPhase(keys, phase.Merging) || !spentInPhase(keys, phase.Verifying) {
		t.Fatalf("the merger's processed API completions after the refused send = %v, want the merging completion's key and the refused send's key of verifying", keys)
	}
	if found := mergerReceipt(t, h, merger); found != 0 {
		t.Fatalf("the merger's completion receipt after the refused send is of generation %d, want none", found)
	}
	return request
}

// retryKeepsTheNoTaskRefusal sends request again from merger's claim, with a grant of its own, and
// fails the test unless it is refused HANDOFF_NO_RUN with the whole refusal of a claim that holds no
// task while statusRoot is on generation 1 in verifying (noRunCompletion), and the record is left as
// the send found it (mergerRetryStateOf).
func retryKeepsTheNoTaskRefusal(t *testing.T, h *harness, merger liveClaim, request HandoffCompleteRequest) {
	t.Helper()
	before := mergerRetryStateOf(t, h, merger)
	request.GrantID = merger.grant(t)
	held := fmt.Sprintf("this claim holds no task at all, and %s is on generation 1 in %s", statusRoot, phase.Verifying)
	refusedSaying(t, h.complete(request), http.StatusConflict, "HANDOFF_NO_RUN", noRunCompletion(statusRoot, 1, phase.Verifying, held))
	if after := mergerRetryStateOf(t, h, merger); !reflect.DeepEqual(after, before) {
		t.Fatalf("the record after the refused send = %+v, want it as the send found it, %+v", after, before)
	}
}

// spentInPhase says whether keys holds the key of a merger's completion sent while statusRoot stood
// in p: the route's key names the issue's phase after the completing role (answerCompletion).
func spentInPhase(keys []string, p phase.Phase) bool {
	return slices.ContainsFunc(keys, func(key string) bool {
		return strings.Contains(key, ":"+string(claim.RoleMerger)+":"+string(p)+":")
	})
}
