package store

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

// DeveloperBoxTokens gives the number of live developer-box tokens that list a project and the
// latest expiry among them.
type DeveloperBoxTokens struct {
	Live          int
	LastExpiresAt *time.Time
}

// LiveDeveloperBoxTokens counts the live access tokens that carry oauthwire.ClaimDeveloperBox and
// list project, and answers the latest expiry among them (nil for none). It reads the claim that
// the exchange's decide writes by the trade, never the project-scope word: a scope word is shared
// by tokens of different trades (person also by a service entry's token, which names no project),
// and only the claim says the trade was a developer box's. A row of
// oauth_access_tokens counts while it is active and unexpired, and one of
// oauth_narrowed_access_tokens while oauthstore.NarrowedLive holds, so a narrowed token whose
// credential or subject has ended does not count. Both tables hold the project key in the
// space-joined projects claim (oauthwire.JoinProjects).
//
// The count takes the project's exclusive advisory lock before reading. It waits for stores
// holding the shared lock to finish, then counts their committed tokens. A store that takes its
// shared lock after the count checks the age of its project answers only then.
func (s *Store) LiveDeveloperBoxTokens(ctx context.Context, project string) (DeveloperBoxTokens, error) {
	// Use a fresh snapshot for the count after the lock wait, regardless of the database default.
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return DeveloperBoxTokens{}, fmt.Errorf("begin the developer-box token count of %s: %w", project, err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(`+oauthstore.DeveloperBoxLockKey("$1")+`)`, project); err != nil {
		return DeveloperBoxTokens{}, fmt.Errorf("lock the developer-box token count of %s: %w", project, err)
	}

	var answer DeveloperBoxTokens
	err = tx.QueryRow(ctx, `select count(*), max(expires_at) from (
		select expires_at from oauth_access_tokens
		where active and expires_at > now()
			and request #>> array['session', 'extra', $2::text] = $3
			and $1 = any(string_to_array(request #>> '{session,extra,projects}', ' '))
		union all
		select n.expires_at from oauth_narrowed_access_tokens n
		where `+oauthstore.NarrowedLive+`
			and n.request #>> array['session', 'extra', $2::text] = $3
			and $1 = any(string_to_array(n.request #>> '{session,extra,projects}', ' '))
	) as live`, project, oauthwire.ClaimDeveloperBox, "true").Scan(&answer.Live, &answer.LastExpiresAt)
	if err != nil {
		return DeveloperBoxTokens{}, fmt.Errorf("count the live developer-box tokens of %s: %w", project, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return DeveloperBoxTokens{}, fmt.Errorf("commit the developer-box token count of %s: %w", project, err)
	}
	return answer, nil
}
