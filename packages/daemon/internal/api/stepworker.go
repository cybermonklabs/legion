package api

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// workerToken is the claim of the agent that works role's steps of issue, read from the issue's
// record and its phases rows in a read-only transaction of its own, as a completion reads its
// position (handoffPosition): the claim the rows of the role's running steps name, each step's own
// row (record.RoleStepsClaim), where they name one, and the role's own token otherwise, an issue the
// record does not hold among them. The operator's spawn and the controller's agent door name a
// claim by its issue and role alone, and so reach the claim that works that role's steps rather
// than a claim of the role's name that runs none; neither names a task, and one claim serves each
// role, so neither reads one step of the role for it. A daemon built with no record cannot say
// which claim that is, so it refuses, as every route that reads the record does.
func (s *server) workerToken(ctx context.Context, key string, role claim.Role) (claim.Token, error) {
	if s.pool == nil || s.records == nil {
		return "", errors.New("record dependencies are unavailable")
	}
	var token claim.Token
	err := store.TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := s.records.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		if issue == nil {
			token, err = claim.NewToken(s.project, key, role)
			return err
		}
		rows, err := s.records.Phases(ctx, tx, key)
		if err != nil {
			return err
		}
		token, err = record.RoleStepsClaim(s.project, *issue, role, rows)
		return err
	})
	return token, err
}
