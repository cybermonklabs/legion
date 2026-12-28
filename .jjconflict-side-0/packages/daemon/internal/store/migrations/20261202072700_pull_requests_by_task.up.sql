-- 20261202072700_pull_requests_by_task.up.sql — the pull request of each task of an issue:
-- pull_requests keyed by the issue and the branch, and what each pull request remembers of its
-- settled heads keyed by them too.
--
-- The table held one row for each issue, keyed by issue (0004); each task of an issue now keeps
-- its own pull request on its own branch, so the key is (issue, branch), and 0004's unique
-- pull_requests_repo_branch stays. The table stores no task: a pull request's task is the task of
-- its issue's plan at the issue's generation whose branch the pull request is on, which the record
-- reads from plan_tasks at each read (record.PullRequest.Task), so no row can hold a task that a
-- branch given to a task after the row was written contradicts. Each row the upgrade finds keeps
-- its issue and its branch, which is legion/<KEY>, so it is the pull request of the task that holds
-- that branch: the one task of a plan of one, which the release before ran (plan.Supported refused
-- more), and the row of the issue's merge (record.Store.MergePullRequest).
--
-- pull_request_settled_heads (20261120144241) keeps what a pull request remembers of its settled
-- heads by the issue alone, with a foreign key on pull_requests (issue), which the key of one row
-- for each issue served. That key goes here, and the table refers to it, so the foreign key goes
-- first: a change of the key of pull_requests while it stands fails with SQLSTATE 2BP01. The table
-- takes the branch of its pull request, filled from the issue's one row, which every row of it has
-- (the foreign key held it so), and is keyed by (issue, branch, kind, head) with its foreign key
-- on pull_requests (issue, branch), so each task's pull request keeps its own memory and a row
-- deleted takes its memory with it (on delete cascade), as before. The record reads and writes the
-- memory by the issue and the branch (record's loadSettledHeads, putSettledHeads). The migration
-- adds no outbox kind, so it writes no kind list: 20261202072600_task_copies, below it, still
-- writes outbox_kind_check last.
--
-- There is no down file. This directory keeps none, so the way back is the transaction that ends
-- this header, its last paragraph (migrations.WayBack), run with every daemon of the database
-- stopped, before the earlier image is pinned, through PGPASSFILE=<pgpass file> psql
-- '<postgres_url>' -X -v ON_ERROR_STOP=1; a rollback past 20261202072600_task_copies too runs this
-- block before that migration's own: this version stands above it, the ways back of a rollback run
-- newest first, and this block reads plan_tasks.branch, which that one drops. The release before
-- writes each row with `on conflict (issue)`, which needs the key of one row for each issue, and
-- its record reads and writes the settled heads by the issue alone. So the block keeps, of each
-- issue, the row on the branch of the task that merges (the one task of its plan at its generation
-- that no task needs, on the branch its row holds or on legion/<KEY> where it holds none) or on
-- legion/<KEY> where the issue has no plan rows there, and deletes the others, which takes the
-- settled heads of each with it; keys pull_requests by the issue again, and
-- pull_request_settled_heads by (issue, kind, head) without its branch, with the foreign key
-- 20261120144241 wrote; and deletes its version row, which is owed to the roll-forward, so that it
-- runs this file again. What the way back costs is the row of each task's pull request but the one
-- that merges, and what it remembered of its settled heads: the record holds it no longer, so a
-- later event of that pull request names no row. While every plan holds one task, each issue holds
-- one row, on legion/<KEY>, so the way back costs nothing then.
--
-- begin;
-- delete from pull_requests pr where pr.branch <> coalesce((select coalesce(nullif(t.branch, ''), 'legion/' || t.issue) from plan_tasks t join issues i on i.key = t.issue and i.generation = t.generation where t.issue = pr.issue and not exists (select 1 from plan_tasks u where u.issue = t.issue and u.generation = t.generation and t.task = any(u.needs)) order by t.task limit 1), 'legion/' || pr.issue);
-- alter table pull_request_settled_heads drop constraint pull_request_settled_heads_issue_fkey,
--   drop constraint pull_request_settled_heads_pkey;
-- alter table pull_request_settled_heads drop column branch,
--   add constraint pull_request_settled_heads_pkey primary key (issue, kind, head);
-- alter table pull_requests drop constraint pull_requests_pkey, add constraint pull_requests_pkey primary key (issue);
-- alter table pull_request_settled_heads add constraint pull_request_settled_heads_issue_fkey
--   foreign key (issue) references pull_requests (issue) on delete cascade;
-- delete from schema_version where version = 20261202072700;
-- commit;
alter table pull_request_settled_heads drop constraint pull_request_settled_heads_issue_fkey;
alter table pull_request_settled_heads add column branch text;
update pull_request_settled_heads heads set branch = pr.branch from pull_requests pr where pr.issue = heads.issue;
alter table pull_request_settled_heads alter column branch set not null;

alter table pull_requests drop constraint pull_requests_pkey,
  add constraint pull_requests_pkey primary key (issue, branch);

alter table pull_request_settled_heads drop constraint pull_request_settled_heads_pkey,
  add constraint pull_request_settled_heads_pkey primary key (issue, branch, kind, head),
  add constraint pull_request_settled_heads_issue_fkey foreign key (issue, branch)
    references pull_requests (issue, branch) on delete cascade;
