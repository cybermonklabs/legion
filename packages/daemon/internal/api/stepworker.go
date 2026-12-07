package api

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// workerToken is the claim of the agent that works role's step of issue now, read in a standalone
// read-only transaction (store.ReadOnly): the claim of the open run of issue that role works
// (record.Store.OpenRunOfRole), where it is a claim of this daemon's project (record.Run.ClaimOf).
// The operator's spawn and the controller's agent door name a claim by its issue and role, and so
// reach the claim that works that role's step rather than a claim of the role's name that runs
// none. Where role works two open runs, of two tasks, the read is refused, naming both, since the
// request names neither. Where role works no open run, or the run names another project's claim (a
// run of that project's issue on the database the two share, whose claim this daemon does not
// run), no run is the request's: it reaches the role's own claim (claim.NewToken), which a spawn
// of a role that works no step now creates. A daemon built with no record cannot say which claim
// that is, so it refuses, as every route that reads the record does. On any error the token is "".
func (s *server) workerToken(ctx context.Context, issue string, role claim.Role) (claim.Token, error) {
	if s.pool == nil || s.records == nil {
		return "", errors.New("record dependencies are unavailable")
	}
	return store.ReadOnly(ctx, s.pool, "read the claim that works the "+string(role)+"'s step of "+issue,
		func(ctx context.Context, tx pgx.Tx) (claim.Token, error) {
			run, ran, err := s.records.OpenRunOfRole(ctx, tx, issue, role)
			if err != nil {
				return "", err
			}
			if ran {
				if worker, ours := run.ClaimOf(s.project); ours {
					return worker, nil
				}
			}
			return claim.NewToken(s.project, issue, role)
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
