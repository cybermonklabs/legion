-- A turn stop follows the cancel's running-call list. A finished call may
-- own a detached process, which lives until session teardown instead. Check
-- for a result before the cancel too: it can commit while the driver's list
-- is on its way to the session row lock.
create or replace function public.agentsession_enqueue_namespace_stop() returns trigger
language plpgsql set search_path = pg_catalog, public as $$
begin
    insert into public.executor_stops (executor_id, session_id, call_id, epoch)
        select started.body ->> 'executor_id', started.session_id, started.call_id, new.epoch
        from public.events started
        where started.session_id = new.session_id and started.kind = 'tool_started'
            and started.author = 'executor' and started.body ->> 'namespace' = 'true'
            and started.body ->> 'executor_id' <> ''
            and (
                new.kind = 'session_ended'
                or (new.kind = 'tool_result' and started.call_id = new.call_id)
                or (new.kind = 'cancel_applied' and (new.body -> 'killed') ? started.call_id
                    and exists (
                        select 1 from public.events planned
                        where planned.session_id = started.session_id and planned.kind = 'tool_planned'
                            and planned.call_id = started.call_id and planned.body ->> 'turn' = new.body ->> 'turn'
                    ) and not exists (
                        select 1 from public.events result
                        where result.session_id = started.session_id and result.kind = 'tool_result'
                            and result.call_id = started.call_id and result.seq < new.seq
                    ) and not exists (
                        select 1 from public.events prior
                        where prior.session_id = new.session_id and prior.kind = 'cancel_applied'
                            and prior.author = 'driver' and prior.seq < new.seq
                            and prior.body ->> 'turn' = new.body ->> 'turn'
                    )
                )
            )
        on conflict (executor_id, session_id, call_id) do nothing;
    return null;
end
$$;
