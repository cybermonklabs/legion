//go:build !testhooks

package access

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func TieSession(ctx context.Context, pool *store.Pool, session, login string, proof SessionProof) (newest bool, err error) {
	err = pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		newest, err = TieSessionIn(ctx, tx, session, login, proof)
		return err
	})
	if err != nil {
		return false, fmt.Errorf("tie a session to its person: %w", err)
	}
	return newest, nil
}

func MemberKind(ctx context.Context, q store.Queryer, login string) (model.MemberKind, error) {
	var kind string
	err := q.QueryRow(ctx, memberKindQuery, model.CanonicalLogin(login)).Scan(&kind)
	if errors.Is(err, pgx.ErrNoRows) {
		return model.MemberNone, nil
	}
	if err != nil {
		return model.MemberNone, fmt.Errorf("read a person's member kind: %w", err)
	}
	return model.MemberKind(kind), nil
}
