-- Run it once no process of this release serves, since that release writes the columns. The release
-- before then judges each status by its last_message_at, in the window's evidence too, so it can take
-- as passed a status that this release held after a gap. The file deletes when each status was
-- proved: after a later upgrade, a gap recorded before holds each status stored until then.
create or replace function ci_window_evidence_current(p_repo text, p_head text, p_view jsonb)
returns boolean language sql stable as $$
    select coalesce(
        (p_view #>> '{evidence,generation}')::bigint = e.generation
        and (p_view #>> '{evidence,repository_id}')::bigint = e.repository_id
        and (p_view #>> '{evidence,lane_generation}')::bigint = e.lane_generation
        and coalesce((
            select p.stream_epoch from ci_event_positions p
            where p.durable in ('dispatch-ci-copies', 'dispatch-ci') and p.worker = 0
            order by (p.durable = 'dispatch-ci-copies') desc limit 1
        ), 0) <= coalesce((p_view ->> 'stream_epoch')::bigint, 0)
        and not exists (
            select from ci_commit_statuses s where lower(s.repo) = lower(p_repo) and s.head_sha = p_head
                and s.last_message_at >= coalesce((p_view #>> '{evidence,gap_to}')::timestamptz, '-infinity')
                and s.last_message_at < e.gap_to)
        and not exists (select from ci_receipt_uncovered d where d.repo = lower(p_repo) and d.head_sha = p_head),
        false)
    from ci_window_evidence_stamp(p_repo, p_head) e
$$;
drop function ci_status_proved_at(timestamptz, timestamptz, boolean);
alter table ci_event_gaps drop column reads_started_at, drop column reads_ended_at;
alter table ci_commit_statuses drop column newer_at, drop column status_read_at;
delete from schema_migrations where version = 20261230050800;
