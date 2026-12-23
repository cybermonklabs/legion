package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// A tester's verdict on a test record that carries a check states serial, 0 included, is not taken.
// A tester of the new contract completes with the verdict pass: the completion is taken, its fact
// carries the serial beside the verdict as sent, the tester's phase row holds no verdict, the issue
// waits in testing for the check states, which no state event has given yet, and the answer
// carries the notice VERDICT_NOT_TAKEN, which is no refusal. The state event of serial 1, at or past
// the record's serial, then says that the head's one check fails at the tested head. Dispatch
// publishes a state for a before_merge check alone, so a required check fails, and those states
// move the task back to implementing, though the verdict passed; the tester's row still holds no
// verdict. The same completion with no verdict is refused 400 TESTER_VERDICT_REQUIRED before the
// daemon writes the test record, so Dispatch holds none and nothing is recorded. A plugin of the
// contract before, whose claim records that contract and which states it in Legion-Plugin-Contract
// as every plugin from shapedAnswersContract on does, is answered the same, but for the notice,
// which its answer leaves out.
//
// The faults it catches are the verdict deciding such a report (its control: report in
// core/workflow's step.go without its case that sends a tester's report on a record with a serial
// to decideTesting, under which the pass moves the task on to reviewing at its completion, so the
// issue does not wait in testing), and the check states deciding no waiting report (its control:
// testingEvent calling decideTesting for no state event, CauseState, under which the failing state
// leaves the task in testing).
func TestAVerdictOnARecordWithASerialIsNotTaken(t *testing.T) {
	const issue = "LEGION-208"
	for _, tc := range []struct {
		name   string
		serial int64
		before bool
	}{
		{name: "serial 1", serial: 1},
		{name: "serial 0", serial: 0},
		{name: "serial 1 from the contract before", serial: 1, before: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, facts, workflow := statesHarness(t)
			h.handoffs.testSerial = new(tc.serial)
			seedIssueAt(t, h, issue, phase.Testing)
			seedPullRequest(t, h, issue, headSHA)
			tester := newLiveClaim(t, h, issue, claim.RoleTester)
			var header http.Header
			if tc.before {
				before := entryNumber(testingCheckStatesContract) - 1
				h.makeStale(t, tester.token, tester.session, tester.secret, before)
				header = http.Header{pluginContractHeader: {strconv.Itoa(before)}}
			}
			complete := func(req HandoffCompleteRequest) *httptest.ResponseRecorder {
				return h.request(http.MethodPost, "/legion/v1/handoff/complete", req, header)
			}
			report := tester.report("test", 1)
			req := HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "Every check ran.", Commit: headSHA, Report: report}

			refused(t, complete(req), http.StatusBadRequest, "TESTER_VERDICT_REQUIRED")
			if written := h.handoffs.written; len(written) != 0 {
				t.Fatalf("the daemon wrote %+v for the refused completion, want no record", written)
			}
			if got := facts.recorded(); len(got) != 0 {
				t.Fatalf("facts after the refusal = %#v, want none", got)
			}
			if keys := completionKeys(t, h, issue); len(keys) != 0 {
				t.Fatalf("the completion keys after the refusal = %q, want none", keys)
			}

			req.Verdict, req.GrantID = "pass", tester.grant(t)
			answer := complete(req)
			raw := answer.Body.String()
			completed := completion(t, answer)
			written := h.writtenRecord(report)
			if fact := lastCompletion(t, facts); fact.Role != claim.RoleTester || fact.HandoffRecord != written.ID || fact.Verdict != "pass" || !serialIs(fact.StatesSerial, tc.serial) {
				t.Fatalf("the completion's fact = %+v, want the tester's naming %s with the verdict pass as sent and serial %d", fact, written.ID, tc.serial)
			}
			if row := phaseRowOf(t, h, issue, claim.RoleTester); row == nil || row.HandoffRecord != written.ID || row.Verdict != "" || !serialIs(row.StatesSerial, tc.serial) {
				t.Fatalf("the tester's row = %+v, want its completion naming %s at serial %d with no verdict", row, written.ID, tc.serial)
			}
			assertIssuePhase(t, h, phase.Testing)

			applyStates(t, h, workflow, issue, "acme/widgets", headSHA, 1, intake.DispatchCheckState{Check: "k1", State: "no", Reason: "fail"})
			assertIssuePhase(t, h, phase.Implementing)
			if row := phaseRowOf(t, h, issue, claim.RoleTester); row == nil || row.HandoffRecord != written.ID || row.Verdict != "" {
				t.Fatalf("the tester's row after the failing state = %+v, want its completion naming %s with no verdict", row, written.ID)
			}

			var body map[string]json.RawMessage
			if err := json.Unmarshal([]byte(raw), &body); err != nil {
				t.Fatalf("decode the answer %s: %v", raw, err)
			}
			if tc.before {
				if _, held := body["notice"]; held || completed.Notice != nil {
					t.Fatalf("the answer to a plugin of the contract before = %s, want no notice: its reader knows no such key", raw)
				}
				return
			}
			want := fmt.Sprintf("carries Dispatch's check states serial %d", tc.serial)
			if notice := completed.Notice; notice == nil || notice.Code != "VERDICT_NOT_TAKEN" || !strings.Contains(notice.Message, want) ||
				!strings.Contains(notice.Message, "check states at the head you tested decide the testing move") || !strings.Contains(notice.Message, "your verdict pass was not taken") {
				t.Fatalf("the answer = %s, want the notice VERDICT_NOT_TAKEN saying the record %s and that the verdict was not taken", raw, want)
			}
		})
	}
}
