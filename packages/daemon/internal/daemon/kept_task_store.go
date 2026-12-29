package daemon

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// keptTaskStore writes what the workflow owes a root's architect in the transaction that takes one of
// its tasks back or retires it. Both need the design gates, which the claim store does not read.
type keptTaskStore struct {
	supervise.Store
	st     *store.Store
	engine *workflow.Engine
}

func owingWhatATaskLeaves(claims supervise.Store, st *store.Store, engine *workflow.Engine) supervise.Store {
	if engine == nil {
		return claims
	}
	return keptTaskStore{Store: claims, st: st, engine: engine}
}

func (s keptTaskStore) PutDelivery(ctx context.Context, token claim.Token, d supervise.Delivery) error {
	approval, err := unconfirmedApproval(token, d)
	if err != nil {
		return err
	}
	if approval.Approved == 0 {
		return s.Store.PutDelivery(ctx, token, d)
	}
	return s.st.TransactTask(ctx, token, d.Kept, func(ctx context.Context, tx pgx.Tx) error {
		if err := s.oweRetaken(ctx, tx, token, d, approval); err != nil {
			return err
		}
		return s.st.PutDeliveryTx(ctx, tx, token, d)
	})
}

func (s keptTaskStore) PutClaimAndDelivery(ctx context.Context, c supervise.Claim, d supervise.Delivery) (bool, error) {
	approval, err := unconfirmedApproval(c.Token, d)
	if err != nil {
		return false, err
	}
	if approval.Approved == 0 {
		return s.Store.PutClaimAndDelivery(ctx, c, d)
	}
	var over bool
	if err := s.st.TransactTask(ctx, c.Token, d.Kept, func(ctx context.Context, tx pgx.Tx) error {
		if err := s.oweRetaken(ctx, tx, c.Token, d, approval); err != nil {
			return err
		}
		over, err = s.st.PutClaimAndDeliveryTx(ctx, tx, c, d)
		return err
	}); err != nil {
		return false, err
	}
	return over, nil
}

func (s keptTaskStore) RetireDelivery(ctx context.Context, c supervise.Claim, deliveryID string) (bool, error) {
	if !claim.IsTreeArchitect(c.Role, c.Issue, c.Tree) {
		return s.Store.RetireDelivery(ctx, c, deliveryID)
	}
	var over bool
	if err := s.st.TransactTask(ctx, c.Token, nil, func(ctx context.Context, tx pgx.Tx) error {
		var released bool
		var err error
		if over, released, err = s.st.RetireDeliveryTx(ctx, tx, c, deliveryID); err != nil || !released {
			return err
		}
		return s.engine.CatchUpOnWhatTheTreeIsOwed(ctx, tx, c.Tree)
	}); err != nil {
		return false, err
	}
	return over, nil
}

func (s keptTaskStore) oweRetaken(ctx context.Context, tx pgx.Tx, token claim.Token, d supervise.Delivery, approval record.KeptApproval) error {
	tree, retaken, err := s.st.TreeOfRetaken(ctx, tx, token, d.ID)
	if err != nil || !retaken {
		return err
	}
	return s.engine.OweRetakenApproval(ctx, tx, tree, d.Generation, approval)
}

func unconfirmedApproval(token claim.Token, d supervise.Delivery) (record.KeptApproval, error) {
	if !d.ConfirmedAt.IsZero() || len(d.Kept) == 0 {
		return record.KeptApproval{}, nil
	}
	var named record.KeptDecisions
	if err := json.Unmarshal(d.Kept, &named); err != nil {
		return record.KeptApproval{}, fmt.Errorf("decode what the task %s for %s names: %w", d.ID, token, err)
	}
	return named.KeptApproval, nil
}
