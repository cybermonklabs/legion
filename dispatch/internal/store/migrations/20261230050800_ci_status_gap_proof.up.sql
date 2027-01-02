-- ci_commit_statuses.newer_at and status_read_at say what proves a status against a recorded gap of
-- the CI lane: when the status that the row holds arrived as the context's newest, and when the
-- newest read that answered a status of the context began. ci_event_gaps.reads_started_at and
-- reads_ended_at are when the repair's reads of the statuses that the gap holds began and ended.
--
-- Nullable columns and functions, so no row is rewritten. The release before this one writes
-- neither time and leaves those that a row has, so it serves beside this one while the release
-- rolls and after an image rollback. Once a gap is recorded, this release holds each status that the
-- release before stored, also one that came after the gap. The release before still judges a status
-- by its last_message_at, which each message that it applies moves, GitHub's failed answer too, so it
-- can show a status as passed that this release holds. While this file's ci_window_evidence_current
-- stands, the merge window takes no such view, whichever release wrote it. The down file gives that
-- release its own function back, and with it its own rule.
--
-- The merge window's read of a head takes ci_event_gaps and then ci_commit_statuses, and a read of
-- the CI record alone takes them in the other order. So the file takes both at once or none: a wait
-- for one while it holds the other could end as a deadlock with such a read. Where a read holds one,
-- the runner tries again.
set local lock_timeout = '500ms';
lock table ci_event_gaps, ci_commit_statuses in access exclusive mode nowait;
alter table ci_event_gaps
    add column reads_started_at timestamptz,
    add column reads_ended_at timestamptz;
alter table ci_commit_statuses
    add column newer_at timestamptz,
    add column status_read_at timestamptz;

-- When a status was last proved the newest of its context, null for never. A recorded lane gap that
-- ends later holds the status, and each recorded gap holds one that was never proved. At an open
-- pull request's current head a read that answered it proves it too; at a merge-group head only a
-- newer status does.
create function ci_status_proved_at(p_newer_at timestamptz, p_status_read_at timestamptz, p_open boolean)
returns timestamptz language sql immutable as $$
    select greatest(p_newer_at, case when p_open then p_status_read_at end)
$$;

-- A view is current only where each status that it shows as passed, failed or running was proved
-- after the newest recorded gap. A status that the view holds is in none of the three sets, and it
-- does not refuse the view: the head's checks would stay unread until the status is proved.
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
                and ((p_view -> 'passed') ? s.context or (p_view -> 'failed') ? s.context or (p_view -> 'running') ? s.context)
                and e.gap_to is not null
                and coalesce(ci_status_proved_at(s.newer_at, s.status_read_at, exists (
                    select from pull_request_heads h
                    where lower(h.repo) = lower(p_repo) and h.head_sha = p_head and h.state = 'open')) < e.gap_to, true))
        and not exists (select from ci_receipt_uncovered d where d.repo = lower(p_repo) and d.head_sha = p_head),
        false)
    from ci_window_evidence_stamp(p_repo, p_head) e
$$;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (newer_at, status_read_at) on public.ci_commit_statuses to dispatch_reader;
    grant select (reads_started_at, reads_ended_at) on public.ci_event_gaps to dispatch_reader;
  end if;
end
$$;
