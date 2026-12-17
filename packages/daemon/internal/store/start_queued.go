package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// ownTokenSQL is the role's own token (record.ClaimOrOwn, claim.NewToken), as an SQL expression
// over the row that holds the issue, the project token and the role: a reader that cannot name the
// token in Go (its role is a column) builds it the way the claims table holds it. project is
// already a project token.
func ownTokenSQL(project, issue, role string) string {
	return `'legion-' || ` + project + ` || '-' || lower(` + issue + `) || '-' || ` + role
}

// startNamesClaim is the one SQL condition, over an outbox start `outbox`, that the start is for the
// claim token names (an SQL expression): the claim its payload names (record.SuperviseRequest.Claim),
// or, for a start that names no claim, the own token of the start's own role
// (record.SuperviseRequest.ClaimOf), and only it, so a start that names none is read by its role's
// own claim alone — not a second claim of that role, two of which an issue can hold, nor a claim of
// another role. The own token is built from the start's own row the way the claims table holds it
// (its project is the issue's, ownTokenSQL), so no caller passes it.
func startNamesClaim(token string) string {
	return `(outbox.payload->>'claim' = ` + token + ` or (coalesce(outbox.payload->>'claim', '') = '' and ` + token + ` = ` + string(startOwnTokenSQL) + `))`
}

// startOwnTokenSQL is the own token of an outbox start's own role (ClaimOf), built once at init
// from the start's own row `outbox` the way the claims table holds it (ownTokenSQL over the
// start's issue, project and role columns): the claim a start that names none is read by.
var startOwnTokenSQL = builtSQL(ownTokenSQL("lower(split_part(outbox.issue, '-', 1))", "outbox.issue", "coalesce(outbox.payload->>'role', '')"))

// SignOffStartQueued is whether a marked merger start of issue's claim token at generation is
// queued, including a pause's start that carries its marked launch on. Unconditional outbox starts
// wait for it before they resume the claim or supersede its start: a marked phase start can finish
// without acting once its entry is left, so it must mark the claim before its first launch.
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
