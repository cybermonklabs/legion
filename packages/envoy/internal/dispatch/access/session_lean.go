package access

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// SessionFactsStatement reads, for the viewer bound at $1, the facts of the session rule that do
// not depend on the session, as one jsonb object: whether the fill finished (filled), the
// listener's record whatever its age (listener_all, which session_clause_visible reads) and while
// its roster stands (listener, which session_content_visible reads), the private projects the
// viewer does not see (private_unseen), the people who see one of them (insiders), and whether the
// viewer's own person sees a project the viewer does not (viewer_sees_unseen). A statement that
// binds it beside the viewer judges each session by SessionClauseLean and SessionContentClauseLean,
// which read no rule function: the planner reads each function's stored body at every call site.
var SessionFactsStatement = fmt.Sprintf(`select jsonb_build_object(
	'filled', exists (select 1 from public.session_projects_filled offset 0),
	'listener_all', (select listener.projects from public.route_roster_session_projects listener where listener.id = true),
	'listener', (select listener.projects from public.route_roster_session_projects listener
		join public.route_roster roster on roster.id = listener.id where listener.id = true and roster.expires_at > now()),
	'private_unseen', coalesce((select jsonb_agg(hidden.key) from public.projects hidden
		where hidden.visibility = 'private' and not (($1::jsonb->'sees') ? hidden.key)), '[]'::jsonb),
	'insiders', coalesce((select jsonb_agg(distinct insider.login) from (
		select hidden.owner as login from public.projects hidden
		where hidden.visibility = 'private' and not (($1::jsonb->'sees') ? hidden.key)
		union all
		select listed.principal from public.project_access listed
		join public.projects hidden on hidden.key = listed.project_key and hidden.visibility = 'private' and not (($1::jsonb->'sees') ? hidden.key)
		where listed.principal_kind = 'person'
		union all
		select member.person from public.project_access listed
		join public.projects hidden on hidden.key = listed.project_key and hidden.visibility = 'private' and not (($1::jsonb->'sees') ? hidden.key)
		join public.access_group_members member on member.group_name = listed.principal
		join public.people full_member on full_member.email = member.person and full_member.member_kind = 'full'
		where listed.principal_kind = 'group') insider where insider.login is not null), '[]'::jsonb),
	'viewer_sees_unseen', exists (
		select 1 from public.projects seen
		left join public.people viewer_person on viewer_person.email = %[1]s
		where not (($1::jsonb->'sees') ? seen.key) and %[2]s
		offset 0))`, ViewerPerson("$1"), store.PersonSeesProjectSQLIn("public.", ViewerPerson("$1"), "viewer_person.member_kind", "seen"))

// SessionClauseLean is SessionClause with session_clause_visible's rule written out over the facts
// SessionFactsStatement read, bound at factsParam.
func SessionClauseLean(sessionExpr, viewerParam, factsParam string) string {
	private := ViewerFlag(viewerParam, "private")
	filled := fmt.Sprintf(`(case when %[1]s then (%[2]s::jsonb->>'filled')::boolean else true end)`, private, factsParam)
	acted := fmt.Sprintf(`exists (select 1 from public.session_projects acted where acted.session_id = (%[1]s) offset 0)`, sessionExpr)
	return clause("SessionClause", fmt.Sprintf(`(%[3]s or (%[1]s) = %[2]s::jsonb->>'session'
		or (%[4]s and not %[5]s)
		or coalesce(case
			when %[4]s then case
				when not %[5]s then true
				when not %[6]s then false
				when exists (select 1 from public.session_projects unseen
					where unseen.session_id = (%[1]s) and not ((%[2]s::jsonb->'sees') ? unseen.project_key) offset 0) then false
				when %[7]s then true
				else coalesce(((%[8]s::jsonb->'listener_all')->(%[1]s)) <@ (%[2]s::jsonb->'sees'), false)
			end
			when %[5]s and not %[6]s then false
			when exists (select 1 from public.session_projects acted
				where acted.session_id = (%[1]s) and (%[2]s::jsonb->'sees') ? acted.project_key offset 0) then
				not %[5]s or not exists (select 1 from public.session_projects unseen
					where unseen.session_id = (%[1]s) and (%[8]s::jsonb->'private_unseen') ? unseen.project_key offset 0)
			when %[5]s and not %[7]s then
				coalesce(((%[8]s::jsonb->'listener_all')->(%[1]s)) <> '[]'::jsonb
					and ((%[8]s::jsonb->'listener_all')->(%[1]s)) <@ (%[2]s::jsonb->'sees'), false)
			else false
		end, false))`,
		sessionExpr, viewerParam, ViewerFlag(viewerParam, "all"), ViewerFlag(viewerParam, "open"), private, filled, acted, factsParam))
}

// SessionContentClauseLean is SessionContentClause with session_content_visible's rule written out
// over the facts SessionFactsStatement read, bound at factsParam.
func SessionContentClauseLean(sessionExpr, viewerParam, factsParam string) string {
	open := ViewerFlag(viewerParam, "open")
	listed := fmt.Sprintf(`((%[2]s::jsonb->'listener')->(%[1]s))`, sessionExpr, factsParam)
	ownOnly := fmt.Sprintf(`(exists (select 1 from public.session_owners tied where tied.session_id = (%[1]s) and tied.login = %[2]s offset 0)
			and not exists (select 1 from public.session_owners tied where tied.session_id = (%[1]s) and tied.login is distinct from %[2]s offset 0))`,
		sessionExpr, ViewerPerson(viewerParam))
	return clause("SessionContentClause", fmt.Sprintf(`(%[3]s or (%[1]s) = %[2]s::jsonb->>'session'
		or (%[4]s and not %[5]s)
		or coalesce(not exists (select 1 from public.session_projects unseen
				where unseen.session_id = (%[1]s) and not ((%[2]s::jsonb->'sees') ? unseen.project_key) offset 0)
			and not exists (select 1 from public.session_reached_projects reached
				where reached.session_id = (%[1]s) and not ((%[2]s::jsonb->'sees') ? reached.project_key) offset 0)
			and case when coalesce((%[6]s::jsonb->'listener') ? (%[1]s), false) then
				%[7]s <@ (%[2]s::jsonb->'sees')
				and ((%[4]s and (%[6]s::jsonb->>'filled')::boolean
						and (jsonb_array_length(%[7]s) > 0 or exists (select 1 from public.session_projects acted where acted.session_id = (%[1]s) offset 0)))
					or (not %[4]s and %[8]s))
			else
				(%[4]s and (%[6]s::jsonb->>'filled')::boolean
					and exists (select 1 from public.session_owners tied where tied.session_id = (%[1]s) offset 0)
					and not exists (select 1 from public.session_owners tied
						where tied.session_id = (%[1]s) and (%[6]s::jsonb->'insiders') ? tied.login offset 0))
				or (not %[4]s and %[8]s and not (%[6]s::jsonb->>'viewer_sees_unseen')::boolean)
			end, false))`,
		sessionExpr, viewerParam, ViewerFlag(viewerParam, "all"), open, ViewerFlag(viewerParam, "private"), factsParam, listed, ownOnly))
}
