package record

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type EngineClaimRun struct {
	Issue     EngineIssue
	Attempt   SessionAttempt
	Projected bool
	Known     bool
	Current   bool
	PostClose bool
}

func ReadEngineClaimRun(ctx context.Context, tx pgx.Tx, project string, c supervise.Claim) (EngineClaimRun, error) {
	var run EngineClaimRun
	var err error
	run.Issue, run.Projected, err = ReadEngineIssue(ctx, tx, c.Issue)
	if err != nil {
		return run, err
	}
	run.Known = run.Projected
	if !run.Projected || run.Issue.Mode == "a2" {
		run.Attempt, _, err = LiveSessionAttemptForClaim(ctx, tx, string(c.Token))
		if err != nil {
			return run, err
		}
	}
	if !run.Projected {
		run.Known, err = EngineAttemptIdentifiesClaim(ctx, tx, string(c.Token), c.Session, c.Generation)
		run.Current = !run.Known
		return run, err
	}
	issue := run.Issue
	if issue.Status == "" || (project != "" && issue.Project != project) {
		return run, nil
	}
	switch issue.Mode {
	case "a1":
		if OutOfWorkflow(issue.Status) {
			if issue.Status == DoneStatus && (c.Pending == nil || c.Pending.RetroRun > 0 || c.Pending.RetroWake()) {
				run.PostClose, err = A1PostCloseClaimCurrent(ctx, tx, issue.IssueKey, c.Token)
				run.Current = run.PostClose
			}
			return run, err
		}
		legacy := c.Start.Generation
		if legacy == 0 {
			legacy = c.ServingGeneration
		}
		var epoch *int64
		err = tx.QueryRow(ctx, `select case when $2::bigint > 0 then daemon_legacy_run_epoch($1, $2)
			else (select run_epoch from claims where token = $3) end`, c.Issue, legacy, c.Token).Scan(&epoch)
		run.Current = epoch != nil && *epoch == issue.RunEpoch
	case "a2":
		if OutOfWorkflow(issue.Status) {
			return run, nil
		}
		if a := run.Attempt; a.ID != "" {
			run.Current = a.Issue == c.Issue && a.Role == string(c.Role) && a.RunEpoch == issue.RunEpoch && a.ModeEpoch == issue.ModeEpoch
			return run, nil
		}
		var retired bool
		retired, err = EngineLaunchWasRetired(ctx, tx, string(c.Token), c.Session, c.Generation)
		run.Current = !retired
	}
	return run, err
}
