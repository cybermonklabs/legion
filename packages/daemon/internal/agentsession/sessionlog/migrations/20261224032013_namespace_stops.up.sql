-- A result may leave detached descendants behind. A cancellation, a close, or
-- an unresolved result must therefore stop its namespace even if the driver
-- dies after committing the decision but before contacting the executor.
create function public.agentsession_enqueue_namespace_stop() returns trigger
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
                or (new.kind = 'cancel_applied' and exists (
                    select 1 from public.events planned
                    where planned.session_id = started.session_id and planned.kind = 'tool_planned'
                        and planned.call_id = started.call_id and planned.body ->> 'turn' = new.body ->> 'turn'
                ) and not exists (
                    select 1 from public.events prior
                    where prior.session_id = new.session_id and prior.kind = 'cancel_applied'
                        and prior.author = 'driver' and prior.seq < new.seq
                        and prior.body ->> 'turn' = new.body ->> 'turn'
                ))
            )
        on conflict (executor_id, session_id, call_id) do nothing;
    return null;
end
$$;

create trigger events_enqueue_namespace_stop after insert on events for each row
    when (new.author = 'driver' and (
        new.kind in ('cancel_applied', 'session_ended')
        or (new.kind = 'tool_result' and new.body ->> 'status' = 'may_have_run')
    ))
    execute function public.agentsession_enqueue_namespace_stop();
revoke execute on function public.agentsession_enqueue_namespace_stop() from public;
