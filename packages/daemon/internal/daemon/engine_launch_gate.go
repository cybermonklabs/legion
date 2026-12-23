package daemon

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (w *workflowRuntime) checkEngineLaunch(ctx context.Context, c supervise.Claim) error {
	if c.Issue == "" || c.Role == claim.RoleController {
		return nil
	}
	return store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		current, err := w.engineClaimRunCurrent(ctx, tx, c)
		if err != nil {
			return err
		}
		if !current {
			return fmt.Errorf("%w: %s no longer serves the Dispatch run", supervise.ErrStartLeft, c.Issue)
		}
		return nil
	})
}

func engineClaimRunCurrent(ctx context.Context, tx pgx.Tx, c supervise.Claim) (bool, error) {
	issue, found, err := record.ReadEngineIssue(ctx, tx, c.Issue)
	if err != nil {
		return false, err
	}
	if !found {
		known, err := record.EngineAttemptIdentifiesClaim(ctx, tx, string(c.Token), c.Session, c.Generation)
		return !known, err
	}
	return engineProjectedClaimRunCurrent(ctx, tx, c, issue)
}

func engineProjectedClaimRunCurrent(ctx context.Context, tx pgx.Tx, c supervise.Claim, issue record.EngineIssue) (bool, error) {
	if record.OutOfWorkflow(issue.Status) {
		if issue.Mode == "a1" && issue.Status == record.DoneStatus &&
			(c.Pending == nil || c.Pending.RetroRun > 0 || c.Pending.RetroWake()) {
			return record.A1PostCloseClaimCurrent(ctx, tx, issue.IssueKey, c.Token)
		}
		return false, nil
	}
	if issue.Mode == "a2" {
		a, found, err := record.LiveSessionAttemptForClaim(ctx, tx, string(c.Token))
		if found || err != nil {
			return found && a.RunEpoch == issue.RunEpoch && a.ModeEpoch == issue.ModeEpoch, err
		}
		retired, err := record.EngineLaunchWasRetired(ctx, tx, string(c.Token), c.Session, c.Generation)
		return !retired, err
	}
	legacy := c.Start.Generation
	if legacy == 0 {
		legacy = c.ServingGeneration
	}
	var run *int64
	if err := tx.QueryRow(ctx, `select case when $2::bigint > 0 then daemon_legacy_run_epoch($1, $2)
		else (select run_epoch from claims where token = $3) end`, c.Issue, legacy, c.Token).Scan(&run); err != nil {
		return false, err
	}
	return (run == nil && issue.RunEpoch == 1) || (run != nil && *run == issue.RunEpoch), nil
}
