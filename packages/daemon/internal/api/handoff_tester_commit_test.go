package api

import (
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// A tester's report names the head it tested as a whole commit id, since on a test record that
// carries a check states serial that commit is the head whose states decide the testing move, and
// a state names a whole commit id alone. A short commit and an upper-case one are each refused 400
// INVALID_COMMIT, naming the commit, before the daemon writes the test record, so the serial
// Dispatch would store on it changes nothing: no record, no completion key, no fact, the tester's
// row as it stood and the issue still in testing. The whole lower-case commit is taken on either
// record. The refusal's words are written out here, so the test reads what the tester sees.
func TestATestersReportNamesTheHeadItTestedAsAWholeCommit(t *testing.T) {
	const issue = "LEGION-208"
	for _, serial := range []bool{false, true} {
		for _, tc := range []struct {
			name, commit string
			taken        bool
		}{
			{name: "a short commit", commit: headSHA[:7]},
			{name: "an upper-case commit", commit: strings.ToUpper(headSHA)},
			{name: "the whole lower-case commit", commit: headSHA, taken: true},
		} {
			name := tc.name + " beside a record that carries no serial"
			if serial {
				name = tc.name + " beside a record that carries a serial"
			}
			t.Run(name, func(t *testing.T) {
				h, facts, _ := statesHarness(t)
				if serial {
					h.handoffs.testSerial = new(int64(2))
				}
				seedIssueAt(t, h, issue, phase.Testing)
				seedPullRequest(t, h, issue, headSHA)
				tester := newLiveClaim(t, h, issue, claim.RoleTester)
				before := phaseRowOf(t, h, issue, claim.RoleTester)
				report := tester.report("test", 1)
				req := HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "Every check ran.", Verdict: "pass", Commit: tc.commit, Report: report}
				if tc.taken {
					completion(t, h.complete(req))
					written := h.writtenRecord(report)
					if fact := lastCompletion(t, facts); fact.Role != claim.RoleTester || fact.HandoffRecord != written.ID || fact.Commit != headSHA {
						t.Fatalf("the completion = %+v, want the tester's naming %s at %s", fact, written.ID, headSHA)
					}
					if keys := completionKeys(t, h, issue); len(keys) != 1 || keys[0] != testerKey(headSHA, "pass") {
						t.Fatalf("the completion keys = %q, want [%q]", keys, testerKey(headSHA, "pass"))
					}
					return
				}
				refusedSaying(t, h.complete(req), http.StatusBadRequest, "INVALID_COMMIT", fmt.Sprintf(
					"commit %q is not a whole commit id, 40 lowercase hex characters, or 64 for a SHA-256 repository: name the head you tested in full and send the completion again; nothing was recorded",
					tc.commit))
				if got := facts.recorded(); len(got) != 0 {
					t.Fatalf("facts after the refusal = %#v, want none", got)
				}
				if keys := completionKeys(t, h, issue); len(keys) != 0 {
					t.Fatalf("the completion keys after the refusal = %q, want none", keys)
				}
				if written := h.handoffs.written; len(written) != 0 {
					t.Fatalf("the daemon wrote %+v for the refused completion, want no record", written)
				}
				if after := phaseRowOf(t, h, issue, claim.RoleTester); !reflect.DeepEqual(after, before) {
					t.Fatalf("the tester's row after the refusal = %+v, want it unchanged: %+v", after, before)
				}
				assertIssuePhase(t, h, phase.Testing)
			})
		}
	}
}

// A tester's completion with no report is refused by the workflow core whatever its commit, so
// the route leaves its commit unread: one naming the 80 characters jj prints for the `@-` of a
// working copy on a merge of two commits, which the `legion` tool sends for a phase its run left
// when it gives no report, is answered 400 HANDOFF_REPORT_REQUIRED, as it was before the route
// held a report's commit to a whole commit id, and writes no record and spends no key.
func TestATestersCompletionWithNoReportIsAnsweredForItsReportWhateverItsCommit(t *testing.T) {
	const issue = "LEGION-208"
	h, _, _ := statesHarness(t)
	seedIssueAt(t, h, issue, phase.Testing)
	seedPullRequest(t, h, issue, headSHA)
	tester := newLiveClaim(t, h, issue, claim.RoleTester)
	refused(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "Every check ran.", Verdict: "pass", Commit: headSHA + headSHA}),
		http.StatusBadRequest, "HANDOFF_REPORT_REQUIRED")
	if keys := completionKeys(t, h, issue); len(keys) != 0 {
		t.Fatalf("the completion keys after the refusal = %q, want none", keys)
	}
	if written := h.handoffs.written; len(written) != 0 {
		t.Fatalf("the daemon wrote %+v for the refused completion, want no record", written)
	}
	assertIssuePhase(t, h, phase.Testing)
}
