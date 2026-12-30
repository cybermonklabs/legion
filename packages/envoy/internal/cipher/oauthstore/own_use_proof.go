package oauthstore

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

func ownUseProof(ctx context.Context, tx pgx.Tx, numbers []int64, complete bool) (held []oauthwire.OwnSessionUse, notHeld []int64, err error) {
	held, notHeld = []oauthwire.OwnSessionUse{}, []int64{}
	rows, err := tx.Query(ctx, `select number,payload from (
 select n.number,o.payload,count(o.payload) over places place,sum(octet_length(o.payload::text)) over places bytes
 from (select distinct unnest($1::bigint[]) number) n left join oauth_dispatch_own_uses o on o.number=n.number
 window places as (order by n.number)) asked
 where payload is null or place=1 or bytes<=$2 order by number`, numbers, oauthwire.MaxUseBytes)
	if err != nil {
		return held, notHeld, err
	}
	defer rows.Close()
	for rows.Next() {
		var number int64
		var own *oauthwire.OwnSessionUse
		if err := rows.Scan(&number, &own); err != nil {
			return held, notHeld, err
		}
		switch {
		case own != nil:
			held = append(held, *own)
		case complete:
			notHeld = append(notHeld, number)
		}
	}
	if err := rows.Err(); err != nil {
		return held, notHeld, err
	}
	held, err = oauthwire.WithinUseBytes(held)
	return held, notHeld, err
}
