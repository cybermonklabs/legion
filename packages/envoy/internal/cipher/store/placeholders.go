package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// PlaceholderCandidate is random candidate material prepared outside the final
// release transaction. A concurrent committed winner takes precedence over it.
type PlaceholderCandidate struct {
	Name, Slot, Text, Hash string
}

// ReadPlaceholders is one indexed read by the leading grant_id of the unique
// (grant_id, name, slot) constraint. A staging caller passes its own transaction.
func ReadPlaceholders(ctx context.Context, q DecisionReader, grantID string) (map[string]map[string]string, error) {
	rows, err := q.Query(ctx, `select name, slot, placeholder from airlock_placeholders where grant_id=$1`, grantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	held := map[string]map[string]string{}
	for rows.Next() {
		var name, slot, text string
		if err := rows.Scan(&name, &slot, &text); err != nil {
			return nil, err
		}
		if held[name] == nil {
			held[name] = map[string]string{}
		}
		held[name][slot] = text
	}
	return held, rows.Err()
}

// WritePlaceholders stages this attempt's candidates and preserves prior or
// concurrent winners. It does not commit. Credential-values passes its final tx;
// the independent access-placeholder caller keeps its existing pool boundary.
func WritePlaceholders(ctx context.Context, q interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, grantID string, expires *time.Time, candidates []PlaceholderCandidate) error {
	if len(candidates) == 0 {
		return nil
	}
	n := len(candidates)
	names, slots, texts, hashes := make([]string, n), make([]string, n), make([]string, n), make([]string, n)
	for i, candidate := range candidates {
		names[i], slots[i], texts[i], hashes[i] = candidate.Name, candidate.Slot, candidate.Text, candidate.Hash
	}
	_, err := q.Exec(ctx, `insert into airlock_placeholders (placeholder_sha256, placeholder, grant_id, name, slot, expires_at)
		select hash, placeholder, $1, name, slot, $6 from unnest($2::text[], $3::text[], $4::text[], $5::text[]) as minted(name, slot, placeholder, hash)
		on conflict (grant_id, name, slot) do nothing`, grantID, names, slots, texts, hashes, expires)
	return err
}

// MarkProxyDelivery belongs to the same final transaction as the response's
// placeholders and grant.used row, never an earlier pool write.
func MarkProxyDelivery(ctx context.Context, tx pgx.Tx, grantID string, names []string) error {
	_, err := tx.Exec(ctx, `update request_secrets set delivery='proxy'
		where request_id=(select request_id from grants where id=$1) and name=any($2)`, grantID, names)
	return err
}

// ReleaseLive is the separate fresh owner/liveness read after the grant lock and
// any staging wait. It takes no enrollment lock; hand-over keeps its existing path.
func ReleaseLive(ctx context.Context, tx pgx.Tx, grantID, enrollmentID string) (bool, error) {
	var live bool
	err := tx.QueryRow(ctx, `select g.enrollment_id=e.id and g.revoked_at is null
		and (g.expires_at is null or g.expires_at > clock_timestamp())
		and e.revoked_at is null and enrollment_lease_live(e.lease_expires_at)
		from grants g, enrollments e where g.id=$1 and e.id=$2`, grantID, enrollmentID).Scan(&live)
	return live, err
}
