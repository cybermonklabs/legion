package daemon

func windowSeed(insert string) string {
	return `with seeded as (` + insert + ` returning repo, followed_branch, followed_commit, read_at), named as (
		insert into repository_default_branches (repo, default_branch, read_at)
		select repo, followed_branch, read_at from seeded
		on conflict (repo) do update set default_branch = excluded.default_branch, read_at = excluded.read_at
	)
	insert into workflow_task_readiness_base_tips (repo, base_ref, sha, observed_at)
	select repo, followed_branch, followed_commit, read_at from seeded where followed_commit <> ''
	on conflict (repo, base_ref) do update set sha = excluded.sha, observed_at = excluded.observed_at`
}
