package store

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

// DeveloperBoxTokens gives the number of live developer-box tokens that list a project and the
// latest expiry among them. LastExpiresAt is the zero time when none is live.
type DeveloperBoxTokens struct {
	Live          int
	LastExpiresAt time.Time
}

// LiveDeveloperBoxTokens counts live access tokens that list project and whose project scope has
// base word person (oauthwire.BaseProjectScope). The ordinary access-token table holds person
// tokens from machine logins and sign-ins, including consented tokens from Dispatch sign-ins.
// The narrowed table holds read-person tokens from trades narrowed to reading. It uses
// oauthstore.NarrowedLive so a token whose credential or subject has ended does not count.
// Both tables hold the project's key in the space-joined projects claim (oauthwire.JoinProjects)
// beside the project_scope claim in the stored session.
func (s *Store) LiveDeveloperBoxTokens(ctx context.Context, project string) (DeveloperBoxTokens, error) {
	var answer DeveloperBoxTokens
	var last *time.Time
	err := s.Pool.QueryRow(ctx, `select count(*), max(expires_at) from (
		select expires_at from oauth_access_tokens
		where active and expires_at > now()
			and request #>> '{session,extra,project_scope}' in ($2, $3)
			and $1 = any(string_to_array(request #>> '{session,extra,projects}', ' '))
		union all
		select n.expires_at from oauth_narrowed_access_tokens n
		where `+oauthstore.NarrowedLive+`
			and n.request #>> '{session,extra,project_scope}' = $4
			and $1 = any(string_to_array(n.request #>> '{session,extra,projects}', ' '))
	) as live`, project, oauthwire.ProjectScopePerson, oauthwire.ProjectScopeConsented, oauthwire.ProjectScopeReadPerson).Scan(&answer.Live, &last)
	if err != nil {
		return DeveloperBoxTokens{}, fmt.Errorf("count the live developer-box tokens of %s: %w", project, err)
	}
	if last != nil {
		answer.LastExpiresAt = *last
	}
	return answer, nil
}
