-- A step append's notification names the holder of the session's live lease, as the batch
-- append's does (sessionlog.Notice.Owner), so a driver that does not hold the session takes no
-- action on it: the holder hears the same notification, and Wake's sweep yields the session once
-- that lease runs out. The function is otherwise as 20261223060122_append_step made it; CREATE OR
-- REPLACE keeps its grants.
create or replace function public.agentsession_append_event(
    sid uuid, next_seq bigint, event_kind text, event_author text, event_epoch bigint,
    event_body jsonb, event_raw bytea, target_call text, notify_channel text
) returns bigint language plpgsql volatile security invoker set search_path = pg_catalog, public as $$
declare
    planned_turn integer;
    placement text;
    started boolean;
    result_seq bigint;
    holder text;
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
        where id = sid
        returning case when lease_expires_at > clock_timestamp() then lease_owner end into holder;
        perform pg_notify(notify_channel, json_strip_nulls(json_build_object('session', sid, 'seq', next_seq, 'owner', holder))::text);
    end if;
    return next_seq;
end
$$;
