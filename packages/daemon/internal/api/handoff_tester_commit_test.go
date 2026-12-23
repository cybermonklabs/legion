package api

import (
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// A tester's completion is taken whatever form its commit has, as the release before took it, and
// on a test record that carries a check states serial as on one that carries none, since neither
// the serial nor this route may refuse a completion that release took: a short commit, an
// upper-case one and the whole lower-case one are each taken, the fact naming the commit as sent
// and the completion keyed by it as that release keyed it (testerKey). The same completion sent
// again is answered 409 HANDOFF_ALREADY_RECORDED and changes no key, record, row or phase. On a
// record with no serial the pass moves the issue to reviewing; on one with a serial the answer
// says the verdict was not taken, and the issue waits in testing for the check states.
func TestATestersCompletionIsTakenWhateverItsCommitAndItsResendIsAlreadyRecorded(t *testing.T) {
	const issue = "LEGION-208"
	for _, serial := range []bool{false, true} {
		for _, tc := range []struct{ name, commit string }{
			{name: "a short commit", commit: headSHA[:7]},
			{name: "an upper-case commit", commit: strings.ToUpper(headSHA)},
			{name: "the whole lower-case commit", commit: headSHA},
		} {
			name, reached := tc.name+" beside a record that carries no serial", phase.Reviewing
			if serial {
				name, reached = tc.name+" beside a record that carries a serial", phase.Testing
			}
			t.Run(name, func(t *testing.T) {
				h, facts, _ := statesHarness(t)
				if serial {
					h.handoffs.testSerial = new(int64(2))
				}
				seedIssueAt(t, h, issue, phase.Testing)
				seedPullRequest(t, h, issue, headSHA)
				tester := newLiveClaim(t, h, issue, claim.RoleTester)
				report := tester.report("test", 1)
				req := HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "Every check ran.", Verdict: "pass", Commit: tc.commit, Report: report}
				answer := completion(t, h.complete(req))
				written := h.writtenRecord(report)
				if fact := lastCompletion(t, facts); fact.Role != claim.RoleTester || fact.HandoffRecord != written.ID || fact.Commit != tc.commit ||
					(fact.StatesSerial != nil) != serial {
					t.Fatalf("the completion = %+v, want the tester's naming %s at %s as sent, with a serial only on a record that carries one", fact, written.ID, tc.commit)
				}
				if notTaken := answer.Notice != nil && answer.Notice.Code == verdictNotTakenCode; notTaken != serial {
					t.Fatalf("the answer = %+v, want the notice %s only on a record that carries a serial", answer, verdictNotTakenCode)
				}
				key := testerKey(tc.commit, "pass")
				if keys := completionKeys(t, h, issue); !slices.Equal(keys, []string{key}) {
					t.Fatalf("the completion keys = %q, want the release before's key %q alone", keys, key)
				}
				assertIssuePhase(t, h, reached)
				row := phaseRowOf(t, h, issue, claim.RoleTester)
				records := slices.Clone(h.handoffs.written)

				req.GrantID = tester.grant(t)
				refused(t, h.complete(req), http.StatusConflict, "HANDOFF_ALREADY_RECORDED")
				if keys := completionKeys(t, h, issue); !slices.Equal(keys, []string{key}) {
					t.Fatalf("the completion keys after the resend = %q, want %q alone", keys, key)
				}
				if !reflect.DeepEqual(h.handoffs.written, records) {
					t.Fatalf("the handoff records after the resend = %+v, want those before it, %+v", h.handoffs.written, records)
				}
				if after := phaseRowOf(t, h, issue, claim.RoleTester); !reflect.DeepEqual(after, row) {
					t.Fatalf("the tester's row after the resend = %+v, want it as it stood, %+v", after, row)
				}
				assertIssuePhase(t, h, reached)
			})
		}
	}
}

// A tester's completion with no report is refused by the workflow core whatever its commit: one
// naming the 80 characters jj prints for the `@-` of a working copy on a merge of two commits,
// which the `legion` tool sends for a phase its run left when it gives no report, is answered 400
// HANDOFF_REPORT_REQUIRED, and writes no record and spends no key.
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
