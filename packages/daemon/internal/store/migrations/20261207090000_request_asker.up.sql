-- 20261207090000_request_asker.up.sql — the person who asked for a request for new work is kept on
-- the request's row, so only that person's done ends it with no pull request, and a status write
-- the daemon makes for a caller keeps who asked for it whichever of its own fact and its Dispatch
-- event applies first.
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
-- own_write_askers (record's OwnWriteAsker) holds each status write the daemon makes in Dispatch
-- fenced on a reading, from before the write goes until a real event of the issue past that
-- reading takes it (intake's ApplyFact), with who asked for it. Dispatch records every such write
-- as the daemon's, so only its writer knows who asked: set_status, rerun_child and
-- release_children record their caller (requester: person, controller or architect, and person,
-- the person who asked through the operator's grant), an acceptance's write back records the
-- architect whose act it undoes, and the daemon's own writes, the outbox's status rows and
-- hand-overs and an acceptance, record none (requester ''). A row names the issue, the sequence of
-- the reading the write is fenced on (reading_seq), the status written, and the write's operation:
-- the Idempotency-Key a write a caller asked for is sent under, or the identity of the daemon's
-- own writer. The writer records it in a transaction of its own that commits before the write
-- goes. The key (issue, reading_seq) holds one write at a reading: any other writer at that reading
-- sends no status request at it, and only a writer asking again for the same status for the same
-- caller sends the write again, under the row's key. A route answers that the issue changed,
-- without recording an intent or request for its refused call; where the held writer no longer
-- waits on Dispatch, it first posts that write's fence message, so its caller's next reading
-- advances. A failed fence is logged and the next call at that reading tries it again. The
-- daemon's own writer fences and reads again too. The message ends any chance that the standing
-- write lands later; a write that landed before the fence stands, with its own asker. A row goes
-- only in four cases: on Dispatch's own refusal of the write's first request, or of a request its
-- key's stored answer replays, since such a write never lands; where the issue's Dispatch event log
-- shows that the write never landed (intake's SettleOwnWrites, which a catch-up runs); where an
-- acceptance's set-back cannot be queued, so its request is never sent; or once a real event of
-- the issue past its reading applies. No row expires, and none is written over. Once its writer
-- learns that the write landed, the row keeps the sequence of the write's last event on the issue
-- as Dispatch's answer names it (landed_seq, 0 until then): every event of the write lies between
-- its reading and that sequence, so its status event, the one issue event among them, is the event
-- the row's asker belongs to.
--
-- Dispatch's fence makes a write's events the first after its reading, and its status event the
-- first issue event among them, and every reading of the daemon's is a sequence Dispatch showed,
-- which never falls inside one write's events. So an event of the daemon's own, at the row's status,
-- takes the asker of the newest row below it, at a reading the daemon had not applied past, only
-- where that row's write is known to have made it: its landed_seq reaches the event, or its writer
-- finished with no answer that settles it, and then no other write could make the event, since
-- every writer of the daemon's records its row first. While that writer still waits on Dispatch,
-- the event waits for it and is applied again. Every other fact takes no asker.
--
-- This is the one migration of the release whose request on a closed issue starts one next
-- change, so its way back is the rollback of that release to the release before it. That release
-- holds every migration through 20261207001429_production_check_of_each_merge, among them
-- 20261201135504_slot_binding, 20261201223437_done_by_checks, 20261201223438_merged_new_work,
-- 20261202160500_branch_refusals, 20261204000500_stacked_merge_snapshots and
-- 20261205212853_claim_launch_failure_times, and none of the doors. It decodes a merge_read row
-- strictly, and its MergeRead has neither toldAt nor person. It knows no merge-unread notice. It
-- applies no merge read's answer, and its boot listing runs the whole tree of a closed issue that
-- Dispatch shows todo again.
--
-- There is no down file. This directory keeps none, so the way back is the transaction that ends
-- this header, its last paragraph (migrations.WayBack). Run it with every project's daemon on that
-- database stopped. A rollback past the release before runs this way back first.
-- Next run 20261208114023_production_check_result_floor, then
-- 20261206031656_next_change_follows_repo, then
-- 20261204192929_pull_requests_by_repository_and_number, then 20261208143936_step_commits.
-- Next run 20261207052802_status_write_ids' conversion for each project that rolls back.
-- Then run 20261206053940_sign_off_wake, followed by 20261203182606_release_suspends_claims
-- and the remaining ways back in the order its rollback page gives.
-- Run each only where the store recorded it and the destination release does not hold it.
-- It first prints three lists that a person keeps, as notices:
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
-- no error. The drop costs the asker of a route's own status write still unsettled at the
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
-- delete from schema_version where version = 20261207090000;
-- commit;
alter table defects add column person text not null default '',
  add constraint defects_person_check check (person = '' or (kind = 'request' and role = 'person'));

create table own_write_askers (
  issue text not null,
  reading_seq bigint not null check (reading_seq > 0),
  status text not null,
  requester text not null check (requester in ('', 'person', 'controller', 'architect')),
  person text not null default '',
  operation text not null check (operation <> ''),
  landed_seq bigint not null default 0,
  primary key (issue, reading_seq),
  constraint own_write_askers_person_check check (person = '' or requester = 'person'),
  constraint own_write_askers_landed_seq_check check (landed_seq = 0 or landed_seq > reading_seq)
);
