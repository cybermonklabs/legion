-- 20261129042001_agent_conversations.up.sql — every conversation an agent of this daemon's claims
-- has had (dispatch://INFRA-204).
--
-- One row per session (store.AgentConversation): the Legion project token, issue, role and role
-- token it ran for, the harness it ran on, where its conversation lives (the session file's path,
-- which is also its key in Oh My Pi's session table, or the Claude Code transcript's path), when it
-- started, and how the daemon learned of it: 'register' from a claim's registration
-- (store.RegisterConversation, started_at the registration's time), 'scan' from a backfill by
-- title (store.ScanConversation, started_at the session header's). A register row is never
-- replaced by a scan, and no close, suspension or retirement deletes a row: the table is the record
-- of who an issue's agents were, after their claims forgot them. agent_conversations_token is a
-- role token's conversations (store.RoleConversations).
--
-- There is no down file: migrations here are forward-only. The release before this one names
-- agent_conversations in no statement, and its migrator applies each migration it embeds that the
-- database has not recorded and refuses no version it does not know (store.Migrate), so it boots
-- with the table standing. A rollback leaves the table and this version's schema_version row as
-- they are, so no statement is owed on the way back and this header carries none: the roll forward
-- finds the version recorded, does not run this file again, and finds every conversation as this
-- release left it. What the rollback costs is the conversations the release before starts: it
-- records none of them, so a session that registered only while it ran has no row after the roll
-- forward until a registration or a backfill by title records it.
create table agent_conversations (
  session text primary key,
  project text not null,
  issue text not null,
  role text not null,
  token text not null,
  harness text not null check (harness in ('omp', 'claude')),
  location text not null,
  started_at timestamptz not null,
  source text not null check (source in ('register', 'scan')),
  recorded_at timestamptz not null
);

create index agent_conversations_token on agent_conversations (token);
