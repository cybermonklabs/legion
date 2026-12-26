-- Carry existing merge dependency markers through the project's confirmed repository renames.
-- Later confirmed renames copy only the name being retired at that time. A new marker on a
-- reused repository name must not travel through an earlier rename.
--
-- It carries no way back: the copied rows preserve the same prerequisite when the repository
-- changes name, and a rollback still needs both names while a workspace holds the old name.
with recursive markers(issue, project, repo, number) as (
    select d.issue, i.project, d.repo, d.number
    from pull_request_merge_dependencies d join issues i on i.key = d.issue
    union
    select m.issue, m.project, lower(r.current_repo), m.number
    from markers m join flow_repo_renames r on r.project = m.project and r.old_repo = m.repo
)
insert into pull_request_merge_dependencies (issue, repo, number)
select issue, repo, number from markers
on conflict (issue, repo, number) do nothing;
