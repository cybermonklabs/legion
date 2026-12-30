// Package access is Dispatch's one rule of who may see a project, and the reads and
// writes of what that rule reads: each project's owner and visibility, its access list of people
// and groups, the groups, and each person's member kind.
//
// The rule. A person P with member kind M sees project p when p's owner is P, when p's access
// list names P, when a group p's list names has P as a member, or when p is public and M is full.
// A browser sees what its person sees. An agent credential sees what its person sees and its list
// covers (CredentialCovers): a full member's list decides only which private projects it sees,
// so it sees each public project its person sees and the private ones it lists. A restricted
// member's list narrows what its person sees to the projects it lists, and with no list it sees
// the public part of what its person sees.
// A credential with no person sees the public projects and the private projects it lists. A viewer
// is open when it is not a restricted member: it reads every row that belongs to no project, as
// every caller did before.
//
// One home. The rule is written once in SQL (accessrule.PersonSeesProjectSQL and
// VisibleProjectsSQL) and once in Go over a person already
// resolved (CredentialCovers, Credential.Sees), and a test holds the two equal over every
// combination. The outside sign-in's question, whether some project names an email directly, is
// listed.go's, the same rule's direct arm read from the other side. Every SQL fragment this
// package hands a statement, accessrule.PersonSeesProjectSQL among them, starts with Marker and its own
// name, so a statement that binds one says so wherever its text is read.
package access

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/accessrule"
)

// ErrUnresolvedActor is Resolve's refusal of an actor that carries no credential: one a write
// recorded (model.Actor.Recorded), or the person actingPerson answers. What a caller may see is
// read off the request's credential - its list of projects, and whether the broker proved its
// session - so such an actor has nothing to resolve, and answering it as a credential that lists
// nothing would quietly widen or narrow what it sees.
var ErrUnresolvedActor = errors.New("access: the actor carries no credential to resolve; resolve the request's caller (optionalActor)")

// Marker opens every SQL fragment this package writes; the fragment's own name and ` */` follow.
const Marker = "/* project access: "

func fragment(name, sql string) string { return Marker + name + " */ " + sql }

const visibleProjectsMarker = Marker + "VisibleProjectsSQL */ "

// VisibleProjectsSQL answers one caller's viewer in one row: every project it sees as a sorted
// jsonb array, whether it is a restricted member, whether any project is private or is being made
// private (dispatch_privacy_active), whether Resolve answers its list as Viewer.Lists, whether it
// sees every project (Viewer.EveryProject), and whether its credential's session has a tuple mark
// (Viewer.SessionTuplesMarked). Its parameters are $1 the person (null for a credential that names
// none), $2 whether the credential is a broker token, whose person reads as a full member when no
// people row holds them (the broker signs in only people of its sign-in domain), $3 whether it is
// an agent credential rather than a browser, $4 its list of projects (null or empty for none), and
// $5 its session (null for none).
//
// A project passes when the person sees it (accessrule.PersonSeesProjectSQL; a credential of no person
// has no person's limit) and the credential's list covers it, which is CredentialCovers in SQL: a
// browser is covered everywhere; a restricted member's credential that lists projects, for those
// alone; and every other credential for each public project and each private one it lists.
// TestTheListRuleIsOneInGoAndSQL holds the two equal over every combination. With no private
// project a full member's list decides nothing it reads, and the caller sees what a credential
// listing none sees (R9). Resolve answers the list as Viewer.Lists for every credential but a
// broker token in every state, and for a broker token while some project is private or its person
// is a restricted member: a broker token's list existed before projects could be private, when its
// caller was answered no list (R9), and a personal token's list is new with private projects.
//
// dispatch_projects_cover_all judges the seen projects against every project as the tables' owner,
// in the statement's own snapshot: a row policy that hides a project from the statement's role
// would otherwise make its caller read as one that sees every project.
//
// It names projects by its schema, public.projects, so a statement bound at a cut still reads
// present projects. Resolve's other access tables have no shadows. Keep the statement in a
// variable so the keyed-write analyzer can inspect the SQL that Resolve sends.
var VisibleProjectsSQL = visibleProjectsMarker + `
		select resolved.*, ` + store.SessionTuplesMarkedSQL(`$5::text`) + `
		from (values ($1::text, $2::boolean, $3::boolean, $4::text[]))
			as credential(person, broker, agent, listed)
		cross join lateral (` + visibleProjectsForCredential + `) as resolved`

// Both callers bind a typed row as credential so the SQL rule does not depend on parameter numbers.
// ResolveArgumentSQL runs under the request role, whose projects hold no hidden one, so the owner's
// function answers whether any project is private.
var visibleProjectsForCredential = `
		with deployment as (
			select public.dispatch_privacy_active() as private
		), person as (
			select credential.person,
				case when credential.person is null then null
					else coalesce(
						(select member_kind from people where email = credential.person),
						case when credential.broker then 'full' end)
				end as member_kind
		), viewer as (
			select person.person, person.member_kind,
				coalesce(person.member_kind <> 'full', false) as restricted,
				coalesce(cardinality(credential.listed), 0) > 0 as listed,
				deployment.private
			from deployment, person
		), answered as (
			select
				coalesce(jsonb_agg(p.key order by p.key collate "C") filter (where
					(viewer.person is null or ` + accessrule.PersonSeesProjectSQL("viewer.person", "viewer.member_kind", "p") + `)
					and ((viewer.person is not null and not credential.agent)
						or case when viewer.restricted and viewer.listed
							then p.key = any(credential.listed)
							else p.visibility = 'public' or coalesce(p.key = any(credential.listed), false)
						end)), '[]'::jsonb) as sees,
				viewer.restricted,
				viewer.private,
				viewer.listed and (not credential.broker or viewer.private or viewer.restricted) as keep_list
			from viewer
			left join public.projects p on true
			group by viewer.person, viewer.member_kind, viewer.restricted, viewer.listed, viewer.private
		)
		select answered.sees, answered.restricted, answered.private, answered.keep_list,
			public.dispatch_projects_cover_all(array(select jsonb_array_elements_text(answered.sees))) as every_project
		from answered`

// ResolveArgumentSQL computes the visibility argument in the row read's own database snapshot.
// Bind the authenticated credential with CredentialArgument, not a recorded writer.
func ResolveArgumentSQL(parameter string) string {
	return `(select jsonb_build_object(
		'person', credential.person, 'session', credential.session, 'session_proven', coalesce(credential.session_proven, false),
		'open', not resolved.restricted, 'all', false, 'sees', resolved.sees, 'every_project', resolved.every_project,
		'private', resolved.private,
		'lists', case when resolved.keep_list then to_jsonb(credential.listed) else '[]'::jsonb end)
		from jsonb_to_record(` + parameter + `::jsonb)
			as credential(person text, session text, session_proven boolean, broker boolean, agent boolean, listed text[])
		cross join lateral (` + visibleProjectsMarker + visibleProjectsForCredential + `)
			as resolved(sees, restricted, private, keep_list, every_project))`
}

type visibilityCredential struct {
	Person        *string  `json:"person"`
	Session       *string  `json:"session"`
	SessionProven bool     `json:"session_proven"`
	Broker        bool     `json:"broker"`
	Agent         bool     `json:"agent"`
	Listed        []string `json:"listed"`
}

// CredentialArgument binds the credential facts that ResolveArgumentSQL needs, without deciding access.
func CredentialArgument(actor model.Actor) ([]byte, error) {
	credential, err := visibilityCredentialOf(actor)
	if err != nil {
		return nil, err
	}
	return json.Marshal(credential)
}

// The clauses below test one row against the viewer a statement binds as jsonb at viewerParam,
// in the shape of "the visibility argument": {"person", "session", "session_proven", "open", "all",
// "sees", "every_project", "private", "lists"}. "all" is the server's own viewer (model.ServerViewer),
// which passes every clause.
//
// Each clause answers true or false, never NULL. A viewer that names no person or session, or a
// row whose key is NULL, makes a comparison NULL; a NULL clause passes no row in a positive WHERE,
// but its negation is NULL as well, so a rule written as `not <clause>` ("no recipient the viewer
// may not see") would admit the row. clause wraps each one so the negation fails closed too
// (TestEveryClauseAnswersTrueOrFalseNeverNull).
func clause(name, sql string) string { return fragment(name, "coalesce("+sql+", false)") }

// ViewerFlag is one boolean member of the visibility argument viewerParam binds - "all", "open",
// "every_project", "private" or "session_proven" - false where it is absent. It is the one spelling of that read,
// which refs' rules share.
func ViewerFlag(viewerParam, flag string) string {
	return fmt.Sprintf(`coalesce((%s::jsonb->>'%s')::boolean, false)`, viewerParam, flag)
}

// ViewerPerson is the person of the visibility argument viewerParam binds, as text: null for a
// viewer that names no person, so an equality with it is null and passes no row.
func ViewerPerson(viewerParam string) string { return "(" + viewerParam + "::jsonb->>'person')" }

// ViewerProjects is the projects of the visibility argument viewerParam binds, as the text array that
// store.RowSecurityPredicate tests a row's keys against: store.EveryProjectTarget where the viewer
// sees every project, then each project it sees. The reserved key inside "sees" gives nothing, so a
// list that a credential names can never supply it.
func ViewerProjects(viewerParam string) string {
	return fmt.Sprintf(`array(select '%[1]s'::text where %[2]s
		union all select sees.key from jsonb_array_elements_text(%[3]s::jsonb->'sees') as sees(key) where sees.key <> '%[1]s')`,
		store.EveryProjectTarget, ViewerFlag(viewerParam, "every_project"), viewerParam)
}

// StoredRowReadable is the rule of the row policy of table, as the row aliased alias holds its keys, for the viewer that
// viewerParam binds and not for the viewer of the connection. It does not pass the server's own viewer (all), and it can
// be null, so it stands only where a null keeps the row out. The rule of a table that copies rows about a repository, such as
// events, reads what every project names, so there the statement runs as the owner of the tables; as a request's role it
// keeps those rows out. It passes the marks of ViewerMarks.
func StoredRowReadable(table, alias, viewerParam string) string {
	return storedRowReadable(table, alias, viewerParam, ViewerMarks(viewerParam))
}

// ViewerMarks is the text[] of the marks of undecided sessions that the viewer of the visibility argument viewerParam
// binds passes: those of the person's own entries, and those of the session where the credential proves it.
func ViewerMarks(viewerParam string) string {
	return store.SessionUseViewerMarksSQL(ViewerPerson(viewerParam), provenSession(viewerParam))
}

func provenSession(viewerParam string) string {
	return "(case when " + ViewerFlag(viewerParam, "session_proven") + " then " + viewerParam + "::jsonb->>'session' end)"
}

func provenSessionMarks(viewerParam string) string {
	return store.SessionUseViewerMarksSQL("null::text", provenSession(viewerParam))
}

func storedRowReadable(table, alias, viewerParam, marks string) string {
	projects, open := ViewerProjects(viewerParam), ViewerFlag(viewerParam, "open")
	predicate, err := store.RowSecurityPredicate(store.RowSecurityClasses, table, alias, store.RowSecurityViewer{
		Projects:                projects,
		Open:                    open,
		Parties:                 "array_remove(array['person:' || " + ViewerPerson(viewerParam) + "], null)",
		Marks:                   marks,
		ClosedRepositories:      store.ClosedRepositoriesSQL(projects, open),
		HiddenNamedRepositories: store.HiddenNamedRepositoriesSQL(projects, open),
	})
	if err != nil {
		panic(err)
	}
	return predicate
}

// visibilityArgument is the visibility argument's shape: an empty person or session is null, so
// a comparison with it is null and passes no row, and sees and lists are never null.
type visibilityArgument struct {
	Person        *string  `json:"person"`
	Session       *string  `json:"session"`
	SessionProven bool     `json:"session_proven"`
	Open          bool     `json:"open"`
	All           bool     `json:"all"`
	Sees          []string `json:"sees"`
	EveryProject  bool     `json:"every_project"`
	Private       bool     `json:"private"`
	Lists         []string `json:"lists"`
}

// VisibilityArgument is viewer as the visibility argument a statement binds as jsonb for every
// clause of this file: its person and session (null where it names none), whether its credential
// proves that session, whether it is open and whether it is the server's own (all), the projects it
// sees and whether they are every project, whether any project is private, and the projects its
// credential's list names (Viewer.Lists, which ListsClause reads).
func VisibilityArgument(viewer model.Viewer) []byte {
	argument := visibilityArgument{
		Open: viewer.Open, All: viewer.All, Sees: viewer.Sees, EveryProject: viewer.EveryProject,
		Private: viewer.AnyPrivate, Lists: viewer.Lists,
	}
	if viewer.Person != "" {
		argument.Person = &viewer.Person
	}
	if viewer.Session != "" {
		argument.Session = &viewer.Session
		argument.SessionProven = viewer.SessionProven
	}
	if argument.Sees == nil {
		argument.Sees = []string{}
	}
	if argument.Lists == nil {
		argument.Lists = []string{}
	}
	// Strings, booleans and lists of strings: json.Marshal has nothing here to fail on.
	encoded, _ := json.Marshal(argument)
	return encoded
}

// SeesEveryRow reports whether a read for viewer withholds no row, so it binds none of this
// file's clauses: the server's own viewer (model.ServerViewer), and an open viewer while no project
// is private, which reads every row as every caller did before projects could be private, whatever
// its Sees lists.
func SeesEveryRow(viewer model.Viewer) bool {
	return viewer.All || viewer.Open && !viewer.AnyPrivate
}

// ListsClause passes a row of the project projectExpr names when the credential of the viewer
// bound at viewerParam lists that project (Viewer.Lists); a credential that lists none passes no
// row.
func ListsClause(projectExpr, viewerParam string) string {
	return clause("ListsClause", "(("+viewerParam+"::jsonb->'lists') ? ("+projectExpr+"))")
}

// ProjectClause passes a row of the project projectExpr names when the viewer sees that project.
func ProjectClause(projectExpr, viewerParam string) string {
	return clause("ProjectClause", fmt.Sprintf(`(%s or (%s::jsonb->'sees') ? (%s))`,
		ViewerFlag(viewerParam, "all"), viewerParam, projectExpr))
}

// EveryProjectClause passes when the supplied viewer sees every present project, independent of
// the request's row filtering and any as-of shadow.
func EveryProjectClause(viewerParam string) string {
	return clause("EveryProjectClause", `(`+ViewerFlag(viewerParam, "all")+` or
		public.dispatch_projects_cover_all(array(select jsonb_array_elements_text(`+viewerParam+`::jsonb->'sees'))))`)
}

// HiddenPrivateProjectClause passes when keyExpr names a present private project outside the
// supplied viewer's projects, independent of the request's row filtering and any as-of shadow.
func HiddenPrivateProjectClause(keyExpr, viewerParam string) string {
	return clause("HiddenPrivateProjectClause", `(not `+ViewerFlag(viewerParam, "all")+` and
		public.dispatch_project_hidden_private((`+keyExpr+`), array(select jsonb_array_elements_text(`+viewerParam+`::jsonb->'sees'))))`)
}

// OpenClause passes an open viewer: one that is not a restricted member, whatever its credential
// lists, which reads every row that belongs to no project and to no conversation, as every caller
// did before a project could be private. The server's own viewer is open.
func OpenClause(viewerParam string) string {
	return clause("OpenClause", ViewerFlag(viewerParam, "open"))
}

// PersonClause passes a person, by login, to an open viewer; to any other viewer, when it is the
// viewer's own person or a person of a project the viewer sees: one that the rule lets see it.
// The projects are read from the viewer's own list, each by its key, so the clause probes the
// projects primary key once per project the viewer sees rather than reading every project. The
// person's member kind is read under an alias of its own (person_kind), so a loginExpr that names
// a column of the statement's own `people` row (people.email) is that row's and never the
// subquery's.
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

// SessionClause passes a session by its immutable initial project. An unplaced session passes full
// members, a viewer whose credential proves that session, and the person that the session's complete
// history names as its only one (dispatch_session_reader_person). Cumulative credential projects
// protect transcripts, not identity.
func SessionClause(sessionExpr, viewerParam string) string {
	return clause("SessionClause", fmt.Sprintf(`(%[3]s or (%[4]s and not %[5]s)
		or public.session_clause_visible((%[1]s), %[2]s::jsonb, true))`,
		sessionExpr, viewerParam, ViewerFlag(viewerParam, "all"), ViewerFlag(viewerParam, "open"),
		ViewerFlag(viewerParam, "private")))
}

// RosterSessionsSQL applies SessionClause to session IDs in $1 and the viewer in $2, and says which of the sessions it
// passes have a stored row.
const RosterSessionsSQL = Marker + "SessionClause */ " + `
	select listed.id, exists (select from public.agent_sessions stored where stored.id = listed.id) as recorded
	from unnest($1::text[]) as listed(id)
	where coalesce(($2::jsonb->>'all')::boolean, false)
		or (coalesce(($2::jsonb->>'open')::boolean, false)
			and not coalesce(($2::jsonb->>'private')::boolean, false))
		or public.session_clause_visible(listed.id, $2::jsonb, true)`

func sessionClauseFunctionBody() string {
	return `select coalesce((
		select case when held.project_key is null then
			coalesce(($2->>'open')::boolean, false) or held.id = $2->>'session'
			or held.person = $2->>'person' and public.dispatch_session_reader_person(held.person, held.first_at, held.seen_before) is not null
		else ($2->'sees') ? held.project_key end
		from public.agent_sessions held where held.id = $1
	), coalesce(($2->>'open')::boolean, false))`
}

// SessionContentClause passes a complete transcript only when the viewer covers every project
// any credential used with it could read. A name that no project has counts from the moment on
// which a project takes it. A limited viewer must also be the person that the
// session's complete history names as its only one. Proof of the session itself opens no content,
// because another person can have used it, and neither does the report of an edge listener. The
// function that decides runs as the tables' owner: to the caller, a hidden project would look like
// a name that no project has.
func SessionContentClause(sessionExpr, viewerParam string) string {
	return clause("SessionContentClause", fmt.Sprintf(`(%[3]s or (%[4]s and not %[5]s)
		or public.session_content_visible((%[1]s), %[2]s::jsonb))`,
		sessionExpr, viewerParam, ViewerFlag(viewerParam, "all"), ViewerFlag(viewerParam, "open"),
		ViewerFlag(viewerParam, "private")))
}

// sessionContentFunctionBody is the body of session_content_visible(session_id text, viewer
// jsonb), the migration's function: SessionContentClause's decision for the session $1 and the
// visibility argument $2 for every viewer the clause's own SQL does not answer first, the rule
// SessionContentClause's comment states. It is written here, beside the clause whose rule it is,
// and the migration holds it as this text renders it, as the
// function's SQL-standard body (`begin atomic … end`), which PostgreSQL stores parsed:
// TestTheContentFunctionIsTheBodyGoRenders fails while the function a migrated database holds
// differs from it, so a change of the rule here ships with a migration that replaces the
// function.
func sessionContentFunctionBody() string {
	return `select coalesce((
		select not held.placed_by_edge
			and (coalesce(($2->>'open')::boolean, false)
				or held.person = $2->>'person' and public.dispatch_session_reader_person(held.person, held.first_at, held.seen_before) is not null)
			and (held.project_key is null or ($2->'sees') ? held.project_key)
			and not exists (
				select from unnest(held.target_project_keys) project(key)
				where not coalesce(($2->'sees') ? project.key, false)
					and exists (select from public.projects known where known.key = project.key offset 0))
		from public.agent_sessions held where held.id = $1
	), false)`
}

// roleProjectSQL is contracts.RoleProject in SQL, over the role name roleExpr gives: the project
// key a Legion role's name, legion-<token>-…, gives, its token of lower-case letters and digits
// upper-cased when that is a project key, and null for every other name. translate upper-cases the
// token the same in every locale, as strings.ToUpper does the ASCII a token holds.
func roleProjectSQL(roleExpr string) string {
	return `translate(substring((` + roleExpr + `) from '^legion-([a-z][a-z0-9]{1,9})-.'), 'abcdefghijklmnopqrstuvwxyz', 'ABCDEFGHIJKLMNOPQRSTUVWXYZ')`
}

// RoleProjectClause passes the project key keyExpr gives - the project a Legion role's name works
// for (contracts.RoleProject; roleProjectSQL reads it off a role's name) - unless it is a private
// project the viewer does not see (ProjectClause). A null key, a key no project holds and a public
// project's key pass, and a deployment that holds no private project reads no project: the
// viewer's "private" flag is false there, so the clause is true before it reads a row (R9).
//
// It is the one spelling of the half of a role's rule that reads the role's name. RoleClause
// splices it beside the role's held_by holders; the api's reads splice it where a role's holder
// comes from the Envoy listener's answer instead of a tuple (a route's reach, a delivery's
// resolve), each keeping its own holder lookup.
func RoleProjectClause(keyExpr, viewerParam string) string {
	return clause("RoleProjectClause", fmt.Sprintf(`(not (%[2]s and exists (
		select 1 from projects hidden
		where hidden.key = (%[1]s) and hidden.visibility is distinct from 'public'
			and not %[3]s
		offset 0)))`,
		keyExpr, ViewerFlag(viewerParam, "private"), ProjectClause("hidden.key", viewerParam)))
}

// RoleClause passes a role, by name, to no viewer but the server's when it works for a private
// project the viewer does not see (RoleProjectClause over contracts.RoleProject: legion-<token>-…),
// whether or not a session holds it. Any other role it passes to a viewer when a session that holds
// it now (its held_by tuple not retracted since) passes SessionClause for that viewer, and to an
// open viewer as well when no session that holds it now fails SessionClause, a role nobody holds
// included. So a role held only by sessions of a private project the viewer does not see reaches no
// viewer that may not read one of them, and a role one of whose holders the viewer may read reaches
// it, the hidden holder staying hidden wherever holders are listed. A deployment that holds no
// private project skips the read of the role's project and the open viewer's read of the holders:
// SessionClause then passes every session to it (R9).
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

// PartyClause passes an owner-held row to full members or a person explicitly stored as a party.
// Session names are addresses, not credentials that grant access to another writer's words.
func PartyClause(partiesExpr, viewerParam string) string {
	return clause("PartyClause", fmt.Sprintf(`(%[2]s or %[3]s
		or ('person:' || (%[4]s::jsonb->>'person')) = any(%[1]s))`,
		partiesExpr, ViewerFlag(viewerParam, "all"), ViewerFlag(viewerParam, "open"), viewerParam))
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
		credential.SessionProven = actor.Credential.Session == actor.ID
	}
	return credential, nil
}

// Resolve answers what actor may see, in one read of VisibleProjectsSQL. actor is the request's
// caller as optionalActor resolved it, with its credential: one that carries none is refused with
// ErrUnresolvedActor before any read. The person is a browser's login or the person an agent
// credential acts for; a broker token is the credential whose session the broker proved; the list
// is the credential's Projects. A caller is a browser only when it is a person acting with no
// agent: a person-scope token acting for its person (actingPerson) is a user that carries an act,
// and it sees what its own list lets it see, never everything its person sees.
//
// A list decides what its credential reads (CredentialCovers): for a restricted member's
// credential, every project it sees, whatever the deployment holds (R3), so it sees exactly the
// projects its list and its person both see; for every other credential, only which private
// projects it sees, so with no private project it reads as a credential that lists none, exactly as
// it read before (R9), and once one is private it sees each public project and the private ones it
// lists. Viewer.Lists is the credential's list as a later slice's whoami tells the caller it and
// its resume reads it: every credential's but a broker token's, whose list is answered only while
// some project is private or its person is a restricted member, as it was before (R9). Open is
// every viewer that is not a restricted member's.
// What a broker token that names one project writes, CredentialCovers states: every project's
// objects that a credential naming no project may write, but for a private project that the token
// does not name. Each write check of internal/dispatch/api asks it with the visibility of the
// project that the write names.
func Resolve(ctx context.Context, q store.Queryer, actor model.Actor) (model.Viewer, error) {
	credential, err := visibilityCredentialOf(actor)
	if err != nil {
		return model.Viewer{}, err
	}
	viewer := model.Viewer{SessionProven: credential.SessionProven}
	if credential.Person != nil {
		viewer.Person = *credential.Person
	}
	if credential.Session != nil {
		viewer.Session = *credential.Session
	}
	held, err := readVisibleProjects(ctx, q, &viewer, credential.Person, credential.Broker, credential.Agent, credential.Listed, credential.Session)
	if err != nil {
		return model.Viewer{}, fmt.Errorf("resolve what the caller sees: %w", err)
	}
	if held {
		viewer.Lists = credential.Listed
	}
	viewer.HeldTo = heldTo(actor, viewer.Restricted)
	viewer.Open = !viewer.Restricted
	return viewer, nil
}

func readVisibleProjects(ctx context.Context, q store.Queryer, viewer *model.Viewer, person *string, broker, agent bool, listed []string, session *string) (held bool, err error) {
	err = store.AsOwnerIn(ctx, q, store.OwnerReadsAccess, func(q store.Queryer) error {
		return q.QueryRow(ctx, VisibleProjectsSQL, person, broker, agent, listed, session).
			Scan(&viewer.Sees, &viewer.Restricted, &viewer.AnyPrivate, &held, &viewer.EveryProject, &viewer.SessionTuplesMarked)
	})
	return held, err
}

func heldTo(actor model.Actor, restricted bool) string {
	if actor.Project != nil {
		return *actor.Project
	}
	if restricted && len(actor.Credential.Projects) == 1 {
		return actor.Credential.Projects[0]
	}
	return ""
}

// ResolvesAlike is whether Resolve reads a and b as one caller: the same kind, id and names
// (model.Actor.SameCredential), a credential on both or on neither, the same list, a broker's
// session on both or on neither, and an act for a person on both or on neither.
func ResolvesAlike(a, b model.Actor) bool {
	if !a.SameCredential(b) || (a.Act == nil) != (b.Act == nil) || (a.Credential == nil) != (b.Credential == nil) {
		return false
	}
	return a.Credential == nil ||
		slices.Equal(a.Credential.Projects, b.Credential.Projects) && (a.Credential.Session == "") == (b.Credential.Session == "")
}

// CallerKey is a text that two callers share only where Resolve reads them as one caller (ResolvesAlike).
func CallerKey(caller model.Actor) string {
	credential := cmp.Or(caller.Credential, &model.Credential{})
	key, _ := json.Marshal([]any{
		caller.Kind, caller.ID, caller.Owner, caller.Service, caller.Act != nil,
		caller.Credential != nil, credential.Projects, credential.Session != "",
	})
	return string(key)
}

// RecordedViewer answers what the person a stored row records as its author may see now, in one
// read of VisibleProjectsSQL: the person a user author names, or a session author's owner, read as
// that person at a browser (their member kind and every project access names them on, restricted
// or full, as Resolve reads them, and no credential's list). It is not Resolve, which takes the
// request's own caller with its credential: it is the viewer refs.Reader resolves the short ids of
// a stored text for, at a write and at every rebuild of that text alike (refs.Reader.seenBy), so it
// reads no credential and sees no more than the person does. A session author, and a user author
// that acted through a token (Act), are read as their person too, not as an agent credential
// naming no list, which sees no private project: the row stores no credential a rebuild could read
// again, and such a credential would never resolve a short id of a private project's nodes for an
// agent of a person on it, nor keep, at a rebuild, an edge resolved while the project was public.
// A reader still sees a reference only through its own visibility. An author that records no
// person sees what a credential naming nobody sees: the public projects.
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
	if _, err := readVisibleProjects(ctx, q, &viewer, person, false, false, nil, nil); err != nil {
		return model.Viewer{}, fmt.Errorf("resolve what a recorded author sees: %w", err)
	}
	viewer.Open = !viewer.Restricted
	return viewer, nil
}
