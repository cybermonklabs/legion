-- 20261223005434_merged_into_base_rows_removed.up.sql — the daemon judges no merge by the branch
-- it went into: the merge of a task's own pull request is its merge, whatever its base.
--
-- What this takes out: every queued outbox row of kind notice whose payload kind is
-- pr-merged-into-base, which told the architect of a merge into a base that held no merge of the
-- issue, and every queued row of kind stacked_carry_read, which read whether a later merge into the
-- default branch carried a production check's stacked wait. This release writes neither and decodes
-- neither: pr-merged-into-base left record.validNoticeKinds and stacked_carry_read left the
-- outbox's kinds, so such a row would fail at every attempt and hold its lane, as
-- 20261129041016_drop_merge_holds.up.sql says of the rows it deletes. Every other row stays.
--
-- An older merge read saved a merged answer that named another issue and one rejected solely
-- because of its destination in the same form: merged true, names false. Neither can be accepted
-- without another read. Clear only those answers and make their rows runnable again. Keep the
-- candidates, their order, other answers and the total attempts already spent. The ordinary
-- bounded reader checks whether each candidate belongs to the issue.
--
-- What stays: pull_requests.merged_into_issue_base, pull_requests.stacked_check_base and
-- pull_requests.stacked_check_after, with the values each row holds, the check
-- pull_requests_stacked_check_shape and the partial indexes pull_requests_stacked_on_base and
-- pull_requests_stacked_check_wait. This release reads and writes none of them: a row it inserts
-- takes merged_into_issue_base's default, false, and a row it writes again keeps the value and the
-- stacked wait it held. The release before reads and writes all of them, so they stay for its way
-- back.
--
-- There is no down file: migrations here are forward-only. The way back is the one transaction that
-- closes this header, its last paragraph (migrations.WayBack), run with every daemon of the
-- database stopped and before the release before starts. The release before decodes every row
-- this release queues, and this migration changes no schema, so the way back deletes no row and
-- changes no table: it deletes the row schema_version records for this migration, so the roll
-- forward runs this file again, repeating the cleanup and invalidating answers the old release
-- saved. An invalidated answer is read again under whichever release runs next.
-- A deleted row cannot come back: after the rollback no architect is told of a merge into
-- another issue's branch made before it, and no stacked carry read queued before it runs. The
-- release before reads a merge this release recorded into another issue's branch as its issue's
-- merge, since merged_into_issue_base stays false on it. The outbox holds the rows
-- of every project that shares the database, so every daemon of one database moves back, and
-- forward, together. It runs twice with no error.
--
-- begin;
-- delete from schema_version where version = 20261223005434;
-- commit;
delete from outbox where kind = 'notice' and payload->>'kind' = 'pr-merged-into-base';
delete from outbox where kind = 'stacked_carry_read';

update outbox
set payload = jsonb_set(payload, '{progress}',
        ((payload->'progress') - array['state', 'failures', 'cause', 'retryAt']) ||
        jsonb_build_object('candidates', (
            select jsonb_agg(case when (item->'answer') @> '{"merged":true,"names":false}'::jsonb
                then item - 'answer' else item end order by ord)
            from jsonb_array_elements(payload #> '{progress,candidates}') with ordinality as candidate(item, ord)
        )), false),
    next_at = least(next_at, now())
where kind = 'merge_read'
    and jsonb_path_exists(payload, '$.progress.candidates[*].answer ? (@.merged == true && @.names == false)');
