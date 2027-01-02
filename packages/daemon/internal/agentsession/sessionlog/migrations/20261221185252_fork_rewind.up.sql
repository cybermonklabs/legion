alter table sessions
    add column fork_session uuid references sessions (id),
    add column fork_seq bigint,
    add column fork_keep text[],
    add column one_turn boolean not null default false,
    add column parent_seq bigint,
    add column worktree_pending boolean not null default false,
    add column pending_rewinds bigint[] not null default '{}',
    add constraint sessions_fork check ((fork_session is null) = (fork_seq is null) and (fork_seq is null or fork_seq > 0));

alter table sessions alter column unfinished set expression as (
    (state = 'open' and (cardinality(pending_wake) > 0 or compact_pending or close_pending
        or cardinality(pending_rewinds) > 0 or worktree_pending))
    or open_turn > 0
    or cardinality(open_calls) > 0
    or (state = 'ended' and parent_id is not null and not child_end_published));

-- Apply before serving production traffic or during maintenance: validating these checks locks events.
alter table events drop constraint events_kind_check, add constraint events_kind_check check (kind in (
    'input', 'turn_started', 'model_reply', 'tool_planned', 'tool_started', 'tool_result', 'hook_ran',
    'cancel_requested', 'compact_requested', 'close_requested', 'workspace_set', 'cancel_applied',
    'compaction_failed', 'turn_ended', 'checkpoint', 'doc_revision', 'session_ended', 'child_end_published',
    'rewind_requested'));
alter table events drop constraint events_actor, add constraint events_actor check (
    (actor is not null) = (kind in ('input', 'cancel_requested', 'compact_requested', 'close_requested', 'workspace_set', 'rewind_requested'))
    and (actor is null or actor ~ '^person:[^@[:space:]A-Z]+@[^@[:space:]A-Z]+$' or actor ~ '^service:.+$'
        or actor ~ '^session:[0-9a-f-]{36}$')
    and (actor_via is null or (actor is not null and actor ~ '^(person|session):' and actor_via <> '')));

-- The line can be computed without reading any context windows.
create table checkpoint_index (
    session_id uuid not null references sessions (id),
    seq bigint not null,
    method text not null,
    covers_to_seq bigint not null,
    fork_seq bigint,
    rewind_to_seq bigint,
    rewind_request_seq bigint,
    closed_children uuid[] not null default '{}',
    primary key (session_id, seq)
);
insert into checkpoint_index (session_id, seq, method, covers_to_seq)
    select session_id, seq, coalesce(body ->> 'method', ''), coalesce((body ->> 'covers_to_seq')::bigint, 0)
    from events where kind = 'checkpoint';
create unique index checkpoint_index_rewind on checkpoint_index (session_id, rewind_request_seq)
    where rewind_request_seq is not null;
create index sessions_fork on sessions (fork_session) where fork_session is not null;

-- Readers find a replacement by the identity of the first input it copies.
create index events_input_identity on events (session_id, (coalesce(body ->> 'original_delivery_id', body ->> 'delivery_id'))) where kind = 'input';
grant update (pending_rewinds, worktree_pending) on sessions to agentsession_gateway, agentsession_executor;
grant select, insert on checkpoint_index to agentsession_gateway;
