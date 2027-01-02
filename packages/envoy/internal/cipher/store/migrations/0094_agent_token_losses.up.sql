-- A loss can also be that of an agent token of Dispatch's which was revoked, named by Dispatch's id of it.
-- It names no person and no project. The token's count in access_counts then stays above 0, and with it no
-- session gets a token for that agent token any more.
alter table access_losses add column agent_token text not null default '';
-- The new check is not valid yet, so that no write of a count waits while PostgreSQL reads the stored ones.
-- 0096 reads them, after 0095, which runs outside a transaction, so that this one is committed before it.
alter table access_counts
  -- squawk-ignore ban-drop-constraint
  drop constraint access_counts_kind_check,
  add constraint access_counts_kind_check check (kind in ('person', 'project', 'agent_token')) not valid;
