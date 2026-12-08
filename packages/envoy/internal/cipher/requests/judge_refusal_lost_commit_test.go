package requests

import (
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/audit"
)

// TestAJudgesRefusalWhoseCommitAnswerWasLostLeavesOneRow is the refusal's half of
// TestAJudgesApprovalWhoseCommitAnswerWasLostLeavesOneRow, through the machine and its database
// rather than the judge package's fake. The judge's refusal commits the denial and its own
// request.judged row together, the row saying refused with applied false. When that COMMIT
// applied and only its answer was lost, DenyJudged returns ErrCommitUncertain, and the judge then
// gives LogJudged the run's row with applied unknown. LogJudged must find the refusal's own row
// (approvalLanded) and write nothing more, so the request keeps the one row that says what
// became of it. TestAPostedRefusalWhoseCommitAnswerWasLostLeavesOneRow holds the posted verdict's
// route, which makes this reconciliation in production, to the same.
//
// Control: let approvalLanded see only a row whose applied is true, an approval's, and LogJudged
// writes the run's row beside the refusal's (JudgedWritten).
func TestAJudgesRefusalWhoseCommitAnswerWasLostLeavesOneRow(t *testing.T) {
	t.Parallel()
	const reason = "ACME-12: rotate the deploy key"
	lost := errors.New("unexpected EOF: the COMMIT's answer was lost")
	m, enr, key := newJudgeFixture(t)
	req := pendingJudgeable(t, m, enr, key, reason, 600, "DEEL_API_KEY")
	m.testCommitCut = func() error { return lost }
	_, err := m.DenyJudged(t.Context(), *req.RecordID, judgeModel, audit.Judged{Verdict: "deny"}, "the model denied it",
		m.scopeForDecision(t.Context(), *req.RecordID), DeniedByVerdict)
	m.testCommitCut = nil
	if !errors.Is(err, lost) || !errors.Is(err, ErrCommitUncertain) {
		t.Fatalf("DenyJudged with its COMMIT's answer lost = %v; want ErrCommitUncertain wrapping the lost answer's error", err)
	}
	if got := readDecided(t, m, *req.RecordID); got.state != "denied" {
		t.Fatalf("the request after the cut = %+v; want denied: the COMMIT applied", got)
	}
	res, err := m.LogJudged(t.Context(), *req.RecordID, judgeModel, audit.Judged{Verdict: "deny", Applied: audit.AppliedUnknown, NotApplied: new(err.Error())})
	if err != nil || res.Write != JudgedAlreadyApplied {
		t.Fatalf("LogJudged(applied unknown) after a refusal that applied = %q, %v; want %q and nothing written", res.Write, err, JudgedAlreadyApplied)
	}
	if judged := readJudged(t, m, *req.RecordID); len(judged) != 1 || judged[0].verdict != JudgedRefused || judged[0].applied != "false" {
		t.Errorf("request.judged rows = %+v; want the refusal's own row alone, refused with applied false", judged)
	}
}
