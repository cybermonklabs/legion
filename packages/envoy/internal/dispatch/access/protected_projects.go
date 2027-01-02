package access

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/accessrule"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// HiddenProjectsCTE is the with query hidden_projects, the projects that are private or being prepared to be private.
// A statement that holds ProtectedProjectsSQL names it once, so that it reads them once for all of its rows. A request under the row policies finds no hidden project in it, so a statement with it runs on the server's own pool.
const HiddenProjectsCTE = Marker + `HiddenProjectsCTE */ hidden_projects as materialized (
		select p.key from public.projects p where ` + store.HiddenProjectSQL + `
	)`

// LimitedPeopleCTE is the with query limited_people, the people who are limited members. A statement that holds
// LoginProjectsSQL names it once. It reads the people once, and holds no row while no limited member exists.
const LimitedPeopleCTE = Marker + `LimitedPeopleCTE */ limited_people as materialized (
		select limited.email, limited.member_kind from public.people limited where limited.member_kind is distinct from 'full'
	)`

// ProtectedProjects is the answer of ProtectedProjectsSQL and LoginProjectsSQL for one item.
type ProtectedProjects struct {
	// Keys is the hidden projects that protect the item, sorted by bytes.
	Keys []string
	// Undecided says that the item's row does not name all of its projects yet. Keys holds those that it names.
	Undecided bool
	// Login is nil where the item carries no words of a limited member. Otherwise only a login that names one of these projects
	// gets the item: the project in which it stands, or, where it stands in none, those that each limited member behind it sees,
	// sorted by bytes.
	Login []string
	// Own is the Login of the item for each session whose own words it carries beside its writer's, such as the one that asked
	// the question that the item answers: as the others' words decide.
	Own map[string][]string
}

// For is p for a copy that goes to session alone, which has its own words already.
func (p ProtectedProjects) For(session string) ProtectedProjects {
	if login, own := p.Own[session]; own {
		p.Login = login
	}
	return p
}

// ProtectedProjectsSQL is two columns, the Keys and the Undecided of ProtectedProjects, of an item whose protection is
// stored in the given columns: its project, its owner where it has no project, its second projects and those of the
// words that it copied. A row for readers of every project (store.EveryProjectTarget) is protected by each hidden one.
func ProtectedProjectsSQL(project, owner, targets, copied string) string {
	return fragment("ProtectedProjectsSQL", fmt.Sprintf(`array(
			select hidden.key from hidden_projects hidden
			where hidden.key = %[1]s or hidden.key = any(%[3]s || %[4]s) or '`+store.EveryProjectTarget+`' = any(%[3]s || %[4]s)
			order by hidden.key collate "C"
		), (%[1]s is null and %[2]s is null or %[3]s is null or %[4]s is null
			or array_position(%[3]s || %[4]s, null) is not null or '`+store.NobodyTarget+`' = any(%[3]s || %[4]s))`,
		project, owner, targets, copied))
}

// WriterLoginsSQL is the logins, a text[], of the people behind an item: the user that actor, a stored model.Actor, names, or
// the owner of the session that it names, and those of cause, the stored model.Actor.CausedBy. It names nobody for an item
// behind which nobody stands, such as one of a service.
func WriterLoginsSQL(actor, cause string) string {
	return fragment("WriterLoginsSQL", fmt.Sprintf(`(array[public.user_threads_login(
			case when %[1]s->>'kind' = 'user' then %[1]s->>'id' else %[1]s->>'owner' end)] || %[2]s)`, actor, cause))
}

// LoginProjectsSQL is one column, the Login of ProtectedProjects, of an item that stands in the project that the expression
// project gives, null for none, and that the people of logins (WriterLoginsSQL) wrote. An item of no project goes by the
// projects that all of the limited members among them see.
func LoginProjectsSQL(logins, project string) string {
	return fragment("LoginProjectsSQL", fmt.Sprintf(`(
			select case when %[2]s is not null then array[%[2]s] else array(
				select seen.key from public.projects seen
				where not exists (
					select from limited_people limited
					where limited.email = any(writers.emails) and (`+accessrule.PersonSeesProjectSQLIn("public.", "limited.email", "limited.member_kind", "seen")+`) is not true)
				order by seen.key collate "C") end
			from (select array_agg(limited.email) as emails from limited_people limited where limited.email = any(%[1]s)) writers
			where writers.emails is not null)`, logins, project))
}

// ShownJoin joins shown to an item, with authors, a jsonb[] of the stored model.Actor behind the words that the item shows
// beside its writer's. Each of authors is an expression for some of them, a jsonb[] that is null, or holds null, where the
// item shows no such words. While no limited member exists, shown holds null and the statement reads none of the
// expressions. A statement that holds it names LimitedPeopleCTE.
func ShownJoin(authors ...string) string {
	return fragment("ShownJoin", `left join lateral (
			select `+strings.Join(authors, ` || `)+` as authors where exists (select from limited_people) offset 0
		) shown on true`)
}

// WordsSQL is the jsonb[] of the stored model.Actor behind the words of a post, of which id, a text, author and editedAt are
// expressions: its author, and who changed the words last, with the people behind that change. edited is the type of the
// events that tell of such a change. For a comment the changes of the message with its id count too. Of the changes only those
// before the event whose id the expression before gives count, and all where before is null.
func WordsSQL(id, author, editedAt, edited, before string) string {
	type change struct{ of, function string }
	changes := []change{{edited, "dispatch_ask_event_keys"}}
	if edited == model.CommentEdited.Type() {
		changes = []change{{edited, "dispatch_comment_state_event_keys"}, {model.MessageEdited.Type(), "dispatch_message_state_event_keys"}}
	}
	reads := make([]string, len(changes))
	for index, change := range changes {
		reads[index] = `select edited.id, edited.actor, edited.caused_by from (
					select one.id, one.type, one.actor, one.caused_by from events one
					where one.id = any(array(select found.id from public.` + change.function + `(array[` + id + `]) found)) offset 0) edited
				where edited.type = '` + change.of + `' and edited.id < coalesce(` + before + `, 9223372036854775807)`
	}
	return fragment("WordsSQL", `(array[`+author+`] || case when `+editedAt+` is not null then (
			select array[edit.actor] || array(select jsonb_build_object('kind', 'user', 'id', cause.login) from unnest(edit.caused_by) cause (login))
			from (
				`+strings.Join(reads, `
				union all
				`)+`
				offset 0
			) edit
			order by edit.id desc limit 1) end)`)
}

// AnsweredSQL is WordsSQL of the post that a message answers, whose id, a text, the expression postID gives.
func AnsweredSQL(postID, before string) string {
	return fragment("AnsweredSQL", `(select `+WordsSQL(`answered.id::text`, `answered.author`, `answered.edited_at`, `comment.edited`, before)+`
				from comments answered where answered.id::text = `+postID+`)`)
}

// OthersLoginsSQL is the logins of the people behind authors, a jsonb[] of stored model.Actor, but for what the session of
// the id session, a text expression, wrote itself. A token can name a session that is not its owner's, so words that are
// stored for a session count as its own only under the person to whom it is tied (SessionOfPersonSQL).
func OthersLoginsSQL(authors, session string) string {
	return fragment("OthersLoginsSQL", authorsLoginsSQL(authors, `
			where (other.author->>'kind' = 'session' and other.author->>'id' = `+session+`
				and `+SessionOfPersonSQL(`other.author->>'id'`, `public.user_threads_login(other.author->>'owner')`)+`) is not true`))
}

func authorsLoginsSQL(authors, where string) string {
	return `array(select unnest(` + WriterLoginsSQL("other.author", "'{}'::text[]") + `) from unnest(` + authors + `) other (author)` + where + `)`
}

// LoginsSQL is two columns, the Login and the Own of ProtectedProjects, of an item that stands in project (LoginProjectsSQL)
// and shows the words of ShownJoin. writers is the logins of the people who wrote the item (WriterLoginsSQL), and replaced
// those behind an older answer that the item carries beside its own.
func LoginsSQL(writers, replaced, project string) string {
	return fragment("LoginsSQL", LoginProjectsSQL(writers+` || `+authorsLoginsSQL(`shown.authors`, ``)+` || `+replaced, project)+`,
		       (select jsonb_object_agg(own.author->>'id', `+LoginProjectsSQL(writers+` || `+OthersLoginsSQL(`shown.authors`, `own.author->>'id'`), project)+`)
		        from unnest(shown.authors) own (author) where own.author->>'kind' = 'session')`)
}

// LoginClause passes an item that people of logins (WriterLoginsSQL) wrote in the project that the expression project gives,
// null for none. It fails one of a limited member to an agent whose credential lists none of the projects of its
// LoginProjectsSQL, also while no project is private. A statement that holds it names LimitedPeopleCTE.
func LoginClause(logins, project, viewerParam string) string {
	listed := viewerParam + `::jsonb->'login'`
	return clause("LoginClause", `case when jsonb_typeof(`+listed+`) = 'array'
		then coalesce((`+listed+`) ?| `+LoginProjectsSQL(logins, project)+`, true) else true end`)
}

// LoginEntry is the entry of contracts.ProtectedProjectsField that says Login, beside the Keys, and no entry where the item
// has none.
func (p ProtectedProjects) LoginEntry() native.LoginEntry {
	if p.Login == nil {
		return ""
	}
	return native.NewLoginEntry(p.Login, len(p.Keys))
}

// OnTopic is what p says on a copy for a topic, whose readers the topic's own project decides: none of Keys. A copy that
// stands in another project than its item names that project in wakes, and every other copy gives an empty one.
func (p ProtectedProjects) OnTopic(wakes string) ProtectedProjects {
	if p.Login != nil && wakes != "" {
		return ProtectedProjects{Login: []string{wakes}}
	}
	return ProtectedProjects{Login: p.Login}
}

// Protects says whether a copy of the item names a project that decides who gets it.
func (p ProtectedProjects) Protects() bool { return len(p.Keys) > 0 || p.Login != nil }

// AddTo is event, the JSON object of an event with at least one member, with Keys and then LoginEntry as its member
// contracts.ProtectedProjectsField. An event that nothing protects stays as it is.
func (p ProtectedProjects) AddTo(event string) string {
	if !p.Protects() {
		return event
	}
	entries := p.Keys
	if entry := p.LoginEntry(); entry != "" {
		entries = append(slices.Clip(entries), string(entry))
	}
	encoded, _ := json.Marshal(entries)
	return strings.TrimSuffix(event, "}") + `,"` + contracts.ProtectedProjectsField + `":` + string(encoded) + "}"
}
