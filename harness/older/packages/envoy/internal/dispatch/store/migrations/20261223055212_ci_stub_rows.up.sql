-- 20261223055212_ci_stub_rows.up.sql
--
-- Stub rows of Dispatch's CI record, and the repair step's view of what the record owes a read.
--
-- A stub row records a repair answer about an object the record does not hold (a 403, 404, 410,
-- 429 or 5xx answer, or a read with no body): stub true, the key, the head, first_stored_at,
-- last_message_at, the stream position and claim of the answer, its read facts (read_at,
-- read_status, read_phase) and gone. Every other column is null, or holds its default where it has
-- one. A reader of the record leaves stub rows out of a head's objects (cievents.Read); the repair
-- reads their read facts, so an object read and still lacking waits before it is read again, and
-- an object GitHub answered 404 or 410 to is not read again (gone). A GitHub delivery of the
-- object, or a 200 answer to a read of it, replaces the stub whole and clears stub.
--
-- So each table drops not null from exactly the columns it held not null with no default other
-- than its key, repo, head_sha, first_stored_at, last_message_at, stream_seq, stream_epoch and
-- delivery, and a check holds those columns not null on every row that is not a stub. The checks
-- are added not valid: every stored row was written under not null, so none can fail them, and a
-- validation would read every row under the table's ACCESS EXCLUSIVE lock. ci_workflow_runs gains
-- gone, which ci_check_runs and ci_check_suites hold already.
--
-- ci_repair_needs is the repair step's view (cievents.RepairStep): one row for each need of an
-- object, worked out at read time from the facts the intake writes. It stores nothing and holds no
-- due time: the step computes each due time from origin and the read facts with its waits. The
-- columns:
--   kind                 the object's kind: check_run, check_suite, workflow_run (an attempt where
--                        attempt is above 0, the run's newest otherwise), suite_runs (the suite's
--                        newest-attempt runs, listed with filter=latest) or status.
--   object_id            GitHub's id of the object (the suite for suite_runs, the run for
--                        workflow_run); 0 for a status.
--   object_name          a status's context; '' for every other object.
--   repo, head_sha       the head, repo as a row of the object spells it.
--   suite_id             the suite the object is of, 0 where none is known.
--   attempt              the attempt read: a workflow run's attempt, a listing's newest attempt.
--   need                 the need (1 to 10) that owes the read.
--   origin               the time a later event proved the object owed (each need says which).
--   head_last_delivery_at
--                        the newest GitHub delivery of any object at the head.
--   read_at, read_status the newest repair answer of the object, null where none was recorded.
--   can_hold             the object is of a suite that can hold the listener's settlement:
--                        GitHub Actions' (App 15368) or one that names no App.
--   gave_up_at           origin plus 24 hours where a read was recorded at or after origin: the
--                        need gives up once that time passes.
--   requests             the GitHub requests the read spends: a listing's pages, 1 otherwise.
-- Needs 1 to 8 are of the heads someone can still ask about: an open pull request's head or former
-- head, or the final head of a pull request merged in the last 30 days. Need 9 is of an open pull
-- request's head, a merged pull request's final head, and the merge-group and default-branch push
-- heads of a workflow run stored in the last 30 days, never a former head of an open pull request.
-- Need 10 is of any head. An object that is gone is no need's.
--
-- Its shared parts are not materialized, each DISTINCT ON key names the head first, and quiet_heads
-- leaves the former heads out with not exists, never EXCEPT, so the head filter of a reader of one
-- head's needs (cievents.Read's gave-up gap) reaches each scan: Postgres moves the filter into a
-- DISTINCT ON subquery only where its keys name every column the filter does, and into no set
-- operation that holds EXCEPT, which it then builds whole for each of need 9's three arms: every
-- open or recently merged head, every merge-group and default-branch push run of 30 days, and every
-- former head. The record's tables, pull_request_heads and pull_request_former_heads are then read
-- through their head indexes (20261221084215_pull_request_former_heads_repo_head builds
-- pull_request_former_heads'), or by the ids of the head's own rows
-- (TestTheReadOfOneHeadsGiveUpsReadsOnlyThatHeadsRows). A suite or a run belongs to one head, so the
-- head in the key changes no row, but for an id stored under two spellings of a repository name,
-- which gives one row a spelling; the step and the reader lower the name and keep one.
--
-- Three functions give the suite facts the needs share, and the record's reader serves the same
-- two (cievents.Suite.Current and Short), so one rule decides both: ci_suite_newest_attempt, the
-- newest workflow-run attempt naming the suite; ci_suite_current, whether the suite's completion is
-- its newest attempt's; and ci_suite_short, whether a completed suite holds fewer check runs of its
-- newest attempt than its latest_check_runs_count.
--
-- Columns dropped to nullable, not valid checks, a column with a constant default, functions and a
-- view: catalog changes alone, reading and rewriting no row. The release before this one writes no
-- stub, so it rolls beside this one, and an image rollback past it leaves the schema: an earlier
-- build writes every column and ignores the new ones. It reads a held row into a whole row,
-- though, and refuses a stub's nulls, which parks each later delivery of that object; so before
-- the image moves back past this release the operator removes the stub rows, as the CI repair
-- guide's rollback says (docs/site/src/content/docs/dispatch/server/ci-repair.md). A stub holds
-- only read facts, so the repair reads those objects again.
alter table ci_check_runs add column stub boolean not null default false;

alter table ci_check_suites add column stub boolean not null default false;

alter table ci_workflow_runs
    add column stub boolean not null default false,
    add column gone boolean not null default false;

-- ok_read_at: the read time of the newest repair answer GitHub answered 200 about the object.
-- read_at and read_status hold the newest read whatever its status, which the repair's waits need;
-- a completion's proof time needs the newest read that held it, which a later failed read must not
-- erase (the need origins below).
alter table ci_check_suites add column ok_read_at timestamptz;

alter table ci_workflow_runs add column ok_read_at timestamptz;

-- A stub holds no state of its object: these columns are null on a stub alone (the checks below).
-- squawk-ignore ban-drop-not-null
alter table ci_check_runs alter column repository_id drop not null;
-- squawk-ignore ban-drop-not-null
alter table ci_check_runs alter column name drop not null;
-- squawk-ignore ban-drop-not-null
alter table ci_check_runs alter column app_id drop not null;
-- squawk-ignore ban-drop-not-null
alter table ci_check_runs alter column app_slug drop not null;
-- squawk-ignore ban-drop-not-null
alter table ci_check_runs alter column check_suite_id drop not null;
-- squawk-ignore ban-drop-not-null
alter table ci_check_runs alter column status drop not null;
-- squawk-ignore ban-drop-not-null
alter table ci_check_runs alter column html_url drop not null;

alter table ci_check_runs add constraint ci_check_runs_whole check (stub or (
    repository_id is not null and name is not null and app_id is not null and app_slug is not null
    and check_suite_id is not null and status is not null and html_url is not null)) not valid;

-- A stub holds no state of its object: these columns are null on a stub alone (the checks below).
-- squawk-ignore ban-drop-not-null
alter table ci_check_suites alter column repository_id drop not null;
-- squawk-ignore ban-drop-not-null
alter table ci_check_suites alter column app_id drop not null;
-- squawk-ignore ban-drop-not-null
alter table ci_check_suites alter column app_slug drop not null;
-- squawk-ignore ban-drop-not-null
alter table ci_check_suites alter column status drop not null;
-- squawk-ignore ban-drop-not-null
alter table ci_check_suites alter column lists_pull_request drop not null;
-- squawk-ignore ban-drop-not-null
alter table ci_check_suites alter column updated_at drop not null;

alter table ci_check_suites add constraint ci_check_suites_whole check (stub or (
    repository_id is not null and app_id is not null and app_slug is not null and status is not null
    and lists_pull_request is not null and updated_at is not null)) not valid;

-- A stub holds no state of its object: these columns are null on a stub alone (the checks below).
-- squawk-ignore ban-drop-not-null
alter table ci_workflow_runs alter column check_suite_id drop not null;
-- squawk-ignore ban-drop-not-null
alter table ci_workflow_runs alter column path drop not null;
-- squawk-ignore ban-drop-not-null
alter table ci_workflow_runs alter column event drop not null;
-- squawk-ignore ban-drop-not-null
alter table ci_workflow_runs alter column status drop not null;
-- squawk-ignore ban-drop-not-null
alter table ci_workflow_runs alter column updated_at drop not null;

alter table ci_workflow_runs add constraint ci_workflow_runs_whole check (stub or (
    check_suite_id is not null and path is not null and event is not null and status is not null
    and updated_at is not null)) not valid;

-- The newest attempt of the workflow runs whose own check suite is suite, 0 where none names it.
create function ci_suite_newest_attempt(suite bigint) returns integer language sql stable as $$
    select coalesce(max(run_attempt), 0) from ci_workflow_runs where check_suite_id = suite and not stub
$$;

-- Whether a completion of suite stored with updated and completed_attempt is its newest attempt's
-- (plan D5): it is where the suite has no attempt above 1; where its newest attempt n started
-- before updated; and, where n started in the same instant or names no start, where the
-- completion was stored after attempt n's first fact (completed_attempt >= n) and no run placed in
-- attempt n started or completed after updated. A completion before attempt n started is not.
create function ci_suite_current(suite bigint, updated timestamptz, completed_attempt smallint)
returns boolean language sql stable as $$
    select case
        when n.attempt is null or n.attempt <= 1 then true
        when n.started is not null and updated > n.started then true
        when n.started is not null and updated < n.started then false
        else coalesce(completed_attempt, 0) >= n.attempt and not exists (
            select 1 from ci_check_runs r
            left join ci_workflow_jobs j on j.job_id = r.check_run_id
            where r.check_suite_id = suite and not r.stub
                and coalesce(j.run_attempt, r.listed_attempt) = n.attempt
                and (r.started_at > updated or r.completed_at > updated))
    end
    from (
        select max(run_attempt) as attempt, (array_agg(run_started_at order by run_attempt desc))[1] as started
        from ci_workflow_runs where check_suite_id = suite and not stub
    ) n
$$;

-- Whether suite, completed with latest check runs, holds fewer check runs of its newest attempt
-- (plan D5): every run the record holds where the newest attempt is 1 or none, else the runs placed
-- in the newest attempt: by its workflow_job row's attempt, else by a listing's answer
-- (listed_attempt), as cievents.Head.Placed places them for the record's reader.
create function ci_suite_short(suite bigint, latest integer) returns boolean language sql stable as $$
    select latest > count(*)
    from ci_check_runs r
    cross join (select ci_suite_newest_attempt(suite) as attempt) n
    left join ci_workflow_jobs j on j.job_id = r.check_run_id
    where r.check_suite_id = suite and not r.stub
        and (n.attempt <= 1 or coalesce(j.run_attempt, r.listed_attempt) = n.attempt)
$$;

create view ci_repair_needs as
with askable as not materialized (
    select lower(h.repo) as repo, h.head_sha
    from pull_request_heads h
    where h.state = 'open'
        or (h.state = 'merged' and coalesce(h.merged_at, h.event_at) > now() - interval '30 days')
    union
    select lower(f.repo), f.head_sha
    from pull_request_former_heads f
    join pull_request_heads h on h.repo = f.repo and h.number = f.number and h.state = 'open'
),
quiet_heads as not materialized (
    select q.repo, q.head_sha from (
        select lower(h.repo) as repo, h.head_sha
        from pull_request_heads h
        where h.state = 'open'
            or (h.state = 'merged' and coalesce(h.merged_at, h.event_at) > now() - interval '30 days')
        union
        select lower(w.repo), w.head_sha
        from ci_workflow_runs w
        where (w.event = 'merge_group' or w.on_default_branch)
            and (w.event = 'merge_group' or w.event = 'push')
            and w.first_stored_at > now() - interval '30 days'
            and not w.stub
    ) q
    where not exists (
        select 1 from pull_request_former_heads f
        join pull_request_heads h on h.repo = f.repo and h.number = f.number and h.state = 'open'
        where lower(f.repo) = q.repo and f.head_sha = q.head_sha)
),
held_runs as not materialized (
    select r.*
    from askable a
    join ci_check_runs r on lower(r.repo) = a.repo and r.head_sha = a.head_sha
),
-- A completed object's proof time is the newest delivery or 200 answer that holds it
-- (last_delivery_at, ok_read_at), else the message that stored it first. A failed read moves
-- read_at and read_status alone, so it never moves the proof time.
-- 1: a run not completed while its suite's current completion, or its suite's newest attempt's,
-- was stored by a message published after the run's first time. Origin: the earliest such proof.
need1 as (
    select 'check_run'::text as kind, r.check_run_id as object_id, ''::text as object_name, r.repo,
        r.head_sha, r.check_suite_id as suite_id, 0 as attempt, 1 as need, p.origin, r.read_at,
        r.read_status, r.gone, coalesce(r.app_id, 0) in (0, 15368) as can_hold, 1 as requests
    from held_runs r
    cross join lateral (
        select min(proof.at) as origin from (
            select coalesce(greatest(s.last_delivery_at, s.ok_read_at),
                s.first_stored_at) as at
            from ci_check_suites s
            where s.check_suite_id = r.check_suite_id and not s.stub and s.status = 'completed'
                and ci_suite_current(s.check_suite_id, s.updated_at, s.completed_attempt)
            union all
            select coalesce(greatest(w.last_delivery_at, w.ok_read_at),
                w.first_stored_at)
            from ci_workflow_runs w
            where w.check_suite_id = r.check_suite_id and not w.stub and w.status = 'completed'
                and w.run_attempt = ci_suite_newest_attempt(r.check_suite_id)
        ) proof
        where proof.at > coalesce(r.first_delivery_at, r.first_stored_at)
    ) p
    where not r.stub and r.status <> 'completed' and p.origin is not null
),
-- The GitHub Actions suites a held run names, with the suite's row or stub where the record holds
-- one.
named_suites as not materialized (
    select distinct on (r.repo, r.head_sha, r.check_suite_id) r.check_suite_id as suite_id, r.repo, r.head_sha,
        coalesce(r.first_delivery_at, r.first_stored_at) as named_at
    from held_runs r
    where not r.stub and r.app_id = 15368 and r.check_suite_id <> 0
    order by r.repo, r.head_sha, r.check_suite_id, coalesce(r.first_delivery_at, r.first_stored_at)
),
-- 2: such a suite the record lacks (no row or a stub), holds not completed, or holds completed by
-- an attempt older than its newest, while its newest attempt's workflow run is stored completed.
-- Origin: that workflow run's proof time.
need2 as (
    select 'check_suite'::text, n.suite_id, ''::text, n.repo, n.head_sha, n.suite_id, 0, 2,
        coalesce(greatest(w.last_delivery_at, w.ok_read_at), w.first_stored_at),
        s.read_at, s.read_status, coalesce(s.gone, false), true, 1
    from named_suites n
    left join ci_check_suites s on s.check_suite_id = n.suite_id
    join ci_workflow_runs w on w.check_suite_id = n.suite_id and not w.stub and w.status = 'completed'
        and w.run_attempt = ci_suite_newest_attempt(n.suite_id)
    where s.check_suite_id is null or s.stub or s.status <> 'completed'
        or not ci_suite_current(s.check_suite_id, s.updated_at, s.completed_attempt)
),
held_suites as not materialized (
    select s.*
    from askable a
    join ci_check_suites s on lower(s.repo) = a.repo and s.head_sha = a.head_sha
    where not s.stub
),
-- 3: a suite whose current completion is short of its runs: its newest attempt's runs, listed.
-- Origin: the completion's proof time. Its reads are the listing's answers (the listed runs' read
-- facts) and a failed page's (the suite's).
need3 as (
    select 'suite_runs'::text, s.check_suite_id, ''::text, s.repo, s.head_sha, s.check_suite_id,
        greatest(ci_suite_newest_attempt(s.check_suite_id), 1), 3,
        coalesce(greatest(s.last_delivery_at, s.ok_read_at), s.first_stored_at),
        listing.read_at, listing.read_status, s.gone, coalesce(s.app_id, 0) in (0, 15368),
        greatest(1, (s.latest_check_runs_count + 99) / 100)
    from held_suites s
    cross join lateral (
        select read.read_at, read.read_status from (
            select s.read_at, s.read_status
            union all
            select r.read_at, r.read_status from ci_check_runs r
            where r.check_suite_id = s.check_suite_id and not r.stub and r.listed_attempt is not null
        ) read
        order by read.read_at desc nulls last
        limit 1
    ) listing
    where s.status = 'completed'
        and ci_suite_current(s.check_suite_id, s.updated_at, s.completed_attempt)
        and ci_suite_short(s.check_suite_id, s.latest_check_runs_count)
),
-- 4: an unresolved run. Origin: the message that unsettled it.
need4 as (
    select 'check_run'::text, r.check_run_id, ''::text, r.repo, r.head_sha, r.check_suite_id, 0, 4,
        r.unresolved_at, r.read_at, r.read_status, r.gone, coalesce(r.app_id, 0) in (0, 15368), 1
    from held_runs r
    where not r.stub and r.unresolved and r.unresolved_at is not null
),
-- 5: a run, suite or status context stored from a marker and not read since. Origin: the object's
-- newest delivery, the marker or a later one.
need5 as (
    select 'check_run'::text, r.check_run_id, ''::text, r.repo, r.head_sha, coalesce(r.check_suite_id, 0), 0, 5,
        coalesce(r.last_delivery_at, r.first_stored_at), r.read_at, r.read_status, r.gone,
        coalesce(r.app_id, 0) in (0, 15368), 1
    from held_runs r
    where not r.stub and r.body_omitted
    union all
    select 'check_suite'::text, s.check_suite_id, ''::text, s.repo, s.head_sha, s.check_suite_id, 0, 5,
        coalesce(s.last_delivery_at, s.first_stored_at), s.read_at, s.read_status, s.gone,
        coalesce(s.app_id, 0) in (0, 15368), 1
    from held_suites s
    where s.body_omitted
    union all
    select 'status'::text, 0::bigint, c.context, c.repo, c.head_sha, 0::bigint, 0, 5,
        coalesce(c.last_delivery_at, c.first_stored_at), c.read_at, c.read_status, false, false, 1
    from askable a
    join ci_commit_statuses c on lower(c.repo) = a.repo and c.head_sha = a.head_sha
    where c.body_omitted
),
-- 6: a completed workflow job whose check run the record lacks, or holds not completed. Origin:
-- the job's newest delivery.
need6 as (
    select 'check_run'::text, j.job_id, ''::text, j.repo, j.head_sha,
        coalesce((select w.check_suite_id from ci_workflow_runs w
            where w.run_id = j.run_id and w.run_attempt = j.run_attempt and not w.stub), 0), 0, 6,
        coalesce(j.last_delivery_at, j.first_stored_at), r.read_at, r.read_status, coalesce(r.gone, false), true, 1
    from askable a
    join ci_workflow_jobs j on lower(j.repo) = a.repo and j.head_sha = a.head_sha
    left join ci_check_runs r on r.check_run_id = j.job_id
    where j.status = 'completed' and (r.check_run_id is null or r.stub or r.status <> 'completed')
),
held_attempts as not materialized (
    select w.*
    from askable a
    join ci_workflow_runs w on lower(w.repo) = a.repo and w.head_sha = a.head_sha
    where not w.stub
),
-- 7: an attempt missing below the newest stored attempt of a workflow run (the newest 100 kept).
-- Origin: the first time of the nearest stored attempt above it.
need7 as (
    select 'workflow_run'::text, newest.run_id, ''::text, newest.repo, newest.head_sha,
        coalesce(above.check_suite_id, 0), k.attempt, 7, above.at, stub.read_at, stub.read_status,
        coalesce(stub.gone, false), true, 1
    from (
        select distinct on (w.repo, w.head_sha, w.run_id) w.run_id, w.repo, w.head_sha, w.run_attempt
        from held_attempts w
        order by w.repo, w.head_sha, w.run_id, w.run_attempt desc
    ) newest
    cross join lateral generate_series(greatest(1, newest.run_attempt - 99), newest.run_attempt - 1) as k (attempt)
    cross join lateral (
        select w.check_suite_id, coalesce(w.first_delivery_at, w.first_stored_at) as at
        from ci_workflow_runs w
        where w.run_id = newest.run_id and w.run_attempt > k.attempt and not w.stub
        order by w.run_attempt
        limit 1
    ) above
    left join ci_workflow_runs stub on stub.run_id = newest.run_id and stub.run_attempt = k.attempt
    where stub.run_id is null or stub.stub
),
-- 8: a completed GitHub Actions suite with no workflow run: the run its held runs' html_url names.
-- Origin: the completion's proof time. Its reads are the attempt-0 stub's.
need8 as (
    select 'workflow_run'::text, n.run_id, ''::text, s.repo, s.head_sha, s.check_suite_id, 0, 8,
        coalesce(greatest(s.last_delivery_at, s.ok_read_at), s.first_stored_at),
        stub.read_at, stub.read_status, coalesce(stub.gone, false), true, 1
    from held_suites s
    cross join lateral (
        select substring(r.html_url from '/actions/runs/([0-9]+)')::bigint as run_id
        from ci_check_runs r
        where r.check_suite_id = s.check_suite_id and not r.stub and r.html_url ~ '/actions/runs/[0-9]+'
        order by r.check_run_id
        limit 1
    ) n
    left join ci_workflow_runs stub on stub.run_id = n.run_id and stub.run_attempt = 0 and stub.stub
    where s.app_id = 15368 and s.status = 'completed'
        and not exists (select 1 from ci_workflow_runs w where w.check_suite_id = s.check_suite_id and not w.stub)
),
-- 9: the quiet-head fallback, with no later proof, at its four kinds of head: a run not
-- completed (leaving out a GitHub Actions run whose workflow run or job is held not completed), a
-- workflow-run attempt not completed, and a GitHub Actions suite the record lacks that a held run
-- names. Origin: the object's own newest delivery, else its first time.
need9 as (
    select 'check_run'::text, r.check_run_id, ''::text, r.repo, r.head_sha, r.check_suite_id, 0, 9,
        coalesce(r.last_delivery_at, r.first_delivery_at, r.first_stored_at), r.read_at, r.read_status, r.gone,
        coalesce(r.app_id, 0) in (0, 15368), 1
    from quiet_heads q
    join ci_check_runs r on lower(r.repo) = q.repo and r.head_sha = q.head_sha
    where not r.stub and r.status <> 'completed'
        and not (r.app_id = 15368 and (
            exists (select 1 from ci_workflow_runs w
                where w.check_suite_id = r.check_suite_id and not w.stub and w.status <> 'completed')
            or exists (select 1 from ci_workflow_jobs j where j.job_id = r.check_run_id and j.status <> 'completed')))
    union all
    select 'workflow_run'::text, w.run_id, ''::text, w.repo, w.head_sha, w.check_suite_id, w.run_attempt, 9,
        coalesce(w.last_delivery_at, w.first_delivery_at, w.first_stored_at), w.read_at, w.read_status, w.gone, true, 1
    from quiet_heads q
    join ci_workflow_runs w on lower(w.repo) = q.repo and w.head_sha = q.head_sha
    where not w.stub and w.status <> 'completed'
    union all
    select 'check_suite'::text, n.suite_id, ''::text, n.repo, n.head_sha, n.suite_id, 0, 9,
        coalesce(s.last_delivery_at, n.named_at), s.read_at, s.read_status,
        coalesce(s.gone, false), true, 1
    from (
        select distinct on (r.repo, r.head_sha, r.check_suite_id) r.check_suite_id as suite_id, r.repo, r.head_sha,
            coalesce(r.first_delivery_at, r.first_stored_at) as named_at
        from quiet_heads q
        join ci_check_runs r on lower(r.repo) = q.repo and r.head_sha = q.head_sha
        where not r.stub and r.app_id = 15368 and r.check_suite_id <> 0
        order by r.repo, r.head_sha, r.check_suite_id, coalesce(r.first_delivery_at, r.first_stored_at)
    ) n
    left join ci_check_suites s on s.check_suite_id = n.suite_id
    where s.check_suite_id is null or s.stub
),
-- 10: a suite's newest attempt held not completed while the suite's current completion is that
-- attempt's, at any head. Origin: the completion's proof time.
need10 as (
    select 'workflow_run'::text, w.run_id, ''::text, w.repo, w.head_sha, s.check_suite_id, w.run_attempt, 10,
        coalesce(greatest(s.last_delivery_at, s.ok_read_at), s.first_stored_at),
        w.read_at, w.read_status, w.gone, coalesce(s.app_id, 0) in (0, 15368), 1
    from ci_workflow_runs w
    join ci_check_suites s on s.check_suite_id = w.check_suite_id and not s.stub
    where not w.stub and w.status <> 'completed' and s.status = 'completed'
        and s.completed_attempt = w.run_attempt
        and w.run_attempt = ci_suite_newest_attempt(s.check_suite_id)
        and ci_suite_current(s.check_suite_id, s.updated_at, s.completed_attempt)
),
needs (kind, object_id, object_name, repo, head_sha, suite_id, attempt, need, origin, read_at, read_status,
    gone, can_hold, requests) as (
    select * from need1
    union all select * from need2
    union all select * from need3
    union all select * from need4
    union all select * from need5
    union all select * from need6
    union all select * from need7
    union all select * from need8
    union all select * from need9
    union all select * from need10
)
select n.kind, n.object_id, n.object_name, n.repo, n.head_sha, n.suite_id, n.attempt, n.need, n.origin,
    head.last_delivery_at as head_last_delivery_at, n.read_at, n.read_status, n.can_hold,
    case when n.read_at >= n.origin then n.origin + interval '24 hours' end as gave_up_at, n.requests
from needs n
cross join lateral (
    select greatest(
        (select max(x.last_delivery_at) from ci_check_runs x where lower(x.repo) = lower(n.repo) and x.head_sha = n.head_sha),
        (select max(x.last_delivery_at) from ci_check_suites x where lower(x.repo) = lower(n.repo) and x.head_sha = n.head_sha),
        (select max(x.last_delivery_at) from ci_workflow_runs x where lower(x.repo) = lower(n.repo) and x.head_sha = n.head_sha),
        (select max(x.last_delivery_at) from ci_workflow_jobs x where lower(x.repo) = lower(n.repo) and x.head_sha = n.head_sha),
        (select max(x.last_delivery_at) from ci_commit_statuses x where lower(x.repo) = lower(n.repo) and x.head_sha = n.head_sha)
    ) as last_delivery_at
) head
where not n.gone and n.origin is not null;
