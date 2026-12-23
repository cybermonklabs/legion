package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"time"
)

// A single row arbitrates sends across replicas. The original send has a
// shorter deadline than send_until, including when its process stops.
const claimGitHubWriteSQL = `insert into github_write_intents(fingerprint, marker, send_until, expires_at)
	values ($1, $2::text::uuid, $4, $5)
	on conflict (fingerprint) do update set
	  marker = case when github_write_intents.expires_at <= $3 then excluded.marker else github_write_intents.marker end,
	  send_until = case when github_write_intents.expires_at <= $3 then excluded.send_until else github_write_intents.send_until end,
	  expires_at = case when github_write_intents.expires_at <= $3 then excluded.expires_at else github_write_intents.expires_at end,
	  uncertain = github_write_intents.expires_at > $3 and github_write_intents.uncertain
	returning replace(marker::text, '-', ''), uncertain or send_until <= $3`

// ClaimGitHubWrite reserves the only send for a fingerprint or returns its
// current marker. An existing send in progress cannot be settled by a retry.
func (s *Store) ClaimGitHubWrite(ctx context.Context, fingerprint [32]byte, now, sendUntil, expires time.Time) (marker string, send, recoverable bool, err error) {
	var entropy [16]byte
	rand.Read(entropy[:])
	candidate := hex.EncodeToString(entropy[:])
	err = s.Pool.QueryRow(ctx, claimGitHubWriteSQL, fingerprint[:], candidate, now, sendUntil, expires).Scan(&marker, &recoverable)
	return marker, err == nil && marker == candidate, recoverable, err
}

// FinishGitHubWrite removes known outcomes. A lost outcome permits a lookup,
// not another send. Checking the marker fences completion of an expired row.
func (s *Store) FinishGitHubWrite(ctx context.Context, fingerprint [32]byte, marker string, settled bool) error {
	query := `update github_write_intents set uncertain=true where fingerprint=$1 and marker=$2::text::uuid`
	if settled {
		query = `delete from github_write_intents where fingerprint=$1 and marker=$2::text::uuid`
	}
	_, err := s.Pool.Exec(ctx, query, fingerprint[:], marker)
	return err
}

func (s *Store) SweepGitHubWriteIntents(ctx context.Context, now time.Time) error {
	_, err := s.Pool.Exec(ctx, `delete from github_write_intents where expires_at <= $1`, now)
	return err
}
