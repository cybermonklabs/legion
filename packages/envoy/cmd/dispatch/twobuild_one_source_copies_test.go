//go:build twobuild

package main

import (
	"testing"
)

func requireCopiesEqualTheGraph(t *testing.T, builds *twoBuilds, filled ...string) {
	t.Helper()
	for _, table := range filled {
		if queryRows(t, builds, "count "+table, `select count(*)::text from `+table)[0] == "0" {
			t.Errorf("%s has no row, so its columns are compared with nothing", table)
		}
	}
	for _, difference := range queryRows(t, builds, "compare the copied columns with the graph", oneSourceCopies) {
		t.Errorf("a copied column differs from the graph: %s", difference)
	}
}

const oneSourceCopies = `
	with document_facts as (
		select distinct on (from_kind, from_id, kind, to_id) from_kind, from_id, kind, to_id, asserted
		from graph_tuples
		where from_kind in ('comment', 'ask') and kind in ('owned_by', 'part_of', 'anchored_to') and to_kind = 'artifact'
		order by from_kind, from_id, kind, to_id, seq desc
	), documents as (
		select f.from_kind, f.from_id, f.kind, string_agg(coalesce(a.id::text, 'no document at ' || f.to_id), ', ' order by f.to_id) as id
		from document_facts f left join artifacts a on a.ref_key = f.to_id
		where f.asserted group by 1, 2, 3
	), states as (
		select distinct on (from_id) from_id, case when asserted then to_id end as state
		from graph_tuples
		where from_kind = 'ask' and kind = 'answer_state' and to_kind = 'value'
		order by from_id, seq desc
	), conversations as (
		select distinct on (from_id) from_id, case when asserted then to_id end as conversation
		from graph_tuples
		where from_kind = 'interaction' and kind = 'conversation' and to_kind = 'value'
		order by from_id, seq desc
	), copies (tbl, id, col, held, stated) as (
		select 'comments', c.id, v.*
		from comments c
		left join graph_nodes n on n.kind = 'comment' and n.id = c.id::text
		left join documents owner on (owner.from_kind, owner.from_id, owner.kind) = ('comment', c.id::text, 'owned_by')
		left join documents quoted on (quoted.from_kind, quoted.from_id, quoted.kind) = ('comment', c.id::text, 'anchored_to')
		cross join lateral (values
			('id', c.id::text, n.id),
			('author', c.author::text, n.made_by::text),
			('created_at', c.created_at::text, n.made_at::text),
			('artifact_id', c.artifact_id::text, owner.id),
			('anchor', c.anchor->>'artifact_id', quoted.id)) v
		union all
		select 'asks', a.id, v.*
		from asks a
		left join graph_nodes n on n.kind = 'ask' and n.id = a.id::text
		left join states s on s.from_id = a.id::text
		left join documents owner on (owner.from_kind, owner.from_id, owner.kind) = ('ask', a.id::text, 'owned_by')
		left join documents block on (block.from_kind, block.from_id, block.kind) = ('ask', a.id::text, 'part_of')
		left join documents quoted on (quoted.from_kind, quoted.from_id, quoted.kind) = ('ask', a.id::text, 'anchored_to')
		cross join lateral (values
			('id', a.id::text, n.id),
			('author', a.author::text, n.made_by::text),
			('created_at', a.created_at::text, n.made_at::text),
			('state', a.state, coalesce(s.state, 'open')),
			('artifact_id', a.artifact_id::text, owner.id),
			('block_artifact_id', a.block_artifact_id::text, block.id),
			('anchor', a.anchor->>'artifact_id', case when a.block_artifact_id is null then quoted.id end)) v
		union all
		select 'going_requests', r.id, v.*
		from going_requests r
		left join graph_nodes n on n.kind = 'interaction' and n.id = r.id::text
		cross join lateral (values
			('id', r.id::text, n.id),
			('author', r.author::text, n.made_by::text),
			('project', coalesce(r.project, ''), coalesce(n.project_key, ''))) v
		union all
		select 'going_runs', r.id, v.*
		from going_runs r
		left join graph_nodes n on n.kind = 'interaction' and n.id = r.id::text
		left join conversations c on c.from_id = r.id::text
		cross join lateral (values
			('id', r.id::text, n.id),
			('author_login', r.author_login, n.made_by->>'id'),
			('created_at', r.created_at::text, n.made_at::text),
			('conversation_id', coalesce(r.conversation_id, r.id)::text, n.attributes->>'conversation'),
			('conversation_id', coalesce(r.conversation_id, r.id)::text, c.conversation)) v
	)
	select format('%s.%s of %s is %s, and the graph has %s', tbl, col, id, coalesce(held, 'null'), coalesce(stated, 'null'))
	from copies where held is distinct from stated
	order by tbl, id, col`
