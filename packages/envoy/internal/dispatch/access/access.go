package access

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/accessrule"
)

var ErrUnresolvedActor = errors.New("access: the actor carries no credential to resolve; resolve the request's caller (optionalActor)")

const Marker = "/* project access: "

func fragment(name, sql string) string { return Marker + name + " */ " + sql }

const visibleProjectsMarker = Marker + "VisibleProjectsSQL */ "

var VisibleProjectsSQL = visibleProjectsMarker + `
		select resolved.*
		from (values ($1::text, $2::boolean, $3::boolean, $4::text[]))
			as credential(person, broker, agent, listed)
		cross join lateral (` + visibleProjectsForCredential + `) as resolved`

var visibleProjectsForCredential = `
		with deployment as (
			select exists (select 1 from public.projects where visibility = 'private') as private
		), person as (
			select credential.person,
				case when credential.person is null then null
					else coalesce(
						(select member_kind from people where email = credential.person),
						case when credential.broker then 'full' end)
				end as member_kind
		), viewer as (
			select person.person, person.member_kind,
				coalesce(person.member_kind = 'restricted', false) as restricted,
				coalesce(cardinality(credential.listed), 0) > 0 as listed,
				deployment.private
			from deployment, person
		)
		select
			coalesce(jsonb_agg(p.key order by p.key collate "C") filter (where
				(viewer.person is null or ` + accessrule.PersonSeesProjectSQL("viewer.person", "viewer.member_kind", "p") + `)
				and ((viewer.person is not null and not credential.agent)
					or case when viewer.restricted and viewer.listed
						then p.key = any(credential.listed)
						else p.visibility = 'public' or coalesce(p.key = any(credential.listed), false)
					end)), '[]'::jsonb),
			viewer.restricted,
			viewer.private,
			viewer.listed and (not credential.broker or viewer.private or viewer.restricted)
		from viewer
		left join public.projects p on true
		group by viewer.person, viewer.member_kind, viewer.restricted, viewer.listed, viewer.private`

func ResolveArgumentSQL(parameter string) string {
	return `(select jsonb_build_object(
		'person', credential.person, 'session', credential.session,
		'open', not resolved.restricted, 'all', false, 'sees', resolved.sees, 'private', resolved.private,
		'lists', case when resolved.keep_list then to_jsonb(credential.listed) else '[]'::jsonb end)
		from jsonb_to_record(` + parameter + `::jsonb)
			as credential(person text, session text, broker boolean, agent boolean, listed text[])
		cross join lateral (` + visibleProjectsMarker + visibleProjectsForCredential + `)
			as resolved(sees, restricted, private, keep_list))`
}

type visibilityCredential struct {
	Person  *string  `json:"person"`
	Session *string  `json:"session"`
	Broker  bool     `json:"broker"`
	Agent   bool     `json:"agent"`
	Listed  []string `json:"listed"`
}

func CredentialArgument(actor model.Actor) ([]byte, error) {
	credential, err := visibilityCredentialOf(actor)
	if err != nil {
		return nil, err
	}
	return json.Marshal(credential)
}

func clause(name, sql string) string { return fragment(name, "coalesce("+sql+", false)") }

func ViewerFlag(viewerParam, flag string) string {
	return fmt.Sprintf(`coalesce((%s::jsonb->>'%s')::boolean, false)`, viewerParam, flag)
}

func ViewerPerson(viewerParam string) string { return viewerParam + "::jsonb->>'person'" }

type visibilityArgument struct {
	Person  *string  `json:"person"`
	Session *string  `json:"session"`
	Open    bool     `json:"open"`
	All     bool     `json:"all"`
	Sees    []string `json:"sees"`
	Private bool     `json:"private"`
	Lists   []string `json:"lists"`
}

func VisibilityArgument(viewer model.Viewer) []byte {
	argument := visibilityArgument{Open: viewer.Open, All: viewer.All, Sees: viewer.Sees, Private: viewer.AnyPrivate, Lists: viewer.Lists}
	if viewer.Person != "" {
		argument.Person = &viewer.Person
	}
	if viewer.Session != "" {
		argument.Session = &viewer.Session
	}
	if argument.Sees == nil {
		argument.Sees = []string{}
	}
	if argument.Lists == nil {
		argument.Lists = []string{}
	}
	encoded, _ := json.Marshal(argument)
	return encoded
}

func ListsClause(projectExpr, viewerParam string) string {
	return clause("ListsClause", "(("+viewerParam+"::jsonb->'lists') ? ("+projectExpr+"))")
}

func ProjectClause(projectExpr, viewerParam string) string {
	return clause("ProjectClause", fmt.Sprintf(`(%s or (%s::jsonb->'sees') ? (%s))`,
		ViewerFlag(viewerParam, "all"), viewerParam, projectExpr))
}

func EveryProjectClause(viewerParam string) string {
	return clause("EveryProjectClause", "not exists (select from public.projects every_project where not "+ProjectClause("every_project.key", viewerParam)+")")
}

func HiddenPrivateProjectClause(keyExpr, viewerParam string) string {
	return clause("HiddenPrivateProjectClause", `(not `+ProjectClause(keyExpr, viewerParam)+` and exists (
		select from projects hiding where hiding.key = (`+keyExpr+`) and hiding.visibility = 'private'
		offset 0))`)
}

func OpenClause(viewerParam string) string {
	return clause("OpenClause", ViewerFlag(viewerParam, "open"))
}

func PersonClause(loginExpr, viewerParam string) string {
	return clause("PersonClause", fmt.Sprintf(`(%[2]s or %[3]s or (%[1]s) = %[4]s::jsonb->>'person'
		or exists (
			select 1 from jsonb_array_elements_text(%[4]s::jsonb->'sees') as sees (key)
			join projects seen on seen.key = sees.key
			where %[5]s
			offset 0))`,
		loginExpr, ViewerFlag(viewerParam, "all"), ViewerFlag(viewerParam, "open"), viewerParam,
		accessrule.PersonSeesProjectSQL("("+loginExpr+")", "(select person_kind.member_kind from people person_kind where person_kind.email = ("+loginExpr+"))", "seen")))
}

func SessionClause(sessionExpr, viewerParam string) string {
	return clause("SessionClause", fmt.Sprintf(`(%[3]s or (%[1]s) = %[2]s::jsonb->>'session'
		or (%[4]s and not %[5]s)
		or session_clause_visible((%[1]s), %[2]s::jsonb,
			case when %[5]s then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end))`,
		sessionExpr, viewerParam, ViewerFlag(viewerParam, "all"), ViewerFlag(viewerParam, "open"),
		ViewerFlag(viewerParam, "private")))
}

// RosterSessionsSQL applies SessionClause to a batch of IDs. The scalar rule
// stays in place for indexed callers; a roster can group its project pairs
// and unpack the listener's single JSON record once instead.
const RosterSessionsSQL = Marker + "SessionClause */ " + `
	with listed as materialized (
		select id from unnest($1::text[]) as roster(id)
	), viewer as materialized (
		select session, sees, open_viewer, all_sessions, has_private,
			not all_sessions and case when has_private then
				exists (select 1 from session_projects_filled)
			else not open_viewer end as check_projects
		from (
			select $2::jsonb->>'session' as session, $2::jsonb->'sees' as sees,
				coalesce(($2::jsonb->>'open')::boolean, false) as open_viewer,
				coalesce(($2::jsonb->>'all')::boolean, false) as all_sessions,
				coalesce(($2::jsonb->>'private')::boolean, false) as has_private
		) flags
	), written as materialized (
		select pair.session_id,
			bool_or(viewer.sees ? pair.project_key) as seen,
			bool_or(not (viewer.sees ? pair.project_key)) as unseen,
			bool_or(project.visibility = 'private' and not (viewer.sees ? pair.project_key)) as hidden
		from public.session_projects pair cross join viewer
		left join public.projects project on project.key = pair.project_key
		where (select check_projects from viewer) and pair.session_id = any($1::text[])
		group by pair.session_id
	), listener as materialized (
		select entry.key, entry.value
		from viewer
		cross join lateral jsonb_each((
			select case when jsonb_typeof(projects) = 'object' then projects else '{}'::jsonb end
			from public.route_roster_session_projects where id = true
		)) entry
		where viewer.has_private and viewer.check_projects and exists (
			select 1 from listed left join written on written.session_id = listed.id
			where written.session_id is null and listed.id is distinct from viewer.session
		)
	)
	select listed.id from listed cross join viewer
	left join written on written.session_id = listed.id
	left join listener on listener.key = listed.id
	where viewer.all_sessions or listed.id = viewer.session
		or (viewer.open_viewer and not viewer.has_private)
		or (viewer.check_projects and case
			when viewer.open_viewer then case
				when written.session_id is not null then not written.unseen
				else listener.value <@ viewer.sees end
			when written.seen then not viewer.has_private or not coalesce(written.hidden, false)
			when viewer.has_private and written.session_id is null then
				listener.value <> '[]'::jsonb and listener.value <@ viewer.sees
			else false end)`

func SessionContentClause(sessionExpr, viewerParam string) string {
	return clause("SessionContentClause", fmt.Sprintf(`(%[3]s or (%[1]s) = %[2]s::jsonb->>'session'
		or (%[4]s and not %[5]s)
		or session_content_visible((%[1]s), %[2]s::jsonb))`,
		sessionExpr, viewerParam, ViewerFlag(viewerParam, "all"), ViewerFlag(viewerParam, "open"),
		ViewerFlag(viewerParam, "private")))
}

func sessionContentFunctionBody() string {
	held := `(select listener.projects from public.route_roster_session_projects listener join public.route_roster roster on roster.id = listener.id where listener.id = true and roster.expires_at > now())`
	open := ViewerFlag("$2", "open")
	ownOnly := fmt.Sprintf(`(exists (
				select 1 from public.session_owners tied
				where tied.session_id = $1 and tied.login = %[1]s
				offset 0)
			and not exists (
				select 1 from public.session_owners tied
				where tied.session_id = $1 and tied.login is distinct from %[1]s
				offset 0))`, ViewerPerson("$2"))
	coversItsPerson := fmt.Sprintf(`not exists (
				select 1 from public.projects seen
				left join public.people viewer_person on viewer_person.email = %[1]s
				where not (($2->'sees') ? seen.key) and %[2]s
				offset 0)`,
		ViewerPerson("$2"), accessrule.PersonSeesProjectSQLIn("public.", ViewerPerson("$2"), "viewer_person.member_kind", "seen"))
	return fmt.Sprintf(`select coalesce(not exists (
				select 1 from public.session_projects unseen
				where unseen.session_id = $1 and not (($2->'sees') ? unseen.project_key)
				offset 0)
			and not exists (
				select 1 from public.session_reached_projects reached
				where reached.session_id = $1 and not (($2->'sees') ? reached.project_key)
				offset 0)
			and case when coalesce(%[2]s ? $1, false) then
				(%[2]s->$1) <@ ($2->'sees')
				and ((%[1]s
						and exists (select 1 from public.session_projects_filled offset 0)
						and (jsonb_array_length(%[2]s->$1) > 0
							or exists (select 1 from public.session_projects acted where acted.session_id = $1 offset 0)))
					or (not %[1]s and %[4]s))
			else
				(%[1]s
					and exists (select 1 from public.session_projects_filled offset 0)
					and exists (select 1 from public.session_owners tied where tied.session_id = $1 offset 0)
					and not exists (
						select 1 from public.session_owners tied
						join public.projects hidden on hidden.visibility = 'private' and not (($2->'sees') ? hidden.key)
						left join public.people tied_person on tied_person.email = tied.login
						where tied.session_id = $1 and %[3]s
						offset 0))
				or (not %[1]s and %[4]s and %[5]s)
			end, false)`,
		open, held, accessrule.PersonSeesProjectSQLIn("public.", "tied.login", "tied_person.member_kind", "hidden"), ownOnly, coversItsPerson)
}

func roleProjectSQL(roleExpr string) string {
	return `translate(substring((` + roleExpr + `) from '^legion-([a-z][a-z0-9]{1,9})-.'), 'abcdefghijklmnopqrstuvwxyz', 'ABCDEFGHIJKLMNOPQRSTUVWXYZ')`
}

func RoleProjectClause(keyExpr, viewerParam string) string {
	return clause("RoleProjectClause", fmt.Sprintf(`(not (%[2]s and exists (
		select 1 from projects hidden
		where hidden.key = (%[1]s) and hidden.visibility = 'private'
			and not %[3]s
		offset 0)))`,
		keyExpr, ViewerFlag(viewerParam, "private"), ProjectClause("hidden.key", viewerParam)))
}

func RoleClause(roleExpr, viewerParam string) string {
	session := SessionClause("holder.to_id", viewerParam)
	holder := func(condition string) string {
		return fmt.Sprintf(`exists (
			select 1 from graph_tuples holder
			where holder.from_kind = 'role' and holder.from_id = (%[1]s) and holder.kind = 'held_by'
				and holder.to_kind = 'session' and holder.asserted
				and not exists (
					select 1 from graph_tuples later
					where later.from_kind = holder.from_kind and later.from_id = holder.from_id
						and later.kind = holder.kind and later.to_kind = holder.to_kind
						and later.to_id = holder.to_id and later.seq > holder.seq
					offset 0)
				and %[2]s
			offset 0)`, roleExpr, condition)
	}
	return clause("RoleClause", fmt.Sprintf(`(%[1]s
		or (%[6]s
			and ((%[2]s and (not %[3]s or not %[4]s)) or %[5]s)))`,
		ViewerFlag(viewerParam, "all"), ViewerFlag(viewerParam, "open"), ViewerFlag(viewerParam, "private"),
		holder("not "+session), holder(session), RoleProjectClause(roleProjectSQL(roleExpr), viewerParam)))
}

func PartyClause(partiesExpr, viewerParam string) string {
	return clause("PartyClause", fmt.Sprintf(`(%[2]s
		or ((('person:' || (%[4]s::jsonb->>'person')) = any(%[1]s)
				or ('session:' || (%[4]s::jsonb->>'session')) = any(%[1]s)
				or (%[3]s and (not %[6]s or coalesce(cardinality(%[1]s), 0) > 0))
				or (not %[3]s and coalesce(cardinality(%[1]s), 0) > 0 and not exists (
					select 1 from unnest(%[1]s) party
					where party not like 'session:%%'
					offset 0)))
			and not exists (
				select 1 from unnest(%[1]s) party
				where party like 'session:%%' and not (%[5]s and %[7]s)
				offset 0)))`,
		partiesExpr, ViewerFlag(viewerParam, "all"), ViewerFlag(viewerParam, "open"), viewerParam,
		SessionClause("substr(party, 9)", viewerParam), ViewerFlag(viewerParam, "private"),
		SessionContentClause("substr(party, 9)", viewerParam)))
}

func visibilityCredentialOf(actor model.Actor) (visibilityCredential, error) {
	if actor.Credential == nil {
		return visibilityCredential{}, ErrUnresolvedActor
	}
	credential := visibilityCredential{
		Broker: actor.Credential.Session != "",
		Agent:  actor.Kind != "user" || actor.Act != nil,
		Listed: actor.Credential.Projects,
	}
	login := ""
	switch {
	case actor.Kind == "user":
		login = model.CanonicalLogin(actor.ID)
	case actor.Owner != nil:
		login = model.CanonicalLogin(*actor.Owner)
	}
	if login != "" {
		credential.Person = &login
	}
	if actor.Kind == "session" && actor.ID != "" {
		credential.Session = &actor.ID
	}
	return credential, nil
}

func Resolve(ctx context.Context, q store.Queryer, actor model.Actor) (model.Viewer, error) {
	credential, err := visibilityCredentialOf(actor)
	if err != nil {
		return model.Viewer{}, err
	}
	var viewer model.Viewer
	if credential.Person != nil {
		viewer.Person = *credential.Person
	}
	if credential.Session != nil {
		viewer.Session = *credential.Session
	}
	var held bool
	if err := q.QueryRow(ctx, VisibleProjectsSQL, credential.Person, credential.Broker, credential.Agent, credential.Listed).
		Scan(&viewer.Sees, &viewer.Restricted, &viewer.AnyPrivate, &held); err != nil {
		return model.Viewer{}, fmt.Errorf("resolve what the caller sees: %w", err)
	}
	if held {
		viewer.Lists = credential.Listed
	}
	viewer.Open = !viewer.Restricted
	return viewer, nil
}

func ResolvesAlike(a, b model.Actor) bool {
	if !a.SameCredential(b) || (a.Act == nil) != (b.Act == nil) || (a.Credential == nil) != (b.Credential == nil) {
		return false
	}
	return a.Credential == nil ||
		slices.Equal(a.Credential.Projects, b.Credential.Projects) && (a.Credential.Session == "") == (b.Credential.Session == "")
}

func RecordedViewer(ctx context.Context, q store.Queryer, recorded model.Actor) (model.Viewer, error) {
	login := ""
	switch {
	case recorded.Kind == "user":
		login = model.CanonicalLogin(recorded.ID)
	case recorded.Owner != nil:
		login = model.CanonicalLogin(*recorded.Owner)
	}
	var person *string
	if login != "" {
		person = &login
	}
	viewer := model.Viewer{Person: login}
	if recorded.Kind == "session" {
		viewer.Session = recorded.ID
	}
	var held bool
	if err := q.QueryRow(ctx, VisibleProjectsSQL, person, false, false, []string(nil)).
		Scan(&viewer.Sees, &viewer.Restricted, &viewer.AnyPrivate, &held); err != nil {
		return model.Viewer{}, fmt.Errorf("resolve what a recorded author sees: %w", err)
	}
	viewer.Open = !viewer.Restricted
	return viewer, nil
}
