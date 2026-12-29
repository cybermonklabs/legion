package workflow

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type OutOfWorkflowStart struct {
	Look      *record.ProductionCheck
	RetroRun  uint64
	RetroWake bool
}

func (s OutOfWorkflowStart) Starts() bool { return s.Look != nil || s.RetroRun != 0 || s.RetroWake }

func OutOfWorkflowStartOf(ctx context.Context, records record.Store, tx pgx.Tx, issue record.Issue, token claim.Token, role claim.Role,
	now time.Time) (OutOfWorkflowStart, error) {
	open, err := records.OpenProductionChecksOfIssue(ctx, tx, issue.Key)
	if err != nil {
		return OutOfWorkflowStart{}, err
	}
	run, architect, err := RetroWakeOf(ctx, records, tx, issue, token, now)
	if err != nil {
		return OutOfWorkflowStart{}, err
	}
	for i := len(open) - 1; i >= 0; i-- {
		if check := open[i]; check.Open() && check.LookOpen && check.Role == role {
			return OutOfWorkflowStart{Look: &check, RetroRun: run}, nil
		}
	}
	return OutOfWorkflowStart{RetroRun: run, RetroWake: architect}, nil
}

func LeftToTaskRestart(ctx context.Context, records record.Store, tx pgx.Tx, issue record.Issue, role claim.Role) (bool, error) {
	stopped, err := StoppedStepRole(ctx, records, tx, issue, "")
	return err == nil && stopped == role, err
}
