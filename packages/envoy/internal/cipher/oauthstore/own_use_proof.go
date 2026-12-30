package oauthstore

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

func ownUseProof(ctx context.Context, tx pgx.Tx, numbers []int64, complete bool) (held []oauthwire.OwnSessionUse, notHeld []int64, err error) {
	list := useList[oauthwire.OwnSessionUse]{rows: []oauthwire.OwnSessionUse{}}
	notHeld = []int64{}
	rows, err := tx.Query(ctx, `select n.number,o.payload from (select distinct unnest($1::bigint[]) number) n
 left join oauth_dispatch_own_uses o on o.number=n.number order by n.number`, numbers)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var number int64
		var own *oauthwire.OwnSessionUse
		if err := rows.Scan(&number, &own); err != nil {
			return nil, nil, err
		}
		switch {
		case own != nil:
			if _, err := list.take(*own); err != nil {
				return nil, nil, err
			}
		case complete:
			notHeld = append(notHeld, number)
		}
	}
	return list.rows, notHeld, rows.Err()
}
