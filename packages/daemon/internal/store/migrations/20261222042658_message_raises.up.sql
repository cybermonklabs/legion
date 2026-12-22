-- 20261222042658_message_raises.up.sql — the outbox keeps no message.
--
-- A daemon message to an agent (the kinds notice, controller_notice, role_message, phase_ended,
-- hook_prompt, update_ask, merge_queue_removal, merge_forward and cap_prompt) is no outbox row any
-- more. The transaction that raises one writes a row of message_raises, which holds who the message
-- is for and what it is about, and never its words, nor when it is due, its attempts, a lease or a
-- pause's mark: the words and the lane's state are the daemon's carrier's, in memory, from the
-- moment that transaction commits (internal/store/raises). A raise's id is taken from the outbox's
-- own sequence, so no raise has the id of an outbox row, and every key built from a row's id (the
-- notice core's notice id, a publish key, an alert key, a kept decision's claim) names one thing.
--
-- The check refuses a new outbox row of those kinds and the old kind agent_message. It is not
-- valid: the rows of those kinds the release before left stay where they are until the daemon's
-- boot carries each once and deletes it, so no record is deleted here.
--
-- A kept decision's claim (parked_decisions.claimed_by, readmitted_approvals.claimed_by) can name a
-- raise as well as an outbox row, so it references neither table. The two triggers clear a claim
-- when the row or the raise it names is deleted, as the foreign keys' "on delete set null" did.
--
-- The way back below is one transaction. Run it with every daemon of the database stopped, in a
-- rollback to a release that does not hold this migration, in its place among the ways back of the
-- rollback ("The ways back a rollback runs" in docs/kubernetes.md). The words of a message raised
-- under this release live only in the daemon that raised it, so a raise left at the stop is
-- deleted, and the claims it held are cleared by the foreign keys' set null when they are added
-- back; the release before carries no fallback for such a raise. The delete of schema_version makes
-- the roll forward apply this migration again.
--
-- begin;
-- update parked_decisions set claimed_by = null where claimed_by is not null and not exists (select 1 from outbox o where o.id = parked_decisions.claimed_by);
-- update readmitted_approvals set claimed_by = null where claimed_by is not null and not exists (select 1 from outbox o where o.id = readmitted_approvals.claimed_by);
-- drop trigger if exists outbox_releases_kept_claims on outbox;
-- drop table if exists message_raises;
-- drop function if exists release_kept_claims();
-- alter table parked_decisions add constraint parked_decisions_claimed_by_fkey foreign key (claimed_by) references outbox (id) on delete set null;
-- alter table readmitted_approvals add constraint readmitted_approvals_claimed_by_fkey foreign key (claimed_by) references outbox (id) on delete set null;
-- alter table outbox drop constraint if exists outbox_keeps_no_message;
-- delete from schema_version where version = 20261222042658;
-- commit;
create table message_raises (
  id bigint primary key default nextval('outbox_id_seq'),
  issue text not null,
  project text not null generated always as (split_part(issue, '-', 1)) stored,
  kind text not null,
  sub_kind text not null default '',
  role text not null default '',
  claim text not null default '',
  refs jsonb not null default '{}'::jsonb,
  created_at timestamptz not null default now());

create index message_raises_issue_kind on message_raises (issue, kind);
create index message_raises_project_kind on message_raises (project, kind, sub_kind);

alter table outbox add constraint outbox_keeps_no_message check (kind <> all (array[
  'notice', 'controller_notice', 'role_message', 'phase_ended', 'hook_prompt', 'update_ask',
  'merge_queue_removal', 'merge_forward', 'cap_prompt', 'agent_message'])) not valid;

alter table parked_decisions drop constraint if exists parked_decisions_claimed_by_fkey;
alter table readmitted_approvals drop constraint if exists readmitted_approvals_claimed_by_fkey;

create function release_kept_claims() returns trigger language plpgsql as $$
begin
  update parked_decisions set claimed_by = null where claimed_by = old.id;
  update readmitted_approvals set claimed_by = null where claimed_by = old.id;
  return old;
end $$;

create trigger outbox_releases_kept_claims after delete on outbox
  for each row execute function release_kept_claims();
create trigger message_raises_release_kept_claims after delete on message_raises
  for each row execute function release_kept_claims();
