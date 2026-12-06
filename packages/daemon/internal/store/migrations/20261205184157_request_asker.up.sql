-- 20261205184157_request_asker.up.sql — the person who asked for a request for new work is kept on
-- the request's row, so only that person's done ends it with no pull request, and a route's own
-- status write keeps who asked for it whichever of its own fact and its Dispatch event applies
-- first.
--
-- defects.person (record's Defect.Person) is the Dispatch id of the person whose own event asked
-- for a request of a person (kind request, role person): the user who wrote the todo. A check
-- holds it empty on every other row. It is empty too on a request whose door names no person,
-- such as the boot listing's todo and the operator's grant. A person's done ends a request of a
-- person with no pull request only where that done's person is the one the row names, or where
-- the row names nobody (record's CloseDefectsByPerson). Every row the upgrade finds names nobody,
-- so each request it finds ends on any person's done, as before.
--
-- A merge_read row (record's MergeRead) names the same person in its payload's person, and the
-- apply of the read's answer writes it on the request's row. It changes no kind check or row of
-- outbox_kinds.
--
-- own_write_askers (record's OwnWriteAsker) holds the asker a route's own status write records
-- before the write, and keeps it until the issue's first fact past the reading takes it (intake's
-- ApplyFact). set_status, rerun_child and release_children each write an issue's status in
-- Dispatch fenced on a reading, and Dispatch records the write as the daemon's, so only the route
-- knows who asked. A row names the issue, the sequence of the reading the write is fenced on
-- (reading_seq), the status written, who asked (requester: person, controller or architect) and
-- the person where one asked through the operator's grant. The route records it in a transaction
-- of its own that commits before the write, and deletes it where Dispatch refuses the write.
-- Dispatch's fence makes the write's event the issue's first event after the reading, so the first
-- fact of the issue past the reading is that event or the route's own fact at the same sequence:
-- whichever applies first takes the row, and the event no longer records the request as a
-- person's that names nobody. The key (issue, reading_seq) holds one write in flight at a reading:
-- a second route at the same reading finds the row and is refused, as Dispatch would refuse it.
-- A row recorded longer ago than the Dispatch client waits on a write is a write whose route has
-- finished with it, and a route at the same reading then writes its own row over it.
--
-- This is the one migration of the release whose request on a closed issue starts one next
-- change, so its way back is the rollback of that release to the release before it. That release
-- holds every migration through 20261205174728_release_cyber_policy_holds, among them
-- 20261201135504_slot_binding, 20261201223437_done_by_checks, 20261201223438_merged_new_work,
-- 20261202160500_branch_refusals and 20261204000500_stacked_merge_snapshots, and none of the
-- doors. It decodes a merge_read row strictly, and its MergeRead has neither toldAt nor person. It
-- knows no merge-unread notice. It applies no merge read's answer, and its boot listing runs the
-- whole tree of a closed issue that Dispatch shows todo again.
--
-- There is no down file. This directory keeps none, so the way back is the transaction that ends
-- this header, its last paragraph (migrations.WayBack). Run it with every project's daemon on that
-- database stopped. A rollback past the release before runs it first, before each earlier
-- migration's way back, newest first. It first prints three lists that a person keeps, as notices:
-- each open request of a person with its asker; each request that no change carries yet, whoever
-- asked, with its issue's phase and the status Dispatch shows (a door keeps such a request on a
-- stranded child, at done or in verifying, and a move out of todo keeps a person's request that
-- waited for its merge read); and each issue whose merge read was pending, with its requester, its
-- asker and its request. Before the release before starts, set to backlog each issue of the second
-- or the third list that Dispatch shows todo: that release re-enters a stranded child at done as a
-- new run of its work, and runs a closed issue's whole tree again. Leave every other issue as it
-- stands. Then the block deletes what that release cannot read, the merge reads and the
-- merge-unread notices. It drops the table own_write_askers and the column, and deletes this
-- migration's schema_version row, so the roll forward applies this file again. Each statement
-- that names the table or the column runs only where it still exists, so the block runs again with
-- no error. The drop costs the asker of a route's own status write still in flight at the
-- rollback, whose event the daemon has not applied: that write is recorded as its event makes it,
-- which is how the release before records every one.
--
-- begin;
-- do $$ begin
--   if exists (select 1 from information_schema.columns where table_schema = current_schema() and table_name = 'defects' and column_name = 'person') then
--     raise notice 'open requests of a person: %', (select coalesce(json_agg(listed), '[]') from (select issue, id, person, text from defects where kind = 'request' and role = 'person' and merged_at is null and withdrawn_at is null order by issue, id) listed);
--   else
--     raise notice 'open requests of a person: []';
--   end if;
--   raise notice 'kept requests: %', (select coalesce(json_agg(listed), '[]') from (select d.issue, d.id, d.role, d.text, i.phase, i.dispatch_status as shows from defects d join issues i on i.key = d.issue where d.kind = 'request' and d.carried_by is null and d.merged_at is null and d.withdrawn_at is null order by d.issue, d.id) listed);
--   raise notice 'pending merge reads: %', (select coalesce(json_agg(listed), '[]') from (select issue, payload->>'requester' as requester, payload->>'person' as person, payload->>'request' as request from outbox where kind = 'merge_read' order by issue, id) listed);
-- end $$;
-- delete from outbox where kind = 'merge_read';
-- delete from outbox where kind in ('notice', 'controller_notice') and payload->>'kind' = 'merge-unread';
-- drop table if exists own_write_askers;
-- alter table defects drop column if exists person;
-- delete from schema_version where version = 20261205184157;
-- commit;
alter table defects add column person text not null default '',
  add constraint defects_person_check check (person = '' or (kind = 'request' and role = 'person'));

create table own_write_askers (
  issue text not null,
  reading_seq bigint not null check (reading_seq > 0),
  status text not null,
  requester text not null check (requester in ('person', 'controller', 'architect')),
  person text not null default '',
  recorded_at timestamptz not null default now(),
  primary key (issue, reading_seq)
);
