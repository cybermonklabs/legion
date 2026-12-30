package oauthstore

import (
	"context"
	"fmt"
)

// OldSessions counts the sessions the broker knew before it kept its tokens' facts
// (sessions_before_token_facts), and names none of them. Sessions is how many there are,
// SeveralPrincipals how many of them more than one principal held, and NoPrincipal how many no
// source named a principal for. ByKind counts them by the kind of their principal, and ByAccount
// those of a service account by that principal. A session of several principals counts once under
// each kind and each account it had, so the parts can add up to more than Sessions.
type OldSessions struct {
	Sessions, SeveralPrincipals, NoPrincipal int
	ByKind                                   map[PrincipalKind]int
	ByAccount                                map[string]int
}

// CountOldSessions reads OldSessions.
func (s *Store) CountOldSessions(ctx context.Context) (OldSessions, error) {
	counted := OldSessions{ByKind: map[PrincipalKind]int{}, ByAccount: map[string]int{}}
	rows, err := s.db(ctx).Query(ctx, `select coalesce(array_agg(distinct principal) filter (where principal is not null), '{}')
		from sessions_before_token_facts group by session`)
	if err != nil {
		return OldSessions{}, fmt.Errorf("count the old sessions: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var principals []string
		if err := rows.Scan(&principals); err != nil {
			return OldSessions{}, fmt.Errorf("count the old sessions: %w", err)
		}
		counted.Sessions++
		switch len(principals) {
		case 0:
			counted.NoPrincipal++
		case 1:
		default:
			counted.SeveralPrincipals++
		}
		kinds := map[PrincipalKind]bool{}
		for _, principal := range principals {
			kind, _ := KindOf(principal)
			kinds[kind] = true
			if kind == KindPod {
				counted.ByAccount[principal]++
			}
		}
		for kind := range kinds {
			counted.ByKind[kind]++
		}
	}
	if err := rows.Err(); err != nil {
		return OldSessions{}, fmt.Errorf("count the old sessions: %w", err)
	}
	return counted, nil
}
