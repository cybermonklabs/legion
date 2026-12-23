-- 20261223090502_merged_into_base_rows_removed.up.sql — the daemon judges no merge by the branch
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
-- A saved wait of an issue already done becomes a production check of its recorded pull request.
-- The saved wait has no role or bound. Use tester and the 336-hour legacy default, and queue the
-- normal two-hour deadline for look 1. The existing boot repair assigns the open look an ID and
-- starts its task. The migration does not close any task's pull request.
-- The old writer copied each wait onto all merged rows of its branch. Treat those copies as one
-- wait. Prefer the pull request the issue's merge record names, then its recorded own merge, then
-- the newest merged row. A current check on any copy covers the wait.
--
-- What stays: pull_requests.merged_into_issue_base, pull_requests.stacked_check_base and
-- pull_requests.stacked_check_after, the check pull_requests_stacked_check_shape and the indexes
-- pull_requests_stacked_on_base and pull_requests_stacked_check_wait. Consume only waits for which
-- this migration opens a check. The old daemon can still read the columns on rollback; the new
-- daemon does not use them.
--
-- There is no down file: migrations here are forward-only. The way back is the one transaction that
-- closes this header (migrations.WayBack). Stop every daemon using the database before the way
-- back. The earlier daemon decodes the production-check deadlines, so the way back removes only
-- this migration's schema_version row. It does not restore a wait that became a check. A roll
-- forward will not open a second check. An invalidated merge answer is read again under whichever
-- release runs next.
-- A deleted row cannot come back: after the rollback no architect is told of a merge into
-- another issue's branch made before it, and no stacked carry read queued before it runs. The
-- release before reads a merge this release recorded into another issue's branch as its issue's
-- merge, since merged_into_issue_base stays false on it. The outbox holds the rows
-- of every project that shares the database, so every daemon of one database moves back, and
-- forward, together. It runs twice with no error.
--
-- begin;
-- delete from schema_version where version = 20261223090502;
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

with copies as (
    select p.issue, i.project, i.tree, i.generation, p.repo, p.number, p.merge_sha,
        p.branch, p.stacked_check_base, p.stacked_check_after, p.merged_as_own, p.merged_at,
        coalesce(i.merge_number = p.number and lower(i.merge_repo) = lower(p.repo), false) as recorded,
        exists (
            select 1 from production_checks c
            where c.issue = p.issue and lower(c.repo) = lower(p.repo) and c.pr_number = p.number
              and coalesce(nullif(c.generation, 0), c.opened_generation, 0) in (0, i.generation)
        ) as already_checked
    from pull_requests p join issues i on i.key = p.issue
    where p.stacked_check_after is not null and i.phase = 'done' and i.status = 'done'
), ranked as (
    select copies.*,
        bool_or(already_checked) over wait as covered,
        row_number() over (wait order by recorded desc, merged_as_own desc, merged_at desc nulls last, number desc) as preference
    from copies
    window wait as (partition by issue, lower(repo), branch, stacked_check_base, stacked_check_after)
), pending as (
    select * from ranked where preference = 1 and not covered
), scheduled as (
    select p.*,
        greatest(now(), (select max(c.opened_at) from production_checks c where c.issue = p.issue))
            + row_number() over (partition by p.issue order by lower(p.repo), p.number) * interval '1 microsecond' as opening,
        coalesce((
            select case when count(*) = 1 then min(t.task) end
            from plan_tasks t
            where t.issue = p.issue and t.generation = p.generation
              and not exists (
                  select 1 from plan_tasks u
                  where u.issue = t.issue and u.generation = t.generation and t.task = any(u.needs)
              )
        ), '') as task
    from pending p
), opened as (
    insert into production_checks (issue, project, tree, repo, pr_number, merge_sha, opened_at, bound_at,
        role, looks, look_open, look_wake_at, last_wake_kind, last_wake_detail, last_wake_at,
        opened_generation, generation, task)
    select issue, project, tree, repo, number, merge_sha, opening, opening + interval '336 hours',
        'tester', 1, true, opening, 'merge', merge_sha, opening, generation, generation, task
    from scheduled
    returning issue, repo, pr_number, opened_at, bound_at
), consumed as (
    update pull_requests p set stacked_check_base = '', stacked_check_after = null
    from opened c join pending w on c.issue = w.issue and lower(c.repo) = lower(w.repo) and c.pr_number = w.number
    where p.issue = w.issue and lower(p.repo) = lower(w.repo) and p.branch = w.branch
      and p.stacked_check_base = w.stacked_check_base and p.stacked_check_after = w.stacked_check_after
)
insert into outbox (kind, issue, payload, attempts, next_at, last_error)
select 'check_bound', issue, jsonb_build_object('openedAt', opened_at), 0, bound_at, '' from opened
union all
select 'check_look', issue, jsonb_build_object('openedAt', opened_at, 'look', 1), 0, opened_at + interval '2 hours', '' from opened;
