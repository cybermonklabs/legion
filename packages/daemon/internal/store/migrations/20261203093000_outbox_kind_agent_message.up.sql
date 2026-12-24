-- 20261203093000_outbox_kind_agent_message.up.sql — the outbox kind agent_message, the answer
-- loop's message to an agent whose claim the daemon released.
--
-- An agent_message row (record.AgentMessage) is for giving such an agent what the answer loop does
-- not answer for it: waking the claim and delivering the message once the woken session holds its
-- role (20261202073005_released_agent_messages). It runs on the role-message lane, a project's
-- pause holds it, and it holds the issue's pod (the store's idleWaitingKinds).
--
-- 20261203030347_outbox_kinds put the outbox's kinds in the table outbox_kinds and held
-- outbox.kind to it by a foreign key in place of outbox_kind_check, so this migration inserts its
-- one row into that table and rewrites no list of kinds. This version stands above 20261203030347,
-- so a store that applies the migrations in version order holds outbox_kinds when Migrate applies
-- this one, and on conflict do nothing lets it run again over a table that already holds the row.
-- Migrate applies every migration a store has not recorded, so a store that already ran
-- 20261207062440_drop_outbox_kinds, which drops outbox_kinds and outbox_kind_fkey, applies this
-- one after that drop. The insert is skipped there, since record.OutboxKindAgentMessage then
-- admits the kind alone: the migration records its version and changes nothing else.
--
-- There is no down file. This directory keeps none — migrations here are forward-only and no
-- .down.sql file exists — so the way back is the one transaction that closes this header, its last
-- paragraph (migrations.WayBack), run with every daemon of the database stopped and before the
-- earlier image is pinned, through PGPASSFILE=<pgpass file> psql '<postgres_url>' -X -v
-- ON_ERROR_STOP=1 (docs/kubernetes/reaching-the-daemons-database-by-hand.md, "Reaching the daemon's database by hand"). The release
-- before writes and runs no agent_message row, since it puts the kind in no lane and its outbox
-- runs a row only on the lane of its kind (record's UnfinishedLanes leaves out a kind no lane
-- holds). The way back deletes each queued agent_message row first (since outbox_kind_fkey refuses
-- the delete of a kind a row still carries), deletes the agent_message row from outbox_kinds where
-- the table stands, and deletes this migration's version row so the roll-forward applies this file
-- again. It runs before the way back of 20261203030347_outbox_kinds and every migration below it,
-- since the ways back of a rollback run newest first and 20261203030347's roll-forward inserts its
-- forty-one kinds alone. Each statement of the transaction runs again with no error.
-- The way back discards each queued agent_message row, a message to a released agent that the roll
-- forward does not deliver. The release that adds this migration queues none, since nothing in it
-- starts the answer loop. The outbox holds the rows of every project that shares the database, so
-- every daemon of one database moves back, and forward, together.
--
-- begin;
-- delete from outbox where kind = 'agent_message';
-- do $$ begin
--   if to_regclass('outbox_kinds') is not null then
--     delete from outbox_kinds where kind = 'agent_message';
--   end if;
-- end $$;
-- delete from schema_version where version = 20261203093000;
-- commit;
do $$ begin
  if to_regclass('outbox_kinds') is not null then
    insert into outbox_kinds (kind) values ('agent_message') on conflict do nothing;
  end if;
end $$;
