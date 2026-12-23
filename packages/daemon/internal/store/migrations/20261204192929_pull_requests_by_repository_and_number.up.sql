-- 20261204192929_pull_requests_by_repository_and_number.up.sql — each pull request of an issue
-- keyed by its repository and its number (dispatch://INFRA-5910): pull_requests and what each pull
-- request remembers of its settled heads keyed by (repo, number), the review decision of each pull
-- request, whether each merge was its task's own, the issue's links to pull requests
-- (pull_request_links), and the two outbox kinds that read GitHub for an issue's set: the read of a
-- linked pull request (pull_request_link_read), and the read of the branches of the issue's tasks
-- that comes before the close of its last open pull request that holds its close is told
-- (pull_request_branch_read). The repository of the merge an issue's newest next change follows
-- (issues.next_change_follows_repo), of the same release, is
-- 20261206031656_next_change_follows_repo's.
--
-- 20261202072700 keyed pull_requests by the issue and the branch, so two pull requests on one
-- branch of an issue shared one row, and the second replaced the first: the deployment
-- repository's #3654 onto main and the draft #3955 onto legion/INFRA-1276-ci-base stand on one
-- branch, and the draft took #3654's row. GitHub names a pull request by its repository and its
-- number, so that is the key here, and the issue is a column of the row: a pull request belongs to
-- one issue. Every read of a repository name in the record compares it without case (record's
-- PullRequestByNumber), so a unique index on (lower(repo), number) stands beside the key, in place
-- of the index of that name that 20261102095707 made, and two spellings of one repository cannot
-- make two rows. The rows that collide without case are merged first: of each set the row in the
-- spelling of its issue's github_repo stays, then the newest (head_updated_at), then the first by
-- issue and branch, and the others go, each with what it remembers of its settled heads (the
-- foreign key 20261202072700 wrote cascades the delete). Two rows under the two names of a
-- configured rename are not this migration's to find, since the renames are the daemon's
-- configuration and no table: the rename pass merges them by (lower(repo), number) (record's
-- RenameIssueRepository). 0004's unique pull_requests_repo_branch goes, since one branch of a
-- repository can hold several pull requests; 20261102095707's pull_requests_lower_repo_branch,
-- which is not unique, stays for the reads that have only a branch (record's
-- OpenPullRequestsOnBranch). The partial index of the open rows by repository and base
-- (pull_requests_open_on_base, 20261029120300) is made again on lower(repo), the expression
-- record's OpenPullRequestsOnBase compares. The key (issue, branch) served every read of an
-- issue's pull requests (record's issueRows, OpenPullRequests, clearGeneration) and the cascade
-- from issues, and no index of the new shape begins with the issue, so pull_requests_issue indexes
-- it. 20261130100000's pull_requests_stacked_check_wait and pull_requests_stacked_check_shape stay
-- as they stand.
--
-- pull_request_settled_heads keeps what a pull request remembers of its settled heads with a
-- foreign key on pull_requests (issue, branch), which the key (issue, branch) serves, so the
-- foreign key goes first: PostgreSQL refuses to drop a key another table's foreign key depends on
-- (SQLSTATE 2BP01). The table takes the repository and the number of its pull request, filled from
-- pull_requests by the issue and the branch, which every row of it has (the foreign key held it
-- so), drops the issue and the branch, and is keyed by (repo, number, kind, head) with its foreign
-- key on pull_requests (repo, number), on delete cascade as before, and on update cascade, since
-- the rename pass writes a new repo on a pull request (record's RenameIssueRepository) and its
-- memory follows it. The record reads and writes the memory by the repository and the number
-- (record's loadSettledHeads, putSettledHeads).
--
-- pull_requests.review_decision is the newest deciding review of the review round for that pull
-- request, at its head, in the shape of the reviewer's decision (record.ReviewDecision), null while
-- none decided: a round with several open pull requests judges each of them. A new generation
-- clears it (record's clearGeneration).
--
-- pull_requests.merged_as_own is whether the merge of a merged pull request was its task's own
-- merge: the pull request was its task's own when its merge was recorded, and did not merge into
-- another issue's branch (record.PullRequest.MergedAsOwn, which workflow's Engine.merged writes).
-- It is decided when the merge is recorded, as merged_into_issue_base is, so such a row stays its
-- task's own pull request whatever base a later pull request of its branch targets (record's
-- pickOwnRow). The release before decided the same of each merge it recorded, and this migration
-- writes that decision down: 20261202072700 keyed pull_requests by the issue and the branch, so
-- the one row of a branch was its task's pull request, recorded only on the issue's own branch or
-- on a branch a task of its plan held (that release's pullRequestOpened), and that release's merge
-- handler recorded a merge into another issue's branch as such (merged_into_issue_base,
-- 20261203030000) and took every other merge as its task's own. So each row this migration finds
-- merged, and not into another issue's branch, takes true. An open row, a row closed without a
-- merge and a merge into another issue's branch take false, and so does each row the daemon
-- writes later until its merge records otherwise.
--
-- pull_request_links is the daemon's copy of the links of each issue that Dispatch holds and that
-- name a pull request (https://github.com/<owner>/<name>/pull/<number>), one row for each link,
-- keyed by the pull request's repository and number, with a unique index on (lower(repo), number)
-- beside the key, since Dispatch lets one URL link one issue alone. refused is why the daemon took
-- the link into no set ('' for a link it took): its head is in a fork ('fork'), the record holds
-- the pull request for another issue ('other-issue'), its repository fails the checks the daemon
-- makes of a recorded repository ('unserved'), or GitHub answered 404 for it ('unreadable').
-- told_at is when a notice to the issue's architect named the link, null while none did.
-- cleared_read is whether a read of the link recorded nothing of its pull request, which GitHub
-- showed merged or closed: the read a new generation's clear queued, which found it as the clear
-- left it, or a read of a pull request GitHub merged or closed before the issue's run began. The
-- link is read, and while the record holds no row of its pull request it holds nothing of the
-- issue's close (record.PullRequestLink.ClearedRead). The rows go with their issue (on delete
-- cascade), and a new generation keeps them and clears told_at and cleared_read: the links are
-- Dispatch's and outlive a run. The record reads whether a pull request is linked at each read and
-- stores it on no pull_requests row (record.PullRequest.Linked).
--
-- 20261203030347 replaced the outbox's check constraint with the table outbox_kinds and a foreign
-- key from outbox.kind to it, so this migration inserts its two new kinds into outbox_kinds and
-- writes no check constraint.
--
-- There is no down file. This directory keeps none, so the way back is the transaction that ends
-- this header, its last paragraph (migrations.WayBack), run with every daemon of the database
-- stopped, before the earlier image is pinned, through
-- PGPASSFILE=<pgpass file> psql '<postgres_url>' -X -v ON_ERROR_STOP=1, in its place among the
-- ways back of the rollback ("The ways back a rollback runs" in
-- docs/kubernetes/the-ways-back-a-rollback-runs.md). The release before decodes an outbox row strictly
-- and knows neither the kinds pull_request_link_read and pull_request_branch_read, nor the notice
-- kinds pr-closed-others-open, pr-holds-close and pr-link-refused, nor the key repo on the
-- payloads that name a pull request by its number; and it writes pull_requests with
-- `on conflict (issue, branch)`, which needs the key (issue, branch). So the block deletes each
-- row of the new kinds and removes them from outbox_kinds, deletes each unsent notice of the three
-- kinds and each row whose payload names a repo; drops pull_request_links; keeps, of each issue,
-- the rows on the branch of a task of its plan at its generation, in the issue's own repository
-- (on legion/<KEY> where the issue has no plan rows there, as 20261202072700's way back reads it),
-- and of two rows on one branch the task's own pull request by the plan's rule: an open row before
-- a merged one, and a merged one before one closed unmerged; then the row on the issue's default
-- branch where the record holds one; then the lowest number, so the record of INFRA-1276 keeps
-- #3654 onto main and not the draft #3955 onto legion/INFRA-1276-ci-base, which GitHub changed
-- later at the same head. It deletes the others, which takes the settled heads of each with them;
-- keys pull_request_settled_heads by (issue, branch, kind, head) again, filled from pull_requests
-- by the repository and the number, with the foreign key 20261202072700 wrote; drops
-- pull_requests_issue and keys pull_requests by (issue, branch) again with 0004's unique
-- pull_requests_repo_branch, 20261102095707's index of the repository and the number and
-- 20261029120300's index of the open rows; drops review_decision and merged_as_own; and deletes
-- its version row, which is owed to the roll-forward, so that it runs this file again.
-- What the way back costs is the row of each pull request that no task's branch holds, each linked
-- one among them, and of each pull request on a task's branch other than the task's own, and what
-- each remembered of its settled heads, each review decision, each record that a merge was its
-- task's own and each link: the earlier release reads none of them,
-- the roll-forward's daemon reads each linked pull request again from the issue's links, and the
-- roll-forward's run of this file marks again, as its task's own, each merged row it finds that
-- did not merge into another issue's branch.
-- The way back is database-wide and drops a table and keys without if exists, so it runs once,
-- in the first project's session. A later project's session finds this migration's version row
-- absent and skips it.
-- A rollback this far also removes the review facts schema, whose foreign key depends on
-- (repo, number). Unlike this database-wide key change, the review facts' own way back clears
-- only one project's facts and keeps its schema. The roll forward applies both migrations again.
--
-- begin;
-- delete from outbox where kind in ('pull_request_link_read', 'pull_request_branch_read');
-- delete from outbox_kinds where kind in ('pull_request_link_read', 'pull_request_branch_read');
-- delete from outbox where kind = 'notice' and payload->>'kind' in ('pr-closed-others-open', 'pr-holds-close', 'pr-link-refused');
-- delete from outbox where kind in ('merge_queue_read', 'merge_queue_removal', 'conflict_confirm', 'merge_forward') and payload ? 'repo';
-- drop table pull_request_links;
-- delete from pull_requests pr where not exists (select 1 from issues i where i.key = pr.issue
--   and lower(pr.repo) in (lower(i.repo), lower(i.github_repo))
--   and pr.branch in (select coalesce(nullif(t.branch, ''), 'legion/' || t.issue) from plan_tasks t
--     where t.issue = i.key and t.generation = i.generation
--     union all select 'legion/' || i.key
--     where not exists (select 1 from plan_tasks t where t.issue = i.key and t.generation = i.generation)));
-- delete from pull_requests pr using (select repo, number, row_number() over (partition by issue, branch
--   order by case state when 'open' then 0 when 'merged' then 1 else 2 end,
--   coalesce(lower(base) = lower(task_base), false) desc, number) as rank
--   from (select p.issue, p.branch, p.repo, p.number, p.state, p.base, nullif(i.default_branch, '') as task_base
--     from pull_requests p join issues i on i.key = p.issue) weighed) ranked
--   where ranked.repo = pr.repo and ranked.number = pr.number and ranked.rank > 1;
-- alter table pull_request_settled_heads drop constraint pull_request_settled_heads_pull_request_fkey;
-- alter table pull_request_settled_heads drop constraint pull_request_settled_heads_pkey;
-- alter table pull_request_settled_heads add column issue text, add column branch text;
-- update pull_request_settled_heads heads set issue = pr.issue, branch = pr.branch from pull_requests pr
--   where pr.repo = heads.repo and pr.number = heads.number;
-- alter table pull_request_settled_heads alter column issue set not null, alter column branch set not null;
-- drop table if exists pull_request_reviews;
-- alter table pull_requests drop column if exists review_facts_adopted;
-- alter table plan_tasks drop column if exists review_round_started_at, drop column if exists review_round_held;
-- delete from schema_version where version = 20261222223202;
-- alter table pull_request_settled_heads drop column repo, drop column number;
-- drop index pull_requests_issue;
-- drop index pull_requests_lower_repo_number;
-- drop index pull_requests_open_on_base;
-- alter table pull_requests drop constraint pull_requests_pkey;
-- alter table pull_requests add constraint pull_requests_pkey primary key (issue, branch);
-- alter table pull_requests drop column review_decision, drop column merged_as_own;
-- create unique index pull_requests_repo_branch on pull_requests (repo, branch);
-- create index pull_requests_lower_repo_number on pull_requests (lower(repo), number);
-- create index pull_requests_open_on_base on pull_requests (repo, base) where state = 'open';
-- alter table pull_request_settled_heads add constraint pull_request_settled_heads_pkey primary key (issue, branch, kind, head),
--   add constraint pull_request_settled_heads_issue_fkey foreign key (issue, branch)
--     references pull_requests (issue, branch) on delete cascade;
-- delete from schema_version where version = 20261204192929;
-- commit;
delete from pull_requests pr using (
  select p.issue, p.branch, row_number() over (partition by lower(p.repo), p.number
    order by coalesce(p.repo = i.github_repo, false) desc, p.head_updated_at desc, p.issue, p.branch) as rank
  from pull_requests p left join issues i on i.key = p.issue) ranked
  where ranked.issue = pr.issue and ranked.branch = pr.branch and ranked.rank > 1;

alter table pull_request_settled_heads drop constraint pull_request_settled_heads_issue_fkey;
alter table pull_request_settled_heads add column repo text, add column number integer;
update pull_request_settled_heads heads set repo = pr.repo, number = pr.number
  from pull_requests pr where pr.issue = heads.issue and pr.branch = heads.branch;
alter table pull_request_settled_heads alter column repo set not null, alter column number set not null;
alter table pull_request_settled_heads drop constraint pull_request_settled_heads_pkey;
alter table pull_request_settled_heads drop column issue, drop column branch;
alter table pull_request_settled_heads add constraint pull_request_settled_heads_pkey primary key (repo, number, kind, head);

alter table pull_requests drop constraint pull_requests_pkey;
alter table pull_requests add constraint pull_requests_pkey primary key (repo, number);
drop index pull_requests_repo_branch;
drop index pull_requests_lower_repo_number;
create unique index pull_requests_lower_repo_number on pull_requests (lower(repo), number);
drop index pull_requests_open_on_base;
create index pull_requests_open_on_base on pull_requests (lower(repo), base) where state = 'open';
create index pull_requests_issue on pull_requests (issue);
alter table pull_requests add column review_decision jsonb;
alter table pull_requests add column merged_as_own boolean not null default false;
update pull_requests set merged_as_own = true where state = 'merged' and not merged_into_issue_base;

alter table pull_request_settled_heads add constraint pull_request_settled_heads_pull_request_fkey
  foreign key (repo, number) references pull_requests (repo, number) on delete cascade on update cascade;

create table pull_request_links (
  issue text not null references issues (key) on delete cascade,
  repo text not null,
  number integer not null check (number > 0),
  refused text not null default '' check (refused in ('', 'fork', 'other-issue', 'unserved', 'unreadable')),
  told_at timestamptz,
  cleared_read boolean not null default false,
  primary key (repo, number)
);
create unique index pull_request_links_lower_repo_number on pull_request_links (lower(repo), number);
create index pull_request_links_issue on pull_request_links (issue);

insert into outbox_kinds (kind) values ('pull_request_link_read'), ('pull_request_branch_read') on conflict do nothing;
