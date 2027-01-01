package store

import "context"

// ReserveOrdinaryGradeForward spends one of the writer's forwards and holds a slot, as
// ReserveOrdinaryGradeObservationBudget does for an observation's leg, with no observation. It lets
// the budget tests check the writer's forward ceiling and the lease rules without an admission.
func (s *Store) ReserveOrdinaryGradeForward(ctx context.Context, installationID int64) (OrdinaryGradeBudgetLease, error) {
	return s.reserveOrdinaryGradeBudget(ctx, installationID, nil, false)
}
