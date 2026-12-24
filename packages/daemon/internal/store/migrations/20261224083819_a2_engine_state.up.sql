-- 20261224083819_a2_engine_state.up.sql — the A2 engine's facts on the daemon's existing rows.
--
-- issues.run_epoch, issues.mode and issues.mode_epoch copy Dispatch's run epoch, mode and mode
-- epoch of the issue from its issue events and issue reads (intake); an issue Dispatch names none
-- of them for reads a1 at epoch 1. claims.request_id, claims.run_epoch and claims.mode_epoch name
-- the A2 session request a claim serves, stored with the claim before its first launch;
-- claims.declared_wait is that session's declared wait. claim_launches.receipt_at is the launch's
-- first ready handshake, the moment its attempt runs. issues.engine_news holds, for each engine event
-- type that can end a declared wait, the newest such event the daemon applied: its seq, run epoch and
-- the time the daemon applied it, so a wait declared after its event ends at once.
--
-- begin;
-- alter table claim_launches drop column receipt_at;
-- alter table claims drop column declared_wait, drop column mode_epoch, drop column run_epoch, drop column request_id;
-- alter table issues drop column engine_news, drop column mode_epoch, drop column mode, drop column run_epoch;
-- delete from schema_version where version = 20261224083819;
-- commit;
alter table issues
  add column run_epoch bigint not null default 1 check (run_epoch >= 1),
  add column mode text not null default 'a1' check (mode in ('a1', 'a2')),
  add column mode_epoch bigint not null default 1 check (mode_epoch >= 1),
  add column engine_news jsonb not null default '{}'::jsonb;

alter table claims
  add column request_id uuid,
  add column run_epoch bigint,
  add column mode_epoch bigint,
  add column declared_wait jsonb;

alter table claim_launches add column receipt_at timestamptz;
