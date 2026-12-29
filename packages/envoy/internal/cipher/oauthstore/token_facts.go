package oauthstore

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

const tokenFactsQuery = `select asked.position, marked.old, marked.principals, used.held,
		used.person, used.service, used.held_for, used.project_scope, used.projects, used.first_token_at
	from unnest($1::text[]) with ordinality asked (session, position)
	cross join lateral (
		select count(*) > 0 as old, coalesce(array_agg(mark.principal order by mark.principal) filter (where mark.principal is not null), '{}') as principals
		from sessions_before_token_facts mark where mark.session = asked.session
	) marked
	left join lateral (
		select true as held, token.person, token.service, token.held_for, token.project_scope, token.projects,
			case when min(coalesce(token.issued, '-infinity')) >= '0001-01-01Z'
				and min(coalesce(token.issued, '-infinity')) < '10000-01-01Z'
				then min(coalesce(token.issued, '-infinity')) end as first_token_at
		from (
			select person, service, held_for, project_scope, projects, first_token_at
			from oauth_token_facts where session = asked.session
			union all
			select live.extra ->> 'person', live.extra ->> 'service', live.extra ->> 'held_for', live.extra ->> 'project_scope',
				case when live.extra ->> 'projects' is not null then
					array(select distinct project collate "C" from unnest(string_to_array(live.extra ->> 'projects', ' ')) project where project <> '' order by 1)
				end,
				case when pg_input_is_valid(live.requested, 'timestamptz') then live.requested::timestamptz end
			from (
				select request #> '{session,extra}' as extra, request ->> 'requestedAt' as requested
				from oauth_access_tokens where request #>> '{session,extra,session}' = asked.session
				union all
				select request #> '{session,extra}', request ->> 'requestedAt'
				from oauth_narrowed_access_tokens where request #>> '{session,extra,session}' = asked.session
			) live
		) token (person, service, held_for, project_scope, projects, issued)
		group by token.person, token.service, token.held_for, token.project_scope, token.projects
	) used on true
	order by asked.position, used.first_token_at nulls first, used.person, used.service, used.held_for, used.project_scope, used.projects`

// TokenFacts reads what the tokens of each of sessions were issued for, one item for each name in
// the order given. No name may hold a NUL, which PostgreSQL refuses in text.
//
// It is one statement, so it reads the live rows and the kept facts in one snapshot. The
// transaction that deletes a token's row keeps its facts (keep_oauth_token_facts), so every
// snapshot holds the row, the facts or both: a deletion that commits while the statement runs is
// either wholly in its snapshot or not at all. Two statements would each take a snapshot of their
// own, and one that read the facts first would miss a token deleted between them. For the same
// reason the statement calls no volatile function that reads these tables.
//
// The snapshot is taken when the statement starts, after the call. Nothing is kept and no call
// shares another's read, so a token whose row was committed before the call is in the answer.
func (s *Store) TokenFacts(ctx context.Context, sessions []string) ([]oauthwire.SessionTokenFacts, error) {
	facts := make([]oauthwire.SessionTokenFacts, len(sessions))
	rows, err := s.db(ctx).Query(ctx, tokenFactsQuery, sessions)
	if err != nil {
		return nil, fmt.Errorf("read token facts: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			position   int64
			old        bool
			principals []string
			held       *bool
			use        oauthwire.TokenUse
		)
		if err := rows.Scan(&position, &old, &principals, &held,
			&use.Person, &use.Service, &use.HeldFor, &use.ProjectScope, &use.Projects, &use.FirstTokenAt); err != nil {
			return nil, fmt.Errorf("read token facts: %w", err)
		}
		of := &facts[position-1]
		if of.Uses == nil {
			of.Session, of.Principals, of.Uses = sessions[position-1], principals, []oauthwire.TokenUse{}
			switch {
			case old:
				of.History = oauthwire.TokenHistoryBeforeRecords
			case held != nil:
				of.History = oauthwire.TokenHistoryRecorded
			default:
				of.History = oauthwire.TokenHistoryUnknown
			}
		}
		if held != nil {
			if use.FirstTokenAt != nil {
				*use.FirstTokenAt = use.FirstTokenAt.UTC()
			}
			of.Uses = append(of.Uses, use)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read token facts: %w", err)
	}
	return facts, nil
}
