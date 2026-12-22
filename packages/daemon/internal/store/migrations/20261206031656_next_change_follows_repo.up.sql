-- 20261206031656_next_change_follows_repo.up.sql — the repository of the merge an issue's newest
-- next change follows, and the merge of the issue's own repository its branch starts from
-- (dispatch://INFRA-5910).
--
-- issues.next_change_follows_repo is the repository of the merge the issue's newest next change
-- follows, beside its number (next_change_follows, 20261201223437), null where none started: a pull
-- request is named by its repository and its number, and the merge a change follows can be one of
-- a linked pull request in another repository whose number the change's own pull request carries
-- too (record.Issue.NextChangeFollowsRepo, workflow's changeOpenedNoPullRequest). Before this
-- release the merge a change followed was always the issue's own pull request, so each row that
-- holds a number takes the issue's own repository, GitHub's spelling of it where the record holds
-- one (issues.github_repo, else issues.repo, as record's inIssueRepository reads it), and no reader
-- needs a rule for a number with no repository. The rename pass writes a configured rename's new
-- name over it as over merge_repo (record's RenameIssueRepository).
--
-- issues.next_change_start_number, next_change_start_base and next_change_start_head are the
-- number, the base and the final head of the merge the issue's newest next change starts its
-- branch from: the newest merge of the run it leaves in the issue's own repository, which the start
-- reads before its clear deletes that run's rows (record.Issue.NextChangeStart, workflow's
-- StartNextChange), null where that run merged nothing there. The merge snapshot can be a linked
-- merge of another repository, whose base and head name another repository's branch and commit, so
-- the branch start no longer reads it (record.IssueBranchOf, workflow's nextChangeStartAt). Before
-- this release the branch started from the snapshot, so each issue on an open next change whose
-- snapshot is of its own repository (merge_repo null, or issues.repo or issues.github_repo without
-- case) takes the snapshot's number, base and head, and an issue whose snapshot names another
-- repository takes none: its change's roles start with no start at the branch.
--
-- It ships in the release of 20261204192929_pull_requests_by_repository_and_number, in a migration
-- of its own: it adds columns record's PutIssue writes, so a store at the schema of an older
-- release can take it alone, before a write of an issue through this release's record, while
-- 20261204192929 rekeys pull_requests over tables that later migrations made. It changes no outbox
-- kind.
--
-- There is no down file. This directory keeps none, so the way back is the transaction that ends
-- this header, its last paragraph (migrations.WayBack), run with every daemon of the database
-- stopped, before the earlier image is pinned, through
-- PGPASSFILE=<pgpass file> psql '<postgres_url>' -X -v ON_ERROR_STOP=1, in its place among the
-- ways back of the rollback ("The ways back a rollback runs" in
-- docs/kubernetes/the-ways-back-a-rollback-runs.md). The release before names each column of issues in every statement it runs and
-- names none of this one, so it boots with the columns in place, but it never writes them: a
-- repository left in place would stand beside the number of a later change that release starts,
-- and this release would read the two as one merge after the roll-forward, and a start merge left in
-- place would start the branch of a later change of that release from an earlier change's merge. So
-- the block drops the columns and deletes this migration's version row, and the roll-forward adds
-- the columns again and fills them as above. Each statement runs again with no error, so it runs in
-- each project's session of a rollback. What the way back costs is the repository of each merge a
-- next change follows and the merge each open next change starts its branch from: the earlier
-- release tells the merge a change follows by its number alone, and starts the branch from the
-- snapshot.
--
-- begin;
-- alter table issues drop column if exists next_change_follows_repo, drop column if exists next_change_start_number, drop column if exists next_change_start_base, drop column if exists next_change_start_head;
-- delete from schema_version where version = 20261206031656;
-- commit;
alter table issues add column next_change_follows_repo text;
update issues set next_change_follows_repo = coalesce(nullif(github_repo, ''), nullif(repo, '')) where next_change_follows is not null;
alter table issues add column next_change_start_number integer, add column next_change_start_base text, add column next_change_start_head text;
update issues set next_change_start_number = merge_number, next_change_start_base = merge_base, next_change_start_head = merge_head
	where next_change is not null and merge_number is not null
	and (coalesce(merge_repo, '') = '' or lower(merge_repo) = lower(repo) or lower(merge_repo) = lower(github_repo));
