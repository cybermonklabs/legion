package sessionlog

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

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
