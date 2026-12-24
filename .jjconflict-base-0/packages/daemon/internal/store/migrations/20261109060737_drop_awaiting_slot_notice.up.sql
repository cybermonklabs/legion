-- 20261109060737_drop_awaiting_slot_notice.up.sql -- the mark of a notice that can no longer be
-- written goes, with the trigger that kept it safe.
--
-- What this takes out: the column awaiting_slot_notice_at, the trigger
-- issues_carried_slot_notice_cleared and the function behind it, and the two clauses they were
-- added with inside issues_awaiting_shape. What is left is 0057_awaiting_person.up.sql's own
-- shape check, word for word.
--
-- Why the notice can no longer fire: an issue keeps its admission slot from the moment the daemon
-- starts it until it is done, leaves the workflow or waits only for its merge (record.KeepsSlot).
-- A root that hands its work to a person keeps the row it was started with through the whole
-- wait, so the pass that finds the wait answered resumes its architect on that row and asks the
-- cap for nothing. No root waits for a slot to resume, so nothing writes the mark, and the
-- architect reads where it stands in the line from `waitingLine` in its own record instead.
--
-- The notice already queued goes with the mark. A waiting-for-slot row in the outbox is the
-- telling the previous release wrote: kind 'notice', with a payload whose own kind is
-- 'waiting-for-slot' and which carries a waiting_for_slot field. This release decodes neither —
-- the kind left record.validNoticeKinds and the field left record.Notice, which is decoded with
-- DisallowUnknownFields (record/outbox.go) — so such a row fails on every attempt and never
-- finishes: there is no attempt cap and no dead letter. It costs far more than the sentence
-- nobody reads. While its backoff holds next_at ahead of now it is one of the rows
-- record.Store.WaitingNotices returns, and daemon.pacedCatchUps returns its decode error, so
-- GET /legion/v1/state answers an error for the whole project — the state the controller,
-- `legion state` and an issue's own after-merge check all read.
--
-- Deleting the rows a migration leaves unrunnable is what this directory does:
-- 0016_ready_packet.up.sql:19,25, 0035_resident_roles.up.sql:9 and
-- 20261105231916_production_check_role_and_wake.up.sql:42, whose comment states the rule.
-- 20261108055000_awaiting_slot_notice.up.sql:54 names this very row as a step the release that
-- cannot decode it owes, and this is that release: the boot applies every migration before the
-- API serves and before any outbox lane claims a row (st.Migrate in daemon.Run), so the last
-- statement below is the whole of the upgrade's side of it. The same delete stands in
-- docs/rollbacks/sections/rolling-back-the-release-that-keeps-a-slot-to-the-merge.md as an operator step, to run with the daemon stopped, and it stays there as
-- a precaution with no window behind it: a daemon of the earlier release cannot write such a row
-- after this migration has run, since it names awaiting_slot_notice_at among the columns it
-- reads an issue with and so fails every issue read before it reaches the code that would queue
-- the notice, and that queue and the issue write marking the root are one transaction.
--
-- There is no down file: migrations here are forward-only. This one supersedes
-- 20261108055000_awaiting_slot_notice.up.sql rather than editing it, so a database that ran that
-- migration and a database that runs both reach the same shape, and the history of what the
-- deployment once held stays readable.
--
-- The order of the four shape statements is the order this change needs, for two reasons. A
-- bare drop of the column would take the whole shape check with it and say nothing: ALTER TABLE
-- ... DROP COLUMN drops a same-table check constraint that names the column automatically, and
-- the constraint names many columns besides this one. So it comes off by hand and goes back
-- on, in its 0057 form, once the column is gone. The trigger comes off before either, because the
-- dependency Postgres does track is the trigger on the table and not what the plpgsql body
-- reads: a function body naming a dropped column raises at the next write rather than at the
-- drop, so dropping the trigger and its function by hand is the whole of what removes them.
--
-- Rolling the image back is not free. Every release from legion-v19.45.0 on names
-- awaiting_slot_notice_at in its PutIssue and scans it in scanIssue, so pinning one of them
-- after this migration fails every issue read and every issue write until the column is back.
-- The statement that brings it back is the way back that closes this header (migrations.WayBack),
-- run with the daemon stopped, before that image is pinned. Nothing else of this migration need
-- come with it: that daemon reads and writes the column and asks nothing else of the shape. A
-- rollback to a release before legion-v19.45.0 needs no statement at all, since such a release
-- names awaiting_slot_notice_at nowhere.
--
-- -- Only in a rollback to a release from legion-v19.45.0 on.
-- alter table issues add column if not exists awaiting_slot_notice_at timestamptz;
drop trigger issues_carried_slot_notice_cleared on issues;
drop function issues_carried_slot_notice_cleared();
alter table issues drop constraint issues_awaiting_shape;
alter table issues drop column awaiting_slot_notice_at;
alter table issues add constraint issues_awaiting_shape check (
  case when phase = 'awaiting_person'
    then (awaiting_ask is null) <> (awaiting_gate_version is null) and held_from is null
      and (awaiting_gate_version is null or awaiting_artifact is not null)
      and (awaiting_answered_by is null or awaiting_answered_at is not null)
      and (awaiting_answered_detail is null or awaiting_answered_by is not null)
    else awaiting_ask is null and awaiting_gate_version is null and awaiting_artifact is null
      and awaiting_answered_at is null and awaiting_answered_by is null and awaiting_answered_detail is null
      and awaiting_since_seq is null and awaiting_since is null
  end);

-- The telling no daemon of this release can run, deleted as the paragraph above says.
delete from outbox where kind = 'notice' and payload->>'kind' = 'waiting-for-slot';
