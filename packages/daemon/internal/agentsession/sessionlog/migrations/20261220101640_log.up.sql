-- The harness log: one row per session, its events in one sequence per session, the exact bytes
-- of each tool's output, the agent definitions sessions name, and the executors drivers reach.

create table schema_version (
    version bigint primary key,
    applied_at timestamptz not null default clock_timestamp()
);

-- A session's head row. Its lock orders the session's appends and assigns each next seq
-- (head_seq), so no global id cursor exists. The lease columns fence the driver's writes, judged
-- by the database's clock. pending_inputs, pending_wake, open_turn, open_calls, state, workspace
-- and child_end_published summarise what the log holds, kept by the same transaction that appends
-- the event they follow from, so a driver resumes and Wake finds unfinished work without reading
-- the log. An ended session's wake inputs are no unfinished work: its core takes no input.
create table sessions (
    id uuid primary key,
    parent_id uuid references sessions (id),
    root_id uuid not null,
    create_key text,
    depth integer not null check (depth >= 0),
    detached boolean not null default false,
    agent text not null,
    agent_digest text not null,
    workspace jsonb,
    tools text[] not null default '{}',
    env jsonb not null default '{}',
    lease_owner text,
    lease_epoch bigint not null default 0,
    lease_expires_at timestamptz,
    head_seq bigint not null default 0,
    checkpoint_seq bigint not null default 0,
    state text not null default 'open' check (state in ('open', 'ended')),
    open_turn integer not null default 0,
    pending_inputs bigint[] not null default '{}',
    pending_wake bigint[] not null default '{}',
    open_calls text[] not null default '{}',
    child_end_published boolean not null default false,
    unfinished boolean generated always as (
        (state = 'open' and cardinality(pending_wake) > 0)
        or open_turn > 0
        or cardinality(open_calls) > 0
        or (state = 'ended' and parent_id is not null and not child_end_published)
    ) stored,
    created_at timestamptz not null default clock_timestamp()
);

create index sessions_unfinished on sessions (lease_expires_at) where unfinished;
create index sessions_parent on sessions (parent_id) where parent_id is not null;

-- One session per key among a parent's children, and one among roots, so a retried Create of one
-- task call or one session/new makes one session.
create unique index sessions_child_key on sessions (parent_id, create_key) where create_key is not null;
create unique index sessions_root_key on sessions (create_key) where create_key is not null and parent_id is null;

create table events (
    session_id uuid not null references sessions (id),
    seq bigint not null check (seq > 0),
    kind text not null check (kind in (
        'input', 'turn_started', 'model_reply', 'tool_planned', 'tool_started', 'tool_result',
        'cancel_requested', 'compact_requested', 'close_requested', 'workspace_set', 'cancel_applied',
        'turn_ended', 'checkpoint', 'doc_revision', 'session_ended', 'child_end_published'
    )),
    at timestamptz not null default clock_timestamp(),
    author text not null check (author in ('gateway', 'driver', 'executor')),
    epoch bigint not null,
    body jsonb not null,
    raw bytea,
    delivery_id text generated always as (
        case when kind in ('input', 'cancel_requested', 'compact_requested', 'close_requested', 'workspace_set')
            then body ->> 'delivery_id' end
    ) stored,
    call_id text generated always as (
        case when kind in ('tool_planned', 'tool_started', 'tool_result') then body ->> 'call_id' end
    ) stored,
    primary key (session_id, seq)
);

-- One gateway input per delivery id, and one plan, one start and one result per call.
create unique index events_delivery on events (session_id, delivery_id) where delivery_id is not null;
create unique index events_call on events (session_id, call_id, kind) where call_id is not null;

-- The cancel of a turn, which a call's start reads to refuse a call of a cancelled turn.
create index events_cancel on events (session_id, ((body ->> 'turn')::integer)) where kind = 'cancel_applied';

create table output_chunks (
    session_id uuid not null references sessions (id),
    call_id text not null,
    n integer not null check (n >= 0),
    bytes bytea not null,
    primary key (session_id, call_id, n)
);

-- An agent definition's exact bytes, under the digest a session's agent_digest names.
create table agent_definitions (
    digest text primary key,
    name text not null,
    body bytea not null
);

-- Where each executor serves, and the hash of the bearer token it accepts.
create table executors (
    id text primary key,
    url text not null,
    token_hash text not null
);

-- The group roles a deployment's logins join, one per part of the harness. Roles belong to the
-- server, not the database, so a second database's migration finds them made.
do $$
declare
    name text;
begin
    foreach name in array array['agentsession_driver', 'agentsession_gateway', 'agentsession_executor', 'agentsession_reader'] loop
        if not exists (select 1 from pg_roles where rolname = name) then
            begin
                execute format('create role %I nologin', name);
            exception when duplicate_object or unique_violation then
                null;
            end;
        end if;
    end loop;
end
$$;

grant usage on schema public to agentsession_driver, agentsession_gateway, agentsession_executor, agentsession_reader;

-- The reader reads everything; the driver reads and writes everything but deletes nothing.
grant select on all tables in schema public to agentsession_reader, agentsession_driver, agentsession_gateway, agentsession_executor;
grant insert, update on sessions, events, output_chunks, agent_definitions, executors to agentsession_driver;

-- The gateway creates sessions, appends inputs and stores definitions. Its appends lock and update
-- a session's summary, not its lease, so it can take no lease.
grant insert on sessions, events, agent_definitions to agentsession_gateway;
grant update (head_seq, pending_inputs, pending_wake, open_turn, open_calls, state, checkpoint_seq,
    child_end_published, workspace) on sessions to agentsession_gateway;

-- The executor writes its fenced tool_started, its results and chunks, and its own record.
grant insert on events, output_chunks, executors to agentsession_executor;
grant update (head_seq, pending_inputs, pending_wake, open_turn, open_calls, state, checkpoint_seq,
    child_end_published, workspace) on sessions to agentsession_executor;
grant update (url, token_hash) on executors to agentsession_executor;

-- A table a later migration makes is readable by the reader and writable by the driver at once.
alter default privileges in schema public grant select on tables to agentsession_reader, agentsession_driver;
alter default privileges in schema public grant insert, update on tables to agentsession_driver;
