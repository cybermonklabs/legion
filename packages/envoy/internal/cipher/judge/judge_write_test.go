package judge

import (
	"fmt"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/requests"
)

func finalCheckRow() verdictRow {
	return verdictRow{checks: []check{{Check: checkPolicy, Detail: "the policy denies " + testSecret + " to this session now", Final: true}}}
}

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
