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
// the public part of what its person sees. One that lost its whole list sees no project.
// A credential with no person sees the public projects and the private projects it lists. A viewer
// is open when it is not a restricted member: it reads every row that belongs to no project, as
// every caller did before.
//
// One home. The rule is written once in SQL (accessrule.PersonSeesProjectSQL, which
// accessrule.RecordReachedProjects reads too, and VisibleProjectsSQL). Its part over a credential's
// list is written once in Go too (CredentialCovers), and a test holds the two equal over every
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
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/accessrule"
)

// ErrUnresolvedActor is Resolve's refusal of an actor that carries no credential: one a write
// recorded (model.Actor.Recorded), or the person ActingPerson answers. What a caller may see is
// read off the request's credential - its list of projects, and whether the broker proved its
// session - so such an actor has nothing to resolve, and answering it as a credential that lists
// nothing would quietly widen or narrow what it sees.
var ErrUnresolvedActor = errors.New("access: the actor carries no credential to resolve; resolve the request's caller (optionalActor)")

// Marker opens every SQL fragment this package writes; the fragment's own name and ` */` follow.
const Marker = "/* project access: "

func fragment(name, sql string) string { return Marker + name + " */ " + sql }

const visibleProjectsMarker = Marker + "VisibleProjectsSQL */ "

// VisibleProjectsSQL answers one caller's viewer in one row: every project it sees as a sorted
// jsonb array, whether it is a restricted member, whether any project is private, and whether
// Resolve answers its list as Viewer.Lists. Its parameters are $1 the person (null for a credential that names
// none), $2 whether the credential is a broker token, whose person reads as a full member when no
// people row holds them (the broker signs in only people of its sign-in domain), $3 whether it is
// an agent credential rather than a browser, $4 its list of projects (null or empty for none),
// $5 whether it listed projects and may reach none of them any more, and $6 the project of a Legion
// daemon's own token (DaemonProject), null for every other credential.
//
// A project passes when the person sees it (accessrule.PersonSeesProjectSQL; a credential of no person
// has no person's limit) and the credential's list covers it. A daemon's own project passes whoever
// the person of its token is: the token acts for the project. A browser is covered everywhere. For
// every other caller this is CredentialCovers in SQL: a restricted member's credential that lists
// projects, for those alone, and for none where it lost its whole list; and every other credential
// for each public project and each private one it lists. TestTheListRuleIsOneInGoAndSQL holds the
// two equal over every combination. With no private
// project a full member's list decides nothing it reads, and the caller sees what a credential
// listing none sees (R9). Resolve answers the list as Viewer.Lists for every credential but a
// broker token in every state, and for a broker token while some project is private or its person
// is a restricted member: a broker token's list existed before projects could be private, when its
// caller was answered no list (R9), and a personal token's list is new with private projects.
//
// It names projects by its schema, public.projects, so a statement bound at a cut still reads
// present projects. Resolve's other access tables have no shadows.
var VisibleProjectsSQL = visibleProjectsMarker + `
		select resolved.*
		from (values ($1::text, $2::boolean, $3::boolean, $4::text[], $5::boolean, $6::text))
			as credential(person, broker, agent, listed, lost, own)
		cross join lateral (` + visibleProjectsForCredential + `) as resolved`

// Both callers bind a typed row as credential so the SQL rule does not depend on parameter numbers.
// A function answers whether a project is private: the policy on projects hides that project from the request that asks.
var visibleProjectsForCredential = `
		with deployment as (
			select ` + privacyActiveSQL + ` as private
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
				credential.lost,
				deployment.private
			from deployment, person
		)
		select
			coalesce(jsonb_agg(p.key order by p.key collate "C") filter (where
				(viewer.person is null or p.key = credential.own or ` + accessrule.PersonSeesProjectSQL("viewer.person", "viewer.member_kind", "p") + `)
				and ((viewer.person is not null and not credential.agent)
					or case when viewer.restricted and (viewer.listed or viewer.lost)
						then p.key = any(credential.listed)
						else p.visibility = 'public' or coalesce(p.key = any(credential.listed), false)
					end)), '[]'::jsonb),
			viewer.restricted,
			viewer.private,
			viewer.listed and (not credential.broker or viewer.private or viewer.restricted)
		from viewer
		left join public.projects p on true
		group by viewer.person, viewer.member_kind, viewer.restricted, viewer.listed, viewer.lost, viewer.private`

// ResolveArgumentSQL computes the visibility argument in the row read's own database snapshot.
// Bind the authenticated credential with CredentialArgument, not a recorded writer.
func ResolveArgumentSQL(parameter string) string {
	return `(select jsonb_build_object(
		'person', credential.person, 'session', credential.session, 'own_sign_in', not credential.agent,
		'open', not resolved.restricted, 'all', false, 'sees', resolved.sees, 'private', resolved.private,
		'lists', case when resolved.keep_list then to_jsonb(credential.listed) else '[]'::jsonb end,
		'issued', credential.issued,
		'login', case when credential.agent then coalesce(to_jsonb(credential.listed), '[]'::jsonb) end)
		from jsonb_to_record(` + parameter + `::jsonb)
			as credential(person text, session text, broker boolean, agent boolean, listed text[], lost boolean, own text, issued text[])
		cross join lateral (` + visibleProjectsMarker + visibleProjectsForCredential + `)
			as resolved(sees, restricted, private, keep_list))`
}

// RecordedPersonSQL is the visibility argument of what the person of the login loginExpr may see at their own sign-in, for a
// statement that has to say what a stored person finds. RecordedViewer reads the same projects and holds no sign-in.
func RecordedPersonSQL(loginExpr string) string {
	return ResolveArgumentSQL(`jsonb_build_object('person', ` + loginExpr + `, 'broker', false, 'agent', false)`)
}

type visibilityCredential struct {
	Person  *string  `json:"person"`
	Session *string  `json:"session"`
	Broker  bool     `json:"broker"`
	Agent   bool     `json:"agent"`
	Listed  []string `json:"listed"`
	Lost    bool     `json:"lost"`
	Own     *string  `json:"own"`
	Issued  []string `json:"issued"`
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
// in the shape of "the visibility argument": {"person", "session", "own_sign_in", "open", "all",
// "sees", "private", "lists", "issued", "login"}. "all" is the server's own viewer (model.ServerViewer), which passes
// every clause.
//
// Each clause answers true or false, never NULL. A viewer that names no person or session, or a
// row whose key is NULL, makes a comparison NULL; a NULL clause passes no row in a positive WHERE,
// but its negation is NULL as well, so a rule written as `not <clause>` ("no recipient the viewer
// may not see") would admit the row. clause wraps each one so the negation fails closed too
// (TestEveryClauseAnswersTrueOrFalseNeverNull).
func clause(name, sql string) string { return fragment(name, "coalesce("+sql+", false)") }

// ViewerFlag is one boolean member of the visibility argument viewerParam binds - "all", "open",
// "private" or "own_sign_in" - false where it is absent. It is the one spelling of that read, which
// refs' rules share.
func ViewerFlag(viewerParam, flag string) string {
	return fmt.Sprintf(`coalesce((%s::jsonb->>'%s')::boolean, false)`, viewerParam, flag)
}

// ViewerPerson is the person of the visibility argument viewerParam binds, as text: null for a
// viewer that names no person, so an equality with it is null and passes no row.
func ViewerPerson(viewerParam string) string { return viewerParam + "::jsonb->>'person'" }

// visibilityArgument is the visibility argument's shape: an empty person or session is null, so
// a comparison with it is null and passes no row, sees and lists are never null, and login is null for
// a viewer that is no agent.
type visibilityArgument struct {
	Person  *string  `json:"person"`
	Session *string  `json:"session"`
	SignIn  bool     `json:"own_sign_in"`
	Open    bool     `json:"open"`
	All     bool     `json:"all"`
	Sees    []string `json:"sees"`
	Private bool     `json:"private"`
	Lists   []string `json:"lists"`
	Issued  []string `json:"issued"`
	Login   []string `json:"login"`
}

// VisibilityArgument is viewer as the visibility argument a statement binds as jsonb for every
// clause of this file: its person and session (null where it names none), whether it is a person at
// their own sign-in, whether it is open and whether it is the server's own (all), the projects it
// sees, whether any project is private, the projects its credential's list names (Viewer.Lists), those
// that its token was issued for (Viewer.Issued, null where it lost none), and those that an agent's
// credential lists, whatever Viewer.Lists answers of them (Viewer.LoginProjects, null for a viewer
// that is no agent, and empty for an agent whose credential lists none).
func VisibilityArgument(viewer model.Viewer) []byte {
	argument := visibilityArgument{SignIn: viewer.AtOwnSignIn, Open: viewer.Open, All: viewer.All,
		Sees: viewer.Sees, Private: viewer.AnyPrivate, Lists: viewer.Lists, Issued: viewer.Issued, Login: viewer.LoginProjects}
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
	// Strings, booleans and lists of strings: json.Marshal has nothing here to fail on.
	encoded, _ := json.Marshal(argument)
	return encoded
}

// ArgumentViewer reads the viewer a statement returns in VisibilityArgument's form.
func ArgumentViewer(encoded []byte) (model.Viewer, error) {
	var argument visibilityArgument
	if err := json.Unmarshal(encoded, &argument); err != nil {
		return model.Viewer{}, fmt.Errorf("read the statement's project access: %w", err)
	}
	viewer := model.Viewer{
		AtOwnSignIn: argument.SignIn, Open: argument.Open, Restricted: !argument.Open, All: argument.All,
		Sees: argument.Sees, AnyPrivate: argument.Private, Lists: argument.Lists, Issued: argument.Issued, LoginProjects: argument.Login,
	}
	if argument.Person != nil {
		viewer.Person = *argument.Person
	}
	if argument.Session != nil {
		viewer.Session = *argument.Session
	}
	return viewer, nil
}

// KeepArgument keeps the reader that the rows of a statement gave back in VisibilityArgument's form, and none for a statement
// without a row.
func KeepArgument(ctx context.Context, encoded []byte) error {
	if encoded == nil {
		return nil
	}
	reader, err := ArgumentViewer(encoded)
	if err != nil {
		return err
	}
	KeepReader(ctx, reader)
	return nil
}

// SeesEveryRow reports whether a read for viewer withholds no row, so it binds none of this
// file's clauses: the server's own viewer (model.ServerViewer), and an open viewer while no project
// is private, which reads every row as every caller did before projects could be private, whatever
// its Sees lists.
func SeesEveryRow(viewer model.Viewer) bool {
	return viewer.All || viewer.Open && !viewer.AnyPrivate
}

// EveryRowSeen is SeesEveryRow of the viewer that viewerParam binds.
func EveryRowSeen(viewerParam string) string {
	return `(` + ViewerFlag(viewerParam, "all") + ` or ` + ViewerFlag(viewerParam, "open") + ` and not ` + ViewerFlag(viewerParam, "private") + `)`
}

// ProjectClause passes a row of the project projectExpr names when the viewer sees that project.
func ProjectClause(projectExpr, viewerParam string) string {
	return clause("ProjectClause", fmt.Sprintf(`(%s or (%s::jsonb->'sees') ? (%s))`,
		ViewerFlag(viewerParam, "all"), viewerParam, projectExpr))
}

// EveryProjectClause passes when the supplied viewer sees every present project, independent of
// the request's row filtering and any as-of shadow. PostgreSQL runs the uncorrelated subquery once
// per statement.
func EveryProjectClause(viewerParam string) string {
	return clause("EveryProjectClause", `(`+ViewerFlag(viewerParam, "all")+` or (select
		not exists (select hp.key from public.projects hp except select unnest(array(select jsonb_array_elements_text(`+viewerParam+`::jsonb->'sees'))))))`)
}

// HiddenPrivateProjectClause passes when keyExpr names a present private project outside the
// supplied viewer's projects, independent of the request's row filtering and any as-of shadow.
func HiddenPrivateProjectClause(keyExpr, viewerParam string) string {
	return clause("HiddenPrivateProjectClause", `(not `+ViewerFlag(viewerParam, "all")+` and
		(select exists (select from public.projects hp where hp.key = given.asked and hp.visibility is distinct from 'public' and not coalesce(hp.key = any(given.seen), false))
			from (select (`+keyExpr+`)::text as asked, array(select jsonb_array_elements_text(`+viewerParam+`::jsonb->'sees')) as seen) given))`)
}

// HiddenProjectClause passes when keyExpr names a present project that is hidden from the viewer: a private one that an open
// viewer does not see, and any one that a viewer that is not open does not see.
func HiddenProjectClause(keyExpr, viewerParam string) string {
	return clause("HiddenProjectClause", `(case when `+ViewerFlag(viewerParam, "open")+` then `+HiddenPrivateProjectClause(keyExpr, viewerParam)+`
		else `+unseenProjectSQL(`array[`+keyExpr+`]`, viewerParam)+` end)`)
}

// OpenClause passes an open viewer: one that is not a restricted member, whatever its credential
// lists, which reads every row that belongs to no project and to no conversation, as every caller
// did before a project could be private. The server's own viewer is open.
func OpenClause(viewerParam string) string {
	return clause("OpenClause", ViewerFlag(viewerParam, "open"))
}

// SeesEveryRowClause is SeesEveryRow of the viewer that viewerParam binds.
func SeesEveryRowClause(viewerParam string) string {
	return clause("SeesEveryRowClause", `(`+ViewerFlag(viewerParam, "all")+` or `+ViewerFlag(viewerParam, "open")+` and not `+ViewerFlag(viewerParam, "private")+`)`)
}

// WorkflowWriterClause passes a run of a workflow when the viewer sees each project that actorExpr, the actor who wrote it,
// names.
func WorkflowWriterClause(actorExpr, viewerParam string) string {
	return clause("WorkflowWriterClause", `(`+SeesEveryRowClause(viewerParam)+`
		or to_jsonb((select case when given.actor->>'kind' = 'session' then array_remove(array_remove(array[given.actor->>'project',
			substring(given.actor->>'id' from '^legion-daemon:(.*)$'), substring(given.actor#>>'{act,session}' from '^legion-daemon:(.*)$')], null), '')
			else array[]::text[] end from (select (`+actorExpr+`)::jsonb as actor) given)) <@ (`+viewerParam+`::jsonb->'sees'))`)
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

// SessionClause passes a session, by id, when it is the viewer's own, and every session to an open
// viewer of a deployment that holds no private project.
//
// While a project is private, an open viewer is passed no session that a record of Dispatch puts in
// a project that the viewer does not see: a project the session wrote in (session_projects) or
// reached (session_reached_projects), or one that its own row names (agent_sessions: the project
// that the session belongs to, and each project that a credential of the session listed). Every
// other session that Dispatch has a record of passes, and no other does: one with a pair, or one
// that dispatch_session_recorded finds. A row that a migration made for a listed session is no such
// record. An id longer than store.MaxSessionIDBytes has no row to say what it used, so it does not
// pass either.
//
// A viewer that is not open is passed the agents of its own person alone: a session that no credential
// of another person used (agent_sessions.person), or whose newest tie names the person
// (SessionOfPersonSQL). A private project that the viewer does not see hides such a session too.
//
// While a project is private and session_projects_filled holds no row, no session passes but the
// viewer's own: a pair that hides a session can still be missing.
//
// The server's viewer, the viewer's own session and an open viewer of a deployment that holds no
// private project are answered in the statement's own SQL, which then reads no table. Every other
// row asks session_clause_visible once. Its declared cost keeps the statements that bind this clause
// on their indexes, which the same decision written into the statement does not
// (refs.TestBacklinkCountStatementReadsEveryArmThroughAnIndex).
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
// stays in place for indexed callers; a roster can read its project pairs once
// instead. It reads tables that are closed to a request, so it runs as their
// owner (store.OwnerReadsAccess), and gives back ids alone.
//
// It compares ids by their bytes (collate "C"). The database's own collation makes each comparison
// slower, and a roster of thousands of ids makes several for each id and table. The indexes
// session_projects_session_bytes, agent_sessions_id_bytes and session_reached_projects_session_bytes
// answer it. session_owners has no index by bytes, so its lookup keeps the collation of
// session_owners_pair: by bytes it would read the table for each id.
//
// rosterIDs holds the ids as one value that PostgreSQL reads once, before the tables. The plan for
// the ids at hand is then the plan for any others, so PostgreSQL keeps it (blockNodesAddressed in
// refs/node_loaders.go).
var RosterSessionsSQL = Marker + "SessionClause */ " + `
	with listed as materialized (
		select id collate "C" as id from unnest($1::text[]) as roster(id)
	), viewer as materialized (
		select session, person, sees, open_viewer, all_sessions, has_private,
			not all_sessions and case when has_private then
				exists (select 1 from session_projects_filled)
			else not open_viewer end as check_projects
		from (
			select $2::jsonb->>'session' as session, $2::jsonb->>'person' as person,
				case when jsonb_typeof($2::jsonb->'sees') = 'array' then $2::jsonb->'sees' else '[]'::jsonb end as sees,
				coalesce(($2::jsonb->>'open')::boolean, false) as open_viewer,
				coalesce(($2::jsonb->>'all')::boolean, false) as all_sessions,
				coalesce(($2::jsonb->>'private')::boolean, false) as has_private
		) flags
	), sees as materialized (
		select jsonb_array_elements_text(sees) as key from viewer
	), hidden_projects as materialized (
		select key from public.projects where visibility = 'private' and key not in (select key from sees)
	), placed as materialized (
		select id, recorded,
			case when used_keys is null then project_key in (select key from sees)
				else (select sees from viewer) ?& (used_keys || project_key) end as seen,
			(select not open_viewer from viewer) and exists (select from hidden_projects unseen where unseen.key = any(used_keys || project_key)) as hidden
		from (
			select session_id collate "C" as id, project_key, null::text[] as used_keys, true as recorded
			from public.session_projects
			where (select check_projects from viewer) and session_id collate "C" = any(` + rosterIDs + `)
			union all
			select id collate "C", project_key, target_project_keys, false
			from public.agent_sessions
			where (select check_projects from viewer) and id collate "C" = any(` + rosterIDs + `)
			union all
			select session_id collate "C", project_key, null::text[], false
			from public.session_reached_projects
			where (select check_projects from viewer) and session_id collate "C" = any(` + rosterIDs + `)
		) facts
	), tied as materialized (
		select id from (
			select id from listed
			where (select open_viewer and check_projects from viewer) and id not in (select id from placed where recorded)
			offset 0
		) unrecorded
		where exists (select 1 from public.session_owners owner where owner.session_id = unrecorded.id collate "default" offset 0)
			or id in (select id from placed) and (select exists (
				select from public.agent_sessions held where held.id = given.asked and (
					held.person is not null or held.project_key is not null or held.target_project_keys <> '{}'
					or held.used_without_list_by is not null
					or exists (select from public.events e where e.actor ->> 'kind' = 'session' and e.actor ->> 'id' = given.asked)
					or exists (select from public.events e where e.actor -> 'act' ->> 'session' = given.asked))
			) or exists (select from public.session_owners owned where owned.session_id = given.asked)
			from (select (id collate "default")::text as asked) given)
	), own as materialized (
		select listed.id from listed cross join viewer
		where viewer.check_projects and not viewer.open_viewer and (
			exists (select from public.agent_sessions used where used.id collate "C" = listed.id and used.person = viewer.person offset 0)
			or ` + SessionOfPersonSQL(`listed.id collate "default"`, "viewer.person") + `)
	)
	select listed.id from listed cross join viewer
	where viewer.all_sessions or listed.id = viewer.session
		or (viewer.open_viewer and not viewer.has_private)
		or (viewer.check_projects and case
			when viewer.open_viewer then octet_length(listed.id) <= ` + strconv.Itoa(store.MaxSessionIDBytes) + `
				and listed.id not in (select id from placed where not seen)
				and (listed.id in (select id from placed where recorded) or listed.id in (select id from tied))
			else listed.id in (select id from own) and (not viewer.has_private or listed.id not in (select id from placed where hidden)) end)`

const rosterIDs = `(select $1::text[])::text[]`

// SeenSessions answers which of the sessions ids viewer sees, by RosterSessionsSQL. The statement runs as the tables' owner:
// the policy of agent_sessions hides from a request the row that places an agent in a hidden project, and the policy of
// projects hides from a limited person that the project is there, so an agent that also worked in it would show.
func SeenSessions(ctx context.Context, q store.Queryer, ids []string, viewer model.Viewer) (map[string]bool, error) {
	return sessionsAsOwner(ctx, q, RosterSessionsSQL, ids, VisibilityArgument(viewer))
}

var signedInSessionsSQL = `select asked.id from unnest($1::text[]) asked(id) where ` + SessionOfPersonSQL("asked.id", "$2")

// SignedInSessions answers which of the sessions ids the person of viewer signed in to, with nobody else among the newest who
// did (SessionOfPersonSQL). A token that Dispatch made only names its agent, so what the Envoy listener says of that agent (its
// title, folder, machine and roles, and whether it runs) can be about somebody else's: a viewer who is not open is told it only
// of an agent of this answer. It asks also where ids names none, so an answer that shows no agent fails where one that shows an
// agent does.
func SignedInSessions(ctx context.Context, q store.Queryer, ids []string, viewer model.Viewer) (map[string]bool, error) {
	if viewer.Person == "" {
		return nil, nil
	}
	return sessionsAsOwner(ctx, q, signedInSessionsSQL, ids, viewer.Person)
}

func sessionsAsOwner(ctx context.Context, q store.Queryer, statement string, arguments ...any) (map[string]bool, error) {
	sessions := map[string]bool{}
	err := store.AsOwnerIn(ctx, q, store.OwnerReadsAccess, func(q store.Queryer) error {
		rows, err := q.Query(ctx, statement, arguments...)
		if err != nil {
			return err
		}
		var id string
		_, err = pgx.ForEachRow(rows, []any{&id}, func() error {
			sessions[id] = true
			return nil
		})
		return err
	})
	return sessions, err
}

// SessionContentClause passes a session whose whole conversation the viewer bound at viewerParam may
// read: the agent view's transcript, and each file and message of a conversation (PartyClause). It
// can hold whatever the session read.
//
//   - An open viewer is passed the sessions that SessionClause passes. A full member's credential
//     reaches a private project only when its list names it (CredentialCovers), and agent_sessions
//     keeps each project listed, so what the session's person sees does not count.
//   - A viewer that is not open is passed its own session, and otherwise only one that no
//     session_projects or session_reached_projects pair puts in a project the viewer does not see,
//     that is tied to the viewer's own person and to nobody else, and whose row in agent_sessions
//     names that person and no such project. The row alone is no proof: a token that Dispatch
//     made only names its agent. The viewer must also see
//     every project that its person sees, since a wider credential of the same person can have
//     served the session.
//
// The arms that read no table are SessionClause's. Every other row asks session_content_visible
// once, whose declared cost serves as session_clause_visible's does.
func SessionContentClause(sessionExpr, viewerParam string) string {
	return clause("SessionContentClause", fmt.Sprintf(`(%[3]s or (%[1]s) = %[2]s::jsonb->>'session'
		or (%[4]s and not %[5]s)
		or session_content_visible((%[1]s), %[2]s::jsonb))`,
		sessionExpr, viewerParam, ViewerFlag(viewerParam, "all"), ViewerFlag(viewerParam, "open"),
		ViewerFlag(viewerParam, "private")))
}

// AddressedSessionClause passes a viewer that is not open an agent that it may write to and whose answers it then reads: an
// agent that SessionClause passes, and each other one of which a login named a project that the viewer sees, as the delivery
// asks it (SessionLoginClause). A private project that the viewer does not see hides the agent. Like SessionContentClause it
// passes no viewer that sees less than its person, since an answer can hold whatever the person may see. An open viewer is
// passed nothing: SessionClause says all for it.
func AddressedSessionClause(sessionExpr, viewerParam string) string {
	return clause("AddressedSessionClause", `(not `+ViewerFlag(viewerParam, "open")+` and (select coalesce((
			public.session_clause_visible(reader.asked, reader.viewer, reader.filled)
			or exists (select from public.agent_sessions used where used.id = reader.asked and used.target_project_keys && reader.sees offset 0)
				and (not reader.private or reader.filled and not exists (
					select from (
						select placed.project_key from public.session_projects placed where placed.session_id = reader.asked
						union all
						select reached.project_key from public.session_reached_projects reached where reached.session_id = reader.asked
						union all
						select unnest(used.target_project_keys || used.project_key) from public.agent_sessions used where used.id = reader.asked
					) held
					join public.projects hidden on hidden.key = held.project_key and hidden.visibility = 'private'
					where not (held.project_key = any(reader.sees))
					offset 0))
			) and not exists (
				select 1 from public.projects seen
				left join public.people viewer_person on viewer_person.email = reader.person
				where not (seen.key = any(reader.sees)) and (seen.owner = reader.person
					or exists (select 1 from public.project_access listed
						where listed.project_key = seen.key and listed.principal_kind = 'person' and listed.principal = reader.person offset 0)
					or exists (select 1 from public.project_access listed
						join public.access_group_members member on member.group_name = listed.principal
						where listed.project_key = seen.key and listed.principal_kind = 'group' and member.person = reader.person offset 0)
					or (seen.visibility = 'public' and viewer_person.member_kind = 'full'))
				offset 0
			), false)
			from (select given.asked, given.viewer, coalesce((given.viewer->>'private')::boolean, false) as private, given.viewer->>'person' as person,
				array(select jsonb_array_elements_text(given.viewer->'sees')) as sees, exists (select from public.session_projects_filled offset 0) as filled
				from (select (`+sessionExpr+`)::text as asked, `+viewerParam+`::jsonb as viewer) given offset 0) reader))`)
}

func roleProjectsSQL(roleExpr string) string {
	keys := store.RoleProjectKeysSQL("claim.role")
	return `(select array[` + strings.Join(keys[:], ", ") + `] from (select (` + roleExpr + `) as role) claim)`
}

// RoleProjectClause passes the project key keyExpr gives - one that a role's name gives
// (roleProjectsSQL reads them off the name) - unless it is a project that is hidden from the viewer
// (HiddenProjectClause). A null key and a key no project holds pass, and for a viewer that sees every
// row the clause is true before it reads a project (R9).
//
// RoleClause splices it beside the role's held_by holders, and the api's list of agents asks it of
// the roles in the Envoy listener's answer. A route's reach and a delivery go by ReadsDelivery, which
// also refuses a key that no project holds.
func RoleProjectClause(keyExpr, viewerParam string) string {
	return clause("RoleProjectClause",
		`(`+EveryRowSeen(viewerParam)+` or not `+HiddenProjectClause(keyExpr, viewerParam)+`)`)
}

// RoleClause passes a role, by name, to no viewer but the server's when the name gives a project
// that is hidden from the viewer (RoleProjectClause over each of roleProjectsSQL), whether or not a
// session holds it. Any other role it passes to a viewer when a session that holds
// it now (its held_by tuple not retracted since) passes SessionClause for that viewer, and the person of a viewer who is not
// open signed in to it, since the listener says who holds a role. Such a role passes to an
// open viewer as well when no session that holds it now fails SessionClause, a role nobody holds
// included. To a viewer who is not open it passes a role whose name gives a project that they see as well: that tells them
// nothing of who holds it. So a role held only by sessions of a private project the viewer does not see reaches no
// viewer that may not read one of them, and a role one of whose holders the viewer may read reaches
// it, the hidden holder staying hidden wherever holders are listed. A deployment that holds no
// private project skips the read of the role's project and the open viewer's read of the holders:
// SessionClause then passes every session to it (R9). Whether every holder is hidden is asked of the
// tables' owner (dispatch_role_held_hidden): to a request, a role that only hidden sessions hold
// looks like one that nobody holds.
func RoleClause(roleExpr, viewerParam string) string {
	holder := `exists (
			select 1 from graph_tuples holder
			where holder.from_kind = 'role' and holder.from_id = (` + roleExpr + `) and holder.kind = 'held_by'
				and holder.to_kind = 'session' and holder.asserted
				and not exists (
					select 1 from graph_tuples later
					where later.from_kind = holder.from_kind and later.from_id = holder.from_id
						and later.kind = holder.kind and later.to_kind = holder.to_kind
						and later.to_id = holder.to_id and later.seq > holder.seq
					offset 0)
				and ` + SessionClause("holder.to_id", viewerParam) + `
				and (` + ViewerFlag(viewerParam, "all") + ` or ` + ViewerFlag(viewerParam, "open") + `
					or ` + SessionOfPersonInRequestSQL("holder.to_id", ViewerPerson(viewerParam)) + `)
			offset 0)`
	return clause("RoleClause", fmt.Sprintf(`(%[1]s
		or (%[6]s
			and ((%[2]s and (not %[3]s or not %[4]s)) or %[5]s or not %[2]s and exists (
				select from unnest(%[7]s) named(key) where %[8]s offset 0))))`,
		ViewerFlag(viewerParam, "all"), ViewerFlag(viewerParam, "open"), ViewerFlag(viewerParam, "private"),
		`(select coalesce(not bool_or(public.session_clause_visible(holder.to_id, given.reader, record.filled)), false)
			from (select (`+roleExpr+`)::text as asked, `+viewerParam+`::jsonb as reader) given cross join (select exists (select from public.session_projects_filled) as filled) record
			cross join public.graph_tuples holder
			where holder.from_kind = 'role' and holder.from_id = given.asked and holder.kind = 'held_by' and holder.to_kind = 'session' and holder.asserted
				and not exists (select from public.graph_tuples later where later.from_kind = holder.from_kind and later.from_id = holder.from_id
					and later.kind = holder.kind and later.to_kind = holder.to_kind and later.to_id = holder.to_id and later.seq > holder.seq))`, holder, `(`+EveryRowSeen(viewerParam)+` or not exists (
				select from unnest(`+roleProjectsSQL(roleExpr)+`) named(key)
				where not `+RoleProjectClause("named.key", viewerParam)+` offset 0))`, roleProjectsSQL(roleExpr), ProjectClause("named.key", viewerParam)))
}

// PartyClause passes a conversation that belongs to no project, by its parties ("person:<login>",
// "session:<id>"), when the viewer's own person or session is a party, or the viewer is open, or
// a session is a party, and every session party passes both SessionClause and
// SessionContentClause, or AddressedSessionClause in a conversation that a viewer who is not open began
// or holds with its own agent. A party "reader:session:<id>" excuses that session from seeing the others
// (CommentPartiesSQL); it is no party itself, and the session's person is not excused.
// Every such conversation is a session's content: a file of its conversation
// and that file's node, an ask or a comment on such a file, and a direct message to or from it with
// every reply under it. What a session writes there can hold whatever it read, which no rule over
// what it wrote bounds, so each session party is held to the rule the live agent view keeps for the
// session's transcript too. The content rule only narrows (SessionClause still holds), and the
// agents list, whose rows carry no content, keeps SessionClause alone (K6). An open viewer of a
// deployment that holds no private project passes SessionContentClause for every session in its
// SQL's own `open and not private` arm, as it passes SessionClause, so it reads every conversation
// as before (R9). A viewer that is not open reads what its own person wrote to an agent, and what came
// back, as long as it may write to that agent (AddressedSessionClause). A session that its own person
// alone proved and used it reads whole, as its agent view watches it: the session's files and their nodes, whose
// parties are the session alone, and its conversation, with what another agent wrote there that the
// viewer may write to. Once another person uses the session, each of them reads it as one that nobody holds.
//
// A conversation that names no party - null parties, a direct post that no row
// holds, or an empty list - says nothing of who may read it: it passes an open viewer while no
// project is private, as every conversation did before one could be (R9), and no viewer but the
// server's once one is. A node of the graph store that names neither a project nor parties has a
// rule of its own (StoreNodeClause); the reads of references show one that stands on another node to
// a reader of every project alone.
//
// A full member's sessions are the same under both rules for a session, so SessionContentClause alone
// judges each agent for them.
//
// A switch to private does not wait for such a conversation: a deployment runs `envoy-dispatch
// census --store` before its first project turns private, and backfills the graph store where the
// census finds one.
func PartyClause(partiesExpr, viewerParam string) string {
	return clause("PartyClause", fmt.Sprintf(`(%[2]s
		or ((('person:' || (%[4]s::jsonb->>'person')) = any(%[1]s)
				or ('session:' || (%[4]s::jsonb->>'session')) = any(%[1]s)
				or (%[3]s and (not %[6]s or coalesce(cardinality(%[1]s), 0) > 0))
				or (not %[3]s and exists (
					select 1 from unnest(%[1]s) party
					where party like 'session:%%'
					offset 0)))
			and not exists (
				select 1 from unnest(%[1]s) party
				where party like 'session:%%'
					and not coalesce(party <> ('session:' || (%[4]s::jsonb->>'session')) and ('reader:session:' || (%[4]s::jsonb->>'session')) = any(%[1]s), false)
					and not (%[7]s and (%[3]s or %[5]s))
					and not (not %[3]s and (coalesce(('person:' || (%[4]s::jsonb->>'person')) = any(%[1]s), false) or exists (
						select 1 from unnest(%[1]s) own
						where own like 'session:%%' and own <> party and %[9]s
						offset 0)) and %[8]s)
				offset 0)))`,
		partiesExpr, ViewerFlag(viewerParam, "all"), ViewerFlag(viewerParam, "open"), viewerParam,
		SessionClause("substr(party, 9)", viewerParam), ViewerFlag(viewerParam, "private"),
		SessionContentClause("substr(party, 9)", viewerParam), AddressedSessionClause("substr(party, 9)", viewerParam),
		SessionContentClause("substr(own, 9)", viewerParam)))
}

func readsAsAgent(actor model.Actor) bool {
	return actor.Kind != "user" || actor.Act != nil && !startedAtSignIn(actor)
}

func startedAtSignIn(actor model.Actor) bool {
	act, credential := actor.Act, actor.Credential
	return act.Agent == model.ActAgentCommandBar && act.TokenID == "" && act.Session == "" &&
		credential != nil && credential.TokenID == "" && credential.Session == "" && len(credential.Projects) == 0
}

func visibilityCredentialOf(actor model.Actor) (visibilityCredential, error) {
	if actor.Credential == nil {
		return visibilityCredential{}, ErrUnresolvedActor
	}
	credential := visibilityCredential{
		Broker: actor.Credential.Session != "",
		Agent:  readsAsAgent(actor),
		Listed: actor.Credential.Projects,
		Lost:   actor.Credential.LostEveryProject(),
	}
	if lost := actor.Credential.LostProjects; len(lost) > 0 {
		credential.Issued = slices.Concat(actor.Credential.Projects, lost)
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
	if project, daemon := DaemonProject(actor.Credential); daemon {
		credential.Own = &project
	}
	return credential, nil
}

// Resolve answers what actor may see, in one read of VisibleProjectsSQL. actor is the request's
// caller as OptionalActor resolved it, with its credential: one that carries none is refused with
// ErrUnresolvedActor before any read. The person is a browser's login or the person an agent
// credential acts for; a broker token is the credential whose session the broker proved; the list
// is the credential's Projects. A caller is a browser when it is a person at their own sign-in: one
// acting with no agent, or a run of the command bar started there, which no token, session or list
// bounds. A person-scope token acting for its person (ActingPerson) is a user that carries an act,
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
// does not name or that the person it acts for does not see. Each write check of internal/dispatch/api asks it with the visibility of the
// project that the write names.
//
// Under a context that carries a span (WithSpan), the call is inside it, refused or not.
func Resolve(ctx context.Context, q store.Queryer, actor model.Actor) (model.Viewer, error) {
	defer Span(ctx)()
	credential, err := visibilityCredentialOf(actor)
	if err != nil {
		return model.Viewer{}, err
	}
	viewer := model.Viewer{AtOwnSignIn: AtOwnSignIn(actor), Issued: credential.Issued}
	if credential.Person != nil {
		viewer.Person = *credential.Person
	}
	if credential.Session != nil {
		viewer.Session = *credential.Session
	}
	var held bool
	if err := q.QueryRow(ctx, VisibleProjectsSQL, credential.Person, credential.Broker, credential.Agent, credential.Listed, credential.Lost, credential.Own).
		Scan(&viewer.Sees, &viewer.Restricted, &viewer.AnyPrivate, &held); err != nil {
		return model.Viewer{}, fmt.Errorf("resolve what the caller sees: %w", err)
	}
	if held {
		viewer.Lists = credential.Listed
	}
	if credential.Agent {
		viewer.LoginProjects = append([]string{}, credential.Listed...)
	}
	viewer.Open = !viewer.Restricted
	return viewer, nil
}

type spanKey struct{}

// WithSpan is ctx under which every Resolve and every Span calls begin as it starts and the end
// begin answered as it ends, so a caller that measures the reads that decide what it sees reaches
// the ones other packages make for it. begin is given the context of that call, not ctx: what it
// measures into is found there, and work that dropped it from its context is measured into nothing.
func WithSpan(ctx context.Context, begin func(context.Context) (end func())) context.Context {
	return context.WithValue(ctx, spanKey{}, begin)
}

// Span begins the span ctx carries (WithSpan), for a read of another package's own that decides
// what its caller sees, and answers its end. Under a context that carries none, both do nothing.
func Span(ctx context.Context) (end func()) {
	if begin, carried := ctx.Value(spanKey{}).(func(context.Context) func()); carried {
		return begin(ctx)
	}
	return func() {}
}

// ResolvesAlike is whether Resolve reads a and b as one caller: the same kind, id and names
// (model.Actor.SameCredential), a credential on both or on neither, the same list, the same lost
// projects, a broker's session on both or on neither, the same project of a Legion daemon or none
// (DaemonProject), and a browser, as Resolve tells one from an agent, on both or on neither.
func ResolvesAlike(a, b model.Actor) bool {
	if !a.SameCredential(b) || readsAsAgent(a) != readsAsAgent(b) || (a.Credential == nil) != (b.Credential == nil) {
		return false
	}
	if a.Credential == nil {
		return true
	}
	ofA, _ := DaemonProject(a.Credential)
	ofB, _ := DaemonProject(b.Credential)
	return slices.Equal(a.Credential.Projects, b.Credential.Projects) && slices.Equal(a.Credential.LostProjects, b.Credential.LostProjects) &&
		(a.Credential.Session == "") == (b.Credential.Session == "") && ofA == ofB
}

// CallerKey is a text that two callers share only where Resolve reads them as one caller (ResolvesAlike).
func CallerKey(caller model.Actor) string {
	credential := cmp.Or(caller.Credential, &model.Credential{})
	visibility, err := visibilityCredentialOf(caller)
	key, _ := json.Marshal([]any{
		caller.Kind, caller.ID, caller.Owner, caller.Service, caller.Act != nil,
		caller.Credential != nil, credential.Projects, credential.Session != "",
		visibility, err != nil,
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
	var held bool
	if err := q.QueryRow(ctx, VisibleProjectsSQL, person, false, false, []string(nil), false, nil).
		Scan(&viewer.Sees, &viewer.Restricted, &viewer.AnyPrivate, &held); err != nil {
		return model.Viewer{}, fmt.Errorf("resolve what a recorded author sees: %w", err)
	}
	viewer.Open = !viewer.Restricted
	return viewer, nil
}
