package workflowtest

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func Core(store record.Store, e *workflow.Engine) workflow.CoreEvents {
	adapter := workflowcore.New(store, e)
	return workflowcore.NewEvents(workflowcore.Runner(nil, adapter).WithClock(e), adapter)
}

func StartCurrentStep(ctx context.Context, tx pgx.Tx, e *workflow.Engine, issue record.Issue, role claim.Role) error {
	scope, err := e.PromotedScope(ctx, tx, issue, role)
	if err != nil {
		return err
	}
	started, err := e.StartStep(ctx, tx, issue, scope.Task(), role, record.PhaseRow{}, "", false, "", record.ObligationRef{}, 0, time.Time{}, false)
	if err == nil && !started {
		return fmt.Errorf("the %s step of %s cannot start", role, issue.Key)
	}
	return err
}
