package accessrule

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/advisorystore"
)

func PersonSeesProjectSQL(personExpr, memberExpr, projectAlias string) string {
	return PersonSeesProjectSQLIn("", personExpr, memberExpr, projectAlias)
}

func PersonSeesProjectSQLIn(schema, personExpr, memberExpr, projectAlias string) string {
	return fmt.Sprintf(`/* project access: PersonSeesProjectSQL */ (%[3]s.owner = %[1]s
		or exists (
			select 1 from %[4]sproject_access listed
			where listed.project_key = %[3]s.key and listed.principal_kind = 'person' and listed.principal = %[1]s
			offset 0)
		or exists (
			select 1
			from %[4]sproject_access listed
			join %[4]saccess_group_members member on member.group_name = listed.principal
			where listed.project_key = %[3]s.key and listed.principal_kind = 'group' and member.person = %[1]s
			offset 0)
		or (%[3]s.visibility = 'public' and %[2]s = 'full'))`, personExpr, memberExpr, projectAlias, schema)
}

// RecordReachedProjects records each project of keys as one that the sessions tied to people reached
// (session_reached_projects), for each of these people who no longer sees it. Each session tied to a
// limited member gets the pair, since a credential without a list leaves no project in agent_sessions. A full member's
// credential reaches a private project only when its list names it, so a session tied to one gets the
// pair only where its agent_sessions row names the project.
//
// It runs as the tables' owner (store.OwnerRecordsReachedProjects): session_reached_projects is closed
// to a request, and the sessions and the project can be out of sight for whoever takes the access away.
func RecordReachedProjects(ctx context.Context, tx pgx.Tx, keys, people []string) error {
	if len(keys) == 0 || len(people) == 0 {
		return nil
	}
	lost := lostProjectSQL(`
		join projects lost on lost.key = any($1::text[])`, `tied.login = any($2::text[])`, "lost")
	return store.AsOwner(ctx, tx, store.OwnerRecordsReachedProjects, func(tx pgx.Tx) error {
		lock, args := advisorystore.LockSessionOwners(people).Fragment()
		if err := store.ExecLockWait(ctx, tx, lock, args...); err != nil {
			return fmt.Errorf("lock the sessions of the people who lost a project: %w", err)
		}
		if _, err := tx.Exec(ctx, insertReachedSQL("lost.key", lost), keys, people); err != nil {
			return fmt.Errorf("record the projects the sessions of the people who lost one reached: %w", err)
		}
		return nil
	})
}

func lostProjectSQL(join, who, projectAlias string) string {
	return `from session_owners tied` + join + `
		left join people tied_person on tied_person.email = tied.login
		where ` + who + `
			and not coalesce(` + PersonSeesProjectSQLIn("", "tied.login", "coalesce(tied_person.member_kind, 'full')", projectAlias) + `, false)
			and (coalesce(tied_person.member_kind, 'full') <> 'full' or exists (
				select 1 from agent_sessions used
				where used.id = tied.session_id and ` + projectAlias + `.key = any(used.target_project_keys || used.project_key)))`
}

func insertReachedSQL(key, lost string) string {
	return `insert into session_reached_projects (session_id, project_key)
	select distinct tied.session_id, ` + key + ` ` + lost + `
		and not exists (
			select 1 from session_reached_projects recorded
			where recorded.session_id = tied.session_id and recorded.project_key = ` + key + `)`
}
