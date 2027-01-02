-- 20270101084300_agent_sessions_held.up.sql
--
-- The messages that a session holds because its own message records do not answer, as the session
-- reports them (held_messages of PATCH /api/v2/agents/{session_id}): held_count, how many, and
-- held_reason, the word for why. Both are null while the session holds nothing. The live agent view
-- shows them, and nothing that decides a delivery reads them.
--
-- The check keeps both null, or a count above 0 with a reason. The server checks the word, so a
-- later release adds a reason with no migration.
--
-- Additive: the release before names its columns of agent_sessions and never reads these, and a
-- nullable column with no default is a catalog change that rewrites no row. The check is not valid,
-- so it reads no stored row; each of them holds both null, which it takes, and it refuses each later
-- write that breaks it. An image rollback leaves the columns in place.
--
-- Locks: ACCESS EXCLUSIVE on agent_sessions for the catalog write. Each record of a session's use
-- waits behind it, so its wait for the lock ends after half a second, and the runner tries again.
set local lock_timeout = '500ms';

alter table public.agent_sessions
    add column held_count bigint,
    add column held_reason text,
    add constraint agent_sessions_held_check
        check (held_count is null and held_reason is null or held_count is not null and held_count > 0 and held_reason is not null) not valid;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (held_count, held_reason) on public.agent_sessions to dispatch_reader;
  end if;
end
$$;
