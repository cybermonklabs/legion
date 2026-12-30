package access

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/accessrule"
)

func recordReachedProjects(ctx context.Context, tx pgx.Tx, keys, people []string) error {
	if len(keys) == 0 || len(people) == 0 {
		return nil
	}
	if err := store.ExecLockWait(ctx, tx, lockSessionOwnersSQL(`from unnest($1::text[]) as tied (login)`), people); err != nil {
		return fmt.Errorf("lock the sessions of the people who lost a project: %w", err)
	}
	lost := lostProjectSQL(`
		join projects lost on lost.key = any($1::text[])`, `tied.login = any($2::text[])`, "lost")
	if _, err := tx.Exec(ctx, insertReachedSQL("lost.key", lost), keys, people); err != nil {
		return fmt.Errorf("record the projects the sessions of the people who lost one reached: %w", err)
	}
	return nil
}

func lostProjectSQL(join, who, projectAlias string) string {
	return `from session_owners tied` + join + `
		left join people tied_person on tied_person.email = tied.login
		where ` + who + `
			and not coalesce(` + accessrule.PersonSeesProjectSQLIn("", "tied.login", "coalesce(tied_person.member_kind, 'full')", projectAlias) + `, false)`
}

func lockSessionOwnersSQL(people string) string {
	return `select count(pg_advisory_xact_lock(hashtext('` + accessrule.SessionOwnerLock + `'), hashtext(lost.login)))
	from (select distinct tied.login ` + people + `
		order by tied.login offset 0) as lost`
}

func insertReachedSQL(key, lost string) string {
	return `insert into session_reached_projects (session_id, project_key)
	select distinct tied.session_id, ` + key + ` ` + lost + `
		and not exists (
			select 1 from session_reached_projects recorded
			where recorded.session_id = tied.session_id and recorded.project_key = ` + key + `)`
}
