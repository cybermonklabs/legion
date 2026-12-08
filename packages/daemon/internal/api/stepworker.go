package api

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

// workerToken is the claim of the agent that works role's step of issue now, read from the issue's
// phases rows in a standalone read-only transaction (store.ReadOnly around record.ReadWorkerClaim,
// the read the outbox makes for the claim a row acts on, its workerToken), as a completion reads
// its position (handoffPosition): the claim the role's row names while that row runs a step of the
// plan, and the role's own token otherwise. The operator's spawn and the controller's agent door
// name a claim by its issue and role, and so reach the claim that works that role's step rather
// than a claim of the role's name that runs none. A daemon built with no record cannot say which
// claim that is, so it refuses, as every route that reads the record does. On any error the token
// is "".
func (s *server) workerToken(ctx context.Context, issue string, role claim.Role) (claim.Token, error) {
	if s.pool == nil || s.records == nil {
		return "", errors.New("record dependencies are unavailable")
	}
	return store.ReadOnly(ctx, s.pool, "read the claim that works the "+string(role)+"'s step of "+issue,
		func(ctx context.Context, tx pgx.Tx) (claim.Token, error) {
			return record.ReadWorkerClaim(ctx, s.records, tx, s.project, issue, role)
		})
}

// worksStep is the standing of a request on token, the claim the route read as the worker on
// role's step of issue (workerToken): it holds while the record names that claim there still, read
// again where the request's act on the claim is decided (supervise.Standing).
func (s *server) worksStep(issue string, role claim.Role, token claim.Token) func(context.Context) (bool, error) {
	return func(ctx context.Context) (bool, error) {
		now, err := s.workerToken(ctx, issue, role)
		return now == token, err
	}
}
