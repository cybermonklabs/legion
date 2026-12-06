package store

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

// OutsideTokens gives the number of live tokens that list a project and whose identity is not one
// of the project's own, and the latest expiry among them.
type OutsideTokens struct {
	Live          int
	LastExpiresAt *time.Time
}

// LiveOutsideTokens counts the live access tokens that list project and whose identity is not one
// of the project's own, and answers the latest expiry among them (nil for none). A token is the
// project's own where the claim oauthwire.ClaimOwnProject that the exchange's decide and a minted
// grant's token write names that project: its daemon, an account of its private placement and its
// results workflow. Every other token counts, whatever kind of trade minted it: a machine login's,
// a Dispatch sign-in's, a person's sign-in on a machine, a named entry's, a job entry's (a
// public-scope one that lists the project among them), a full workflow token's and a Google VM
// entry's. A row minted before the claim existed carries none, so it counts until it expires or is
// revoked, and so does a token minted while Dispatch could not be asked, on the state this broker
// process read last. A row of oauth_access_tokens counts while it is active and unexpired, and one
// of oauth_narrowed_access_tokens while oauthstore.NarrowedLive holds, so a narrowed token whose
// credential or subject has ended does not count. Both tables hold the project key in the
// space-joined projects claim (oauthwire.JoinProjects).
//
// Every expiry is read at statement_timestamp(), the count statement's own start, and never at
// now(): the transaction begins before the lock wait, so now() is that earlier moment, and a token
// that expired during the wait would still count.
//
// The count takes the project's exclusive advisory lock before reading (oauthstore's
// LockDeveloperBoxCount, whose key string stays developer-box/<project>, so a broker of the release
// before and this one serialise against one count while a roll runs). It waits for every mint
// holding the shared lock to finish, then counts their committed tokens. A mint that takes its
// shared lock after the count checks its answers then: their age, and the project's fence.
func (s *Store) LiveOutsideTokens(ctx context.Context, project string) (OutsideTokens, error) {
	// Use a fresh snapshot for the count after the lock wait, regardless of the database default.
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return OutsideTokens{}, fmt.Errorf("begin the outside token count of %s: %w", project, err)
	}
	defer tx.Rollback(ctx)
	if err := oauthstore.LockDeveloperBoxCount(ctx, tx, project); err != nil {
		return OutsideTokens{}, fmt.Errorf("lock the outside token count of %s: %w", project, err)
	}

	var answer OutsideTokens
	err = tx.QueryRow(ctx, `select count(*), max(expires_at) from (
		select expires_at from oauth_access_tokens
		where active and expires_at > statement_timestamp()
			and $1 = any(string_to_array(request #>> '{session,extra,projects}', ' '))
			and coalesce(request #>> array['session', 'extra', $2::text], '') <> $1
		union all
		select n.expires_at from oauth_narrowed_access_tokens n
		where `+oauthstore.NarrowedLive("statement_timestamp()")+`
			and $1 = any(string_to_array(n.request #>> '{session,extra,projects}', ' '))
			and coalesce(n.request #>> array['session', 'extra', $2::text], '') <> $1
	) as live`, project, oauthwire.ClaimOwnProject).Scan(&answer.Live, &answer.LastExpiresAt)
	if err != nil {
		return OutsideTokens{}, fmt.Errorf("count the live outside tokens of %s: %w", project, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return OutsideTokens{}, fmt.Errorf("commit the outside token count of %s: %w", project, err)
	}
	return answer, nil
}
