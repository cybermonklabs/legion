package access

import (
	"context"
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// SessionUseRequired reports whether a request has to wait until the use of its session is recorded, where the credential
// lists projects, or listed some that it lost. That is so once a person is a limited member, or of a kind that this build does not know. It is so too
// while the session's record lacks a listed project that is not known to be public, or while the credential is held to
// that project alone and the record places the session in none: the record alone places an agent in a project, so without
// it the agent shows to a reader who may not see that project. The answer is not cached.
func SessionUseRequired(ctx context.Context, q store.Queryer, use store.SessionUse) (bool, error) {
	var required bool
	err := store.AsOwnerIn(ctx, q, store.OwnerReadsAccess, func(q store.Queryer) error {
		return q.QueryRow(ctx, `
			select exists (select from public.people where member_kind is distinct from 'full')
				or exists (select from unnest($2::text[]) named(key)
					where not exists (select from public.projects p where p.key = named.key and p.visibility = 'public')
						and not exists (select from public.agent_sessions s where s.id = $1 and s.target_project_keys @> array[named.key]
							and ($3 <> named.key or s.project_key is not null)))
		`, use.Session, slices.Concat(use.Projects, use.Lost), use.Project).Scan(&required)
	})
	return required, err
}
