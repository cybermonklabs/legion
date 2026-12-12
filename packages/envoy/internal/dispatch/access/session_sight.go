package access

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A session's sight: whether Dispatch may send a session an event of a project. It is the
// package's one rule read from the session's side: what the people the session acts for see,
// narrowed by the list of its credential, which is the most its agent may be shown: the list its
// listener names for it, else the list of the latest-expiring broker-issued token that proved it,
// expired since or not. The outbox asks it of every session an event reaches on its own subject,
// of a role's holder before a forward, of the holder a kept copy is handed to and of the session a
// held fallback copy is bound for (outbox: destinations.withheld, withholdUnseenHolders,
// withholdFromUnseenHolder, fallbackSight).

// listedProjectsSQL is the listener record's projection (route_roster_session_projects: each
// session whose listener lists its credential's projects, by id, to that list) while the stored
// answer it projects has not passed its expires_at, and null once it has: a record past it is a
// listener answer nobody has asked again, whose lists may be older than a session's credential is,
// so it is no list at all, as SessionContentClause reads it. Its tables are named by their schema,
// so session_content_visible, whose body reads it (sessionContentFunctionBody), reads them
// whatever its caller's search_path, and SessionSeesProjectClause reads the same text.
const listedProjectsSQL = `(select listener.projects from public.route_roster_session_projects listener join public.route_roster roster on roster.id = listener.id where listener.id = true and roster.expires_at > now())`

// SessionSeesProjectClause passes the project row projectAlias names to the session sessionExpr
// names when that session may be shown it:
//
//   - The person limit. Every person the session is tied to (session_owners: the people its proved
//     writes and its broker-issued tokens acted for) sees the project (store.PersonSeesProjectSQL),
//     a tied login no people row holds reading as a full member, as a broker token's person reads
//     in VisibleProjectsSQL and as store.RecordReachedProjects reads the people tied to a session.
//     A session tied to two people is shown what both see. A limited member's person sees only the
//     projects it is listed on, public ones included, so this limit alone bounds what a limited
//     member's session is shown.
//   - The credential limit, which decides only which private projects the session is shown, every
//     public project being covered whatever a list names. Where the session's listener record
//     (listedProjectsSQL) lists the session's projects, that list covers the project as
//     CredentialCovers says, every public project and the private ones it names. Where it lists
//     none - a session stopped or gone, which the listener's answer no longer holds, among them -
//     the list of the latest-expiring broker-issued token that proved the session
//     (session_token_projects, RecordTokenProjects) covers it the same way, whether a person is
//     tied to the session or not and whether or not that token has expired since.
//     A session with neither list is a credential that lists none, which is covered for the public
//     projects alone.
//
// So a list decides only which private projects a session is shown (SightListSQL), and with no
// project private and no limited member every session is shown every project, as before a
// project could be private.
//
// It answers true or false, never NULL (clause), so its negation fails closed too.
func SessionSeesProjectClause(sessionExpr, projectAlias string) string {
	return clause("SessionSeesProjectClause", fmt.Sprintf(`(%[1]s
		and (%[3]s.visibility = 'public'
			or case when jsonb_typeof(%[4]s -> (%[2]s)) = 'array'
				then (%[4]s -> (%[2]s)) ? %[3]s.key
				else coalesce((select %[3]s.key = any(recorded.projects) from session_token_projects recorded where recorded.session_id = %[2]s), false)
			end))`,
		everyTiedPersonSees(sessionExpr, projectAlias), sessionExpr, projectAlias, listedProjectsSQL))
}

// everyTiedPersonSees is SessionSeesProjectClause's person limit: no person the session
// sessionExpr names is tied to (session_owners) fails to see the project row projectAlias names
// (store.PersonSeesProjectSQL), a tied login no people row holds reading as a full member. A
// session tied to nobody passes it.
func everyTiedPersonSees(sessionExpr, projectAlias string) string {
	return fmt.Sprintf(`not exists (
			select 1 from session_owners tied
			left join people tied_person on tied_person.email = tied.login
			where tied.session_id = %[1]s
			  and not coalesce(%[2]s, false)
			offset 0)`,
		sessionExpr, store.PersonSeesProjectSQL("tied.login", "coalesce(tied_person.member_kind, 'full')", projectAlias))
}

// SightListSQL is two boolean columns of a select, for the session sessionExpr names over the
// project row projectAlias names. The first is whether that pair's verdict of
// SessionSeesProjectClause can depend on a listener list: a list decides only which private
// projects a session is shown, and never past the person limit, so it can where the project is
// private and every person the session is tied to sees it, and nowhere else. The second is whether
// the stored listener record (route_roster) holds an answer that has not passed its expires_at; a
// silence the API stored for a listener that did not answer lists no session, so it is no answer.
// The clause reads a record past its expires_at as no list at all, and read in the clause's own
// statement, on its one now(), the second column says whether the clause had a list to read, so it
// needs no margin: a reader whose verdict of a pair depends on a list and finds the record expired
// refreshes it and reads again before it judges that pair (SightListUnread).
func SightListSQL(sessionExpr, projectAlias string) string {
	return fragment("SightListSQL", fmt.Sprintf(`%[1]s.visibility = 'private' and %[2]s,
		coalesce((select answered and expires_at > now() from route_roster), false)`,
		projectAlias, everyTiedPersonSees(sessionExpr, projectAlias)))
}

// SightMayWithholdSQL is whether SessionSeesProjectClause can answer false for any session over
// the project row projectAlias names, a left-joined row that is all null included: the project is
// private, or a person is a limited member (member kind restricted), whose person sees only the
// projects it is listed on. With neither, every session sees the project: each person tied to a
// session is a full member, who sees every public project, and a list decides only which private
// projects a session is shown. It is true or false, never null. A reader that judges many sessions
// at once reads it beside what it reads already, so where it is false it reads no session's sight
// at all (the outbox's fallback pass, loadFallbackEvents).
func SightMayWithholdSQL(projectAlias string) string {
	return fragment("SightMayWithholdSQL", fmt.Sprintf(`(coalesce(%[1]s.visibility = 'private', false)
		or exists (select 1 from people limited where limited.member_kind = 'restricted'))`, projectAlias))
}

// AnySightMayWithholdSQL reports whether a project is private or a member is limited.
// It returns a boolean even when no project exists.
// The outbox reads it beside its event rows, so the public issue-mask path adds no statement.
// deliverymask.Readers.MayHide reads it once per pass too.
func AnySightMayWithholdSQL() string {
	return fragment("AnySightMayWithholdSQL", `(exists (select 1 from projects where visibility = 'private')
		or exists (select 1 from people where member_kind = 'restricted'))`)
}

// SessionSightSQL is ReadSessionSight's one statement: a row for each pair of a session of $1 and
// a project row of $2, with whether the session sees the project (SessionSeesProjectClause) beside
// SightListSQL's two columns for that pair. A key no project row holds pairs with no session.
var SessionSightSQL = fragment("SessionSightSQL", `select p.key, s.id, `+
	SessionSeesProjectClause("s.id", "p")+`, `+SightListSQL("s.id", "p")+`
	from projects p
	cross join unnest($1::text[]) as s(id)
	where p.key = any($2::text[])`)

// SessionSight is what one read of sessions' sight answers (ReadSessionSight), which its reader
// judges each pair of a session and a project by (Verdict). Sees is, for each project key, the
// sessions that see it (SessionSeesProjectClause). ListExpired is, for each project key, the
// sessions whose verdict of it could depend on a listener list while the stored listener record
// held no answer that had not expired (SightListSQL), so the clause judged that pair by the
// session's ties and its token's recorded list alone. A reader with no listener to ask again,
// which lists nothing, judges by the record as it stands and clears ListExpired where it reads the
// sight.
type SessionSight struct {
	Sees        map[string]map[string]bool
	ListExpired map[string]map[string]bool
}

// SightVerdict is what a read of sessions' sight answers of one pair of a session and a project
// (SessionSight.Verdict).
type SightVerdict int

const (
	// SightHidden is a session that may not be shown the project. It is the zero verdict, so a
	// pair the read marked nothing for reads as hidden.
	SightHidden SightVerdict = iota
	// SightSees is a session that may be shown the project.
	SightSees
	// SightListUnread is a pair whose verdict rests on a listener list the read could not read
	// (SessionSight.ListExpired), whatever the clause answered by the session's ties and its
	// token's recorded list alone. It is no verdict: its reader refreshes the stored listener
	// record and reads again, and judges by nothing that rests on that list while the pair still
	// reads so.
	SightListUnread
)

// Verdict is the sight's verdict on session over project: SightListUnread where that pair's
// verdict rests on a listener list of an expired record, else SightSees where the session sees
// the project, else SightHidden.
func (s SessionSight) Verdict(session, project string) SightVerdict {
	switch {
	case s.ListExpired[project][session]:
		return SightListUnread
	case s.Sees[project][session]:
		return SightSees
	}
	return SightHidden
}

// ReadSessionSight answers, in one statement (SessionSightSQL), which of sessions see which of
// projects, and which of those verdicts depended on a list of a listener record that had expired.
// A session or a project it names no pair for sees, or is seen by, nothing. With no session or no
// project it reads nothing, and no verdict depends on a list.
func ReadSessionSight(ctx context.Context, q store.Queryer, sessions, projects []string) (SessionSight, error) {
	sight := SessionSight{Sees: map[string]map[string]bool{}, ListExpired: map[string]map[string]bool{}}
	if len(sessions) == 0 || len(projects) == 0 {
		return sight, nil
	}
	rows, err := q.Query(ctx, SessionSightSQL, sessions, projects)
	if err != nil {
		return SessionSight{}, fmt.Errorf("read which sessions see which projects: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var project, session string
		var sees, depends, fresh bool
		if err := rows.Scan(&project, &session, &sees, &depends, &fresh); err != nil {
			return SessionSight{}, fmt.Errorf("read which sessions see which projects: %w", err)
		}
		if sees {
			markPair(sight.Sees, project, session)
		}
		if depends && !fresh {
			markPair(sight.ListExpired, project, session)
		}
	}
	if err := rows.Err(); err != nil {
		return SessionSight{}, fmt.Errorf("read which sessions see which projects: %w", err)
	}
	return sight, nil
}

// markPair records session under project in pairs, either of SessionSight's maps.
func markPair(pairs map[string]map[string]bool, project, session string) {
	if pairs[project] == nil {
		pairs[project] = map[string]bool{}
	}
	pairs[project][session] = true
}
