-- A head may acquire evidence before Dispatch knows any pull request for it.
create table ci_head_evidence (
    repo text not null,
    head_sha text not null,
    generation bigint not null,
    primary key (repo, head_sha)
);

-- Use the same identity as the check-run reader's repository rename lookup.
create function ci_evidence_repository_id(p_repo text) returns bigint language sql stable as $$
    select repository_id from ci_check_runs where lower(repo) = lower(p_repo) and repository_id <> 0
    order by lower(repo), head_sha limit 1
$$;

create function ci_window_evidence_stamp(p_repo text, p_head text)
returns table (generation bigint, repository_id bigint, lane_generation bigint, gap_to timestamptz)
language sql stable as $$
    select coalesce(named.generation, 0) + coalesce(aliased.generation, 0), coalesce(r.id, 0),
        coalesce((select max(generation) from ci_lane_controls), 0), (select max(gap_to) from ci_event_gaps)
    from ci_evidence_repository_id(p_repo) as r(id)
    left join ci_head_evidence named on named.repo = lower(p_repo) and named.head_sha = p_head
    left join ci_head_evidence aliased on aliased.repo = 'id:' || r.id and aliased.head_sha = p_head
$$;

-- Only statuses at the window's current head use the lane gap's time rule. A new gap
-- invalidates statuses that were not already behind the gap seen by this projection.
create function ci_window_evidence_current(p_repo text, p_head text, p_view jsonb)
returns boolean language sql stable as $$
    select coalesce(
        (p_view #>> '{evidence,generation}')::bigint = e.generation
        and (p_view #>> '{evidence,repository_id}')::bigint = e.repository_id
        and (p_view #>> '{evidence,lane_generation}')::bigint = e.lane_generation
        and not exists (
            select from ci_event_positions p where p.durable = 'dispatch-ci' and p.worker = 0
                and p.stream_epoch > coalesce((p_view ->> 'stream_epoch')::bigint, 0))
        and not exists (
            select from ci_commit_statuses s where lower(s.repo) = lower(p_repo) and s.head_sha = p_head
                and s.last_message_at >= coalesce((p_view #>> '{evidence,gap_to}')::timestamptz, '-infinity')
                and s.last_message_at < e.gap_to)
        and not exists (select from ci_receipt_uncovered d where d.repo = lower(p_repo) and d.head_sha = p_head),
        false)
    from ci_window_evidence_stamp(p_repo, p_head) e
$$;

create or replace view pull_request_serving_window_checks as
    select c.repo, c.number, c.head_sha, c.settlement, c.unread, c.updated_at, c.failed_checks
    from pull_request_window_checks c cross join ci_lane_serving mode where not mode.serving
    union all
    select c.repo, c.number, c.head_sha, c.settlement, c.unread, c.updated_at, c.failed_checks
    from pull_request_event_window_checks c cross join ci_lane_serving mode
    where mode.serving and ci_window_evidence_current(c.repo, c.head_sha, c.settlement);
