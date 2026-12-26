package storetext

// OperatorTrees selects, as key, each tree of project $1 an operator lifecycle holds whose cleanup
// is not confirmed.
const OperatorTrees = `select l.tree as key from tree_lifecycles l
	where l.project = $1 and l.authority = 'operator' and l.cleanup_confirmed_at is null`

const ShownRoots = `select i.key from issues i
	where i.project = $2 and i.key = i.tree and (i.phase <> 'done' or i.status = 'todo')
	union all
	select i.key from slots s cross join lateral (
		select key, tree, project from issues where key = s.issue offset 0
	) i where i.project = $2 and i.key = i.tree
	union all
	select i.key from issues i where i.project = $2 and i.key = i.tree and i.linger_until > $3
	union all
	` + OperatorTrees

// ShownIssues selects the key of each issue of the Dispatch project $2 in a tree shown at $3 for
// project $1.
const ShownIssues = `select distinct i.key from (select distinct key from (` + ShownRoots + `) selected_roots) roots
	cross join lateral (select key from issues where tree = roots.key and project = $2 offset 0) i`

const ShownOverTokens = `with shown_issues as materialized (` + ShownIssues + `)
select c.token from shown_issues i cross join lateral (
	select token from claims where issue collate "C" = i.key collate "C" and strpos(issue, '-') > 0
		and project = $1 and over offset 0
) c
union
select c.token from shown_issues i cross join lateral (
	select token from claims where issue = i.key and project = $1 and over offset 0
) c where strpos(i.key, '-') = 0
union
select c.token from tree_lifecycles l cross join lateral (
	select token from claims where tree = l.tree and project = $1 and over offset 0
) c where l.project = $1 and l.authority = 'operator' and l.cleanup_confirmed_at is null`
