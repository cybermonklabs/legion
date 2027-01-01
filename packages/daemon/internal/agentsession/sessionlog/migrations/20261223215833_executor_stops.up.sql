-- A result closes the call in the log. Stopping its process is separate work, kept even
-- when no executor of this ID is registered or the session no longer has a driver.
create table executor_stops (
    executor_id text not null,
    session_id uuid not null references sessions (id),
    call_id text not null,
    epoch bigint not null,
    primary key (executor_id, session_id, call_id)
);

grant insert on executor_stops to agentsession_driver;
grant select on executor_stops to agentsession_executor, agentsession_gateway;

create function public.agentsession_enqueue_executor_stop() returns trigger
language plpgsql set search_path = pg_catalog, public as $$
begin
    if new.kind = 'tool_result' then
        insert into public.executor_stops (executor_id, session_id, call_id, epoch)
            select started.body ->> 'executor_id', new.session_id, new.call_id, new.epoch
            from public.events started
            join public.events planned on planned.session_id = started.session_id
                and planned.call_id = started.call_id and planned.kind = 'tool_planned'
            where started.session_id = new.session_id and started.call_id = new.call_id
                and started.kind = 'tool_started' and started.author = 'executor'
                and started.body ->> 'executor_id' <> ''
                and exists (
                    select 1 from public.events cancelled
                    where cancelled.session_id = new.session_id and cancelled.kind = 'cancel_applied'
                        and cancelled.author = 'driver' and cancelled.seq < new.seq
                        and (cancelled.body ->> 'turn')::integer = (planned.body ->> 'turn')::integer
                )
            on conflict (executor_id, session_id, call_id) do nothing;
    else
        -- The driver can settle a call while its cancellation is still queued. Only calls
        -- named in that cancellation's killed list qualify when their result came first.
        insert into public.executor_stops (executor_id, session_id, call_id, epoch)
            select started.body ->> 'executor_id', new.session_id, started.call_id, new.epoch
            from jsonb_array_elements(case when jsonb_typeof(new.body -> 'killed') = 'array'
                then new.body -> 'killed' else '[]'::jsonb end) killed(value)
            join public.events started on started.session_id = new.session_id
                and started.call_id = (killed.value #>> '{}')
                and started.kind = 'tool_started' and started.author = 'executor'
            join public.events planned on planned.session_id = new.session_id
                and planned.call_id = started.call_id and planned.kind = 'tool_planned'
            join public.events result on result.session_id = new.session_id
                and result.call_id = started.call_id and result.kind = 'tool_result'
            where jsonb_typeof(killed.value) = 'string' and started.body ->> 'executor_id' <> ''
                and (planned.body ->> 'turn')::integer = (new.body ->> 'turn')::integer
                and result.author = 'driver' and result.body ->> 'status' = 'may_have_run' and result.seq < new.seq
                -- A repeated cancellation must not recreate an acknowledged stop.
                and not exists (
                    select 1 from public.events prior
                    where prior.session_id = new.session_id and prior.kind = 'cancel_applied'
                        and prior.author = 'driver' and prior.seq < new.seq
                        and (prior.body ->> 'turn')::integer = (planned.body ->> 'turn')::integer
                        and (prior.seq < result.seq or (
                            jsonb_typeof(prior.body -> 'killed') = 'array'
                            and (prior.body -> 'killed') ? result.call_id
                        ))
                )
            on conflict (executor_id, session_id, call_id) do nothing;
    end if;
    return null;
end
$$;

create trigger events_enqueue_executor_stop after insert on events for each row
    when (new.author = 'driver' and (
        (new.kind = 'tool_result' and new.body ->> 'status' = 'may_have_run')
        or (new.kind = 'cancel_applied' and jsonb_typeof(new.body -> 'killed') = 'array')
    ))
    execute function public.agentsession_enqueue_executor_stop();
revoke execute on function public.agentsession_enqueue_executor_stop() from public;

-- Serialize the acknowledgement with registration changes. Do not grant direct deletion
-- of obligations: only this function may acknowledge one for a live registration.
create function public.agentsession_finish_executor_stop(
    target_executor text, target_incarnation uuid, target_session uuid, target_call text
) returns boolean language plpgsql volatile security definer set search_path = pg_catalog, public as $$
begin
    perform 1 from public.executors
        where id = target_executor and incarnation = target_incarnation and expires_at > clock_timestamp()
        for share;
    if not found then
        return false;
    end if;
    delete from public.executor_stops
        where executor_id = target_executor and session_id = target_session and call_id = target_call;
    return true;
end
$$;

revoke execute on function public.agentsession_finish_executor_stop(text, uuid, uuid, text) from public;
grant execute on function public.agentsession_finish_executor_stop(text, uuid, uuid, text) to agentsession_executor;
