package record

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type EngineClaimRun struct {
	Issue          EngineIssue
	Attempt        SessionAttempt
	Projected      bool
	Known          bool
	Current        bool
	ReceiptCurrent bool
	PostClose      bool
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
		if err != nil || run.Known {
			return run, err
		}
		err = tx.QueryRow(ctx, `select s.stopped, not s.stopped and coalesce((
				select case when $4::bigint > 0 then daemon_legacy_run_epoch(d.key, $4) else d.run_epoch end = d.run_epoch
				from issues d where d.key = $1), true)
			from (select exists (select 1 from claims where token = $2 and epoch_stop_generation >= $3 and $3::bigint > 0) as stopped) s`,
			c.Issue, c.Token, c.Generation, servedGeneration(c)).Scan(&run.Known, &run.Current)
		run.ReceiptCurrent = run.Current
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
				run.ReceiptCurrent = run.PostClose
			}
			return run, err
		}
		err = tx.QueryRow(ctx, `select
			coalesce((select case when $2::bigint > 0 then daemon_legacy_run_epoch(d.key, $2) else d.run_epoch end
				from issues d where d.key = $1), 0) = $6
			and not exists (select 1 from claims c where c.token = $3 and $4::bigint > 0 and c.epoch_stop_generation >= $4),
			exists (select 1 from claims c where c.token = $3 and c.issue = $1
				and c.generation = $4 and c.session = $5 and c.run_epoch = $6
				and c.epoch_stop_generation < c.generation)`,
			c.Issue, servedGeneration(c), c.Token, c.Generation, c.Session, issue.RunEpoch).Scan(&run.Current, &run.ReceiptCurrent)
	case "a2":
		if OutOfWorkflow(issue.Status) {
			return run, nil
		}
		if a := run.Attempt; a.ID != "" {
			run.Current = a.Issue == c.Issue && a.Role == string(c.Role) && a.RunEpoch == issue.RunEpoch && a.ModeEpoch == issue.ModeEpoch
			run.ReceiptCurrent = run.Current && a.LaunchGeneration == c.Generation && a.SessionID != "" && a.SessionID == c.Session
			return run, nil
		}
		var retired bool
		retired, err = EngineLaunchWasRetired(ctx, tx, string(c.Token), c.Session, c.Generation)
		run.Current = !retired
	}
	return run, err
}

func servedGeneration(c supervise.Claim) uint64 {
	if c.Start.Generation != 0 {
		return c.Start.Generation
	}
	return c.ServingGeneration
}
