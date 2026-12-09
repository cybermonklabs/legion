package requests

import (
	"errors"
	"testing"
)

// A lost denial COMMIT reply is resolved from the matching durable key. Reading
// it neither retries the decision nor adds a second audit row.
func TestAJudgesRefusalWhoseCommitAnswerWasLostLeavesOneRow(t *testing.T) {
	t.Parallel()
	const reason = "INFRA-12: rotate the deploy key"
	lost := errors.New("unexpected EOF: the COMMIT's answer was lost")
	m, enr, key := newJudgeFixture(t)
	req := keyedPendingJudgeable(t, m, enr, key, reason, 600, "DEEL_API_KEY")
	claim := keyClaim(t, m, req, "DEEL_API_KEY")
	m.testCommitCut = func() error { return lost }
	_, err := m.ApplyJudgeKeyResult(t.Context(), claim, JudgeKeyResult{Model: judgeModel, Verdict: "deny", Purpose: "ordinary", Reason: "the model denied it"})
	m.testCommitCut = nil
	if !errors.Is(err, lost) || !errors.Is(err, ErrCommitUncertain) {
		t.Fatalf("ApplyJudgeKeyResult with its COMMIT's answer lost = %v; want ErrCommitUncertain wrapping the lost answer's error", err)
	}
	if got := readDecided(t, m, *req.RecordID); got.state != "denied" {
		t.Fatalf("the request after the cut = %+v; want denied: the COMMIT applied", got)
	}
	res, err := m.ReadJudgeKeyOutcome(t.Context(), claim)
	if err != nil || res.Result != "denied" || res.Verdict != "deny" || res.RecordID == "" {
		t.Fatalf("the matching durable refusal = %+v, %v", res, err)
	}
	if judged := readJudged(t, m, *req.RecordID); len(judged) != 1 || judged[0].verdict != "deny" || judged[0].applied != "true" {
		t.Errorf("request.judged rows = %+v; want the refusal's one applied row", judged)
	}
}
