package daemon

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func (w *workflowRuntime) prepareForceStart(ctx context.Context, fact intake.ForceStart) (intake.ForceStart, error) {
	read, cancel := context.WithTimeout(ctx, w.reads().attempt)
	defer cancel()
	return intake.PrepareForceStart(read, w.pool, w.records, w.dispatch, w.dispatchProject, fact)
}

// publishForceStart sends only the stored decision. Neither an expired request,
// a pause nor a later workflow generation can change what already committed.
func (r *outbox) publishForceStart(ctx context.Context, row record.OutboxRow, publish record.ForceStartPublish) error {
	if r.putForceStartState == nil {
		return errors.New("Force start publication requires the broker-authenticated daemon client")
	}
	if !claim.KeyOfProject(r.dispatchProject, row.Issue) {
		return fmt.Errorf("Force start publication belongs to another project")
	}
	decision, err := store.ReadOnly(ctx, r.pool, "read immutable Force start decision", func(ctx context.Context, tx pgx.Tx) (*record.ForceStartDecision, error) {
		return r.records.ForceStartDecision(ctx, tx, publish.RequestID)
	})
	if err != nil {
		return err
	}
	if decision == nil || decision.Request.Project != r.dispatchProject || decision.Result.Issue != row.Issue {
		return errors.New("Force start publication has no matching own-project decision")
	}
	return r.putForceStartState(ctx, decision.Result)
}
