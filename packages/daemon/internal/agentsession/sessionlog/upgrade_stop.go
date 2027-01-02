package sessionlog

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

func upgradeStop(ctx context.Context, tx pg.Tx, legacyToolUsers map[string]string) error {
	users, err := json.Marshal(legacyToolUsers)
	if err != nil {
		return err
	}
	for _, statement := range []string{
		`update public.events set migrated_from_kind = kind, kind = 'migrated',
			body = case when actor is null then body else body || jsonb_build_object('migrated_actor', actor, 'migrated_actor_via', actor_via) end,
			actor = null, actor_via = null where kind in ('close_requested','session_ended','child_end_published')`,
		`update public.events set body = jsonb_set(body, '{source}', '"child_result"')
			where kind = 'input' and body ->> 'source' = 'child_end'`,
		`insert into public.executor_stops (executor_id, session_id, call_id, epoch)
			select e.body ->> 'executor_id', e.session_id, e.call_id, e.epoch
			from public.events e join public.sessions s on s.id = e.session_id
			where s.state <> 'ended' and e.kind = 'tool_started' and e.author = 'executor'
			and e.body ->> 'namespace' = 'true' and e.body ->> 'executor_id' <> ''
			on conflict (executor_id, session_id, call_id) do nothing`,
	} {
		if _, err := tx.Exec(ctx, pg.Write(statement)); err != nil {
			return fmt.Errorf("convert legacy event records: %w", err)
		}
	}
	if _, err := tx.Exec(ctx, pg.Write(`with used as (
		select session_id, body ->> 'executor_id' as executor from public.events
		where kind = 'tool_started' and author = 'executor'
		union select id, workspace ->> 'executor_id' from public.sessions where workspace is not null
	), owners as (
		select session_id, min($1::jsonb ->> executor) as tool_user from used group by session_id
		having bool_and(($1::jsonb ->> executor) is not null) and count(distinct $1::jsonb ->> executor) = 1
	)
	update public.sessions s set tool_user = o.tool_user from owners o where s.id = o.session_id`, string(users))); err != nil {
		return fmt.Errorf("assign legacy tool owners: %w", err)
	}
	if err := appendLegacyStops(ctx, tx); err != nil {
		return err
	}
	if err := releaseEndedWorkspaces(ctx, tx); err != nil {
		return err
	}
	return rewriteLegacyCheckpoints(ctx, tx)
}
