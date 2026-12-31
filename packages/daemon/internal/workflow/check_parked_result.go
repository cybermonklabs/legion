package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

// resultWhileParked keeps a Dispatch result that lands while a verifying issue is parked, so the look the
// issue's leave or resume starts (resumeChecks) runs for it. A check whose last look ended stays owed with
// the result as its cause; a check whose last look closed as not run before the park opens again with no
// look. Nothing starts here. A result at or below the check's result floor was recorded before the check's
// closing report, and one at or below its relook sequence was already spent, so neither names a look.
func (e *Engine) resultWhileParked(ctx context.Context, tx pgx.Tx, fact intake.DispatchResultChanged) (intake.Result, error) {
	if fact.Retracted || fact.Verdict == "" || fact.Check == "" || e.checkRole() == "" {
		return intake.Result{}, nil
	}
	issue, err := e.store.Issue(ctx, tx, fact.Key)
	if err != nil || issue == nil || issue.Generation == 0 || !record.VerificationParked(*issue) {
		return intake.Result{}, err
	}
	checks, err := e.store.ProductionChecksOf(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return intake.Result{}, err
	}
	var check *record.ProductionCheck
	for i := len(checks) - 1; i >= 0; i-- {
		candidate := &checks[i]
		if candidate.ReplacedAssessment(*issue) || !candidate.CanRunIn(*issue) {
			continue
		}
		if check == nil {
			check = candidate
		}
		if fact.Commit != "" && candidate.OfMerge(record.Merge{SHA: fact.Commit}) {
			check = candidate
			break
		}
	}
	if check == nil {
		return intake.Result{}, nil
	}
	reopens := !check.Open() && check.Outcome == record.CheckNotRun
	owed := check.Open() && check.Last && !check.LookOpen
	if !reopens && !owed || fact.Seq <= check.RelookSeq || fact.Seq <= check.ResultFloor {
		return intake.Result{}, nil
	}
	detail := fact.Check + ", recorded while the issue was parked, after the check's last look ended"
	if reopens {
		check.ClosedAt, check.Outcome = nil, ""
		detail = fact.Check + ", recorded while the issue was parked, after the check closed as not run"
	}
	now := e.now()
	check.RelookSeq = fact.Seq
	check.LastWakeKind, check.LastWakeDetail, check.LastWakeAt = wakeResult, detail, &now
	if err := e.store.PutProductionCheck(ctx, tx, *check); err != nil {
		return intake.Result{}, err
	}
	e.logOnCommit(ctx, "workflow: a result while its issue is parked names the production check's look, which starts when the issue leaves its park",
		"issue", issue.Key, "status", issue.Status, "mergeCommit", check.MergeSHA, "check", fact.Check, "result", fact.ResultID,
		"seq", fact.Seq, "reopened", reopens)
	return intake.Result{}, nil
}
