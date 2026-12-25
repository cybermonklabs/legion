alter table sessions add column owner text, add column ancestors uuid[] not null default '{}';
with recursive chain (id, ancestors) as (
    select id, '{}'::uuid[] from sessions where parent_id is null
    union all
    select s.id, c.ancestors || s.parent_id from sessions s join chain c on s.parent_id = c.id)
update sessions set ancestors = chain.ancestors from chain where sessions.id = chain.id;
-- The original schema had no creator to recover, so old sessions must not confer owner privileges.
update sessions set owner = 'service:unrecorded';
alter table sessions alter column owner set not null, alter column ancestors drop default,
    add constraint sessions_owner check (owner ~ '^person:[^@[:space:]A-Z]+@[^@[:space:]A-Z]+$'
        or owner ~ '^service:.+$' or owner ~ '^session:[0-9a-f-]{36}$');
drop index sessions_root_key;
create unique index sessions_root_key on sessions (owner, create_key) where create_key is not null and parent_id is null;
create index sessions_workspace on sessions ((workspace ->> 'executor_id')) where state = 'open' and workspace is not null;

alter table events add column actor text, add column actor_via text;
update events set actor = 'service:unrecorded'
    where kind in ('input', 'cancel_requested', 'compact_requested', 'close_requested', 'workspace_set');
alter table events add constraint events_actor check (
    (actor is not null) = (kind in ('input', 'cancel_requested', 'compact_requested', 'close_requested', 'workspace_set'))
    and (actor is null or actor ~ '^person:[^@[:space:]A-Z]+@[^@[:space:]A-Z]+$' or actor ~ '^service:.+$'
        or actor ~ '^session:[0-9a-f-]{36}$')
    and (actor_via is null or (actor is not null and actor ~ '^(person|session):' and actor_via <> '')));
