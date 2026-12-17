package storetext

// ShownRoots selects the current Dispatch roots and open operator lifecycles. A root that left the
// workflow (record.Issue.Left), closed or parked, is not current unless a todo waits to re-admit it
// or it holds a slot. Its parameters are the claim project token ($1) and the Dispatch project ($2).
const ShownRoots = `select i.key from issues i
	where i.project = $2 and i.key = i.tree and (i.phase <> 'done' or i.status = 'todo')
	union all
	select i.key from slots s cross join lateral (
		select key, tree, project from issues where key = s.issue offset 0
	) i where i.project = $2 and i.key = i.tree
	union all
	select l.tree as key from tree_lifecycles l
	where l.project = $1 and l.authority = 'operator' and l.cleanup_confirmed_at is null`

// ShownRetiredTokens selects retired claims of current issue trees and open operator trees.
const ShownRetiredTokens = `with shown_issues as materialized (
	select distinct i.key from (select distinct key from (` + ShownRoots + `) selected_roots) roots
	cross join lateral (select key from issues where tree = roots.key and project = $2 offset 0) i
)
select c.token from shown_issues i cross join lateral (
	select token from claims where issue collate "C" = i.key collate "C" and strpos(issue, '-') > 0
		and project = $1 and retired offset 0
) c
union
select c.token from shown_issues i cross join lateral (
	select token from claims where issue = i.key and project = $1 and retired offset 0
) c where strpos(i.key, '-') = 0
union
select c.token from tree_lifecycles l cross join lateral (
	select token from claims where tree = l.tree and project = $1 and retired offset 0
) c where l.project = $1 and l.authority = 'operator' and l.cleanup_confirmed_at is null`
