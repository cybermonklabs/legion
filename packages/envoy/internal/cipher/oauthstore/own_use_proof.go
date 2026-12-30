package oauthstore

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

// OwnUseProof is an exact original-number snapshot, never an inference from a higher log head.
type OwnUseProof struct {
	Uses     []oauthwire.OwnSessionUse
	NotHeld  []int64
	Head     int64
	Complete bool
}

// OwnUseProof checks exact original identities under the facts lock. Each replayed wrapper
// retains its own row in the same transaction, so the indexed own table answers each lookup.
// Incomplete startup or restoration returns known rows but never negative proof.
func (s *Store) OwnUseProof(ctx context.Context, numbers []int64) (OwnUseProof, error) {
	var proof OwnUseProof
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, useLockSQL); err != nil {
			return err
		}
		var err error
		proof, err = s.ownUseProofIn(ctx, tx, numbers)
		return err
	})
	return proof, err
}

func (s *Store) ownUseProofIn(ctx context.Context, tx pgx.Tx, numbers []int64) (OwnUseProof, error) {
	proof := OwnUseProof{Uses: []oauthwire.OwnSessionUse{}, NotHeld: []int64{}}
	if len(numbers) > oauthwire.MaxNumberedUses {
		return proof, errors.New("oauthstore: own proof exceeds 500 identities")
	}
	for _, number := range numbers {
		if number <= 0 {
			return proof, errors.New("oauthstore: own proof needs positive identities")
		}
	}
	if err := tx.QueryRow(ctx, `select own_head,broker_complete and own_complete and not replay_pending from oauth_token_facts_delivery where singleton`).Scan(&proof.Head, &proof.Complete); err != nil {
		return proof, err
	}
	rows, err := tx.Query(ctx, `select n.number,o.payload
 from (select distinct unnest($1::bigint[]) number)n
 left join oauth_dispatch_own_uses o on o.number=n.number order by n.number`, numbers)
	if err != nil {
		return proof, err
	}
	defer rows.Close()
	for rows.Next() {
		var number int64
		var own *oauthwire.OwnSessionUse
		if err := rows.Scan(&number, &own); err != nil {
			return proof, err
		}
		if own == nil {
			if proof.Complete {
				proof.NotHeld = append(proof.NotHeld, number)
			}
			continue
		}
		if own.Number != number {
			return proof, errors.New("oauthstore: own proof payload has another original number")
		}
		proof.Uses = append(proof.Uses, *own)
	}
	return proof, rows.Err()
}
