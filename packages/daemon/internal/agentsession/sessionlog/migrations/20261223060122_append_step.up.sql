-- The caller locks the session row and checks any lease before calling this function.
-- VOLATILE makes the call and cancel reads see the commits the row lock waited for,
-- even if those commits were not visible when the outer SELECT took its snapshot.
create function public.agentsession_append_event(
    sid uuid, next_seq bigint, event_kind text, event_author text, event_epoch bigint,
    event_body jsonb, event_raw bytea, target_call text, notify_channel text
) returns bigint language plpgsql volatile security invoker set search_path = pg_catalog, public as $$
declare
    planned_turn integer;
    placement text;
    started boolean;
    result_seq bigint;
begin
    if event_kind <> 'model_reply' then
        select max(case when kind = 'tool_planned' then (body ->> 'turn')::integer end),
               max(case when kind = 'tool_planned' then coalesce(body ->> 'placement', '') end),
               coalesce(bool_or(kind = 'tool_started'), false),
               max(seq) filter (where kind = 'tool_result')
          into planned_turn, placement, started, result_seq
          from public.events where session_id = sid and call_id = target_call;

        if placement is not null and planned_turn is null then
            raise sqlstate 'P1001' using message = format('stored plan for call %s has no turn', target_call);
        end if;

        -- Only the plan has a placement (possibly empty); it also names the turn to check.
        if event_kind = 'tool_planned' then
            if placement is not null then
                raise sqlstate 'P1001' using message = format('call %s is already planned', target_call);
            end if;
        elsif placement is null then
            raise sqlstate 'P1002' using message = format('call %s', target_call);
        elsif event_kind = 'tool_started' then
            if started then
                raise sqlstate 'P1003' using message = format('call %s', target_call);
            elsif result_seq is not null then
                raise sqlstate 'P1004' using message = format('call %s', target_call);
            elsif (event_author = 'driver') <> (placement = 'driver') then
                raise sqlstate 'P1001' using message = format('%s starts call %s placed on the %s', event_author, target_call, placement);
            elsif exists (select 1 from public.events
                where session_id = sid and kind = 'cancel_applied' and (body ->> 'turn')::integer = planned_turn) then
                raise sqlstate 'P1005' using message = format('call %s of turn %s', target_call, planned_turn);
            end if;
        elsif result_seq is not null then
            return result_seq;
        end if;
    end if;

    insert into public.events (session_id, seq, kind, author, epoch, body, raw)
        values (sid, next_seq, event_kind, event_author, event_epoch, event_body, event_raw);

    -- A mixed batch keeps the summary in Go and saves it once after the last event.
    if notify_channel is not null then
        update public.sessions set head_seq = next_seq, open_calls = case event_kind
            when 'tool_planned' then array_append(open_calls, target_call)
            when 'tool_result' then array_remove(open_calls, target_call)
            else open_calls end
        where id = sid;
        perform pg_notify(notify_channel, json_build_object('session', sid, 'seq', next_seq)::text);
    end if;
    return next_seq;
end
$$;

revoke execute on function public.agentsession_append_event(uuid, bigint, text, text, bigint, jsonb, bytea, text, text) from public;
grant execute on function public.agentsession_append_event(uuid, bigint, text, text, bigint, jsonb, bytea, text, text)
    to agentsession_driver, agentsession_executor;
