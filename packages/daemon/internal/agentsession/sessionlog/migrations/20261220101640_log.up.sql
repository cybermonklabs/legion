-- The harness log: one row per session, its events in one sequence per session, and the exact
-- bytes of each tool's output.

create table schema_version (
    version bigint primary key,
    applied_at timestamptz not null default clock_timestamp()
);

-- A session's head row. Its lock orders the session's appends and assigns each next seq
-- (head_seq), so no global id cursor exists. The lease columns fence the driver's writes, judged
-- by the database's clock. pending_inputs, pending_wake, open_turn, open_calls, state and
-- child_end_published summarise what the log holds, kept by the same transaction that appends the
-- event they follow from, so a driver resumes and Wake finds unfinished work without reading the
-- log.
create table sessions (
    id uuid primary key,
    parent_id uuid references sessions (id),
    root_id uuid not null,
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
        cardinality(pending_wake) > 0
        or open_turn > 0
        or cardinality(open_calls) > 0
        or (state = 'ended' and parent_id is not null and not child_end_published)
    ) stored,
    created_at timestamptz not null default clock_timestamp(),
    create_key text check (create_key is null or parent_id is not null)
);

create index sessions_unfinished on sessions (lease_expires_at) where unfinished;
create index sessions_parent on sessions (parent_id) where parent_id is not null;

-- One child per key among a parent's children, so a retried Create of one task call makes one child.
create unique index sessions_create_key on sessions (parent_id, create_key) where create_key is not null;

create table events (
    session_id uuid not null references sessions (id),
    seq bigint not null check (seq > 0),
    kind text not null check (kind in (
        'input', 'turn_started', 'model_reply', 'tool_planned', 'tool_started', 'tool_result',
        'cancel_requested', 'compact_requested', 'cancel_applied', 'turn_ended', 'checkpoint',
        'doc_revision', 'session_ended', 'child_end_published'
    )),
    at timestamptz not null default clock_timestamp(),
    author text not null check (author in ('gateway', 'driver', 'executor')),
    epoch bigint not null,
    body jsonb not null,
    raw bytea,
    delivery_id text generated always as (
        case when kind in ('input', 'cancel_requested', 'compact_requested') then body ->> 'delivery_id' end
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
