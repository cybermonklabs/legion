package access

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/accessrule"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// AnyLimitedMemberSQL says whether a member is limited or of a kind that this build does not know, for a statement whose
// caller asks nothing more while none is.
const AnyLimitedMemberSQL = Marker + `AnyLimitedMemberSQL */ exists (select from public.people where member_kind is distinct from 'full')`

// SomebodyMissesSQL says whether some person may not see the project that keyExpr names: it is private, or a
// member is limited or of a kind that this build does not know. A statement reads it for a caller that asks
// nothing more of an event that everybody sees.
func SomebodyMissesSQL(keyExpr string) string {
	return Marker + `SomebodyMissesSQL */ (` + AnyPrivateProjectSQL + ` and ` + PrivateProjectSQL(keyExpr) + `
	or ` + AnyLimitedMemberSQL + `)`
}

// PrivateProjectSQL says whether the project that keyExpr names is private. One that is not there is not.
func PrivateProjectSQL(keyExpr string) string {
	return Marker + `PrivateProjectSQL */ exists (
		select from public.projects named where named.key = ` + keyExpr + ` and named.visibility = 'private')`
}

// SessionCopy is the copy of an event that goes to a session, the project of that event, and the event's
// ProtectedProjects.LoginEntry. Without a Project only Login is asked about, and not what the session's person sees.
type SessionCopy struct {
	Session, Project string
	Login            native.LoginEntry
}

func loginNamesSQL(session, projects string) string {
	return `exists (select from agent_sessions used where used.id = ` + session + ` and used.target_project_keys && ` + projects + `)`
}

// SessionLoginClause passes every session to an open viewer. To a limited member it passes a session of which a login ever
// named a project that the viewer sees (agent_sessions.target_project_keys): what the viewer writes on no project reaches no
// other one.
func SessionLoginClause(sessionExpr, viewerParam string) string {
	return clause("SessionLoginClause", `(`+ViewerFlag(viewerParam, "open")+` or `+
		loginNamesSQL("("+sessionExpr+")", `array(select jsonb_array_elements_text(`+viewerParam+`::jsonb->'sees'))`)+`)`)
}

// WriterReachesSession says whether what viewer writes about a thing of project reaches session: always for an open viewer,
// and for a limited member where a login of the session ever named that project. A thing of no project, for which project is
// empty, goes by the projects that the member sees. The statement runs as the tables' owner, since the policy of
// agent_sessions hides from the member an agent that also worked in a hidden project.
func WriterReachesSession(ctx context.Context, q store.Queryer, viewer model.Viewer, session, project string) (bool, error) {
	if viewer.Open {
		return true, nil
	}
	projects := viewer.Sees
	if project != "" {
		projects = []string{project}
	}
	var reaches bool
	if err := store.AsOwnerIn(ctx, q, store.OwnerReadsAccess, func(q store.Queryer) error {
		return q.QueryRow(ctx, `select `+loginNamesSQL("$1", "$2::text[]"), session, projects).Scan(&reaches)
	}); err != nil {
		return false, fmt.Errorf("read whether a login of the session %s named a project of its writer: %w", session, err)
	}
	return reaches, nil
}

// PersonReachesSessionSQL says the same of the person that loginExpr names, for a thing of the project that projectExpr names.
func PersonReachesSessionSQL(loginExpr, sessionExpr, projectExpr string) string {
	return Marker + `PersonReachesSessionSQL */ (not exists (
		select from public.people writer where writer.email = ` + loginExpr + ` and writer.member_kind is distinct from 'full')
	or ` + loginNamesSQL(sessionExpr, `array[`+projectExpr+`]`) + `)`
}

var copiesOutOfSightSQL = Marker + `CopiesOutOfSight */
	select asked.place
	from unnest($1::text[], $2::text[], $3::text[]) with ordinality as asked (session, project, login, place)
	where asked.login is not null and not ` + loginNamesSQL("asked.session", "string_to_array(asked.login, ',')") + `
	or exists (
		select from public.projects p
		cross join lateral (
			select coalesce(
				(select array_agg(tied.login) from (` + newestSessionOwners("asked.session") + `) tied),
				(select array[used.person] from agent_sessions used where used.id = asked.session and used.person is not null)) as logins
		) known
		cross join lateral unnest(known.logins) as person (login)
		left join people kind on kind.email = person.login
		where p.key = asked.project
			and (` + accessrule.PersonSeesProjectSQL("person.login", "coalesce(kind.member_kind, 'full')", "p") + `) is not true)`

// CopiesOutOfSight answers which of copies do not go out now: those to a session whose person may not see the
// project, and those of a limited member's event to a session of which no login ever named a project of Login
// (agent_sessions.target_project_keys). The person is the one of the session's newest tie, or each of several that
// were tied at one time; without a tie it is the only person whose credentials used the session. A session of no
// known person, such as one of a service, is out of sight only for its logins: nothing here says what it may see.
func CopiesOutOfSight(ctx context.Context, q store.Queryer, copies []SessionCopy) (map[SessionCopy]bool, error) {
	if len(copies) == 0 {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, outboxQuestionWait)
	defer cancel()
	sessions, projects, logins := make([]string, len(copies)), make([]string, len(copies)), make([]*string, len(copies))
	for index, asked := range copies {
		sessions[index], projects[index] = asked.Session, asked.Project
		if keys, limited := strings.CutPrefix(string(asked.Login), native.CopyLoginProjectsPrefix); limited {
			logins[index] = &keys
		}
	}
	rows, err := q.Query(ctx, copiesOutOfSightSQL, sessions, projects, logins)
	if err != nil {
		return nil, fmt.Errorf("query the sessions whose person may not see the project of an event: %w", err)
	}
	places, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return nil, fmt.Errorf("query the sessions whose person may not see the project of an event: %w", err)
	}
	outOfSight := make(map[SessionCopy]bool, len(places))
	for _, place := range places {
		outOfSight[copies[place-1]] = true
	}
	return outOfSight, nil
}
