// packages/envoy/internal/cipher/judge/judge_write_test.go
// On the judge's write path: what a run logs and writes when its approval or its refusal does not
// answer — the broker stopping under it, a COMMIT whose answer was lost after it applied, one that
// did not apply, and one where whether it applied could not be read.
package judge

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/requests"
)

// finalCheckRow is a run its policy check ended for good, which writes the judge's refusal
// (requests.DeniedByCheck).
func finalCheckRow() verdictRow {
	return verdictRow{checks: []check{{Check: checkPolicy, Detail: "the policy denies " + testSecret + " to this session now", Final: true}}}
}

// TestARefusalWhoseAnswerWasLostWritesNoSecondRow: a refusal whose COMMIT applied and whose answer
// was lost answers requests.ErrCommitUncertain, and its own request.judged row is there, saying
// refused. The run's row says applied unknown, so LogJudged reads what that COMMIT left, finds the
// refusal's own row and writes nothing (requests.JudgedAlreadyApplied): the request keeps the one
// row that says what became of it, and the run says, at INFO, that the refusal committed.
//
// Control: leave the refusal's error out of the run's row, and LogJudged writes a second row
// beside the refusal's, saying not pending.
func TestARefusalWhoseAnswerWasLostWritesNoSecondRow(t *testing.T) {
	dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, "yes")), newRequests()
	machine.denyErr, machine.denyCommits = fmt.Errorf("%w: unexpected EOF", requests.ErrCommitUncertain), true
	New(t.Context(), testOptions(t, dispatch, model, machine)).write(t.Context(), pending(), finalCheckRow())
	denied, _ := machine.refused()
	_, logged := machine.rows()
	if len(denied) != 1 || denied[0]["verdict"] != requests.JudgedRefused || len(logged) != 0 {
		t.Fatalf("the refusal wrote %v and LogJudged wrote %v; want the refusal's own row alone, refused, and no second row", denied, logged)
	}
}

// TestARefusalWhoseCommitFailedLeavesTheRequestToItsPerson: a refusal whose COMMIT failed and
// applied nothing answers requests.ErrCommitUncertain too. LogJudged reads that the refusal left
// no row, so the run's row says the refusal did not apply — applied false, and not_applied naming
// what the refusal answered — and hands the request, still pending, to its person.
//
// Control: leave the refusal's error out of the run's row, and the row says nothing of whether the
// refusal applied.
func TestARefusalWhoseCommitFailedLeavesTheRequestToItsPerson(t *testing.T) {
	dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, "yes")), newRequests()
	machine.denyErr = fmt.Errorf("%w: conn closed", requests.ErrCommitUncertain)
	New(t.Context(), testOptions(t, dispatch, model, machine)).write(t.Context(), pending(), finalCheckRow())
	denied, _ := machine.refused()
	_, logged := machine.rows()
	if len(denied) != 1 || denied[0]["verdict"] != nil || len(logged) != 1 {
		t.Fatalf("the refusal wrote %v and LogJudged wrote %v; want a refusal that wrote nothing and the run's one row", denied, logged)
	}
	row := logged[0]
	if notApplied, _ := row["not_applied"].(string); row["verdict"] != requests.JudgedHandedOver || row["applied"] != false || !strings.Contains(notApplied, "conn closed") {
		t.Errorf("the run's row reads verdict %v, applied %v, not_applied %q; want handed to the person, applied false and the refusal's own error", row["verdict"], row["applied"], row["not_applied"])
	}
}
