package access

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/accessrule"
)

// SomebodyMissesSQL says whether some person may not see the project that keyExpr names: it is private, or a
// member is limited or of a kind that this build does not know. A statement reads it for a caller that asks
// nothing more of an event that everybody sees.
func SomebodyMissesSQL(keyExpr string) string {
	return Marker + `SomebodyMissesSQL */ (` + AnyPrivateProjectSQL + ` and exists (
		select from public.projects named where named.key = ` + keyExpr + ` and named.visibility = 'private')
	or exists (select from public.people where member_kind is distinct from 'full'))`
}

// SessionCopy is the copy of an event that goes to a session, and the project of that event.
type SessionCopy struct{ Session, Project string }

const sessionCopiesWait = 2 * time.Second

var copiesOutOfSightSQL = Marker + `CopiesOutOfSight */
	select asked.place
	from unnest($1::text[], $2::text[]) with ordinality as asked (session, project, place)
	join public.projects p on p.key = asked.project
	cross join lateral (
		select coalesce(
			(select array_agg(tied.login) from (` + newestSessionOwners("asked.session") + `) tied),
			(select array[used.person] from agent_sessions used where used.id = asked.session and used.person is not null)) as logins
	) known
	where known.logins is not null and not exists (
		select from unnest(known.logins) as person (login)
		left join people kind on kind.email = person.login
		where ` + accessrule.PersonSeesProjectSQL("person.login", "coalesce(kind.member_kind, 'full')", "p") + `)`

// CopiesOutOfSight answers which of copies go to a session whose person may not see the project now. The
// person is the one of the session's newest tie, or any of several that were tied at one time; without a tie
// it is the only person whose credentials used the session. A session of no known person, such as one of a
// service, is not among them: nothing here says what it may see.
func CopiesOutOfSight(ctx context.Context, q store.Queryer, copies []SessionCopy) (map[SessionCopy]bool, error) {
	if len(copies) == 0 {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, sessionCopiesWait)
	defer cancel()
	sessions, projects := make([]string, len(copies)), make([]string, len(copies))
	for index, asked := range copies {
		sessions[index], projects[index] = asked.Session, asked.Project
	}
	rows, err := q.Query(ctx, copiesOutOfSightSQL, sessions, projects)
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
