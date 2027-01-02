revoke execute on function public.agentsession_check_registered_tool_start() from public;

do $$
begin
    create role agentsession_fencer nologin;
exception when duplicate_object or unique_violation then
    null;
end
$$;

create table public.legacy_holds (
    id bigserial primary key,
    session uuid,
    delivery_id text,
    complete_seq bigint,
    executor_ids text[],
    directories text[]
);
create table public.pod_final_states (
    pod_uid text primary key,
    object jsonb not null,
    observed_at timestamptz not null
);
create table public.directory_retirements (
    id bigserial primary key,
    host text not null,
    directory text not null,
    taker text not null,
    started_at timestamptz not null default clock_timestamp(),
    ended_at timestamptz,
    removed boolean
);
create table public.executor_fences (
    id bigserial primary key,
    executor_id text not null,
    incarnation uuid not null,
    host_ref text not null,
    method text not null check (method in ('pod_deleted', 'host_rebooted', 'legacy')),
    actor text not null default session_user,
    at timestamptz not null default clock_timestamp(),
    unique (incarnation)
);
revoke insert, update, delete on public.executor_fences, public.legacy_holds,
    public.pod_final_states, public.directory_retirements from agentsession_driver, agentsession_executor;
grant select on public.executor_fences, public.legacy_holds, public.directory_retirements to agentsession_reader;
-- A create and a workspace change read the migrated holds to refuse an overlapping directory,
-- so every writing role reads them too.
grant select on public.legacy_holds, public.directory_retirements
    to agentsession_gateway, agentsession_driver, agentsession_executor;
grant usage on schema public to agentsession_fencer;

drop index public.sessions_workspace;
drop index public.sessions_unfinished;
drop index public.sessions_runnable_id;
drop index public.sessions_active_descendants;
alter table public.sessions
    drop column unfinished,
    add column stop_pending bigint[] not null default '{}',
    add column stop_cut bigint not null default 0,
    add column stop_last bigint not null default 0,
    add column stop_awaiting integer not null default 0,
    add column held_by uuid[] not null default '{}',
    add column active_children uuid[] not null default '{}',
    add column reapers jsonb not null default '{}',
    add column evidence_round bigint not null default 0,
    add column auto_compact_id uuid,
    add column auto_compact_epoch bigint not null default 0,
    add column auto_compact_head bigint not null default 0,
    add column auto_compact_covers bigint not null default 0,
    add column auto_compact_methods text[] not null default '{}',
    add column auto_compact_digest text not null default '',
    add column auto_compact_last_id uuid,
    add column auto_compact_last_seq bigint not null default 0,
    add column compact_seq bigint not null default 0,
    add column workspace_inherited boolean not null default false,
    add column tool_user text,
    add column stopped_seq bigint,
    add column kept_inputs integer not null default 0;
update public.sessions s set compact_seq = coalesce((
    select max(e.seq) from public.events e
    where e.session_id = s.id and e.kind = 'compact_requested'
), 0) where s.compact_pending;
do $$
begin
    if exists (select 1 from public.sessions where compact_pending and compact_seq = 0) then
        raise exception 'pending compaction has no durable request';
    end if;
end
$$;
alter table public.sessions add column awaiting_evidence boolean generated always as (
    jsonb_path_exists(reapers, '$.* ? ((@.lost.size() > 0 || @.last_started > @.cutoff || @.last_reserved > @.settled_reserved) && @.fenced == false)')
) stored;
alter table public.sessions add column unfinished boolean generated always as (
    open_turn > 0 or cardinality(open_calls) > 0 or compact_pending or auto_compact_id is not null
    or (cardinality(stop_pending) = 0 and cardinality(held_by) = 0 and cardinality(pending_wake) > 0)
    or (cardinality(stop_pending) > 0 and stop_awaiting = 0
        and (not jsonb_path_exists(reapers, '$.* ? ((@.lost.size() > 0 || @.last_started > @.cutoff || @.last_reserved > @.settled_reserved) && @.fenced == false)')
            or evidence_round < stop_last))
) stored;
create index sessions_held_by on public.sessions using gin (held_by);
create index sessions_workspace on public.sessions ((workspace ->> 'executor_id')) where workspace is not null;
create index sessions_runnable_id on public.sessions (id) where unfinished;
create index sessions_unfinished on public.sessions (lease_expires_at) where unfinished;
create index sessions_active_descendants on public.sessions (root_id) where parent_id is not null and unfinished;
grant update (stop_pending, stop_cut, stop_last, stop_awaiting, held_by, active_children,
    reapers, evidence_round, compact_seq, workspace_inherited, tool_user, stopped_seq, kept_inputs)
    on public.sessions to agentsession_gateway, agentsession_executor;

alter table public.events add column migrated_from_kind text;
alter table public.events add column batch_length integer not null default 1 check (batch_length > 0);
revoke update, delete on public.events from agentsession_gateway, agentsession_driver, agentsession_executor;
alter table public.events alter column delivery_id set expression as (
    case when kind in ('input', 'cancel_requested', 'compact_requested', 'stop_requested', 'workspace_set')
        then body ->> 'delivery_id' end
);
alter table public.events drop constraint events_kind_check;
alter table public.events add constraint events_kind_check check (kind in (
    'input', 'turn_started', 'model_reply', 'model_charge', 'tool_planned', 'tool_started', 'tool_result',
    'cancel_requested', 'compact_requested', 'workspace_set', 'cancel_applied', 'compaction_failed',
    'turn_ended', 'checkpoint', 'doc_revision', 'stop_requested', 'stop_children', 'stop_complete',
    'child_stopped', 'hold_set', 'hold_released', 'processes_ended', 'processes_lost',
    'cgroup_retired', 'evidence_asked', 'calls_fenced', 'launch_reserved', 'evidence_settled',
    'use_begun', 'migrated'
)) not valid;
alter table public.events drop constraint events_actor;
alter table public.events add constraint events_actor check (
    (actor is not null) = (kind in ('input', 'cancel_requested', 'compact_requested', 'stop_requested', 'workspace_set', 'calls_fenced'))
    and (actor is null or actor ~ '^person:[^@[:space:]A-Z]+@[^@[:space:]A-Z]+$' or actor ~ '^service:.+$'
        or actor ~ '^session:[0-9a-f-]{36}$')
    and (actor_via is null or (actor is not null and actor ~ '^(person|session):' and actor_via <> ''))
) not valid;
create unique index events_model_attempt on public.events (session_id, (body ->> 'turn'), (body ->> 'attempt_id'))
    where kind in ('model_reply', 'model_charge') and coalesce(body ->> 'attempt_id', '') <> '';
create index events_replay_checkpoint on public.events (session_id, seq desc) where kind = 'checkpoint';

create table public.executor_incarnations (
    incarnation uuid primary key,
    executor_id text not null,
    host_ref text not null,
    evidence text not null check (evidence in ('reaper', 'fence_only')),
    evidence_reasons text[] not null default '{}',
    record_dir_id uuid,
    pod_namespace text,
    pod_name text,
    container_name text,
    registered_at timestamptz not null default clock_timestamp(),
    check ((host_ref like 'pod:%') = (pod_namespace is not null and pod_name is not null)),
    check (container_name is null or host_ref like 'pod:%')
);

insert into public.executor_incarnations (incarnation, executor_id, host_ref, evidence, evidence_reasons)
select incarnation, id, 'legacy:' || id, 'fence_only', array['registered before the upgrade']
from public.executors;

alter table public.executors alter column incarnation drop default;
revoke insert, update, delete on public.executors from agentsession_executor, agentsession_driver;
revoke update (url, token, incarnation, expires_at) on public.executors from agentsession_executor, agentsession_driver;
revoke insert, update, delete on public.executor_incarnations from agentsession_executor, agentsession_driver;
grant select on public.executor_incarnations to agentsession_driver, agentsession_executor, agentsession_reader;
-- A fencer reads where an incarnation ran, to ask its platform whether that pod is gone. It
-- reads the placement columns only: no credential of any kind is among them.
grant select (incarnation, executor_id, host_ref, record_dir_id, pod_namespace, pod_name, container_name)
    on public.executor_incarnations to agentsession_fencer;
-- A pod's final object is platform data that may name its environment, so only the fencer that
-- must judge a deletion reads it; the reader role does not.
-- The log's first migration grants the driver and the reader select on every later table by
-- default, and the driver insert and update as well. Protected platform data must leave that
-- default: only the fencer reads a pod's final object, and only its own trusted function writes
-- these tables.
revoke select, insert, update, delete on public.pod_final_states
    from agentsession_driver, agentsession_reader, agentsession_gateway, agentsession_executor;
revoke insert, update, delete on public.executor_fences, public.directory_retirements,
    public.executor_incarnations
    from agentsession_driver, agentsession_gateway, agentsession_executor;
grant select on public.pod_final_states to agentsession_fencer;

create function public.agentsession_register_executor(
    p_id text, p_incarnation uuid, p_url text, p_token text, p_host_ref text, p_evidence text,
    p_evidence_reasons text[], p_record_dir_id uuid, p_pod_namespace text, p_pod_name text, p_container_name text
) returns uuid language plpgsql security definer set search_path = public, pg_temp as $$
begin
    if p_incarnation is null or p_incarnation = '00000000-0000-0000-0000-000000000000'::uuid then
        raise sqlstate 'P1011' using message = 'incarnation must not be nil';
    end if;
    if p_token is null or p_token = '' then
        raise sqlstate 'P1011' using message = 'token must not be empty';
    end if;
    if p_host_ref like 'host:%' or p_host_ref like 'pod:%' then
        if p_record_dir_id is null or p_record_dir_id = '00000000-0000-0000-0000-000000000000'::uuid then
            raise sqlstate 'P1011' using message = 'record_dir_id is required';
        end if;
    end if;
    if p_host_ref like 'pod:%' then
        if p_pod_namespace is null or p_pod_namespace = '' then
            raise sqlstate 'P1011' using message = 'pod_namespace is required';
        end if;
        if p_pod_name is null or p_pod_name = '' then
            raise sqlstate 'P1011' using message = 'pod_name is required';
        end if;
    else
        if p_pod_namespace is not null or p_pod_name is not null then
            raise sqlstate 'P1011' using message = 'pod_namespace and pod_name require a pod host_ref';
        end if;
        if p_container_name is not null then
            raise sqlstate 'P1011' using message = 'container_name requires a pod host_ref';
        end if;
    end if;
    begin
        insert into public.executor_incarnations (incarnation, executor_id, host_ref, evidence, evidence_reasons,
            record_dir_id, pod_namespace, pod_name, container_name)
        values (p_incarnation, p_id, p_host_ref, p_evidence, coalesce(p_evidence_reasons, '{}'),
            p_record_dir_id, p_pod_namespace, p_pod_name, p_container_name);
    exception when unique_violation then
        raise sqlstate 'P1010' using message = format('incarnation %s already registered', p_incarnation);
    end;
    insert into public.executors (id, incarnation, url, token, expires_at)
    values (p_id, p_incarnation, p_url, p_token, clock_timestamp() + interval '30 seconds')
    on conflict (id) do update set incarnation = excluded.incarnation, url = excluded.url,
        token = excluded.token, expires_at = excluded.expires_at;
    return p_incarnation;
end
$$;
revoke execute on function public.agentsession_register_executor(text, uuid, text, text, text, text, text[], uuid, text, text, text) from public;
grant execute on function public.agentsession_register_executor(text, uuid, text, text, text, text, text[], uuid, text, text, text) to agentsession_executor;

create function public.agentsession_remove_executor(p_id text) returns void
language sql security definer set search_path = public, pg_temp as $$
    delete from public.executors where id = p_id;
$$;
revoke execute on function public.agentsession_remove_executor(text) from public;
grant execute on function public.agentsession_remove_executor(text) to agentsession_executor;

create function public.agentsession_renew_executor(p_id text, p_incarnation uuid) returns boolean
language plpgsql security definer set search_path = public, pg_temp as $$
begin
    update public.executors set expires_at = clock_timestamp() + interval '30 seconds'
    where id = p_id and incarnation = p_incarnation and expires_at > clock_timestamp();
    return found;
end
$$;
revoke execute on function public.agentsession_renew_executor(text, uuid) from public;
grant execute on function public.agentsession_renew_executor(text, uuid) to agentsession_executor;

create function public.agentsession_reap_executors() returns void
language sql security definer set search_path = public, pg_temp as $$
    delete from public.executors where expires_at <= clock_timestamp();
$$;
revoke execute on function public.agentsession_reap_executors() from public;
grant execute on function public.agentsession_reap_executors() to agentsession_driver;

create or replace function public.agentsession_enqueue_executor_stop() returns trigger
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
            and not exists (
                select 1 from public.events cancelled
                where cancelled.session_id = new.session_id and cancelled.kind = 'cancel_applied'
                    and cancelled.author = 'driver' and cancelled.seq < new.seq
                    and (cancelled.body ->> 'turn')::integer = (planned.body ->> 'turn')::integer
                    and jsonb_typeof(cancelled.body -> 'killed') = 'array'
                    and (cancelled.body -> 'killed') ? started.call_id
            )
        on conflict (executor_id, session_id, call_id) do nothing;
    else
        insert into public.executor_stops (executor_id, session_id, call_id, epoch)
        select started.body ->> 'executor_id', new.session_id, started.call_id, new.epoch
        from jsonb_array_elements(case when jsonb_typeof(new.body -> 'killed') = 'array'
            then new.body -> 'killed' else '[]'::jsonb end) killed(value)
        join public.events started on started.session_id = new.session_id
            and started.call_id = (killed.value #>> '{}')
            and started.kind = 'tool_started' and started.author = 'executor'
        join public.events planned on planned.session_id = started.session_id
            and planned.call_id = started.call_id and planned.kind = 'tool_planned'
        where jsonb_typeof(killed.value) = 'string' and started.body ->> 'executor_id' <> ''
            and (planned.body ->> 'turn')::integer = (new.body ->> 'turn')::integer
            and not exists (
                select 1 from public.events prior
                where prior.session_id = new.session_id and prior.kind = 'cancel_applied'
                    and prior.author = 'driver' and prior.seq < new.seq
                    and (prior.body ->> 'turn')::integer = (planned.body ->> 'turn')::integer
                    and jsonb_typeof(prior.body -> 'killed') = 'array'
                    and (prior.body -> 'killed') ? started.call_id
            )
        on conflict (executor_id, session_id, call_id) do nothing;
    end if;
    return null;
end
$$;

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
            (new.kind = 'tool_result' and started.call_id = new.call_id)
            or (new.kind = 'cancel_applied' and (new.body -> 'killed') ? started.call_id
                and exists (
                    select 1 from public.events planned
                    where planned.session_id = started.session_id and planned.kind = 'tool_planned'
                        and planned.call_id = started.call_id and planned.body ->> 'turn' = new.body ->> 'turn'
                ) and not exists (
                    select 1 from public.events prior
                    where prior.session_id = new.session_id and prior.kind = 'cancel_applied'
                        and prior.author = 'driver' and prior.seq < new.seq
                        and prior.body ->> 'turn' = new.body ->> 'turn'
                        and jsonb_typeof(prior.body -> 'killed') = 'array'
                        and (prior.body -> 'killed') ? started.call_id
                ))
        )
    on conflict (executor_id, session_id, call_id) do nothing;
    return null;
end
$$;

drop trigger events_enqueue_namespace_stop on public.events;
create trigger events_enqueue_namespace_stop after insert on public.events for each row
    when (new.author = 'driver' and (
        new.kind = 'cancel_applied'
        or (new.kind = 'tool_result' and new.body ->> 'status' = 'may_have_run')
    ))
    execute function public.agentsession_enqueue_namespace_stop();

create function public.agentsession_record_final_state(p_uid text, p_object jsonb) returns void
language plpgsql security definer set search_path = public, pg_temp as $$
begin
    if not pg_has_role(session_user, 'agentsession_fencer', 'MEMBER') then
        raise exception 'recording pod final state requires the fencer role' using errcode = '42501';
    end if;
    if p_uid is null or p_uid = '' or p_object #>> '{metadata,uid}' is distinct from p_uid then
        raise exception 'pod final state UID does not match';
    end if;
    insert into public.pod_final_states (pod_uid, object, observed_at)
    values (p_uid, p_object, clock_timestamp()) on conflict (pod_uid) do nothing;
end
$$;
revoke execute on function public.agentsession_record_final_state(text, jsonb) from public;
grant execute on function public.agentsession_record_final_state(text, jsonb) to agentsession_fencer;

create function public.agentsession_fence(
    p_executor_id text, p_incarnation uuid, p_host_ref text, p_method text, p_proof text
) returns bigint language plpgsql security definer set search_path = public, pg_temp as $$
declare
    target public.executor_incarnations%rowtype;
    current_inc public.executor_incarnations%rowtype;
    fence_id bigint;
begin
    -- Serialize fence creation with credential checks and starts for this executor id.
    perform 1 from public.executors where id = p_executor_id for update;
    select * into target from public.executor_incarnations
        where incarnation = p_incarnation and executor_id = p_executor_id;
    if not found or target.host_ref is distinct from p_host_ref or target.host_ref like 'legacy:%' then
        raise exception 'incarnation and host_ref do not identify a fenceable executor';
    end if;
    if p_method = 'host_rebooted' then
        if not pg_has_role(session_user, 'agentsession_executor', 'MEMBER') or target.host_ref not like 'host:%' then
            raise exception 'host_rebooted requires the executor role and a host incarnation' using errcode = '42501';
        end if;
        select i.* into current_inc
        from public.executors e join public.executor_incarnations i on i.incarnation = e.incarnation
        where e.id = p_executor_id and e.token = p_proof and i.executor_id = p_executor_id;
        if not found or current_inc.incarnation = target.incarnation
            or current_inc.registered_at <= target.registered_at
            or current_inc.host_ref not like 'host:%'
            or split_part(current_inc.host_ref, ':', 2) = ''
            or split_part(current_inc.host_ref, ':', 2) is distinct from split_part(target.host_ref, ':', 2)
            or split_part(current_inc.host_ref, ':', 3) = ''
            or split_part(current_inc.host_ref, ':', 3) = split_part(target.host_ref, ':', 3) then
            raise exception 'host_rebooted proof does not name a newer boot of the same executor';
        end if;
    elsif p_method = 'pod_deleted' then
        if not pg_has_role(session_user, 'agentsession_fencer', 'MEMBER') then
            raise exception 'pod_deleted requires the fencer role' using errcode = '42501';
        end if;
        if target.host_ref not like 'pod:%' or target.container_name is null
            or p_proof::jsonb ->> 'route' is distinct from 'termination_message'
            or not exists (
                select 1 from public.pod_final_states p,
                    lateral jsonb_array_elements(coalesce(p.object #> '{status,containerStatuses}', '[]'::jsonb)) s,
                    lateral (values (s #>> '{state,terminated,message}'),
                                    (s #>> '{lastState,terminated,message}')) messages(message),
                    lateral regexp_split_to_table(coalesce(messages.message, ''), E'\\n') line
                where p.pod_uid = substring(target.host_ref from 5)
                    and p.object #>> '{metadata,uid}' = p.pod_uid
                    and p.object #>> '{metadata,namespace}' = target.pod_namespace
                    and p.object #>> '{metadata,name}' = target.pod_name
                    and s ->> 'name' = target.container_name
                    and (line = p_incarnation::text or right(line, length(p_incarnation::text) + 2) = ': ' || p_incarnation::text)
            ) then
            raise exception 'pod_deleted has no matching terminated container evidence';
        end if;
    else
        raise exception 'unknown fence method %', p_method;
    end if;
    insert into public.executor_fences (executor_id, incarnation, host_ref, method, actor)
    values (p_executor_id, p_incarnation, p_host_ref, p_method, 'service:' || session_user)
    on conflict (incarnation) do nothing;
    select id into fence_id from public.executor_fences where incarnation = p_incarnation;
    return fence_id;
end
$$;
revoke execute on function public.agentsession_fence(text, uuid, text, text, text) from public;
grant execute on function public.agentsession_fence(text, uuid, text, text, text) to agentsession_fencer, agentsession_executor;

create function public.agentsession_fence_session(p_fence_id bigint, p_after uuid) returns uuid
language plpgsql security definer set search_path = public, pg_temp as $$
declare
    f public.executor_fences%rowtype;
    sid uuid;
    next_seq bigint;
    reaper_key text;
    holder text;
begin
    select * into f from public.executor_fences where id = p_fence_id;
    if not found then
        raise exception 'unknown executor fence %', p_fence_id;
    end if;
    reaper_key := f.executor_id || '/' || f.incarnation::text;
    select id, head_seq + 1 into sid, next_seq from public.sessions
    where id > p_after and reapers ? reaper_key and coalesce((reapers -> reaper_key ->> 'fenced')::boolean, false) = false
    order by id limit 1 for no key update;
    if not found then
        return null;
    end if;
    update public.sessions
    set reapers = jsonb_set(reapers, array[reaper_key, 'fenced'], 'true'::jsonb),
        head_seq = next_seq
    where id = sid
    returning case when lease_expires_at > clock_timestamp() then lease_owner end into holder;
    delete from public.executor_stops stop
    where stop.session_id = sid and stop.executor_id = f.executor_id and exists (
        select 1 from public.events started where started.session_id = sid
            and started.call_id = stop.call_id and started.kind = 'tool_started'
            and started.body ->> 'executor_incarnation' = f.incarnation::text
    );
    insert into public.events (session_id, seq, kind, author, actor, epoch, body)
    values (sid, next_seq, 'calls_fenced', 'driver', f.actor, 0,
        jsonb_build_object('fence_id', f.id, 'method', f.method, 'executor_id', f.executor_id, 'incarnation', f.incarnation));
    -- The fence is the proof that no process of the incarnation exists: a newer boot of its host,
    -- or the terminated container it ran in. Its reaper is a process of that same boot and
    -- container, started by the executor with no placement of its own, so no consumer of its
    -- rights survives the fence, and no right of it can be taken again, since every consume needs
    -- that incarnation's current credential. So a right it consumed is discharged here, whether
    -- its child was made or not, and a right it never took is revoked. Both close in this
    -- transaction. Only the two methods whose proof is checked above close anything.
    update public.launch_tickets set state = 'closed',
        closed_reason = case when state = 'consumed' then 'discharged' else 'revoked' end,
        closed_detail = format('calls_fenced at %s: fence %s, %s', next_seq, f.id, f.method),
        closed_seq = next_seq
    where session_id = sid and incarnation = f.incarnation and state <> 'closed'
        and f.method in ('host_rebooted', 'pod_deleted');
    perform pg_notify('agentsession', json_strip_nulls(json_build_object('session', sid, 'seq', next_seq, 'owner', holder))::text);
    return sid;
end
$$;
revoke execute on function public.agentsession_fence_session(bigint, uuid) from public;
grant execute on function public.agentsession_fence_session(bigint, uuid) to agentsession_fencer, agentsession_executor;

create function public.agentsession_guard_calls_fenced() returns trigger
language plpgsql set search_path = pg_catalog, public as $$
declare
    fence_owner name;
begin
    if new.kind in ('calls_fenced', 'processes_ended', 'processes_lost', 'cgroup_retired')
        or (tg_op = 'UPDATE' and old.kind in ('calls_fenced', 'processes_ended', 'processes_lost', 'cgroup_retired')) then
        select pg_get_userbyid(proowner) into fence_owner from pg_proc
        where oid = 'public.agentsession_fence_session(bigint,uuid)'::regprocedure;
        if current_user <> fence_owner then
            raise exception 'fence and executor evidence may only be published by their trusted functions' using errcode = '42501';
        end if;
    end if;
    return new;
end
$$;
revoke execute on function public.agentsession_guard_calls_fenced() from public;
create trigger events_guard_calls_fenced_insert before insert on public.events
    for each row execute function public.agentsession_guard_calls_fenced();
create trigger events_guard_calls_fenced_update before update on public.events
    for each row execute function public.agentsession_guard_calls_fenced();

create function public.agentsession_blocked(sid uuid) returns boolean
language sql stable set search_path = pg_catalog, public as $$
    select cardinality(s.stop_pending) > 0 or cardinality(s.held_by) > 0 or exists (
        select 1 from public.sessions a where a.id = any(s.ancestors) and cardinality(a.stop_pending) > 0)
    from public.sessions s where s.id = sid;
$$;
revoke execute on function public.agentsession_blocked(uuid) from public;
grant execute on function public.agentsession_blocked(uuid) to agentsession_gateway, agentsession_driver, agentsession_executor;

-- A charge records only the cost of a refused in-flight reply. Check the driver lease and stop
-- boundary at the database boundary as well as in the Go writer.
create function public.agentsession_guard_model_outcome() returns trigger
language plpgsql set search_path = pg_catalog, public as $$
declare
    session_turn integer;
    session_epoch bigint;
    expires timestamptz;
begin
    if tg_op = 'UPDATE' and (
        old.kind = 'model_charge' or new.kind = 'model_charge'
        or (old.kind = 'model_reply' and coalesce(old.body ->> 'attempt_id', '') <> '')
        or (new.kind = 'model_reply' and coalesce(new.body ->> 'attempt_id', '') <> '')
    ) then
        raise exception 'model attempt outcomes are immutable' using errcode = '42501';
    end if;
    if new.kind = 'model_reply' and coalesce(new.body ->> 'attempt_id', '') <> ''
        and coalesce(new.body ->> 'turn', '') !~ '^[1-9][0-9]*$' then
        raise sqlstate 'P1001' using message = 'model attempt needs a positive turn';
    end if;
    if new.kind <> 'model_charge' then
        return new;
    end if;
    if not pg_has_role(session_user, 'agentsession_driver', 'MEMBER') or new.author <> 'driver' then
        raise sqlstate 'P1001' using message = 'model charge requires the driver';
    end if;
    if jsonb_typeof(new.body) <> 'object'
        or new.body - array['turn', 'step', 'attempt_id', 'usage']::text[] <> '{}'::jsonb
        or coalesce(new.body ->> 'attempt_id', '') = ''
        or coalesce(new.body ->> 'turn', '') !~ '^[1-9][0-9]*$'
        or coalesce(new.body ->> 'step', '') !~ '^[1-9][0-9]*$'
        or jsonb_typeof(new.body -> 'usage') is distinct from 'object'
        or (new.body -> 'usage') - array['input', 'output', 'cache_write', 'cache_read', 'reasoning', 'cost_usd', 'metered', 'estimated']::text[] <> '{}'::jsonb
        or new.body #> '{usage,metered}' is distinct from 'true'::jsonb
        or (coalesce((new.body #>> '{usage,input}')::numeric, 0) = 0
            and coalesce((new.body #>> '{usage,output}')::numeric, 0) = 0
            and coalesce((new.body #>> '{usage,cache_write}')::numeric, 0) = 0
            and coalesce((new.body #>> '{usage,cache_read}')::numeric, 0) = 0
            and coalesce((new.body #>> '{usage,reasoning}')::numeric, 0) = 0
            and coalesce((new.body #>> '{usage,cost_usd}')::numeric, 0) = 0)
        or new.batch_length <> 1 or new.raw is not null then
        raise sqlstate 'P1001' using message = 'invalid or unmetered model charge';
    end if;
    select open_turn, lease_epoch, lease_expires_at into session_turn, session_epoch, expires
    from public.sessions where id = new.session_id for no key update;
    if not found or expires is null or expires <= clock_timestamp() or session_epoch <> new.epoch then
        raise sqlstate 'P1007' using message = 'model charge lease is not live';
    end if;
    if session_turn = 0 or session_turn::text <> new.body ->> 'turn'
        or not public.agentsession_blocked(new.session_id) then
        raise sqlstate 'P1001' using message = 'model charge requires the open stopping turn';
    end if;
    return new;
end
$$;
revoke execute on function public.agentsession_guard_model_outcome() from public;
create trigger events_guard_model_outcome_insert before insert on public.events
    for each row execute function public.agentsession_guard_model_outcome();
create trigger events_guard_model_outcome_update before update on public.events
    for each row execute function public.agentsession_guard_model_outcome();

create function public.agentsession_call_fenced(sid uuid, target_call text) returns boolean
language sql stable security definer set search_path = public, pg_temp as $$
    select exists (select 1 from public.events started join public.executor_fences f
        on f.incarnation::text = started.body ->> 'executor_incarnation'
        where started.session_id = sid and started.call_id = target_call
            and started.kind = 'tool_started' and started.author = 'executor');
$$;
revoke execute on function public.agentsession_call_fenced(uuid, text) from public;
grant execute on function public.agentsession_call_fenced(uuid, text) to agentsession_gateway, agentsession_driver, agentsession_executor;

-- Applies the reaper rules of one executor fact to the session row the caller holds. A repeated
-- report answers 'repeat' and changes nothing; a refusal raises P1007 (fenced) or P1008 naming
-- its rule as stale_report, stale_generation or cgroup_retired.
create function public.agentsession_reaper_apply(sid uuid, event_seq bigint, event_kind text, event_body jsonb)
returns text language plpgsql set search_path = pg_catalog, public as $$
declare
    exec_id text := event_body ->> 'executor_id';
    inc_text text := coalesce(event_body ->> 'incarnation', event_body ->> 'executor_incarnation');
    inc uuid;
    key text;
    reg public.executor_incarnations%rowtype;
    all_reapers jsonb;
    entry jsonb;
    gen bigint;
    g bigint := coalesce((event_body ->> 'generation')::bigint, 0);
    cut bigint;
    head bigint;
    pending bigint[];
    cgroup text := nullif(nullif(coalesce(event_body ->> 'cgroup_id', ''), ''), '0');
    req bigint := coalesce((event_body ->> 'request_seq')::bigint, 0);
    other record;
    lost jsonb;
    changed boolean := false;
begin
    begin
        inc := inc_text::uuid;
    exception when others then
        raise sqlstate 'P1008' using message = 'stale_generation: the event names no incarnation';
    end;
    select * into reg from public.executor_incarnations where incarnation = inc;
    if not found or reg.executor_id is distinct from exec_id then
        raise sqlstate 'P1008' using message = 'stale_report: the incarnation is not one of this executor id';
    end if;
    key := exec_id || '/' || inc::text;
    select reapers, head_seq, stop_pending into all_reapers, head, pending from public.sessions where id = sid;
    entry := all_reapers -> key;
    if exists (select 1 from public.executor_fences where incarnation = inc)
        or coalesce((entry ->> 'fenced')::boolean, false) then
        raise sqlstate 'P1007' using message = format('incarnation %s is fenced', inc);
    end if;
    gen := coalesce((entry ->> 'generation')::bigint, 0);
    if event_kind = 'launch_reserved' then
        if event_body ->> 'launch_kind' = 'reaper' then
            if entry is null then
                if g <> 1 then
                    raise sqlstate 'P1008' using message = 'stale_generation: the first reaper of an incarnation is generation 1';
                end if;
                entry := jsonb_build_object('generation', 0, 'last_started', 0, 'last_reserved', 0, 'cutoff', 0,
                    'lost', '[]'::jsonb, 'fenced', false, 'cgroup_ids', '{}'::jsonb, 'retired_cgroup_ids', '{}'::jsonb);
            elsif g <> gen + 1 then
                raise sqlstate 'P1008' using message = format('stale_generation: a reaper after generation %s is %s, not %s', gen, gen + 1, g);
            elsif not (entry -> 'lost') @> to_jsonb(gen) and (
                exists (select 1 from public.launch_tickets t where t.session_id = sid
                    and t.incarnation = inc and t.generation = gen and t.state <> 'closed')
                or ((entry ->> 'last_started')::bigint > (entry ->> 'cutoff')::bigint
                    and (entry ->> 'drained_generation')::bigint is distinct from gen)) then
                raise sqlstate 'P1008' using message = format('stale_generation: generation %s is neither lost nor discharged', gen);
            end if;
        elsif entry is null or g <> gen then
            raise sqlstate 'P1008' using message = format('stale_generation: a %s names generation %s, the recorded one is %s',
                event_body ->> 'launch_kind', g, coalesce(gen, 0));
        elsif (entry ->> 'drained_generation')::bigint = g then
            raise sqlstate 'P1008' using message = format('stale_generation: generation %s has drained', g);
        elsif exists (select 1 from public.stop_drains d where d.session_id = sid and d.request_seq = 0
            and d.incarnation = inc and d.generation = g) then
            raise sqlstate 'P1008' using message = format('stale_generation: generation %s is draining', g);
        else
            cgroup := coalesce(cgroup, entry -> 'cgroup_ids' ->> g::text);
        end if;
        if cgroup is not null then
            if coalesce(entry -> 'cgroup_ids' ->> g::text, cgroup) <> cgroup then
                raise sqlstate 'P1008' using message = format('stale_generation: generation %s recorded another cgroup', g);
            end if;
            if exists (select 1 from jsonb_each(all_reapers) r
                join public.executor_incarnations i on r.key = i.executor_id || '/' || i.incarnation::text
                where i.executor_id = exec_id and i.host_ref = reg.host_ref
                    and r.value -> 'retired_cgroup_ids' ? cgroup) then
                raise sqlstate 'P1008' using message = format('cgroup_retired: cgroup %s is retired', cgroup);
            end if;
            entry := jsonb_set(entry, '{cgroup_ids}', coalesce(entry -> 'cgroup_ids', '{}'::jsonb)
                || jsonb_build_object(g::text, cgroup::numeric));
        end if;
        entry := entry || jsonb_build_object('generation', g, 'last_reserved', event_seq, 'settled_reserved', coalesce((entry ->> 'settled_reserved')::bigint, 0));
        if event_body ->> 'launch_kind' = 'reaper' then
            if entry ? 'starts' then
                entry := jsonb_set(entry, '{starts}', coalesce((select jsonb_object_agg(s.key, s.value)
                    from jsonb_each(entry -> 'starts') s where s.key::bigint >= g), '{}'::jsonb));
            end if;
            if (entry ->> 'drained_generation')::bigint < g
                and not (entry -> 'lost') @> (entry -> 'drained_generation') then
                entry := jsonb_set(entry, '{cgroup_ids}',
                    coalesce(entry -> 'cgroup_ids', '{}'::jsonb) - (entry ->> 'drained_generation'));
            end if;
        end if;
        update public.sessions set reapers = jsonb_set(reapers, array[key], entry, true), evidence_round = 0
        where id = sid;
        return 'ok';
    end if;
    if event_kind = 'tool_started' then
        if entry is null then
            if g <> 1 then
                raise sqlstate 'P1008' using message = 'stale_generation: the first call on an incarnation names generation 1';
            end if;
            entry := jsonb_build_object('generation', 0, 'last_started', 0, 'cutoff', 0, 'lost', '[]'::jsonb,
                'fenced', false, 'cgroup_ids', '{}'::jsonb, 'retired_cgroup_ids', '{}'::jsonb);
        elsif g < gen or g > gen + 1 or (g = gen + 1
            and (entry ->> 'last_started')::bigint > (entry ->> 'cutoff')::bigint
            and not (entry -> 'lost') @> to_jsonb(gen)) then
            raise sqlstate 'P1008' using message = format('stale_generation: generation %s after %s', g, gen);
        end if;
        if reg.host_ref like 'host:%' then
            if cgroup is null then
                raise sqlstate 'P1008' using message = 'stale_generation: a host call needs its cgroup_id';
            end if;
            if coalesce(entry -> 'cgroup_ids' ->> g::text, cgroup) <> cgroup then
                raise sqlstate 'P1008' using message = format('stale_generation: generation %s recorded another cgroup', g);
            end if;
            if exists (select 1 from jsonb_each(all_reapers) r
                join public.executor_incarnations i on r.key = i.executor_id || '/' || i.incarnation::text
                where i.executor_id = exec_id and i.host_ref = reg.host_ref
                    and r.value -> 'retired_cgroup_ids' ? cgroup) then
                raise sqlstate 'P1008' using message = format('cgroup_retired: cgroup %s is retired', cgroup);
            end if;
            entry := jsonb_set(entry, '{cgroup_ids}', coalesce(entry -> 'cgroup_ids', '{}'::jsonb) || jsonb_build_object(g::text, cgroup::numeric));
        end if;
        -- The generation's own last start, by its log sequence, kept per generation and keyed by
        -- the generation the start named - never by a call's latest identity, which a retry in a
        -- later generation would overwrite. last_started stays the incarnation's watermark, which
        -- the aggregate reads; a report's cutoff is read from this generation's entry.
        entry := entry || jsonb_build_object('generation', g, 'last_started', event_seq,
            'starts', coalesce(entry -> 'starts', '{}'::jsonb) || jsonb_build_object(g::text, event_seq));
        update public.sessions set reapers = jsonb_set(reapers, array[key], entry, true), evidence_round = 0 where id = sid;
        return 'ok';
    elsif event_kind = 'processes_lost' then
        if entry is null or reg.host_ref like 'legacy:%' then
            raise sqlstate 'P1008' using message = 'stale_report: the session has no reaper entry for this incarnation';
        end if;
        if g <> gen and g <> gen + 1 then
            raise sqlstate 'P1008' using message = format('stale_report: lost generation %s at %s', g, gen);
        end if;
        if (entry ->> 'drained_generation')::bigint = g or exists (
            select 1 from public.events e
            join public.executor_incarnations source on source.incarnation::text = e.body ->> 'incarnation'
            where e.session_id = sid and e.kind = 'processes_ended'
                and source.executor_id = exec_id and source.host_ref = reg.host_ref
                and e.body ->> 'scope' = 'session_cgroup' and coalesce(e.body ->> 'drain_id', '') <> ''
                and e.body ->> 'cgroup_id' = entry -> 'cgroup_ids' ->> g::text
        ) then
            return 'repeat';
        end if;
        lost := entry -> 'lost';
        if not lost @> to_jsonb(g) then
            lost := lost || to_jsonb(g);
        end if;
        entry := entry || jsonb_build_object('generation', g, 'lost', lost);
        update public.sessions set reapers = jsonb_set(reapers, array[key], entry) where id = sid;
        return 'ok';
    elsif event_kind = 'cgroup_retired' then
        if not req = any(pending) or reg.host_ref not like 'host:%' or cgroup is null then
            raise sqlstate 'P1008' using message = 'stale_report: no pending stop names this retirement';
        end if;
        if entry is null or not exists (
            select 1 from jsonb_each_text(coalesce(entry -> 'cgroup_ids', '{}'::jsonb)) recorded
            where recorded.value = cgroup
        ) then
            raise sqlstate 'P1008' using message = 'stale_report: cgroup_id does not match the recorded instance';
        end if;
        entry := jsonb_set(entry, array['retired_cgroup_ids', cgroup],
            coalesce(entry -> 'retired_cgroup_ids' -> cgroup, '[]'::jsonb) || to_jsonb(req), true);
        update public.sessions set reapers = jsonb_set(reapers, array[key], entry, true) where id = sid;
        return 'ok';
    elsif event_kind = 'processes_ended' then
        cut := (event_body ->> 'cutoff')::bigint;
        -- A drain challenge is answered once, whatever the report's scope: the same observation
        -- again is a repeat, and a different one under that challenge is never a new observation.
        if coalesce(event_body ->> 'drain_id', '') <> '' then
            if exists (select 1 from public.events e where e.session_id = sid
                and e.kind = 'processes_ended' and e.body ->> 'drain_id' = event_body ->> 'drain_id'
                and e.body <> event_body) then
                raise sqlstate 'P1008' using message = 'stale_report: another observation already answered that drain';
            end if;
            if exists (select 1 from public.events e where e.session_id = sid
                and e.kind = 'processes_ended' and e.body ->> 'drain_id' = event_body ->> 'drain_id') then
                return 'repeat';
            end if;
        end if;
        if cut is null or cut > head then
            raise sqlstate 'P1008' using message = 'stale_report: the cutoff is above the head';
        end if;
        if coalesce(event_body ->> 'scope', '') = 'session_cgroup' then
            if reg.host_ref not like 'host:%' or cgroup is null or not req = any(pending) then
                raise sqlstate 'P1008' using message = 'stale_report: a session_cgroup report needs a pending stop';
            end if;
            if not exists (
                select 1 from jsonb_each(all_reapers) r
                join public.executor_incarnations i on r.key = i.executor_id || '/' || i.incarnation::text
                where i.executor_id = exec_id and i.host_ref = reg.host_ref
                    and r.value -> 'retired_cgroup_ids' -> cgroup @> to_jsonb(req)
            ) then
                raise sqlstate 'P1008' using message = 'stale_report: the cgroup was not retired for that stop';
            end if;
            for other in
                select r.key, r.value from jsonb_each(all_reapers) r
                join public.executor_incarnations i on r.key = i.executor_id || '/' || i.incarnation::text
                where i.executor_id = exec_id and i.host_ref = reg.host_ref
            loop
                if exists (select 1 from public.events started
                    where started.session_id = sid and started.kind = 'tool_started' and started.seq > cut
                        and started.body ->> 'executor_id' || '/' || (started.body ->> 'executor_incarnation') = other.key
                        and other.value -> 'cgroup_ids' ->> (started.body ->> 'generation') = cgroup) then
                    raise sqlstate 'P1008' using message = 'stale_report: a covered call started after the cutoff';
                end if;
                entry := other.value;
                lost := coalesce((select jsonb_agg(l) from jsonb_array_elements(entry -> 'lost') l
                    where entry -> 'cgroup_ids' ->> (l #>> '{}') is distinct from cgroup), '[]'::jsonb);
                if lost <> entry -> 'lost' then
                    entry := jsonb_set(entry, '{lost}', lost);
                    changed := true;
                end if;
                if entry -> 'cgroup_ids' ->> (entry ->> 'generation') = cgroup and (entry ->> 'cutoff')::bigint < cut then
                    entry := jsonb_set(entry, '{cutoff}', to_jsonb(cut));
                    changed := true;
                end if;
                update public.sessions set reapers = jsonb_set(reapers, array[other.key], entry) where id = sid;
                select reapers into all_reapers from public.sessions where id = sid;
            end loop;
            -- A first answer to a drain challenge is the instance's authenticated empty, so it is
            -- recorded even when it moves no cutoff.
            if not changed and coalesce(event_body ->> 'drain_id', '') = '' then
                return 'repeat';
            end if;
            return 'ok';
        end if;
        -- A report answers for one generation, and its cutoff is that generation's own last
        -- committed start, by log sequence - zero when it started none. Equality, not a bound:
        -- an inflated cutoff would cover work this generation never did, and a stale one would
        -- leave work uncovered. The incarnation's watermark is a different number, read only by
        -- the aggregate.
        if entry is null or g <> gen or (entry -> 'lost') @> to_jsonb(g)
            or coalesce((entry -> 'starts' ->> g::text)::bigint, 0) <> cut then
            raise sqlstate 'P1008' using message = format('stale_report: generation %s cutoff %s, this generation started %s',
                g, cut, coalesce((entry -> 'starts' ->> g::text)::bigint, 0));
        end if;
        if coalesce(event_body ->> 'drain_id', '') = '' and (entry ->> 'cutoff')::bigint = cut then
            return 'repeat';
        end if;
        if cgroup is not null and (entry -> 'cgroup_ids' ->> g::text) is distinct from cgroup then
            raise sqlstate 'P1008' using message = 'stale_report: the generation recorded another cgroup';
        end if;
        -- A retired instance is answered only by the group evidence of its retirement. The
        -- generation's reaper may answer after it: a reaper that was read as lost may only have
        -- stopped answering, and the group reading clears that loss. Its report would then
        -- discharge rights and move a cutoff for an instance whose evidence the group drain owns.
        -- A generation whose instance is another one, and a fence, are not affected.
        if exists (select 1 from jsonb_each(all_reapers) r
            join public.executor_incarnations i on r.key = i.executor_id || '/' || i.incarnation::text
            where i.executor_id = exec_id and i.host_ref = reg.host_ref
                and r.value -> 'retired_cgroup_ids' ? (entry -> 'cgroup_ids' ->> g::text)) then
            raise sqlstate 'P1008' using message = format('cgroup_retired: generation %s ran in cgroup %s, which is retired',
                g, entry -> 'cgroup_ids' ->> g::text);
        end if;
        entry := jsonb_set(entry, '{cutoff}', to_jsonb(greatest(cut, (entry ->> 'cutoff')::bigint)));
        if coalesce(event_body ->> 'drain_id', '') <> '' then
            entry := jsonb_set(entry, '{drained_generation}', to_jsonb(g));
        end if;
        update public.sessions set reapers = jsonb_set(reapers, array[key], entry) where id = sid;
        return 'ok';
    end if;
    raise exception 'agentsession_reaper_apply does not take %', event_kind;
end
$$;
revoke execute on function public.agentsession_reaper_apply(uuid, bigint, text, jsonb) from public;

drop function public.agentsession_append_event(uuid, bigint, text, text, bigint, jsonb, bytea, text, text);
create function public.agentsession_append_event_v2(
    sid uuid, next_seq bigint, event_kind text, event_author text, event_epoch bigint,
    event_body jsonb, event_raw bytea, target_call text, notify_channel text
) returns bigint language plpgsql volatile security invoker set search_path = pg_catalog, public as $$
declare
    planned_turn integer;
    placement text;
    started boolean;
    result_seq bigint;
    prior_kind text;
    prior_seq bigint;
    prior_body jsonb;
    prior_raw bytea;
    prior_batch_length integer;
    holder text;
    door_owner name;
begin
    -- Go reads a tool_result's keys ignoring case, where this log reads status and call_id by
    -- their exact keys. A body that spells either another way is refused, so both readers agree on
    -- what the result says and which call it ends. chr(383), the long s, folds to s in Go.
    if event_kind = 'tool_result' and jsonb_typeof(event_body) = 'object' then
        if exists (select 1 from jsonb_object_keys(event_body) k where k not in ('status', 'call_id')
            and lower(translate(k, chr(383), 's')) in ('status', 'call_id')) then
            raise sqlstate 'P1001' using message = 'a tool_result names its status and its call only as status and call_id';
        end if;
    end if;
    -- A not_started result closes a call the live lease holder may still run, so it is written only
    -- through agentsession_end_not_started, which runs as its owner and calls this function. Any
    -- other caller runs this function as itself and is refused here, before a result already in
    -- the log could answer it as a repeat. events_guard_not_started refuses a plain insert.
    if event_kind = 'tool_result' and event_body ->> 'status' = 'not_started' then
        select pg_get_userbyid(proowner) into door_owner from pg_proc
        where oid = 'public.agentsession_end_not_started(uuid, text, uuid, text, bigint, text, text, uuid, uuid, text, jsonb, bytea, bigint)'::regprocedure;
        if current_user is distinct from door_owner then
            raise sqlstate 'P1001' using message = 'a not_started result is written only through agentsession_end_not_started';
        end if;
    end if;
    if event_kind = 'model_reply' and coalesce(event_body ->> 'attempt_id', '') <> '' then
        select kind, seq, body, raw, batch_length into prior_kind, prior_seq, prior_body, prior_raw, prior_batch_length
        from public.events where session_id = sid and kind in ('model_reply', 'model_charge')
            and body ->> 'turn' = event_body ->> 'turn' and body ->> 'attempt_id' = event_body ->> 'attempt_id';
        if found then
            if prior_kind = 'model_reply' and prior_body = event_body and prior_raw is not distinct from event_raw
                and (notify_channel is null or prior_batch_length = 1) then
                return prior_seq;
            end if;
            raise sqlstate 'P1014' using message = 'model attempt already has a different outcome or batch';
        end if;
    end if;
    if event_kind in ('tool_started', 'model_reply') and public.agentsession_blocked(sid) then
        raise sqlstate 'P1006' using message = format('a stop of session %s or an ancestor is pending', sid);
    end if;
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
        elsif event_author = 'executor' and public.agentsession_call_fenced(sid, target_call) then
            raise sqlstate 'P1007' using message = format('the incarnation that started call %s is fenced', target_call);
        elsif result_seq is not null then
            return result_seq;
        end if;
    end if;
    insert into public.events (session_id, seq, kind, author, epoch, body, raw)
        values (sid, next_seq, event_kind, event_author, event_epoch, event_body, event_raw);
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
revoke execute on function public.agentsession_append_event_v2(uuid, bigint, text, text, bigint, jsonb, bytea, text, text) from public;
grant execute on function public.agentsession_append_event_v2(uuid, bigint, text, text, bigint, jsonb, bytea, text, text)
    to agentsession_driver, agentsession_executor;

-- Check a lost acknowledgement before the head and stop boundary: the exact committed batch is
-- still the answer, but a different plan or a charged attempt is never replayed as fresh work.
create function public.agentsession_append_reply_plan_v2(
    p_sid uuid, p_epoch bigint, p_expected_head bigint, p_reply jsonb, p_reply_raw bytea,
    p_plan jsonb, p_plan_raw bytea, p_call text, p_channel text
) returns table(reply_seq bigint, plan_seq bigint)
language plpgsql security invoker set search_path = pg_catalog, public as $$
declare
    head bigint;
    current_epoch bigint;
    expires timestamptz;
    prior_kind text;
    prior_body jsonb;
    prior_raw bytea;
    prior_batch_length integer;
    prior_seq bigint;
    prior_plan_body jsonb;
    prior_plan_raw bytea;
    first_seq bigint;
    second_seq bigint;
begin
    select head_seq, lease_epoch, lease_expires_at into head, current_epoch, expires
    from public.sessions where id = p_sid for no key update;
    if not found then
        raise sqlstate 'P1012' using message = 'no such session';
    end if;
    if current_epoch <> p_epoch or expires is null or expires <= clock_timestamp() then
        raise sqlstate 'P1007' using message = 'reply-plan lease is not live';
    end if;
    if coalesce(p_reply ->> 'attempt_id', '') <> '' then
        select kind, seq, body, raw, batch_length into prior_kind, prior_seq, prior_body, prior_raw, prior_batch_length
        from public.events where session_id = p_sid and kind in ('model_reply', 'model_charge')
            and body ->> 'turn' = p_reply ->> 'turn' and body ->> 'attempt_id' = p_reply ->> 'attempt_id';
        if found then
            if prior_kind <> 'model_reply' or prior_body <> p_reply or prior_raw is distinct from p_reply_raw
                or prior_batch_length <> 2 then
                raise sqlstate 'P1014' using message = 'model attempt already has a different outcome or batch';
            end if;
            select body, raw into prior_plan_body, prior_plan_raw from public.events
            where session_id = p_sid and seq = prior_seq + 1 and kind = 'tool_planned' and author = 'driver';
            if not found or prior_plan_body <> p_plan or prior_plan_raw is distinct from p_plan_raw then
                raise sqlstate 'P1014' using message = 'model attempt retry has a different plan';
            end if;
            return query select prior_seq, prior_seq + 1;
            return;
        end if;
    end if;
    if head <> p_expected_head then
        raise sqlstate 'P1013' using message = 'session head moved after the model request';
    end if;
    if public.agentsession_blocked(p_sid) then
        raise sqlstate 'P1006' using message = 'a stop of the session or an ancestor is pending';
    end if;
    first_seq := head + 1;
    insert into public.events (session_id, seq, kind, author, epoch, body, raw, batch_length)
        values (p_sid, first_seq, 'model_reply', 'driver', p_epoch, p_reply, p_reply_raw, 2);
    second_seq := public.agentsession_append_event_v2(
        p_sid, first_seq + 1, 'tool_planned', 'driver', p_epoch, p_plan, p_plan_raw, p_call, p_channel);
    return query select first_seq, second_seq;
end
$$;
revoke execute on function public.agentsession_append_reply_plan_v2(uuid, bigint, bigint, jsonb, bytea, jsonb, bytea, text, text) from public;
grant execute on function public.agentsession_append_reply_plan_v2(uuid, bigint, bigint, jsonb, bytea, jsonb, bytea, text, text) to agentsession_driver;

-- The row lock is held until the evidence transaction commits, so registration replacement
-- cannot race a successful credential check. The token is a bound argument and is never returned.
create function public.agentsession_authorize_executor(
    p_id text, p_reporter uuid, p_token text, p_reported uuid
) returns boolean language plpgsql security definer set search_path = public, pg_temp as $$
begin
    if not pg_has_role(session_user, 'agentsession_executor', 'MEMBER') then
        return false;
    end if;
    perform 1 from public.executors e
    where e.id = p_id and e.incarnation = p_reporter and p_token <> '' and e.token = p_token
        and e.expires_at > clock_timestamp()
        and not exists (select 1 from public.executor_fences f where f.incarnation = p_reporter)
        and exists (select 1 from public.executor_incarnations i
            where i.incarnation = p_reported and i.executor_id = p_id)
    for share;
    return found;
end
$$;
revoke execute on function public.agentsession_authorize_executor(text, uuid, text, uuid) from public;

drop function public.agentsession_finish_executor_stop(text, uuid, uuid, text);
create function public.agentsession_finish_executor_stop_v2(
    p_id text, p_reporter uuid, p_token text, p_sid uuid, p_call text
) returns boolean language plpgsql security definer set search_path = public, pg_temp as $$
declare
    holder text;
begin
    if not public.agentsession_authorize_executor(p_id, p_reporter, p_token, p_reporter) then
        return false;
    end if;
    delete from public.executor_stops
    where executor_id = p_id and session_id = p_sid and call_id = p_call;
    if found then
        select case when lease_expires_at > clock_timestamp() then lease_owner end
        into holder from public.sessions where id = p_sid;
        perform pg_notify('agentsession', json_strip_nulls(json_build_object(
            'session', p_sid, 'seq', 0, 'state_changed', true, 'owner', holder))::text);
    end if;
    return true;
end
$$;
revoke execute on function public.agentsession_finish_executor_stop_v2(text, uuid, text, uuid, text) from public;
grant execute on function public.agentsession_finish_executor_stop_v2(text, uuid, text, uuid, text) to agentsession_executor;

-- Reaper evidence is not an ordinary event write. Only these definer paths can change the
-- materialized reaper state; callers keep the update privileges needed for the rest of the head.
create function public.agentsession_guard_reapers() returns trigger
language plpgsql set search_path = pg_catalog, public as $$
declare
    trusted_owner name;
begin
    select pg_get_userbyid(proowner) into trusted_owner from pg_proc
    where oid = 'public.agentsession_fence_session(bigint,uuid)'::regprocedure;
    if current_user <> trusted_owner and (
        (tg_op = 'INSERT' and new.reapers <> '{}'::jsonb)
        or (tg_op = 'UPDATE' and new.reapers is distinct from old.reapers)
    ) then
        raise exception 'reaper state may only be updated by trusted functions' using errcode = '42501';
    end if;
    return new;
end
$$;
revoke execute on function public.agentsession_guard_reapers() from public;
create trigger sessions_guard_reapers_insert before insert on public.sessions
    for each row execute function public.agentsession_guard_reapers();
create trigger sessions_guard_reapers_update before update on public.sessions
    for each row execute function public.agentsession_guard_reapers();

create function public.agentsession_start_reaper() returns trigger
language plpgsql security definer set search_path = public, pg_temp as $$
begin
    perform 1 from public.executors where id = new.body ->> 'executor_id' for share;
    perform public.agentsession_reaper_apply(new.session_id, new.seq, new.kind, new.body);
    return new;
end
$$;
revoke execute on function public.agentsession_start_reaper() from public;
create trigger events_start_reaper before insert on public.events for each row
    when (new.kind = 'tool_started' and new.author = 'executor')
    execute function public.agentsession_start_reaper();

create function public.agentsession_append_evidence(
    p_sid uuid, p_id text, p_reporter uuid, p_token text, p_kind text, p_body jsonb
) returns bigint language plpgsql security definer set search_path = public, pg_temp as $$
declare
    reported uuid;
    head bigint;
    outcome text;
    holder text;
    pending bigint[];
    matched bigint;
begin
    if p_kind not in ('processes_ended', 'processes_lost', 'cgroup_retired') then
        raise sqlstate 'P1001' using message = 'invalid evidence kind';
    end if;
    begin
        reported := (p_body ->> 'incarnation')::uuid;
    exception when others then
        raise sqlstate 'P1007' using message = 'invalid reported incarnation';
    end;
    if p_body ->> 'executor_id' is distinct from p_id
        or reported is null
        or not public.agentsession_authorize_executor(p_id, p_reporter, p_token, reported)
        or ((p_kind = 'cgroup_retired' or p_body ->> 'scope' = 'session_cgroup')
            and not exists (select 1 from public.executor_incarnations source
            join public.executor_incarnations target using (executor_id, host_ref)
            where source.incarnation = p_reporter and target.incarnation = reported)) then
        raise sqlstate 'P1007' using message = 'executor credential or reported incarnation is not current';
    end if;
    select head_seq, stop_pending into head, pending from public.sessions where id = p_sid for no key update;
    if not found then
        raise sqlstate 'P1012' using message = 'no such session';
    end if;
    if p_kind = 'cgroup_retired' then
        p_body := jsonb_set(p_body, '{cutoff}', to_jsonb(head), true);
    end if;
    if p_kind = 'processes_ended' and (p_body ->> 'scope' = 'session_cgroup'
        or coalesce(p_body ->> 'drain_id', '') <> ''
        or exists (select 1 from public.launch_tickets t
            where t.session_id = p_sid and t.incarnation = reported)) then
        -- The challenge names the instance, the scope it covers - an incarnation, a generation
        -- and the cgroup, 0 for the whole instance - and the cutoff it issued. A report answers
        -- its own row and echoes that cutoff exactly, so a value of the other scope, or of
        -- another moment, answers nothing.
        select d.request_seq into matched from public.stop_drains d
        where d.drain_id = nullif(p_body ->> 'drain_id', '')::uuid and d.session_id = p_sid
            and d.incarnation = reported
            and d.generation = coalesce((p_body ->> 'generation')::bigint, 0)
            and d.request_seq = coalesce((p_body ->> 'request_seq')::bigint, 0)
            and d.cgroup_id = case when p_body ->> 'scope' = 'session_cgroup'
                then (p_body ->> 'cgroup_id')::bigint else 0 end
            and d.cutoff = coalesce((p_body ->> 'cutoff')::bigint, 0);
        if not found then
            raise sqlstate 'P1008' using message = 'stale_report: the report answers no challenge of this instance';
        end if;
        if matched = 0 and p_body ->> 'scope' = 'session_cgroup' then
            raise sqlstate 'P1008' using message = 'stale_report: an idle drain answers one generation, never the session cgroup';
        end if;
        if matched = 0 and not exists (select 1 from public.events e where e.session_id = p_sid
            and e.kind = 'processes_ended' and e.body ->> 'drain_id' = p_body ->> 'drain_id') then
            if cardinality(pending) > 0 then
                raise sqlstate 'P1008' using message = 'stale_report: a stop superseded this idle drain';
            end if;
            if exists (select 1 from public.launch_tickets t where t.session_id = p_sid and t.incarnation = reported
                and t.generation = coalesce((p_body ->> 'generation')::bigint, 0) and t.state <> 'closed') then
                raise sqlstate 'P1008' using message = 'stale_report: a launch right of the generation is open';
            end if;
        end if;
    end if;

    outcome := public.agentsession_reaper_apply(p_sid, head + 1, p_kind, p_body);
    if outcome = 'repeat' then
        return 0;
    end if;
    insert into public.events (session_id, seq, kind, author, epoch, body)
    values (p_sid, head + 1, p_kind, 'executor', 0, p_body);
    update public.sessions set head_seq = head + 1 where id = p_sid
    returning case when lease_expires_at > clock_timestamp() then lease_owner end into holder;
    -- An authenticated empty that an incarnation reports for its own generation's reaper
    -- discharges the consumed rights its challenge covered, in the transaction that writes it:
    -- the rights whose handoff or abort this log refused. Every inside right of a generation is
    -- forked by that generation's reaper and by nothing else. The reaper reads its calls ended
    -- only once admission is sealed, and the seal is kept on disk before it is answered; a launch
    -- checks the seal again under the lock that writes its clone mark, and the reading waits for
    -- every launch past that mark to resolve. So a right it took and never cloned can no longer
    -- clone, whoever holds it paused past its consume. No right is reserved while the stop is
    -- pending (agentsession_blocked), so the challenge covers every right of the generation.
    --
    -- A report a later incarnation relays for an earlier one discharges nothing: those rights
    -- close through the adoption, against what the surviving reaper recorded, or through a fence,
    -- and a right that reaper cannot account for stays owed. A session_cgroup report discharges
    -- nothing either. The instance it reads empty does not hold the reaper, which the executor
    -- starts outside it, so a reaper that stopped answering may still be alive, holding a claim
    -- and a pinned call leaf, and clone after the reading. Loss, retirement, a report that
    -- answers no challenge and the executor's word discharge nothing.
    if p_kind = 'processes_ended' and coalesce(p_body ->> 'drain_id', '') <> ''
        and p_body ->> 'scope' is distinct from 'session_cgroup' and p_reporter = reported then
        update public.launch_tickets t set state = 'closed', closed_reason = 'discharged',
            closed_detail = format('processes_ended at %s answered drain %s', head + 1, p_body ->> 'drain_id'),
            closed_seq = head + 1
        from public.stop_drains d
        where d.drain_id = (p_body ->> 'drain_id')::uuid and d.session_id = p_sid
            and d.cgroup_id = 0 and d.incarnation = reported
            and t.session_id = p_sid and t.state = 'consumed' and not t.outside and t.seq <= d.covers_seq
            and t.incarnation = reported and t.generation = d.generation;
    end if;
    perform pg_notify('agentsession', json_strip_nulls(json_build_object('session', p_sid, 'seq', head + 1, 'owner', holder))::text);
    return head + 1;
end
$$;
revoke execute on function public.agentsession_append_evidence(uuid, text, uuid, text, text, jsonb) from public;
grant execute on function public.agentsession_append_evidence(uuid, text, uuid, text, text, jsonb) to agentsession_executor;

create table public.launch_tickets (
    attempt_id uuid primary key,
    session_id uuid not null references public.sessions (id),
    seq bigint not null,
    executor_id text not null,
    incarnation uuid not null,
    generation bigint not null check (generation > 0),
    launch_kind text not null check (launch_kind in ('call', 'reaper', 'helper')),
    call_id text,
    cgroup_id bigint not null default 0,
    launcher_id uuid not null,
    -- The session's workspace directory at the moment the right was taken. A pool keyed to an
    -- assignment the session no longer holds authorizes nothing: the log compares this with the
    -- session's current workspace before it admits a use of that right.
    workspace_dir text not null default '',
    -- A right the reaper does not hold itself must be drained before a kill. The log derives it
    -- from the launch kind and, for a call, the placement its plan recorded, never from a caller.
    outside boolean not null,
    state text not null default 'reserved' check (state in ('reserved', 'consumed', 'closed')),
    pid bigint,
    start_ticks bigint,
    boot_id text,
    pid_ns bigint,
    cgroup_ns bigint,
    consumed_at timestamptz,
    closed_reason text check (closed_reason in ('abort', 'handoff', 'revoked', 'no_fork', 'discharged', 'exec_failed')),
    closed_detail text,
    closed_seq bigint,
    created_at timestamptz not null default clock_timestamp(),
    check ((launch_kind = 'call') = (call_id is not null)),
    check ((state = 'closed') = (closed_reason is not null))
);
create index launch_tickets_open on public.launch_tickets (session_id, incarnation, generation)
    where state <> 'closed';
create table public.stop_drains (
    drain_id uuid primary key default gen_random_uuid(),
    session_id uuid not null references public.sessions (id),
    request_seq bigint not null,
    executor_id text not null,
    incarnation uuid not null,
    generation bigint not null,
    cgroup_id bigint not null default 0,
    cutoff bigint not null,
    -- The sealed reservations the challenge covers, consumed inside rights included. It settles
    -- nothing until an authenticated empty answers this challenge with those rights closed.
    covers_seq bigint not null default 0,
    issued_at timestamptz not null default clock_timestamp(),
    unique (session_id, request_seq, incarnation, generation, cgroup_id)
);
revoke insert, update, delete on public.launch_tickets, public.stop_drains
    from agentsession_gateway, agentsession_driver, agentsession_executor;
grant select on public.launch_tickets, public.stop_drains
    to agentsession_reader, agentsession_driver, agentsession_executor;

create function public.agentsession_reserve_tool_attempt(
    p_sid uuid, p_id text, p_reporter uuid, p_token text, p_epoch bigint, p_attempt uuid,
    p_kind text, p_call text, p_generation bigint, p_cgroup bigint, p_launcher uuid, p_dir text
) returns bigint language plpgsql security definer set search_path = public, pg_temp as $$
declare
    head bigint;
    live boolean;
    held public.launch_tickets%rowtype;
    payload jsonb;
    planned_turn integer;
    placement text := '';
    workdir text := '';
    workclaim bigint := 0;
    holder text;
begin
    if p_attempt is null or p_launcher is null or p_generation <= 0
        or p_kind not in ('call', 'reaper', 'helper')
        or (p_kind = 'call') <> (coalesce(p_call, '') <> '') then
        raise sqlstate 'P1001' using message = 'invalid launch request';
    end if;
    if not public.agentsession_authorize_executor(p_id, p_reporter, p_token, p_reporter) then
        raise sqlstate 'P1007' using message = 'executor credential is not current';
    end if;
    select head_seq, lease_epoch = p_epoch and lease_expires_at > clock_timestamp(),
        coalesce(workspace ->> 'dir', '')
    into head, live, workdir from public.sessions where id = p_sid for no key update;
    if not found then
        raise sqlstate 'P1012' using message = 'no such session';
    end if;
    -- A call runs only in the directory the session's workspace holds now. A Run that names any
    -- other is refused before anything is reserved: no right of the call is then taken under a
    -- directory where the fenced not_started door could never close it, and nothing forks there.
    -- An exact retry of a reserved attempt is checked the same way, since the directory is not
    -- part of the attempt's identity.
    if p_kind = 'call' and (workdir = '' or p_dir is distinct from workdir) then
        raise sqlstate 'P1027' using message = 'the workspace changed before the tool could start';
    end if;
    select coalesce(max(e.seq), 0) into workclaim from public.events e
        where e.session_id = p_sid and e.kind = 'workspace_set';
    select * into held from public.launch_tickets where attempt_id = p_attempt;
    if found then
        if held.session_id <> p_sid or held.executor_id <> p_id or held.incarnation <> p_reporter
            or held.generation <> p_generation or held.launch_kind <> p_kind
            or held.call_id is distinct from nullif(p_call, '') or held.cgroup_id <> coalesce(p_cgroup, 0)
            or held.launcher_id <> p_launcher then
            raise sqlstate 'P1015' using message = 'the attempt is reserved with other fields';
        end if;
        return held.seq;
    end if;
    if not live then
        raise sqlstate 'P1007' using message = 'the lease epoch is not the session''s live lease';
    end if;
    if public.agentsession_blocked(p_sid) then
        raise sqlstate 'P1006' using message = 'a stop of the session or an ancestor is pending';
    end if;
    if p_kind = 'call' then
        select coalesce(body ->> 'placement', ''), (body ->> 'turn')::integer into placement, planned_turn from public.events
        where session_id = p_sid and kind = 'tool_planned' and body ->> 'call_id' = p_call
        order by seq limit 1;
        if coalesce(placement, '') = '' then
            raise sqlstate 'P1002' using message = 'the call was never planned';
        end if;
        if exists (select 1 from public.events where session_id = p_sid
            and kind = 'tool_result' and body ->> 'call_id' = p_call) then
            raise sqlstate 'P1004' using message = 'the call already has a result';
        end if;
        if exists (select 1 from public.events where session_id = p_sid
            and kind = 'tool_started' and body ->> 'call_id' = p_call) then
            raise sqlstate 'P1003' using message = 'the call was already started';
        end if;
        if exists (select 1 from public.events where session_id = p_sid and kind = 'cancel_applied'
            and (body ->> 'turn')::integer = planned_turn) then
            raise sqlstate 'P1005' using message = format('call %s of turn %s', p_call, planned_turn);
        end if;
        -- A call has one unresolved attempt at a time. An earlier attempt that is still open, or
        -- that became a child which neither started nor ended, may yet open its gate, so a new
        -- attempt under another epoch, generation or incarnation waits until that one is settled.
        if exists (select 1 from public.launch_tickets t where t.session_id = p_sid
            and t.launch_kind = 'call' and t.call_id = p_call
            and (t.state <> 'closed' or t.closed_reason = 'handoff')) then
            raise sqlstate 'P1026' using message = format('an earlier attempt of call %s is not resolved', p_call);
        end if;
    end if;
    payload := json_strip_nulls(json_build_object(
        'attempt_id', p_attempt, 'executor_id', p_id, 'incarnation', p_reporter,
        'generation', p_generation, 'launch_kind', p_kind, 'call_id', nullif(p_call, ''),
        'cgroup_id', nullif(coalesce(p_cgroup, 0), 0)))::jsonb;
    perform public.agentsession_reaper_apply(p_sid, head + 1, 'launch_reserved', payload);
    insert into public.events (session_id, seq, kind, author, epoch, body)
    values (p_sid, head + 1, 'launch_reserved', 'executor', p_epoch, payload);
    insert into public.launch_tickets (attempt_id, session_id, seq, executor_id, incarnation,
        generation, launch_kind, call_id, cgroup_id, launcher_id, workspace_dir, workspace_seq, outside)
    -- A right is outside when the generation's reaper does not fork it: the reaper itself, which
    -- the executor clones, and a call its plan placed elsewhere. A helper is forked by the reaper
    -- into this generation's own instance, exactly as an executor-placed call is.
    values (p_attempt, p_sid, head + 1, p_id, p_reporter, p_generation, p_kind,
        nullif(p_call, ''), coalesce(p_cgroup, 0), p_launcher, workdir, workclaim,
        p_kind = 'reaper' or (p_kind = 'call' and placement <> 'executor'));
    update public.sessions set head_seq = head + 1 where id = p_sid
    returning case when lease_expires_at > clock_timestamp() then lease_owner end into holder;
    perform pg_notify('agentsession', json_strip_nulls(json_build_object(
        'session', p_sid, 'seq', head + 1, 'owner', holder))::text);
    return head + 1;
end
$$;
revoke execute on function public.agentsession_reserve_tool_attempt(uuid, text, uuid, text, bigint, uuid, text, text, bigint, bigint, uuid, text) from public;
grant execute on function public.agentsession_reserve_tool_attempt(uuid, text, uuid, text, bigint, uuid, text, text, bigint, bigint, uuid, text) to agentsession_executor;

create function public.agentsession_consume_launch_ticket(
    p_sid uuid, p_id text, p_reporter uuid, p_token text, p_attempt uuid, p_launcher uuid,
    p_pid bigint, p_start bigint, p_boot text, p_pid_ns bigint, p_cgroup_ns bigint
) returns boolean language plpgsql security definer set search_path = public, pg_temp as $$
declare
    held public.launch_tickets%rowtype;
    retired boolean;
begin
    if not public.agentsession_authorize_executor(p_id, p_reporter, p_token, p_reporter) then
        raise sqlstate 'P1007' using message = 'executor credential is not current';
    end if;
    perform 1 from public.sessions where id = p_sid for no key update;
    select * into held from public.launch_tickets where attempt_id = p_attempt for update;
    if not found or held.session_id <> p_sid or held.launcher_id <> p_launcher
        or held.executor_id <> p_id or held.incarnation <> p_reporter or held.state <> 'reserved' then
        return false;
    end if;
    select exists (select 1 from public.sessions s
        where s.id = p_sid and s.reapers -> (p_id || '/' || p_reporter::text) -> 'retired_cgroup_ids'
            ? held.cgroup_id::text) or public.agentsession_blocked(p_sid) into retired;
    if retired then
        return false;
    end if;
    -- An inside right belongs to the reaper the generation handed its ticket to, which is a
    -- different process from the one that took the right to create it. The forker must be that
    -- tracked child, and a tuple a caller supplies grants nothing by itself.
    if not held.outside then
        if not exists (select 1 from public.launch_tickets r
            where r.session_id = p_sid and r.incarnation = held.incarnation
                and r.generation = held.generation and r.launch_kind = 'reaper'
                and r.closed_reason = 'handoff'
                and r.child_pid is not distinct from nullif(p_pid, 0)
                and r.child_start_ticks is not distinct from nullif(p_start, 0)
                and r.child_boot_id is not distinct from nullif(p_boot, '')
                and r.child_pid_ns is not distinct from nullif(p_pid_ns, 0)
                and r.child_cgroup_ns is not distinct from nullif(p_cgroup_ns, 0)) then
            return false;
        end if;
    end if;
    update public.launch_tickets set state = 'consumed', pid = nullif(p_pid, 0),
        start_ticks = nullif(p_start, 0), boot_id = nullif(p_boot, ''), pid_ns = nullif(p_pid_ns, 0),
        cgroup_ns = nullif(p_cgroup_ns, 0), consumed_at = clock_timestamp()
    where attempt_id = p_attempt;
    return true;
end
$$;
revoke execute on function public.agentsession_consume_launch_ticket(uuid, text, uuid, text, uuid, uuid, bigint, bigint, text, bigint, bigint) from public;
grant execute on function public.agentsession_consume_launch_ticket(uuid, text, uuid, text, uuid, uuid, bigint, bigint, text, bigint, bigint) to agentsession_executor;

create function public.agentsession_close_launch_ticket(
    p_sid uuid, p_id text, p_reporter uuid, p_token text, p_attempt uuid, p_launcher uuid,
    p_reason text, p_detail text, p_child_pid bigint, p_child_start bigint, p_child_boot text,
    p_child_pid_ns bigint, p_child_cgroup_ns bigint, p_leaf_cgroup bigint default 0
) returns boolean language plpgsql security definer set search_path = public, pg_temp as $$
declare
    held public.launch_tickets%rowtype;
begin
    if p_sid is null or p_id is null or p_reporter is null or p_token is null or p_attempt is null
        or p_launcher is null or p_reason is null then
        raise sqlstate 'P1001' using message = 'a launch ticket close names its session, executor, incarnation, credential, attempt, launcher and reason';
    end if;
    if p_reason not in ('abort', 'handoff', 'exec_failed')
        or (p_reason in ('handoff', 'exec_failed') and coalesce(p_detail, '') = '') then
        raise sqlstate 'P1001' using message = 'a launch ticket closes with a proven abort, a tracked child or an empty call leaf';
    end if;
    -- A clone whose exec failed has no child to name: Go's Start gives no pid for it, and none is
    -- invented. What closes it is the call leaf the reaper cloned it into and kept as read empty
    -- once the clone was reaped, and only that close names a leaf.
    if (p_reason = 'exec_failed') <> (coalesce(p_leaf_cgroup, 0) <> 0)
        or (p_reason = 'exec_failed' and (p_leaf_cgroup <= 0
            or row(p_child_pid, p_child_start, p_child_boot, p_child_pid_ns, p_child_cgroup_ns)
                is distinct from row(0::bigint, 0::bigint, ''::text, 0::bigint, 0::bigint))) then
        raise sqlstate 'P1001' using message = 'only a failed exec closes on a call leaf, and it names no child';
    end if;
    -- A handoff names the real child the right became, read from that child itself. An abort
    -- proves that no clone was made, so it names no child.
    if p_reason = 'handoff' and not coalesce(p_child_pid > 0 and p_child_start > 0
        and coalesce(p_child_boot, '') <> '' and p_child_pid_ns > 0 and p_child_cgroup_ns > 0, false) then
        raise sqlstate 'P1001' using message = 'a handoff names the child it became: its pid, start, boot and both namespaces';
    end if;
    if p_reason = 'abort' and row(coalesce(p_child_pid, 0), coalesce(p_child_start, 0), coalesce(p_child_boot, ''),
        coalesce(p_child_pid_ns, 0), coalesce(p_child_cgroup_ns, 0))
        is distinct from row(0::bigint, 0::bigint, ''::text, 0::bigint, 0::bigint) then
        raise sqlstate 'P1001' using message = 'an abort proves no clone was made, so it names no child';
    end if;
    if not public.agentsession_authorize_executor(p_id, p_reporter, p_token, p_reporter) then
        raise sqlstate 'P1007' using message = 'executor credential is not current';
    end if;
    -- The session first, then the ticket: the evidence append and the fence take the same order,
    -- so a close that meets a discharge waits for it rather than deadlocking with it.
    perform 1 from public.sessions where id = p_sid for no key update;
    select * into held from public.launch_tickets where attempt_id = p_attempt for update;
    -- Every identity term is compared with is distinct from, so no term can read as unknown and
    -- let a close through that names nothing the row holds.
    if not found or held.session_id is distinct from p_sid or held.launcher_id is distinct from p_launcher
        or held.executor_id is distinct from p_id or held.incarnation is distinct from p_reporter then
        return false;
    end if;
    -- The leaf is one the generation's reaper made for a call or helper it forks itself, under a
    -- right that was consumed; it is never the instance the reaper itself is in, which can never
    -- read empty while the reaper lives.
    if p_reason = 'exec_failed' and (held.outside or held.launch_kind not in ('call', 'helper')
        or held.consumed_at is null or p_leaf_cgroup = held.cgroup_id) then
        return false;
    end if;
    -- A replay is taken only when it is the same close: its reason, detail, child and leaf.
    if held.state = 'closed' then
        return held.closed_reason = p_reason and held.closed_detail is not distinct from nullif(p_detail, '')
            and row(held.child_pid, held.child_start_ticks, held.child_boot_id, held.child_pid_ns, held.child_cgroup_ns)
                is not distinct from row(nullif(p_child_pid, 0), nullif(p_child_start, 0), nullif(p_child_boot, ''),
                    nullif(p_child_pid_ns, 0), nullif(p_child_cgroup_ns, 0))
            and held.leaf_cgroup_id is not distinct from nullif(p_leaf_cgroup, 0);
    end if;
    -- Only a consumed right became a child: a right never consumed was never granted to a forker.
    if p_reason = 'handoff' and (held.state <> 'consumed' or held.consumed_at is null) then
        return false;
    end if;
    update public.launch_tickets set state = 'closed', closed_reason = p_reason,
        closed_detail = nullif(p_detail, ''), child_pid = nullif(p_child_pid, 0),
        child_start_ticks = nullif(p_child_start, 0), child_boot_id = nullif(p_child_boot, ''),
        child_pid_ns = nullif(p_child_pid_ns, 0), child_cgroup_ns = nullif(p_child_cgroup_ns, 0),
        leaf_cgroup_id = nullif(p_leaf_cgroup, 0)
    where attempt_id = p_attempt;
    return true;
end
$$;
revoke execute on function public.agentsession_close_launch_ticket(uuid, text, uuid, text, uuid, uuid, text, text, bigint, bigint, text, bigint, bigint, bigint) from public;
grant execute on function public.agentsession_close_launch_ticket(uuid, text, uuid, text, uuid, uuid, text, text, bigint, bigint, text, bigint, bigint, bigint) to agentsession_executor;

create function public.agentsession_adopt_launch_ticket(
    p_sid uuid, p_id text, p_reporter uuid, p_token text, p_original uuid, p_attempt uuid, p_launcher uuid,
    p_reason text, p_detail text, p_pid bigint, p_start bigint, p_boot text, p_pid_ns bigint, p_cgroup_ns bigint,
    p_child_pid bigint, p_child_start bigint, p_child_boot text, p_child_pid_ns bigint, p_child_cgroup_ns bigint,
    p_leaf_cgroup bigint
) returns boolean language plpgsql security definer set search_path = public, pg_temp as $$
declare
    held public.launch_tickets%rowtype;
begin
    if not public.agentsession_authorize_executor(p_id, p_reporter, p_token, p_original) then
        raise sqlstate 'P1007' using message = 'executor credential is not current';
    end if;
    if p_original = p_reporter or coalesce(p_detail, '') = '' or not exists (
        select 1 from public.executor_incarnations old join public.executor_incarnations current_inc using (executor_id, host_ref)
        where old.incarnation = p_original and current_inc.incarnation = p_reporter
            and old.host_ref not like 'legacy:%' and old.evidence = 'reaper' and current_inc.evidence = 'reaper'
            and not exists (select 1 from public.executor_fences where incarnation = p_original)
    ) then
        return false;
    end if;
    perform 1 from public.sessions where id = p_sid for no key update;
    select * into held from public.launch_tickets where attempt_id = p_attempt for update;
    if not found or held.session_id is distinct from p_sid or held.launcher_id is distinct from p_launcher
        or held.executor_id <> p_id or held.incarnation <> p_original or held.outside
        or held.launch_kind not in ('call', 'helper') or held.consumed_at is null
        or not coalesce(held.pid = p_pid and held.start_ticks = p_start and held.boot_id = p_boot
            and held.pid_ns = p_pid_ns and held.cgroup_ns = p_cgroup_ns, false) then
        return false;
    end if;
    -- Consumption already matched this tuple to the generation's handed-off reaper.
    if p_reason = 'handoff' then
        if not coalesce(p_child_pid > 0 and p_child_start > 0 and p_child_boot = p_boot
            and p_child_pid_ns > 0 and p_child_cgroup_ns > 0, false) or coalesce(p_leaf_cgroup, 0) <> 0 then
            return false;
        end if;
    elsif p_reason = 'abort' then
        if row(p_child_pid, p_child_start, p_child_boot, p_child_pid_ns, p_child_cgroup_ns)
            is distinct from row(0::bigint, 0::bigint, ''::text, 0::bigint, 0::bigint)
            or coalesce(p_leaf_cgroup, 0) <> 0 then
            return false;
        end if;
    elsif p_reason = 'exec_failed' then
        -- The clone failed to exec, so it has no child to name, and the surviving reaper kept that
        -- the call leaf it cloned the attempt into read empty once the clone was reaped. The leaf
        -- is never the instance the reaper itself is in.
        if row(p_child_pid, p_child_start, p_child_boot, p_child_pid_ns, p_child_cgroup_ns)
            is distinct from row(0::bigint, 0::bigint, ''::text, 0::bigint, 0::bigint)
            or coalesce(p_leaf_cgroup, 0) <= 0 or p_leaf_cgroup = held.cgroup_id then
            return false;
        end if;
    else
        return false;
    end if;
    if held.state = 'closed' then
        return held.closed_reason = p_reason and held.closed_detail is not distinct from p_detail
            and row(held.child_pid, held.child_start_ticks, held.child_boot_id, held.child_pid_ns, held.child_cgroup_ns)
                is not distinct from row(nullif(p_child_pid, 0), nullif(p_child_start, 0), nullif(p_child_boot, ''),
                    nullif(p_child_pid_ns, 0), nullif(p_child_cgroup_ns, 0))
            and held.leaf_cgroup_id is not distinct from nullif(p_leaf_cgroup, 0);
    end if;
    update public.launch_tickets set state = 'closed', closed_reason = p_reason, closed_detail = p_detail,
        child_pid = nullif(p_child_pid, 0), child_start_ticks = nullif(p_child_start, 0),
        child_boot_id = nullif(p_child_boot, ''), child_pid_ns = nullif(p_child_pid_ns, 0),
        child_cgroup_ns = nullif(p_child_cgroup_ns, 0), leaf_cgroup_id = nullif(p_leaf_cgroup, 0)
    where attempt_id = p_attempt and state = 'consumed';
    return found;
end
$$;
revoke execute on function public.agentsession_adopt_launch_ticket(uuid, text, uuid, text, uuid, uuid, uuid, text, text, bigint, bigint, text, bigint, bigint, bigint, bigint, text, bigint, bigint, bigint) from public;
grant execute on function public.agentsession_adopt_launch_ticket(uuid, text, uuid, text, uuid, uuid, uuid, text, text, bigint, bigint, text, bigint, bigint, bigint, bigint, text, bigint, bigint, bigint) to agentsession_executor;

create function public.agentsession_confirm_drained(
    p_sid uuid, p_id text, p_reporter uuid, p_token text, p_request bigint, p_incarnation uuid,
    p_generation bigint, p_cgroup bigint
) returns table(drain_id uuid, cutoff bigint, covers_seq bigint) language plpgsql security definer
set search_path = public, pg_temp as $$
declare
    head bigint;
    pending bigint[];
    retired boolean;
    held public.stop_drains%rowtype;
    covers bigint;
    can_fork boolean;
begin
    if not public.agentsession_authorize_executor(p_id, p_reporter, p_token, p_incarnation)
        or (coalesce(p_cgroup, 0) <> 0 and not exists (select 1 from public.executor_incarnations source
            join public.executor_incarnations target using (executor_id, host_ref)
            where source.incarnation = p_reporter and target.incarnation = p_incarnation)) then
        raise sqlstate 'P1007' using message = 'executor credential or reported incarnation is not current';
    end if;
    select head_seq, stop_pending into head, pending from public.sessions where id = p_sid for no key update;
    if not found then
        raise sqlstate 'P1012' using message = 'no such session';
    end if;
    select * into held from public.stop_drains d where d.session_id = p_sid and d.request_seq = p_request
        and d.incarnation = p_incarnation and d.generation = p_generation
        and d.cgroup_id = coalesce(p_cgroup, 0);
    if found then
        return query select held.drain_id, held.cutoff, held.covers_seq;
        return;
    end if;
    if not p_request = any(pending) then
        raise sqlstate 'P1016' using message = 'no pending stop names this drain';
    end if;
    if coalesce(p_cgroup, 0) <> 0 then
        select s.reapers -> (p_id || '/' || p_incarnation::text) -> 'retired_cgroup_ids' -> p_cgroup::text
            @> to_jsonb(p_request) into retired from public.sessions s where s.id = p_sid;
        if not coalesce(retired, false) then
            raise sqlstate 'P1016' using message = 'the instance is not retired for this stop';
        end if;
    end if;
    -- Only a right the reaper does not hold itself must be drained before the kill, and a group
    -- kill drains the whole pinned instance, not one generation.
    select coalesce(max(t.seq), 0), coalesce(bool_or(t.outside and t.state <> 'closed'), false)
    into covers, can_fork
    from public.launch_tickets t
    join public.executor_incarnations i on i.incarnation = t.incarnation
    join public.executor_incarnations target on target.incarnation = p_incarnation
    join public.sessions s on s.id = t.session_id
    where t.session_id = p_sid and i.executor_id = p_id and i.host_ref = target.host_ref
        and (coalesce(p_cgroup, 0) = 0 and t.incarnation = p_incarnation and t.generation = p_generation
            or coalesce(p_cgroup, 0) <> 0 and coalesce(nullif(t.cgroup_id, 0),
                (s.reapers -> (t.executor_id || '/' || t.incarnation::text)
                    -> 'cgroup_ids' ->> t.generation::text)::bigint) = p_cgroup);
    if can_fork then
        raise sqlstate 'P1017' using message = 'an outside launch ticket can still fork';
    end if;
    -- The challenge carries the cutoff the report must echo exactly. A reaper's own scope answers
    -- its generation's last committed start, by log sequence, and 0 when it started none. A
    -- session_cgroup kill answers the log head captured under the session lock at retirement,
    -- which that retirement row persists - never a later poll of the head, and never a start.
    if coalesce(p_cgroup, 0) = 0 then
        select coalesce((s.reapers -> (p_id || '/' || p_incarnation::text) -> 'starts'
            ->> p_generation::text)::bigint, 0) into head from public.sessions s where s.id = p_sid;
    else
        select (e.body ->> 'cutoff')::bigint into head from public.events e
        where e.session_id = p_sid and e.kind = 'cgroup_retired'
            and (e.body ->> 'incarnation')::uuid = p_incarnation
            and (e.body ->> 'cgroup_id')::bigint = p_cgroup
            and (e.body ->> 'request_seq')::bigint = p_request
        order by e.seq limit 1;
        if head is null then
            raise sqlstate 'P1016' using message = 'the instance is not retired for this stop';
        end if;
    end if;
    return query insert into public.stop_drains (session_id, request_seq, executor_id, incarnation,
        generation, cgroup_id, cutoff, covers_seq)
    values (p_sid, p_request, p_id, p_incarnation, p_generation, coalesce(p_cgroup, 0), head, covers)
    returning stop_drains.drain_id, stop_drains.cutoff, stop_drains.covers_seq;
end
$$;
revoke execute on function public.agentsession_confirm_drained(uuid, text, uuid, text, bigint, uuid, bigint, bigint) from public;
grant execute on function public.agentsession_confirm_drained(uuid, text, uuid, text, bigint, uuid, bigint, bigint) to agentsession_executor;

-- An idle drain's challenge: a stop_drains row with request_seq 0 and cgroup 0 for the reporter's
-- own current generation, issued only while no stop is pending and no right of that generation
-- is open. Its cutoff is the generation's last committed start and it answers again on a retry.
create function public.agentsession_confirm_idle(
    p_sid uuid, p_id text, p_reporter uuid, p_token text, p_generation bigint
) returns table(drain_id uuid, cutoff bigint, covers_seq bigint) language plpgsql security definer
set search_path = public, pg_temp as $$
declare
    pending bigint[];
    entry jsonb;
    held public.stop_drains%rowtype;
    cut bigint;
    covers bigint;
begin
    if not public.agentsession_authorize_executor(p_id, p_reporter, p_token, p_reporter) then
        raise sqlstate 'P1007' using message = 'executor credential is not current';
    end if;
    if not exists (select 1 from public.executor_incarnations i where i.incarnation = p_reporter
        and i.evidence = 'reaper' and i.host_ref like 'host:%') then
        raise sqlstate 'P1016' using message = 'an idle drain needs reaper evidence';
    end if;
    select s.stop_pending, s.reapers -> (p_id || '/' || p_reporter::text) into pending, entry
    from public.sessions s where s.id = p_sid for no key update;
    if not found then
        raise sqlstate 'P1012' using message = 'no such session';
    end if;
    if cardinality(pending) > 0 then
        raise sqlstate 'P1016' using message = 'a stop is pending';
    end if;
    if entry is null then
        raise sqlstate 'P1016' using message = 'the session has no reaper entry for this incarnation';
    end if;
    if coalesce((entry ->> 'fenced')::boolean, false)
        or exists (select 1 from public.executor_fences f where f.incarnation = p_reporter) then
        raise sqlstate 'P1016' using message = 'the incarnation is fenced';
    end if;
    if coalesce((entry ->> 'generation')::bigint, 0) <> p_generation then
        raise sqlstate 'P1016' using message = format('generation %s is not the recorded generation %s',
            p_generation, coalesce((entry ->> 'generation')::bigint, 0));
    end if;
    if (entry -> 'lost') @> to_jsonb(p_generation) then
        raise sqlstate 'P1016' using message = format('generation %s is lost', p_generation);
    end if;
    if (entry ->> 'drained_generation')::bigint = p_generation then
        raise sqlstate 'P1028' using message = 'the generation has drained';
    end if;
    if exists (select 1 from public.launch_tickets t where t.session_id = p_sid
        and t.incarnation = p_reporter and t.generation = p_generation and t.state <> 'closed') then
        raise sqlstate 'P1017' using message = 'a launch right of the generation is open';
    end if;
    select * into held from public.stop_drains d where d.session_id = p_sid and d.request_seq = 0
        and d.incarnation = p_reporter and d.generation = p_generation and d.cgroup_id = 0;
    if found then
        return query select held.drain_id, held.cutoff, held.covers_seq;
        return;
    end if;
    cut := coalesce((entry -> 'starts' ->> p_generation::text)::bigint, 0);
    select coalesce(max(t.seq), 0) into covers from public.launch_tickets t
    where t.session_id = p_sid and t.incarnation = p_reporter and t.generation = p_generation;
    return query insert into public.stop_drains (session_id, request_seq, executor_id, incarnation,
        generation, cgroup_id, cutoff, covers_seq)
    values (p_sid, 0, p_id, p_reporter, p_generation, 0, cut, covers)
    returning stop_drains.drain_id, stop_drains.cutoff, stop_drains.covers_seq;
end
$$;
revoke execute on function public.agentsession_confirm_idle(uuid, text, uuid, text, bigint) from public;
grant execute on function public.agentsession_confirm_idle(uuid, text, uuid, text, bigint) to agentsession_executor;

create function public.agentsession_revoke_launch_tickets(p_sid uuid, p_request bigint) returns integer
language plpgsql security definer set search_path = public, pg_temp as $$
declare
    revoked integer;
    kind text;
    body jsonb;
    pending bigint[];
    reapers jsonb;
    inc uuid;
    cgroup bigint;
begin
    select s.stop_pending, s.reapers into pending, reapers
    from public.sessions s where s.id = p_sid for no key update;
    if not found then
        raise sqlstate 'P1012' using message = 'no such session';
    end if;
    select e.kind, e.body into kind, body from public.events e
    where e.session_id = p_sid and e.seq = p_request;
    -- A row that once stood here is not authority: the request must be the session's own, still
    -- pending, and a retirement must still hold the instance whose rights it revokes.
    if kind = 'stop_requested' then
        if not p_request = any(pending) then
            raise sqlstate 'P1020' using message = 'the stop at that sequence is not pending';
        end if;
        delete from public.stop_drains d where d.session_id = p_sid and d.request_seq = 0
            and not exists (select 1 from public.events e where e.session_id = p_sid
                and e.kind = 'processes_ended' and e.body ->> 'drain_id' = d.drain_id::text);
        update public.launch_tickets set state = 'closed', closed_reason = 'revoked'
        where session_id = p_sid and state = 'reserved';
    elsif kind = 'cgroup_retired' then
        inc := (body ->> 'incarnation')::uuid;
        cgroup := (body ->> 'cgroup_id')::bigint;
        if not coalesce(reapers -> ((body ->> 'executor_id') || '/' || (body ->> 'incarnation'))
            -> 'retired_cgroup_ids' ? cgroup::text, false) then
            raise sqlstate 'P1020' using message = 'that instance is not retired';
        end if;
        update public.launch_tickets set state = 'closed', closed_reason = 'revoked'
        where session_id = p_sid and state = 'reserved' and incarnation = inc and cgroup_id = cgroup;
    else
        raise sqlstate 'P1020' using message = 'no stop of this session at that sequence revokes a launch right';
    end if;
    get diagnostics revoked = row_count;
    return revoked;
end
$$;
revoke execute on function public.agentsession_revoke_launch_tickets(uuid, bigint) from public;
grant execute on function public.agentsession_revoke_launch_tickets(uuid, bigint)
    to agentsession_gateway, agentsession_driver;

-- The executor's not_started result, fenced. A result saying a tool never ran closes the call, so
-- it is written on the session lock that lease changes, starts and results also take, only by the
-- executor the call is placed on, in its workspace, and only while no attempt of the call but the
-- one named can still start. A call that did start takes one only for the attempt its recorded
-- start names: the results of a started call belong to that start, and need no lease.
--
-- For a call that never started, the live lease decides, except for an attempt whose right became
-- a child: consumed, or handed off to that child. Without an attempt, the result answers a refusal
-- made before anything was reserved; with a right never consumed, a refusal made before the fork.
-- Either is written only under the live lease, because the live holder may still run the call.
-- A consumed right's attempt comes with the executor's proof, read from toolwrap's own record once
-- toolwrap had ended, that its gate stayed shut. No other attempt of the call can start while that
-- right is open, so the live holder cannot run the call past it; its not_started, which a follower
-- may write after a restart and under no lease, is the call's end whoever holds the lease.
--
-- The attempt is this executor's attempt of the call, reserved under the reporter's incarnation or
-- an earlier incarnation of the same executor on the same host, whose records the reporter read;
-- that proof needs no reaper evidence, so a fence-only executor's restart gives it too. A right
-- never consumed is closed in the same transaction, as no_fork: nothing forked under it, and the
-- close keeps anything from forking after the result. closed_for names the incarnation whose
-- obligations that close may discharge. A consumed right is left consumed, whichever incarnation
-- took it: its attempt became a child, and the gate proof is the executor's reading of toolwrap's
-- record file, not the reaper's account of that child. Such a right is closed only by the
-- reaper-backed abort or a handoff; until then its incarnation owes evidence, and only a fence
-- ends that. A call that already has a result answers that result and writes nothing, but still
-- closes a reserved right it is told of, which needs no lease, since nothing forked under it.
create function public.agentsession_end_not_started(
    p_sid uuid, p_id text, p_reporter uuid, p_token text, p_epoch bigint, p_call text, p_dir text,
    p_attempt uuid, p_launcher uuid, p_proof text, p_body jsonb, p_raw bytea, p_row_epoch bigint
) returns table(seq bigint, inserted boolean, closed_for uuid) language plpgsql security definer
set search_path = public, pg_temp as $$
declare
    head bigint;
    live boolean;
    claimed jsonb;
    placement text;
    started boolean;
    start_attempt text;
    result_seq bigint;
    held public.launch_tickets%rowtype;
    closing uuid;
begin
    if coalesce(p_call, '') = '' or p_body ->> 'call_id' is distinct from p_call
        or p_body ->> 'status' is distinct from 'not_started'
        or (p_attempt is null) <> (p_launcher is null)
        or (p_attempt is not null and coalesce(p_proof, '') = '') then
        raise sqlstate 'P1001' using message = 'a not_started result names its call, and an attempt carries its proof';
    end if;
    if not public.agentsession_authorize_executor(p_id, p_reporter, p_token, p_reporter) then
        raise sqlstate 'P1007' using message = 'executor credential is not current';
    end if;
    select s.head_seq, s.lease_epoch = p_epoch and s.lease_expires_at > clock_timestamp(), s.workspace
    into head, live, claimed from public.sessions s where s.id = p_sid for no key update;
    if not found then
        raise sqlstate 'P1012' using message = 'no such session';
    end if;
    select max(case when e.kind = 'tool_planned' then coalesce(e.body ->> 'placement', '') end),
           coalesce(bool_or(e.kind = 'tool_started'), false),
           max(e.body ->> 'attempt_id') filter (where e.kind = 'tool_started' and e.author = 'executor'),
           max(e.seq) filter (where e.kind = 'tool_result')
    into placement, started, start_attempt, result_seq
    from public.events e where e.session_id = p_sid and e.call_id = p_call;
    if coalesce(placement, '') = '' then
        raise sqlstate 'P1002' using message = format('call %s', p_call);
    end if;
    if placement <> 'executor' or claimed ->> 'executor_id' is distinct from p_id
        or claimed ->> 'dir' is distinct from p_dir then
        raise sqlstate 'P1001' using message = format('call %s is not placed in this executor''s workspace', p_call);
    end if;
    if started and (p_attempt is null or start_attempt is distinct from p_attempt::text) then
        raise sqlstate 'P1003' using message = format('call %s', p_call);
    end if;
    if p_attempt is not null then
        select * into held from public.launch_tickets t where t.attempt_id = p_attempt for update;
        if not found or held.session_id <> p_sid or held.executor_id <> p_id
            or held.launch_kind <> 'call' or held.call_id is distinct from p_call or held.launcher_id <> p_launcher
            or (held.incarnation <> p_reporter and not exists (
                select 1 from public.executor_incarnations old
                join public.executor_incarnations cur using (executor_id, host_ref)
                where old.incarnation = held.incarnation and cur.incarnation = p_reporter
                    and old.host_ref not like 'legacy:%')) then
            raise sqlstate 'P1026' using message = format('the attempt is not this executor''s attempt of call %s', p_call);
        end if;
        if held.state = 'reserved' then
            update public.launch_tickets set state = 'closed', closed_reason = 'no_fork', closed_detail = p_proof
            where attempt_id = p_attempt;
            closing := held.incarnation;
        end if;
    end if;
    if result_seq is not null then
        return query select result_seq, false, closing;
        return;
    end if;
    if not started then
        -- Every term is two-valued: a reserved right's closed_reason is NULL, and a NULL here would
        -- let a stale lease through.
        if live is not true and not coalesce(p_attempt is not null
            and (held.state = 'consumed' or held.closed_reason is not distinct from 'handoff'), false) then
            raise sqlstate 'P1007' using message = 'the lease epoch is not the session''s live lease';
        end if;
        if exists (select 1 from public.launch_tickets t where t.session_id = p_sid
            and t.launch_kind = 'call' and t.call_id = p_call and t.attempt_id is distinct from p_attempt
            and (t.state <> 'closed' or t.closed_reason = 'handoff')) then
            raise sqlstate 'P1026' using message = format('another attempt of call %s can still start', p_call);
        end if;
    end if;
    -- The row is the executor's result as the unfenced door wrote it, with the epoch the
    -- executor gave it: the fence is the lock and the checks above, not the row's epoch.
    perform public.agentsession_append_event_v2(p_sid, head + 1, 'tool_result', 'executor', p_row_epoch,
        p_body, p_raw, p_call, 'agentsession');
    return query select head + 1, true, closing;
end
$$;
revoke execute on function public.agentsession_end_not_started(uuid, text, uuid, text, bigint, text, text, uuid, uuid, text, jsonb, bytea, bigint) from public;
grant execute on function public.agentsession_end_not_started(uuid, text, uuid, text, bigint, text, text, uuid, uuid, text, jsonb, bytea, bigint) to agentsession_executor;

-- The same rules for a plain insert, which the driver, gateway and executor roles may make. A
-- tool_result names its status and its call only by their exact keys, as agentsession_append_event_v2
-- requires. Only agentsession_end_not_started writes a not_started row: it runs as its owner, and
-- so does the append it calls, while any other insert runs as the role that makes it.
create function public.agentsession_guard_not_started() returns trigger
language plpgsql set search_path = pg_catalog, public as $$
declare
    door_owner name;
begin
    if jsonb_typeof(new.body) = 'object' then
        if exists (select 1 from jsonb_object_keys(new.body) k where k not in ('status', 'call_id')
            and lower(translate(k, chr(383), 's')) in ('status', 'call_id')) then
            raise sqlstate 'P1001' using message = 'a tool_result names its status and its call only as status and call_id';
        end if;
    end if;
    if new.body ->> 'status' is distinct from 'not_started' then
        return new;
    end if;
    select pg_get_userbyid(proowner) into door_owner from pg_proc
    where oid = 'public.agentsession_end_not_started(uuid, text, uuid, text, bigint, text, text, uuid, uuid, text, jsonb, bytea, bigint)'::regprocedure;
    if current_user is distinct from door_owner then
        raise sqlstate 'P1001' using message = 'a not_started result is written only through agentsession_end_not_started';
    end if;
    return new;
end
$$;
revoke execute on function public.agentsession_guard_not_started() from public;
create trigger events_guard_not_started before insert or update on public.events
    for each row when (new.kind = 'tool_result')
    execute function public.agentsession_guard_not_started();

-- The cutoff this raises is derived here, never supplied, so a caller cannot clear an
-- obligation the log still holds. It answers the sequence it covered, or 0 when work is owed.
create function public.agentsession_settle_reaper(p_sid uuid, p_key text, p_incarnation uuid)
returns bigint language plpgsql security definer set search_path = public, pg_temp as $$
declare
    entry jsonb;
    covered bigint;
    owed boolean;
begin
    if not exists (select 1 from public.executor_incarnations i where i.incarnation = p_incarnation
        and i.executor_id || '/' || i.incarnation::text = p_key) then
        raise sqlstate 'P1007' using message = 'settlement key does not match the incarnation';
    end if;
    select s.reapers -> p_key into entry from public.sessions s where s.id = p_sid for no key update;
    if entry is null then
        return 0;
    end if;
    select greatest(coalesce((entry ->> 'cutoff')::bigint, 0), coalesce(max(t.seq), 0)),
        coalesce((entry ->> 'last_started')::bigint, 0) > coalesce((entry ->> 'cutoff')::bigint, 0)
            -- A right still open is owed. The evidence that discharges a consumed right, a fence
            -- of its incarnation or an authenticated empty whose challenge covered it, closes it as
            -- discharged in the transaction that writes that evidence, so a closed right owes
            -- nothing more here unless it was handed off.
            or count(*) filter (where t.state <> 'closed') > 0
            -- A handed-off right became a process. Loss and retirement move the obligation; they
            -- do not end it. Only an authenticated empty for that generation — a report that
            -- answers a drain challenge — or a valid fence discharges the right.
            or count(*) filter (where t.closed_reason = 'handoff'
                and coalesce((entry ->> 'fenced')::boolean, false) = false
                and not exists (select 1 from public.events e
                    where e.session_id = p_sid and e.seq > t.seq
                        and (e.body ->> 'incarnation' = p_incarnation::text
                            or (e.kind = 'processes_ended' and e.body ->> 'scope' = 'session_cgroup'
                                and exists (select 1 from public.executor_incarnations source
                                    join public.executor_incarnations target using (executor_id, host_ref)
                                    where source.incarnation = (e.body ->> 'incarnation')::uuid
                                        and target.incarnation = p_incarnation)))
                        and (e.kind = 'calls_fenced'
                            or (e.kind = 'processes_ended'
                                and coalesce(e.body ->> 'drain_id', '') <> ''
                                and ((e.body ->> 'scope' is distinct from 'session_cgroup'
                                        and (e.body ->> 'generation')::bigint = t.generation)
                                    -- Group evidence covers every generation of the instance it
                                    -- names, and only of that exact recorded instance.
                                    or (e.body ->> 'scope' = 'session_cgroup'
                                        and (e.body ->> 'cgroup_id')::bigint = coalesce(nullif(t.cgroup_id, 0),
                                            (entry -> 'cgroup_ids' ->> t.generation::text)::bigint))))))) > 0
            or jsonb_array_length(coalesce(entry -> 'lost', '[]'::jsonb)) > 0
    into covered, owed
    from public.launch_tickets t
    where t.session_id = p_sid and t.incarnation = p_incarnation;
    if owed or covered = 0 then
        return 0;
    end if;
    update public.sessions
    set reapers = jsonb_set(jsonb_set(reapers, array[p_key, 'cutoff'], to_jsonb(covered)),
        array[p_key, 'settled_reserved'], to_jsonb(covered))
    where id = p_sid and reapers ? p_key;
    return covered;
end
$$;
revoke execute on function public.agentsession_settle_reaper(uuid, text, uuid) from public;
grant execute on function public.agentsession_settle_reaper(uuid, text, uuid)
    to agentsession_gateway, agentsession_driver, agentsession_executor;

alter table public.launch_tickets
    add column child_pid bigint,
    add column child_start_ticks bigint,
    add column child_boot_id text,
    add column child_pid_ns bigint,
    add column child_cgroup_ns bigint;

-- The call leaf an exec_failed close rests on: the kernel id of the cgroup the reaper cloned the
-- attempt into and kept as read empty once Start had reaped the clone. Only that close names one,
-- and it always does.
alter table public.launch_tickets add column leaf_cgroup_id bigint check (leaf_cgroup_id > 0);
alter table public.launch_tickets add constraint launch_tickets_exec_failed_leaf
    check ((closed_reason is not distinct from 'exec_failed') = (leaf_cgroup_id is not null));

create function public.agentsession_retire_directory(p_host text, p_dir text, p_taker text)
returns bigint language plpgsql security definer set search_path = public, pg_temp as $$
declare
    claimant uuid;
    made bigint;
begin
    -- A caller that reaches this function directly meets the rule the log applies: an overlap is
    -- compared as text, so a relative or unclean path could hide a claim.
    if p_dir !~ '^/' or p_dir ~ '//' or p_dir ~ '/[.][.]?(/|$)' or p_dir ~ '.+/$' then
        raise sqlstate 'P1001' using message = format('%s is not an absolute clean directory', p_dir);
    end if;
    select s.id into claimant from public.sessions s
    where s.workspace is not null and s.workspace ->> 'executor_id' = p_host
        and (s.workspace ->> 'dir' = p_dir or s.workspace ->> 'dir' like p_dir || '/%'
            or p_dir like (s.workspace ->> 'dir') || '/%')
    limit 1;
    if claimant is not null then
        raise sqlstate 'P1018' using message = format('session %s claims a directory under %s', claimant, p_dir);
    end if;
    if exists (select 1 from public.directory_retirements r where r.host = p_host and r.ended_at is null
        and (r.directory = p_dir or r.directory like p_dir || '/%' or p_dir like r.directory || '/%')) then
        raise sqlstate 'P1009' using message = format('a retirement of %s is unfinished', p_dir);
    end if;
    insert into public.directory_retirements (host, directory, taker)
    values (p_host, p_dir, p_taker) returning directory_retirements.id into made;
    return made;
end
$$;
revoke execute on function public.agentsession_retire_directory(text, text, text) from public;
grant execute on function public.agentsession_retire_directory(text, text, text)
    to agentsession_gateway, agentsession_driver;

create function public.agentsession_finish_retire(p_id bigint, p_removed boolean, p_taker text)
returns boolean language plpgsql security definer set search_path = public, pg_temp as $$
declare
    holder text;
begin
    select taker into holder from public.directory_retirements where id = p_id for update;
    if not found then
        return false;
    end if;
    if holder <> p_taker then
        raise sqlstate 'P1019' using message = format('the retirement belongs to %s', holder);
    end if;
    update public.directory_retirements set ended_at = clock_timestamp(), removed = p_removed
    where id = p_id and ended_at is null;
    return true;
end
$$;
revoke execute on function public.agentsession_finish_retire(bigint, boolean, text) from public;
grant execute on function public.agentsession_finish_retire(bigint, boolean, text)
    to agentsession_gateway, agentsession_driver;

-- The start check takes a row-share lock on the executor row, which PostgreSQL allows only to a
-- role that may also write it. This migration revoked those writes, so the check runs as its
-- owner; its body is unchanged.
create or replace function public.agentsession_check_registered_tool_start() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
    expires timestamptz;
    claimed jsonb;
begin
    select e.expires_at into expires from public.executors e
        where e.id = new.body ->> 'executor_id' and e.incarnation::text = new.body ->> 'executor_incarnation'
        for share;
    if expires is null or expires <= clock_timestamp() then
        raise sqlstate 'P1001' using message = 'the executor registration for this tool start is no longer live';
    end if;
    select s.workspace into claimed from public.sessions s where s.id = new.session_id;
    if claimed ->> 'dir' is null or claimed ->> 'dir' is distinct from new.body ->> 'workspace_dir'
        or claimed ->> 'executor_id' is distinct from new.body ->> 'executor_id' then
        raise sqlstate 'P1001' using message = 'the workspace changed before the tool could start';
    end if;
    return new;
end
$$;

-- agentsession-stop-upgrade
alter table public.sessions drop column state, drop column close_pending,
    drop column child_end_published, drop column detached;
alter table public.events validate constraint events_kind_check;
alter table public.events validate constraint events_actor;

-- The completer login exists for D14: an external driver completes the use it started after the
-- session's lease has moved on. It may execute one function and holds no other right.
do $$
begin
    create role agentsession_completer nologin;
exception when duplicate_object or unique_violation then
    null;
end
$$;

-- A lease is held by a driver process, and a use on the driver's route is authorized by a
-- capability the log issues at acquisition - never by the epoch, the owner name or an
-- incarnation, all of which are public. Only the verifier is stored, in its own table, which no
-- ordinary role may read: a reader of the head learns nothing it could present.
create table public.lease_holders (
    session_id uuid primary key references public.sessions (id),
    epoch bigint not null,
    incarnation uuid not null,
    digest text not null,
    issued_at timestamptz not null default clock_timestamp()
);
revoke all on public.lease_holders from agentsession_gateway, agentsession_driver,
    agentsession_executor, agentsession_reader;

-- Issues the capability of one acquisition. A takeover rotates it; a second mint for the same
-- live epoch is refused, so a re-acquisition under the same owner name neither learns nor
-- replaces the live credential.
create function public.agentsession_issue_lease_holder(
    p_sid uuid, p_epoch bigint, p_incarnation uuid, p_secret text
) returns void language plpgsql security definer set search_path = public, pg_temp as $$
declare
    live bigint;
begin
    select s.lease_epoch into live from public.sessions s where s.id = p_sid for no key update;
    if not found then
        raise sqlstate 'P1012' using message = 'no such session';
    end if;
    if live <> p_epoch then
        raise sqlstate 'P1007' using message = 'the lease epoch is not the session''s live lease';
    end if;
    if exists (select 1 from public.lease_holders h where h.session_id = p_sid and h.epoch = p_epoch) then
        raise sqlstate 'P1025' using message = 'this lease already has a holder capability';
    end if;
    insert into public.lease_holders (session_id, epoch, incarnation, digest)
    values (p_sid, p_epoch, p_incarnation, encode(sha256(convert_to(p_secret, 'UTF8')), 'hex'))
    on conflict (session_id) do update set epoch = excluded.epoch, incarnation = excluded.incarnation,
        digest = excluded.digest, issued_at = clock_timestamp();
end
$$;
revoke execute on function public.agentsession_issue_lease_holder(uuid, bigint, uuid, text) from public;
grant execute on function public.agentsession_issue_lease_holder(uuid, bigint, uuid, text)
    to agentsession_driver, agentsession_gateway;

-- The claim a right was taken under. A handoff away and back to the same directory is a new
-- claim, so the sequence of the workspace_set is compared, not the path.
alter table public.launch_tickets add column workspace_seq bigint not null default 0;

create table public.mcp_uses (
    use_id uuid primary key,
    session_id uuid not null references public.sessions (id),
    seq bigint not null,
    call_id text,
    via text not null check (via in ('helper', 'driver')),
    body jsonb not null,
    driver_incarnation uuid,
    attempt_id uuid,
    -- D14: the capability that may complete this use once the lease has moved on. Only its
    -- digest is stored, and it completes nothing else.
    capability_digest text,
    state text not null default 'open' check (state in ('open', 'completed')),
    result jsonb,
    completed_at timestamptz,
    begun_at timestamptz not null default clock_timestamp()
);
-- One use per planned call: a second one, under any use id, is the ambiguous case and is refused.
create unique index mcp_uses_one_per_call on public.mcp_uses (session_id, call_id) where call_id is not null;
revoke insert, update, delete on public.mcp_uses from agentsession_gateway, agentsession_driver, agentsession_executor;
grant select on public.mcp_uses to agentsession_reader, agentsession_driver, agentsession_gateway, agentsession_executor;

-- Admits one MCP use before it is sent. It writes no event: it answers what the caller may write,
-- so the log's own append path keeps the head's bookkeeping. Every refusal happens here.
create function public.agentsession_admit_mcp_use(
    p_sid uuid, p_epoch bigint, p_id text, p_reporter uuid, p_token text, p_holder text, p_body jsonb
) returns table(start_body jsonb) language plpgsql security definer set search_path = public, pg_temp as $$
declare
    head bigint;
    live boolean;
    workdir text;
    claim bigint;
    holder uuid;
    v_call text;
    v_via text;
    v_gen bigint;
    v_cg bigint;
    v_inc uuid;
    ticket public.launch_tickets%rowtype;
    entry jsonb;
begin
    v_via := p_body ->> 'via';
    v_call := nullif(p_body ->> 'call_id', '');
    if (p_body ->> 'use_id') is null or v_via not in ('helper', 'driver') then
        raise sqlstate 'P1001' using message = 'invalid use';
    end if;
    select s.head_seq, s.lease_epoch = p_epoch and s.lease_expires_at > clock_timestamp(),
        coalesce(s.workspace ->> 'dir', '')
    into head, live, workdir from public.sessions s where s.id = p_sid for no key update;
    if not found then
        raise sqlstate 'P1012' using message = 'no such session';
    end if;
    if not live then
        raise sqlstate 'P1007' using message = 'the lease epoch is not the session''s live lease';
    end if;
    if public.agentsession_blocked(p_sid) then
        raise sqlstate 'P1006' using message = 'a stop of the session or an ancestor is pending';
    end if;
    select coalesce(max(e.seq), 0) into claim from public.events e
        where e.session_id = p_sid and e.kind = 'workspace_set';
    if v_via = 'helper' then
        v_inc := (p_body -> 'helper' ->> 'incarnation')::uuid;
        if coalesce(p_id, '') = '' or p_reporter is null or v_inc is distinct from p_reporter
            or not public.agentsession_authorize_executor(p_id, p_reporter, p_token, p_reporter) then
            raise sqlstate 'P1007' using message = 'executor credential or named incarnation is not current';
        end if;
        v_gen := (p_body -> 'helper' ->> 'generation')::bigint;
        v_cg := coalesce((p_body -> 'helper' ->> 'cgroup_id')::bigint, 0);
        select * into ticket from public.launch_tickets t
            where t.attempt_id = (p_body -> 'helper' ->> 'attempt_id')::uuid;
        if not found or ticket.session_id <> p_sid or ticket.incarnation <> v_inc
            or ticket.launch_kind <> 'helper' or ticket.outside
            or ticket.generation <> v_gen or ticket.cgroup_id <> v_cg
            or ticket.state = 'reserved'
            or (ticket.state = 'closed' and ticket.closed_reason = 'revoked') then
            raise sqlstate 'P1022' using message = 'stale_helper: no live helper right of this generation';
        end if;
        entry := (select s.reapers -> (p_id || '/' || v_inc::text) from public.sessions s where s.id = p_sid);
        if entry is null or coalesce((entry ->> 'generation')::bigint, 0) <> v_gen
            or coalesce((entry ->> 'fenced')::boolean, false) then
            raise sqlstate 'P1022' using message = 'stale_helper: the generation is not the incarnation''s current one';
        end if;
        if ticket.workspace_dir <> workdir or ticket.workspace_seq <> claim then
            raise sqlstate 'P1007' using message = 'the right was taken under a workspace the session no longer holds';
        end if;
    else
        -- The capability is the authority. The epoch, the owner name and the incarnation are
        -- public, and no combination of them admits a use; an executor credential admits none
        -- either, so a caller presents one authority, never both.
        if coalesce(p_id, '') <> '' or p_reporter is not null then
            raise sqlstate 'P1007' using message = 'an executor credential does not authorize a driver use';
        end if;
        if not exists (select 1 from public.lease_holders h where h.session_id = p_sid
            and h.epoch = p_epoch and h.incarnation = (p_body ->> 'driver_incarnation')::uuid
            and h.digest = encode(sha256(convert_to(coalesce(p_holder, ''), 'UTF8')), 'hex')) then
            raise sqlstate 'P1007' using message = 'the capability does not hold this lease';
        end if;
    end if;
    if v_call is not null then
        -- One use per call, under any use id: a second is the ambiguous case, and a caller that
        -- lost an acknowledgement must not reach a fresh send by minting a new identity.
        if exists (select 1 from public.mcp_uses m where m.session_id = p_sid and m.call_id = v_call) then
            raise sqlstate 'P1021' using message = 'use_begun: the call already has a use';
        end if;
        if not exists (select 1 from public.events e where e.session_id = p_sid
                and e.kind = 'tool_planned' and e.body ->> 'call_id' = v_call)
            or exists (select 1 from public.events e where e.session_id = p_sid
                and e.kind = 'tool_result' and e.body ->> 'call_id' = v_call) then
            raise sqlstate 'P1023' using message = 'not_planned: the call is not open';
        end if;
        if not exists (select 1 from public.events e where e.session_id = p_sid
                and e.kind = 'tool_started' and e.body ->> 'call_id' = v_call) then
            return query select json_strip_nulls(json_build_object(
                'call_id', v_call, 'executor_id', nullif(p_id, ''), 'executor_incarnation', v_inc,
                'generation', v_gen, 'cgroup_id', nullif(v_cg, 0),
                'workspace_dir', nullif(workdir, '')))::jsonb;
            return;
        end if;
    end if;
    return query select null::jsonb;
end
$$;
revoke execute on function public.agentsession_admit_mcp_use(uuid, bigint, text, uuid, text, text, jsonb) from public;
grant execute on function public.agentsession_admit_mcp_use(uuid, bigint, text, uuid, text, text, jsonb)
    to agentsession_driver, agentsession_executor;

-- Records the admitted use with the capability that may complete it. The caller has already
-- written use_begun at p_seq inside this transaction.
create function public.agentsession_record_mcp_use(
    p_sid uuid, p_body jsonb, p_seq bigint, p_capability text
) returns void language plpgsql security definer set search_path = public, pg_temp as $$
begin
    insert into public.mcp_uses (use_id, session_id, seq, call_id, via, body,
        driver_incarnation, attempt_id, capability_digest)
    values ((p_body ->> 'use_id')::uuid, p_sid, p_seq, nullif(p_body ->> 'call_id', ''),
        p_body ->> 'via', p_body, (p_body ->> 'driver_incarnation')::uuid,
        (p_body -> 'helper' ->> 'attempt_id')::uuid,
        nullif(encode(sha256(convert_to(coalesce(p_capability, ''), 'UTF8')), 'hex'), ''));
end
$$;
revoke execute on function public.agentsession_record_mcp_use(uuid, jsonb, bigint, text) from public;
grant execute on function public.agentsession_record_mcp_use(uuid, jsonb, bigint, text)
    to agentsession_driver, agentsession_executor;

-- D14: the capability completes the one use it was minted for, and only that one. It is accepted
-- after the lease has moved on, and it authorizes no send: it stores an outcome.
create function public.agentsession_complete_driver_use(
    p_sid uuid, p_use uuid, p_incarnation uuid, p_capability text, p_result jsonb
) returns bigint language plpgsql security definer set search_path = public, pg_temp as $$
declare
    held public.mcp_uses%rowtype;
begin
    select * into held from public.mcp_uses m where m.use_id = p_use for update;
    if not found or held.session_id <> p_sid or held.via <> 'driver'
        or held.driver_incarnation is distinct from p_incarnation
        or held.capability_digest is distinct from encode(sha256(convert_to(coalesce(p_capability, ''), 'UTF8')), 'hex') then
        raise sqlstate 'P1024' using message = 'the capability does not complete this use';
    end if;
    if held.state = 'completed' then
        if held.result is distinct from p_result then
            raise sqlstate 'P1024' using message = 'the use already has another result';
        end if;
        return held.seq;
    end if;
    update public.mcp_uses set state = 'completed', result = p_result, completed_at = clock_timestamp()
        where use_id = p_use;
    return held.seq;
end
$$;
revoke execute on function public.agentsession_complete_driver_use(uuid, uuid, uuid, text, jsonb) from public;
grant execute on function public.agentsession_complete_driver_use(uuid, uuid, uuid, text, jsonb)
    to agentsession_completer;
