package store

import (
	"context"
	"fmt"
	"time"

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
// list project, and answers the latest expiry among them (nil for none). It reads the claim the
// exchange writes by the trade, not the project-scope word, because a limited member's machine
// login is named like an operator entry's token and only the claim tells them apart. A row of
// oauth_access_tokens counts while it is active and unexpired, and one of
// oauth_narrowed_access_tokens while oauthstore.NarrowedLive holds, so a narrowed token whose
// credential or subject has ended does not count. Both tables hold the project key in the
// space-joined projects claim (oauthwire.JoinProjects).
func (s *Store) LiveDeveloperBoxTokens(ctx context.Context, project string) (DeveloperBoxTokens, error) {
	var answer DeveloperBoxTokens
	err := s.Pool.QueryRow(ctx, `select count(*), max(expires_at) from (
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
	return answer, nil
}
