-- 20261219012127_move_reads.up.sql — the judged moves of a pull request's head replace Dispatch's forward read.
--
-- pull_requests.move_reads is record.PullRequest.MoveReads, a nullable jsonb array of
-- {before, sha, forward}: each move of the head whose judgement an approval, a passed task or a
-- completion at a replaced head waits on, judged by the merge-state read from the parents of the
-- move's head commit (classify.ForwardMerge). It replaces pull_requests.forward_read
-- (20261208190641_forward_merge_read), the newest read of a move through Dispatch's conflict worker,
-- which this release no longer makes: its outbox kind forward_merge_read is gone, so every queued
-- row of that kind is deleted, and a row the release before left unanswered is never run.
--
-- Each forward_read becomes one move read from its start to its head, so what the release before
-- knew carries over: an answer that read the move as a forward merge of the base (forward_merge_only
-- or base_merges_only) is judged forward, any other read answer is judged not forward, and a read
-- still on its way, or one Dispatch could not read, is owed, and the merge-state read judges it.
-- A read that names no start or no head, or the same commit for both, moves nothing and is dropped.
--
-- There is no down file. This directory keeps none, so the way back is the transaction that ends
-- this header, its last paragraph (migrations.WayBack). Run it with every project's daemon on that
-- database stopped and before the earlier image is pinned, in a rollback to a release that does
-- not hold this migration, in its place among the ways back of the rollback ("The ways back a
-- rollback runs" in docs/kubernetes.md), after the way back of 20261219012128_approval_yes_or_no.
-- It adds forward_read back, null on every row, and drops move_reads. The release before then holds
-- no read of any move: an approval at a head a merge of the base moved to reads, by that release's
-- rule, as not standing, so its round asks for an approval of the head again; no work is lost. The
-- deleted outbox rows are not restored. It deletes this migration's schema_version row, so a roll
-- forward adds move_reads again from the null forward_read. Each statement runs again with no error.
--
-- begin;
-- alter table pull_requests add column if not exists forward_read jsonb;
-- alter table pull_requests drop column if exists move_reads;
-- delete from schema_version where version = 20261219012127;
-- commit;
alter table pull_requests add column move_reads jsonb;
update pull_requests
set move_reads = jsonb_build_array(jsonb_strip_nulls(jsonb_build_object(
  'before', forward_read->>'from',
  'sha', forward_read->>'head',
  'forward', case when (forward_read->'answer'->>'read')::boolean then
    to_jsonb(coalesce((forward_read->'answer'->>'forward_merge_only')::boolean, false)
      or coalesce((forward_read->'answer'->>'base_merges_only')::boolean, false)) end)))
where forward_read is not null
  and coalesce(forward_read->>'from', '') <> '' and coalesce(forward_read->>'head', '') <> ''
  and forward_read->>'from' <> forward_read->>'head';
delete from outbox where kind = 'forward_merge_read';
alter table pull_requests drop column forward_read;
