-- 20261222041131_daemon_closes_no_pull_request.up.sql — the daemon writes no pull request
-- (dispatch://INFRA-3570/spec R12): it tells a task pull request's owner that it is obsolete, and
-- the owner closes it.
--
-- A queued task_pull_requests_close row asked the daemon to close pull requests of tasks of its
-- issue, with a comment. No daemon of this release runs such a row, so each one becomes one
-- pr-obsolete notice to the issue's architect for each pull request it names, and is deleted. A
-- pull request the record holds closed or merged gets no notice. A plan removal deleted its pull
-- request's row when it queued the close, so the notice names the issue's repository and the number,
-- and leaves the check of its state on GitHub to the owner. close_comments, the comments those closes
-- wrote, goes with them: nothing writes or reads it.
--
-- close_default_refs counts, for each default branch an ancestry read of a task head observed, the
-- pushes of it the daemon has processed since (record.ObserveDefaultRef). A proof of a task head read
-- at one count does not count after a push changes it.
--
-- outbox_project_kind_due names its kinds as SQL literals (20261217084910); task_pull_requests_close
-- leaves it.
--
-- There is no down file. The way back is the transaction that ends this header, its last paragraph
-- (migrations.WayBack). Run it with every daemon sharing the database stopped. It deletes the notices
-- of the two kinds the release before does not know, which it would refuse to deliver: pr-obsolete
-- and close-unmerged-task-head. Read each pr-obsolete notice first: the release before closes an
-- obsolete pull request at its issue's next merge, not the ones this release told about. It restores
-- close_comments empty, so a comment the release before writes again has no row, and the index's
-- predicate with the kind. It cannot restore the rows this release turned into notices.
--
-- begin;
-- delete from outbox where kind = 'notice' and payload->>'kind' in ('pr-obsolete', 'close-unmerged-task-head');
-- drop table if exists close_default_refs;
-- create table if not exists close_comments (
--   key text primary key check (key ~ '^[0-9a-f]{64}$'),
--   issue text not null references issues (key) on delete cascade,
--   repo text not null check (btrim(repo) <> ''),
--   number integer not null check (number > 0),
--   body_digest text not null check (body_digest ~ '^[0-9a-f]{64}$'),
--   marker text not null check (marker ~ '^[0-9a-f]{16}$'),
--   attempted_at timestamptz,
--   posted_at timestamptz,
--   comment_id bigint check (comment_id > 0));
-- create index if not exists close_comments_issue on close_comments (issue);
-- drop index if exists outbox_project_kind_due;
-- create index outbox_project_kind_due on outbox (project, kind, next_at)
--   where kind in (
--     'supervise', 'issue_suspend', 'issue_bundle', 'issue_release',
--     'linger_close', 'workspace_remove', 'gate_seed', 'pending_basis_seed',
--     'reparent_seed', 'issue_branch', 'task_branch', 'task_pull_requests_close',
--     'task_copy_remove', 'check_wake', 'check_look', 'check_bound', 'retro_bound', 'wait_due',
--     'core_point'
--   );
-- delete from schema_version where version = 20261222041131;
-- commit;
insert into outbox (kind, issue, payload, attempts, next_at, last_error)
select 'notice', queued.issue,
       jsonb_build_object('kind', 'pr-obsolete', 'role', 'architect', 'reason',
         format('Pull request %s#%s of a task of %s was queued to be closed with the comment "%s", but Legion closes '
                'no pull request now. Read it on GitHub, and close it with that comment if it is still open and its '
                'work is no longer needed.',
                coalesce(nullif(issue.github_repo, ''), issue.repo), named.number, queued.issue,
                coalesce(queued.payload->>'comment', ''))),
       0, now(), ''
  from outbox queued
  join issues issue on issue.key = queued.issue
 cross join lateral jsonb_array_elements_text(coalesce(queued.payload->'numbers', '[]'::jsonb)) as named(number)
 where queued.kind = 'task_pull_requests_close'
   and not exists (select from pull_requests pr
                    where pr.issue = queued.issue and pr.number = named.number::integer and pr.state <> 'open');
delete from outbox where kind = 'task_pull_requests_close';
drop table close_comments;
create table close_default_refs (
  repo text not null,
  branch text not null,
  revision bigint not null check (revision > 0),
  primary key (repo, branch)
);
drop index outbox_project_kind_due;
create index outbox_project_kind_due on outbox (project, kind, next_at)
  where kind in (
    'supervise', 'issue_suspend', 'issue_bundle', 'issue_release',
    'linger_close', 'workspace_remove', 'gate_seed', 'pending_basis_seed',
    'reparent_seed', 'issue_branch', 'task_branch',
    'task_copy_remove', 'check_wake', 'check_look', 'check_bound', 'retro_bound', 'wait_due',
    'core_point'
  );
