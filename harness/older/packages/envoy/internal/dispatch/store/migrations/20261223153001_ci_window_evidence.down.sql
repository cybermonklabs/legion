create or replace view pull_request_serving_window_checks as
    select c.repo, c.number, c.head_sha, c.settlement, c.unread, c.updated_at, c.failed_checks
    from pull_request_window_checks c cross join ci_lane_serving mode where not mode.serving
    union all
    select c.repo, c.number, c.head_sha, c.settlement, c.unread, c.updated_at, c.failed_checks
    from pull_request_event_window_checks c cross join ci_lane_serving mode
    where mode.serving and not exists (
        select from ci_event_positions p where p.durable = 'dispatch-ci' and p.worker = 0
        and p.stream_epoch > coalesce((c.settlement ->> 'stream_epoch')::bigint, 0)
    );

drop function ci_window_evidence_current(text, text, jsonb);
drop function ci_window_evidence_stamp(text, text);
drop function ci_evidence_repository_id(text);
drop table ci_head_evidence;
