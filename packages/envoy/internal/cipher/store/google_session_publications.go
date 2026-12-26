package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// GoogleSessionPublication is what a destination's row says about publishing to it.
type GoogleSessionPublication struct {
	// Verified is the newest version number this broker read back by number and found holding
	// exactly the keys it meant to publish, 0 before any.
	Verified int64
	// Intent is the SHA-256 of a document an add carried whose answer never arrived, nil for
	// none. While it is set no replica may add: that add may still land.
	Intent []byte
	// Claim identifies the one claim that intent belongs to, and is what clears it. The digest
	// cannot: two replicas publishing the same keys produce the same digest, so a reply arriving
	// late from a replaced writer would otherwise clear its replacement's outstanding intent.
	Claim string
	// IntentVerified is the verified value the claim was taken against, so a claim settles only
	// against the state it was made from.
	IntentVerified int64
	By             string
	At             time.Time
}

func (p GoogleSessionPublication) Outstanding() bool { return len(p.Intent) > 0 }

func googleSessionPublicationLock(secret string) string {
	return "google-session-publication:" + secret
}

// GoogleSessionPublication reads a destination's row. A destination with no row has published
// nothing through this database, which is not evidence that its secret holds no version: a caller
// reconciles the versions that exist before it adds one.
func (s *Store) GoogleSessionPublication(ctx context.Context, secret string) (GoogleSessionPublication, error) {
	var held GoogleSessionPublication
	err := s.Pool.QueryRow(ctx, `select verified, intent_digest, intent_claim, coalesce(intent_verified, 0),
			intent_by, coalesce(intent_at, 'epoch'::timestamptz)
		from google_session_publications where secret = $1`, secret).
		Scan(&held.Verified, &held.Intent, &held.Claim, &held.IntentVerified, &held.By, &held.At)
	if errors.Is(err, pgx.ErrNoRows) {
		return GoogleSessionPublication{}, nil
	}
	return held, err
}

// ClaimGoogleSessionPublication records, before any add is sent, that this replica is about to add
// a document of this digest under this claim, and answers whether the claim is this replica's to
// send. It refuses while another add is outstanding, and refuses where verified has moved since
// the caller read it, so two replicas that both decided to publish cannot both send.
//
// recheck runs once this call holds the destination's lock and before it writes anything. A caller
// may have waited for that lock while its deployment or its signer moved, and an error of recheck
// leaves the row as it was. The transaction holds a connection for as long as recheck runs, so
// recheck must end with ctx.
//
// The claim is committed before the add leaves, because the advisory lock ends at this COMMIT and
// cannot be held across the call. The committed row, not the lock, is what keeps the other
// replicas from sending.
func (s *Store) ClaimGoogleSessionPublication(ctx context.Context, secret, by, claim string, digest []byte, verified int64, now time.Time, recheck func(context.Context) error) (bool, error) {
	if len(digest) != 32 || by == "" || claim == "" {
		return false, errors.New("a publication claim needs a 32-byte digest, a replica name and a claim id")
	}
	claimed := false
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended($1, 0))`, googleSessionPublicationLock(secret)); err != nil {
			return err
		}
		if err := recheck(ctx); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `insert into google_session_publications
				(secret, verified, intent_digest, intent_claim, intent_verified, intent_by, intent_at, updated_at)
			values ($1, $5, $3, $4, $5, $2, $6, $6)
			on conflict (secret) do update set intent_digest = excluded.intent_digest,
				intent_claim = excluded.intent_claim, intent_verified = excluded.intent_verified,
				intent_by = excluded.intent_by, intent_at = excluded.intent_at, updated_at = excluded.updated_at
			where google_session_publications.intent_digest is null and google_session_publications.verified = $5`,
			secret, by, digest, claim, verified, now)
		claimed = err == nil && tag.RowsAffected() == 1
		return err
	})
	return claimed, err
}

// ResolveGoogleSessionPublication records a version this broker read back by number and found
// holding exactly the keys it published, and clears the named claim. verified never moves
// backward: an older version read during a rotation settles nothing. A claim is cleared only
// where its id and the verified value it was taken against both still match, so a late answer
// from a replaced writer cannot clear a replacement's claim.
func (s *Store) ResolveGoogleSessionPublication(ctx context.Context, secret, claim string, against, verified int64, now time.Time) error {
	return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended($1, 0))`, googleSessionPublicationLock(secret)); err != nil {
			return err
		}
		settles := claim != ""
		_, err := tx.Exec(ctx, `insert into google_session_publications (secret, verified, verified_at, updated_at)
			values ($1, $2, $3, $3)
			on conflict (secret) do update set
				verified = greatest(google_session_publications.verified, excluded.verified),
				verified_at = excluded.verified_at,
				intent_digest = case when $6 and google_session_publications.intent_claim = $4
					and google_session_publications.intent_verified = $5 then null else google_session_publications.intent_digest end,
				intent_claim = case when $6 and google_session_publications.intent_claim = $4
					and google_session_publications.intent_verified = $5 then '' else google_session_publications.intent_claim end,
				intent_verified = case when $6 and google_session_publications.intent_claim = $4
					and google_session_publications.intent_verified = $5 then null else google_session_publications.intent_verified end,
				intent_by = case when $6 and google_session_publications.intent_claim = $4
					and google_session_publications.intent_verified = $5 then '' else google_session_publications.intent_by end,
				intent_at = case when $6 and google_session_publications.intent_claim = $4
					and google_session_publications.intent_verified = $5 then null else google_session_publications.intent_at end,
				updated_at = excluded.updated_at`,
			secret, verified, now, claim, against, settles)
		return err
	})
}

// RefuseGoogleSessionIntent clears a claim whose add the service refused outright, which is the
// one answer that proves no version was made. A timeout, a version that cannot be read and a
// version that is not there prove nothing and leave the claim standing.
func (s *Store) RefuseGoogleSessionIntent(ctx context.Context, secret, claim string, against int64, now time.Time) error {
	if claim == "" {
		return errors.New("clearing a refused add needs the claim it was sent under")
	}
	return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended($1, 0))`, googleSessionPublicationLock(secret)); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update google_session_publications
			set intent_digest = null, intent_claim = '', intent_verified = null, intent_by = '', intent_at = null, updated_at = $4
			where secret = $1 and intent_claim = $2 and intent_verified = $3`, secret, claim, against, now)
		return err
	})
}
