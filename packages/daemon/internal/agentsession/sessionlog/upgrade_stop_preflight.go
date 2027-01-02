package sessionlog

import (
	"context"
	"fmt"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

func checkUpgradeBlockers(ctx context.Context, tx pg.Tx) error {
	rows, err := tx.Query(ctx, pg.Read(`
		select format('harness login %s (connection %s)', a.usename, a.pid)
		from pg_catalog.pg_stat_activity a
		where a.datname = current_database() and a.pid <> pg_backend_pid() and a.backend_type = 'client backend'
		and exists (select 1 from pg_catalog.pg_roles r
			where r.rolname in ('agentsession_gateway','agentsession_driver','agentsession_executor','agentsession_reader')
			and (a.usesysid = r.oid or (pg_has_role(a.usesysid, r.oid, 'MEMBER')
				and not exists (select 1 from pg_catalog.pg_roles login where login.oid = a.usesysid and login.rolsuper))))
		union all
		select format('unfinished close in session %s at event %s (executor %s)', e.session_id, e.seq,
			coalesce(s.workspace ->> 'executor_id', 'none recorded'))
		from public.events e join public.sessions s on s.id = e.session_id
		where e.kind = 'close_requested' and not exists (select 1 from public.events ended
			where ended.session_id = e.session_id and ended.kind = 'session_ended' and ended.seq > e.seq)
		union all
		select format('open call %s in session %s (executor %s)', e.call_id, e.session_id,
			coalesce(e.body ->> 'executor_id', 'none recorded'))
		from public.events e where e.kind = 'tool_started' and e.author = 'executor'
		and not exists (select 1 from public.events result where result.session_id = e.session_id
			and result.call_id = e.call_id and result.kind = 'tool_result' and result.seq > e.seq)
		order by 1`))
	if err != nil {
		return err
	}
	defer rows.Close()
	var problems []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return err
		}
		problems = append(problems, name)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(problems) != 0 {
		return fmt.Errorf("cannot upgrade the harness: %s; disconnect old harness logins and run the core binaries from PR #12047 until every close and call finishes", strings.Join(problems, "; "))
	}
	return nil
}
