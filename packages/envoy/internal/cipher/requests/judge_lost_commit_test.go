package requests

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/record"
)

func TestAJudgesApprovalWhoseCommitAnswerWasLostLeavesOneRow(t *testing.T) {
	t.Parallel()
	const reason = "INFRA-12: rotate the deploy key"
	lost := errors.New("unexpected EOF: the COMMIT's answer was lost")
	failureRow := func(applied any, err error) map[string]any {
		return map[string]any{"verdict": "approve", "applied": applied, "not_applied": err.Error()}
	}
	readFails := func(uint32) error { return errors.New("the read of the approval's row failed") }

	t.Run("the commit applied and its answer was lost", func(t *testing.T) {
		m, enr, key := newJudgeFixture(t)
		req := pendingJudgeable(t, m, enr, key, reason, 600, "DEEL_API_KEY")
		m.testCommitCut = func() error { return lost }
		_, err := m.ApplyJudgeDecision(t.Context(), *req.RecordID, judgeModel, map[string]any{"verdict": "approve"})
		m.testCommitCut = nil
		if !errors.Is(err, lost) || !errors.Is(err, ErrCommitUncertain) {
			t.Fatalf("ApplyJudgeDecision with its COMMIT's answer lost = %v; want ErrCommitUncertain wrapping the lost answer's error", err)
		}
		if got := readDecided(t, m, *req.RecordID); got.state != "granted" {
			t.Fatalf("the request after the cut = %+v; want granted: the COMMIT applied", got)
		}
		res, err := m.LogJudged(t.Context(), *req.RecordID, judgeModel, failureRow(AppliedUnknown, err))
		if err != nil || res.Write != JudgedAlreadyApplied {
			t.Fatalf("LogJudged(applied unknown) after an approval that applied = %q, %v; want %q and nothing written", res.Write, err, JudgedAlreadyApplied)
		}
		if judged := readJudged(t, m, *req.RecordID); len(judged) != 1 || judged[0].applied != "true" {
			t.Errorf("request.judged rows = %+v; want the approval's own row alone, applied true", judged)
		}
	})

	t.Run("the commit failed and did not apply", func(t *testing.T) {
		m, enr, key := newJudgeFixture(t)
		req := pendingJudgeable(t, m, enr, key, reason, 600, "DEEL_API_KEY")
		res, err := m.LogJudged(t.Context(), *req.RecordID, judgeModel, failureRow(AppliedUnknown, fmt.Errorf("%w: %w", ErrCommitUncertain, lost)))
		if err != nil || res.Write != JudgedWritten {
			t.Fatalf("LogJudged(applied unknown) with no approval applied = %q, %v; want %q", res.Write, err, JudgedWritten)
		}
		if judged := readJudged(t, m, *req.RecordID); len(judged) != 1 || judged[0].applied != "false" {
			t.Errorf("request.judged rows = %+v; want one, resolved to applied false", judged)
		}
	})

	t.Run("whether the approval applied cannot be read", func(t *testing.T) {
		m, enr, key := newJudgeFixture(t)
		req := pendingJudgeable(t, m, enr, key, reason, 600, "DEEL_API_KEY")
		m.testLandedRead = readFails
		res, err := m.LogJudged(t.Context(), *req.RecordID, judgeModel, failureRow(AppliedUnknown, lost))
		if err != nil || res.Write != JudgedAppliedUnknown {
			t.Fatalf("LogJudged(applied unknown) whose read failed = %q, %v; want %q", res.Write, err, JudgedAppliedUnknown)
		}
		if judged := readJudged(t, m, *req.RecordID); len(judged) != 1 || judged[0].applied != AppliedUnknown {
			t.Errorf("request.judged rows = %+v; want one, applied %q, never false", judged, AppliedUnknown)
		}
	})

	t.Run("the run's time ends while the read fails", func(t *testing.T) {
		m, enr, key := newJudgeFixture(t)
		req := pendingJudgeable(t, m, enr, key, reason, 600, "DEEL_API_KEY")
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		m.testLandedRead = func(uint32) error {
			cancel()
			return context.Canceled
		}
		_, err := m.LogJudged(ctx, *req.RecordID, judgeModel, failureRow(AppliedUnknown, lost))
		m.testLandedRead = nil
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("LogJudged whose run ended during the read = %v; want the row's own transaction refused for the ended run (context.Canceled)", err)
		}
		if judged := readJudged(t, m, *req.RecordID); len(judged) != 0 {
			t.Errorf("request.judged rows = %+v; want none: the run ended before a row could be written", judged)
		}
	})

	// Round 6's m-b: an approval the state machine refused before its COMMIT certainly wrote
	// nothing, so its row says applied false whatever the read would have said, and the read is
	// not made: a failing read here would otherwise turn a known false into "unknown".
	t.Run("an approval refused before its commit is written as given, with no read", func(t *testing.T) {
		m, enr, key := newJudgeFixture(t)
		req := pendingJudgeable(t, m, enr, key, reason, 600, "DEEL_API_KEY")
		m.testLandedRead = readFails
		refused := fmt.Errorf("%w: the request now belongs to a private project", record.ErrNotApprover)
		res, err := m.LogJudged(t.Context(), *req.RecordID, judgeModel, failureRow(false, refused))
		if err != nil || res.Write != JudgedWritten {
			t.Fatalf("LogJudged(applied false) for a refused approval = %q, %v; want %q, with no read", res.Write, err, JudgedWritten)
		}
		if judged := readJudged(t, m, *req.RecordID); len(judged) != 1 || judged[0].applied != "false" {
			t.Errorf("request.judged rows = %+v; want one, applied false: the refusal is certain", judged)
		}
	})
}
