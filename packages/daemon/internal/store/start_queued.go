package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
)

func ownTokenSQL(project, issue, role string) string {
	return `'legion-' || ` + project + ` || '-' || lower(` + issue + `) || '-' || ` + role
}

func startNamesClaim(token string) string {
	return `(outbox.payload->>'claim' = ` + token + ` or (coalesce(outbox.payload->>'claim', '') = '' and ` + token + ` = ` + string(startOwnTokenSQL) + `))`
}

var startOwnTokenSQL = builtSQL(ownTokenSQL("lower(split_part(outbox.issue, '-', 1))", "outbox.issue", "coalesce(outbox.payload->>'role', '')"))

func SignOffStartQueued(ctx context.Context, tx pgx.Tx, issue string, token claim.Token, generation uint64) (bool, error) {
	var queued bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from outbox where issue = $1
		and kind = 'supervise' and payload->>'op' = 'start'
		and payload @> jsonb_build_object('role', 'merger', 'afterSignOff', true, 'generation', $3::bigint)
		and `+startNamesClaim("$2")+`)`, issue, string(token), int64(generation)).Scan(&queued); err != nil {
		return false, fmt.Errorf("read whether a marked merger start of %s's claim %s is queued: %w", issue, token, err)
	}
	return queued, nil
}
