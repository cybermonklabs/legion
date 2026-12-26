package sessionlog

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/google/uuid"

	core "github.com/sjawhar/legion/daemon/internal/core/agentsession"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// checkUpgradeBlockers runs on the old schema while the migration owns the exclusive locks.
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

type LegacyHold struct {
	Session     uuid.UUID
	DeliveryID  string
	CompleteSeq int64
	ExecutorIDs []string
	Directories []string
}

func HoldReport(ctx context.Context, tx pg.Tx) ([]LegacyHold, error) {
	rows, err := tx.Query(ctx, pg.Read(`select session, coalesce(delivery_id,''), coalesce(complete_seq,0), executor_ids, directories
		from public.legacy_holds order by session, complete_seq nulls last, id`))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var holds []LegacyHold
	for rows.Next() {
		var h LegacyHold
		if err := rows.Scan(&h.Session, &h.DeliveryID, &h.CompleteSeq, &h.ExecutorIDs, &h.Directories); err != nil {
			return nil, err
		}
		holds = append(holds, h)
	}
	return holds, rows.Err()
}

func upgradeStop(ctx context.Context, tx pg.Tx, legacyToolUsers map[string]string) error {
	users, err := json.Marshal(legacyToolUsers)
	if err != nil {
		return err
	}
	// Preserve old gateway identity before the new actor check takes effect.
	// The generated delivery ID leaves the old close row when its kind changes.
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

const legacyCoveredUse = `with recursive covered as (
	select id, workspace from public.sessions where id = $1
	union all select s.id, s.workspace from public.sessions s join covered p on s.parent_id = p.id where not s.detached
), used as (
	select workspace ->> 'executor_id' as executor, workspace ->> 'dir' as directory from covered where workspace is not null
	union select e.body ->> 'executor_id', e.body ->> 'workspace_dir' from public.events e join covered c on c.id = e.session_id
	where e.kind = 'tool_started' and e.author = 'executor'
	union select e.body #>> '{workspace,executor_id}', e.body #>> '{workspace,dir}' from public.events e join covered c on c.id = e.session_id
	where e.kind = 'workspace_set'
)
select coalesce(array_agg(distinct executor order by executor) filter (where executor <> ''), '{}'),
	coalesce(array_agg(distinct directory order by directory) filter (where directory <> ''), '{}') from used`

func appendLegacyStops(ctx context.Context, tx pg.Tx) error {
	rows, err := tx.Query(ctx, pg.Read(`select session_id, seq, body ->> 'delivery_id', coalesce(body ->> 'reason',''),
		body ->> 'migrated_actor', body ->> 'migrated_actor_via' from public.events
		where migrated_from_kind = 'close_requested' order by session_id, seq`))
	if err != nil {
		return err
	}
	type legacyClose struct {
		id                      uuid.UUID
		cut                     int64
		delivery, reason, actor string
		via                     *string
	}
	var closes []legacyClose
	for rows.Next() {
		var c legacyClose
		if err := rows.Scan(&c.id, &c.cut, &c.delivery, &c.reason, &c.actor, &c.via); err != nil {
			rows.Close()
			return err
		}
		closes = append(closes, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, c := range closes {
		var ids, dirs []string
		if err := tx.QueryRow(ctx, pg.Read(legacyCoveredUse, c.id)).Scan(&ids, &dirs); err != nil {
			return fmt.Errorf("read work covered by old close for %s: %w", c.id, err)
		}
		var head int64
		var pending []int64
		if err := tx.QueryRow(ctx, pg.Read(`select head_seq, pending_wake from public.sessions where id = $1`, c.id)).Scan(&head, &pending); err != nil {
			return err
		}
		migrated := len(ids) > 0 || len(dirs) > 0
		if _, err := tx.Exec(ctx, pg.Write(`insert into public.events (session_id, seq, kind, author, actor, actor_via, epoch, body) values
			($1,$2,'stop_requested','driver',$3,$4,0,jsonb_build_object('delivery_id',$5::text,'reason',$6::text,'migrated_cut',$7::bigint)),
			($1,$2+1,'stop_children','driver',null,null,0,jsonb_build_object('request_seq',$2,'children','[]'::jsonb)),
			($1,$2+2,'stop_complete','driver',null,null,0,jsonb_build_object('request_seq',$2,'delivery_id',$5::text,
				'settled_input_seqs',to_jsonb($8::bigint[]),'migrated',$9::boolean))`,
			c.id, head+1, c.actor, c.via, c.delivery, c.reason, c.cut, pending, migrated)); err != nil {
			return fmt.Errorf("write replacement stop for %s at old close %d: %w", c.id, c.cut, err)
		}
		if _, err := tx.Exec(ctx, pg.Write(`update public.sessions set head_seq = $2, stop_last = $3,
			stopped_seq = $2, kept_inputs = kept_inputs + cardinality(pending_wake),
			pending_inputs = array(select i from unnest(pending_inputs) with ordinality x(i,n) where not (i = any(pending_wake)) order by n),
			pending_wake = '{}' where id = $1`, c.id, head+3, head+1)); err != nil {
			return err
		}
		if migrated {
			if _, err := tx.Exec(ctx, pg.Write(`insert into public.legacy_holds (session, delivery_id, complete_seq, executor_ids, directories)
				values ($1,$2,$3,$4,$5)`, c.id, c.delivery, head+3, ids, dirs)); err != nil {
				return err
			}
		}
	}
	return nil
}

func releaseEndedWorkspaces(ctx context.Context, tx pg.Tx) error {
	for _, statement := range []string{
		`update public.sessions child set workspace_inherited = false where child.state <> 'ended'
			and child.workspace is not null and exists (select 1 from public.sessions ended
			where ended.id = any(child.ancestors) and ended.state = 'ended' and ended.workspace = child.workspace)`,
		`insert into public.legacy_holds (session, executor_ids, directories)
			select s.id, array_remove(array[s.workspace ->> 'executor_id'],null), array_remove(array[s.workspace ->> 'dir'],null)
			from public.sessions s where s.state = 'ended' and s.workspace is not null and not exists
			(select 1 from public.legacy_holds h where h.session = s.id and (s.workspace ->> 'dir') = any(h.directories))`,
		`insert into public.events (session_id, seq, kind, author, actor, epoch, body)
			select id, head_seq+1, 'workspace_set', 'driver', 'service:migration', 0,
				jsonb_build_object('workspace',null,'reason','release','delivery_id','legacy-workspace-release:' || id::text)
			from public.sessions where state = 'ended' and workspace is not null`,
		`update public.sessions set workspace = null, workspace_inherited = false, head_seq = head_seq+1
			where state = 'ended' and workspace is not null`,
	} {
		if _, err := tx.Exec(ctx, pg.Write(statement)); err != nil {
			return fmt.Errorf("transfer legacy workspace claims: %w", err)
		}
	}
	return nil
}

func rewriteLegacyCheckpoints(ctx context.Context, tx pg.Tx) error {
	type checkpoint struct {
		id      uuid.UUID
		seq     int64
		version int
		state   []byte
	}
	var after uuid.UUID
	var seq int64
	for {
		rows, err := tx.Query(ctx, pg.Read(`select session_id, seq, coalesce((body ->> 'core_state_version')::int,0),
			decode(coalesce(body ->> 'core_state',''),'base64') from public.events
			where kind = 'checkpoint' and (session_id, seq) > ($1, $2) order by session_id, seq limit 256`, after, seq))
		if err != nil {
			return err
		}
		var page []checkpoint
		for rows.Next() {
			var cp checkpoint
			if err := rows.Scan(&cp.id, &cp.seq, &cp.version, &cp.state); err != nil {
				rows.Close()
				return err
			}
			page = append(page, cp)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if len(page) == 0 {
			return nil
		}
		for _, cp := range page {
			buf, err := transcodeLegacyCore(cp.version, cp.state)
			if err != nil {
				return fmt.Errorf("checkpoint %s/%d: %w", cp.id, cp.seq, err)
			}
			if _, err := tx.Exec(ctx, pg.Write(`update public.events set body = body ||
				jsonb_build_object('core_state', $3::text, 'core_state_version', $4::int) where session_id = $1 and seq = $2`,
				cp.id, cp.seq, base64.StdEncoding.EncodeToString(buf), core.StateVersion)); err != nil {
				return err
			}
			after, seq = cp.id, cp.seq
		}
	}
}
