package core

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type goingCarried struct {
	plan     goingplan.Plan
	landings []goingplan.Landing
	proposal agentwire.PlanProposal
	from     []int
}

func goingCarryOf(ctx context.Context, q store.Queryer, continues *string, words string, caller model.Actor) (*goingCarried, error) {
	if continues == nil {
		return nil, nil
	}
	earlier, err := goingrun.Read(ctx, q, *continues, caller)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, nil
	case err != nil || !goingrun.Ended(earlier.State) || earlier.Words != words:
		return nil, err
	}
	plan, err := goingplan.PlanOf(ctx, q, earlier.ID, model.CanonicalLogin(caller.ID))
	if err != nil || plan == nil {
		return nil, err
	}
	landings, err := goingplan.Landings(ctx, q, earlier.ID)
	if err != nil {
		return nil, err
	}
	proposal, from, err := goingplan.Carry(*plan, goingCreatedRecords(plan.Number, landings))
	var refused goingplan.Refusal
	switch {
	case errors.As(err, &refused):
		return nil, nil
	case err != nil:
		return nil, err
	case len(from) == 0:
		return nil, nil
	}
	return &goingCarried{plan: *plan, landings: landings, proposal: proposal, from: from}, nil
}

func (c *goingCarried) carries(proposal agentwire.PlanProposal) bool {
	if c == nil {
		return false
	}
	want, err := json.Marshal(c.proposal)
	if err != nil {
		return false
	}
	got, err := json.Marshal(proposal)
	return err == nil && goingplan.SameValue(want, got)
}
