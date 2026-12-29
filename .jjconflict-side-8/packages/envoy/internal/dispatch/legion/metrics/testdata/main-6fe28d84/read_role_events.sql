
	with scoped as materialized (
		select issue_key, actor, created_at from events where issue_key = any($1))
	select issue_key, actor->>'id', min(created_at) from scoped
	where actor->>'kind' = 'session' and actor->>'id' is not null
	group by issue_key, actor->>'id'