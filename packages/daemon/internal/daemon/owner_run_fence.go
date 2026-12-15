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

// ownerStartHolds checks the stored owner attempt before a start acts.
func (r *outbox) ownerStartHolds(ctx context.Context, issue string, request record.SuperviseRequest) (bool, error) {
	if request.Role != claim.RoleSubOwner {
		return request.OwnerRunID == "", nil
	}
	id, err := record.ParseOwnerRunID(request.OwnerRunID)
	if err != nil || request.Claim == "" || id.Task().Issue() != issue || id.Task().Generation() != request.Generation || id.Task().String() != request.PlanTask {
		return false, nil
	}
	var holds bool
	err = store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		current, err := r.records.Issue(ctx, tx, issue)
		if err != nil || current == nil || current.Generation != request.Generation {
			return err
		}
		run, found, err := r.records.OwnerRunOfClaim(ctx, tx, issue, request.Generation, request.Claim)
		if err == nil && found {
			holds = run.ID == id && run.Claim == request.Claim && run.EndedAt == nil
		}
		return err
	})
	return holds, err
}

// ownerStopHolds lets a stop act only while no replacement attempt has taken the claim.
func (r *outbox) ownerStopHolds(ctx context.Context, issue string, request record.SuperviseRequest) (bool, error) {
	if request.Role != claim.RoleSubOwner {
		return request.OwnerRunID == "", nil
	}
	id, err := record.ParseOwnerRunID(request.OwnerRunID)
	if err != nil || request.Claim == "" || id.Task().Issue() != issue || id.Task().Generation() != request.Generation || id.Task().String() != request.PlanTask {
		return false, nil
	}
	var holds bool
	err = store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		current, err := r.records.Issue(ctx, tx, issue)
		if err != nil || current == nil || current.Generation != request.Generation {
			return err
		}
		latest, found, err := r.records.LatestOwnerRunOfTask(ctx, tx, id.Task())
		if err != nil || !found || latest.ID != id || latest.Claim != request.Claim || latest.EndedAt == nil {
			return err
		}
		_, active, err := r.records.OwnerRunOfClaim(ctx, tx, issue, request.Generation, request.Claim)
		if err == nil {
			holds = !active
		}
		return err
	})
	return holds, err
}

func (w *workflowRuntime) ownerStopCurrent(ctx context.Context, c supervise.Claim, runID string) (bool, error) {
	id, err := record.ParseOwnerRunID(runID)
	if err != nil {
		return false, nil
	}
	runner := outbox{pool: w.pool, records: w.records}
	return runner.ownerStopHolds(ctx, c.Issue, record.SuperviseRequest{
		Role: claim.RoleSubOwner, Claim: c.Token, Generation: id.Task().Generation(),
		PlanTask: id.Task().String(), OwnerRunID: runID,
	})
}

func (w *workflowRuntime) ownerRunRole(ctx context.Context, c supervise.Claim) (claim.Role, error) {
	var role claim.Role
	err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := w.records.Issue(ctx, tx, c.Issue)
		if err != nil {
			return err
		}
		if issue == nil {
			return fmt.Errorf("the issue of %s is not recorded", c.Token)
		}
		run, found, err := w.records.OwnerRunOfClaim(ctx, tx, c.Issue, issue.Generation, c.Token)
		if err != nil {
			return err
		}
		if !found || run.EndedAt != nil || c.Start.OwnerRunID != "" && c.Start.OwnerRunID != run.ID.String() {
			return fmt.Errorf("the owner run of %s is no longer open", c.Token)
		}
		role = run.Role
		return nil
	})
	return role, err
}
