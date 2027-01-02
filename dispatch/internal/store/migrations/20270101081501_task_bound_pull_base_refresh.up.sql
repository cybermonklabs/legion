-- A bound merge without a base remains due until a reader reserves it. The same
-- merge can change its read route without changing its accepted base evidence.
-- A direct repository stamp keeps the provider ids that came with the stamp.
set local lock_timeout = '3s';

alter table pull_request_heads
    add column task_base_refresh_after timestamptz,
    add column task_base_route_event_at timestamptz,
    add column task_base_route_read_at timestamptz,
    add column task_repository_refresh_after timestamptz,
    add column verified_repository_pull_repository_id bigint,
    add column verified_repository_pull_request_id bigint;

do $$
begin
    if exists (select from pg_roles where rolname = 'dispatch_reader') then
        grant select (task_base_refresh_after, task_base_route_event_at, task_base_route_read_at,
                      task_repository_refresh_after,
                      verified_repository_pull_repository_id, verified_repository_pull_request_id)
            on public.pull_request_heads to dispatch_reader;
    end if;
end $$;
