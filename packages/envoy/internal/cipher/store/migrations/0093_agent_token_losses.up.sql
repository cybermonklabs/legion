-- A loss can also be that of an agent token of Dispatch's which was revoked, named by Dispatch's id of it.
-- It names no person and no project. The token's count in access_counts then stays above 0, and with it no
-- session gets a token for that agent token any more.
alter table access_losses add column agent_token text not null default '';
alter table access_counts drop constraint access_counts_kind_check,
  add constraint access_counts_kind_check check (kind in ('person', 'project', 'agent_token'));
