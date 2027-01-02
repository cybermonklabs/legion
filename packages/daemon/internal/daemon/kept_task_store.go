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
	d, err := s.givenBackByALaunch(ctx, token, d)
	if err != nil {
		return err
	}
	return s.put(ctx, token, d,
		func() error { return s.Store.PutDelivery(ctx, token, d) },
		func(ctx context.Context, tx pgx.Tx) error { return s.st.PutDeliveryTx(ctx, tx, token, d) })
}

func (s keptTaskStore) PutClaimAndDelivery(ctx context.Context, c supervise.Claim, d supervise.Delivery) (over bool, err error) {
	if d, err = s.givenBackByALaunch(ctx, c.Token, d); err != nil {
		return false, err
	}
	if !d.ConfirmedAt.IsZero() && claim.IsTreeArchitect(c.Role, c.Issue, c.Tree) {
		named, err := namedApproval(c.Token, d)
		if err != nil {
			return false, err
		}
		if err := s.st.TransactTask(ctx, c.Token, nil, func(ctx context.Context, tx pgx.Tx) error {
			return s.engine.OweUnnamedApproval(ctx, tx, c.Token, d.ID, c.Tree, named)
		}); err != nil {
			return false, err
		}
	}
	err = s.put(ctx, c.Token, d,
		func() (err error) {
			over, err = s.Store.PutClaimAndDelivery(ctx, c, d)
			return err
		},
		func(ctx context.Context, tx pgx.Tx) (err error) {
			over, err = s.st.PutClaimAndDeliveryTx(ctx, tx, c, d)
			return err
		})
	return over, err
}

func (s keptTaskStore) givenBackByALaunch(ctx context.Context, token claim.Token, d supervise.Delivery) (supervise.Delivery, error) {
	if d.TaskLaunch == nil || d.Generation != 0 || len(d.Kept) == 0 {
		return d, nil
	}
	err := s.st.TransactTask(ctx, token, d.Kept, func(ctx context.Context, tx pgx.Tx) error {
		tree, released, err := s.st.ReleaseDelivery(ctx, tx, token, d.ID, d.ConfirmedAt.IsZero())
		if err != nil || !released {
			return err
		}
		return s.engine.CatchUpOnWhatTheTreeIsOwed(ctx, tx, tree)
	})
	d.Kept = nil
	return d, err
}

func (s keptTaskStore) put(ctx context.Context, token claim.Token, d supervise.Delivery, write func() error,
	writeTx func(context.Context, pgx.Tx) error) error {
	approval, err := namedApproval(token, d)
	if err != nil {
		return err
	}
	if approval.Approved == 0 || !d.ConfirmedAt.IsZero() {
		return write()
	}
	return s.st.TransactTask(ctx, token, d.Kept, func(ctx context.Context, tx pgx.Tx) error {
		tree, retaken, err := s.st.TreeOfRetaken(ctx, tx, token, d.ID)
		if err != nil {
			return err
		}
		if retaken {
			if err := s.engine.OweRetakenApproval(ctx, tx, tree, d.Generation, approval); err != nil {
				return err
			}
		}
		return writeTx(ctx, tx)
	})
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

func namedApproval(token claim.Token, d supervise.Delivery) (record.KeptApproval, error) {
	if len(d.Kept) == 0 {
		return record.KeptApproval{}, nil
	}
	var named record.KeptDecisions
	if err := json.Unmarshal(d.Kept, &named); err != nil {
		return record.KeptApproval{}, fmt.Errorf("decode what the task %s for %s names: %w", d.ID, token, err)
	}
	return named.KeptApproval, nil
}
