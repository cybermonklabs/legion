-- 20261228153519_issue_stops_seen.up.sql — the claim of each stop that reached an issue of this
-- project, by the walk of a stop here or by Dispatch's notice of the stop of an issue above it.
--
-- A stop of an issue in one project reaches its open descendants at every depth, across projects
-- (R36). A descendant this daemon records takes that stop as a fact, whose By names the issue whose
-- stop it is and whose BySeq is the Dispatch sequence of the event on By, in By's own project. The
-- delivery of that fact is at-least-once, so the same stop can arrive twice: once on its first
-- delivery and again after a retry, a restart or a replay. The effects of a stop are not idempotent
-- - they release claims, end flow runs and end the issue's slot binding - so a second application
-- is a second leave of work that already left.
--
-- This table is the claim that makes the effects run once. The handler takes the claim in its own
-- transaction, after the reach predicate names the issue a recipient or finds a stop already holding
-- it, and before the first effect, with one statement that inserts or raises by_seq and returns
-- nothing where a stop of the same by_key at the same or a higher sequence was already taken. So the
-- claim and the effects commit or roll back together: a stop whose transaction fails stays unclaimed
-- and applies on its next delivery, and a stop that committed never applies twice.
--
-- The key is the pair of the reached issue and the issue whose stop it is, because two ancestors
-- stopping one issue are two stops, each taken on its own. A stop taken while another already holds
-- the issue keeps that first stop and still reaches what runs beneath it, and its row keeps a replay
-- of it from applying after the issue's own todo. by_seq is kept rather than a count: it orders the
-- stops of one by_key, so an older stop re-delivered after a newer one claims nothing. A row is the
-- record that the stop reached the issue here, which a reader needs to tell "the stop applied once"
-- from "the stop never arrived".
--
-- issue is an issue of this daemon's project and references issues, so a claim does not outlive the
-- issue it was taken for. by_key is the issue whose stop it is, of this project or of another one
-- this store does not record, so it is a key. The table carries the write fence every issue-scoped table
-- carries (legion_tree_fence over its issue column, and the BEFORE TRUNCATE fence), which
-- record/fence_test.go's census requires of every table that is not open with a stated reason: this
-- one is not open, because each row belongs to one issue and is written in that issue's own
-- transaction.
--
-- A rollback past this migration runs its way back first, the last paragraph of this header
-- (migrations.WayBack), with every daemon of the database stopped. It drops the table, which takes
-- its two fence triggers with it, and deletes this migration's version row, so a roll forward runs
-- this file again. Nothing else read or wrote the table, and the release before this one took no
-- cross-project stop at all, so no other row changes. Each statement runs again with no error.
--
-- begin;
-- drop table if exists issue_stops_seen;
-- delete from schema_version where version = 20261228153519;
-- commit;

create table issue_stops_seen (
  issue   text        not null references issues(key) on delete cascade,
  by_key  text        not null,
  by_seq  bigint      not null check (by_seq > 0),
  seen_at timestamptz not null default now(),
  primary key (issue, by_key)
);
create trigger issue_stops_seen_tree_fence after insert or update or delete on issue_stops_seen
  for each row execute function legion_tree_fence('issue', 'issue');
create trigger issue_stops_seen_truncate_fence before truncate on issue_stops_seen
  for each statement execute function legion_tree_fence();
