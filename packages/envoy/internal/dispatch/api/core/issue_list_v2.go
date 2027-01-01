package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func IssueKeyedComponentTerms(chain string) string {
	return refs.IssueComponentChainOn(chain) + `, comp_owner as (
		select distinct on (c.start collate "C") c.start as key, c.key as owner_key, ic.mode, ic.reason
		from comp_chain c
		cross join lateral (
			select ic.mode, ic.reason from issue_components ic where ic.issue_key = c.key limit 1
		) ic
		order by c.start collate "C", c.depth
	), comp as materialized (
		select o.key, o.owner_key, o.mode, o.reason, cm.ids, cm.unknown
		from comp_owner o
		cross join lateral (
			select ` + issueComponentsMemberArrays + `
			from issue_component_members m
			` + IssueComponentsModelJoin + `
			where m.issue_key = o.owner_key
		) cm
	)`
}

func IssueKeyedSummaryTermsReading(chain, live, components string) string {
	return prioritystore.AdvancesChainSeenOf(chain) + `, advances as materialized (
		select c.start as issue_key,
		       coalesce(array_agg(distinct cu.to_id collate "C" order by cu.to_id collate "C")
		                filter (where cu.asserted and live.id is not null and c.depth = 0), '{}') as ids,
		       coalesce(max(cu.seq) filter (where c.depth = 0), 0) as revision,
		       coalesce(array_agg(distinct cu.to_id collate "C" order by cu.to_id collate "C")
		                filter (where cu.asserted and live.id is not null and c.depth > 0), '{}') as inherited
		from advances_chain c
		left join lateral (
			` + prioritystore.AdvancesTupleRead(`, t.seq, t.asserted`, `and t.from_id = c.issue_key`) + `
		) cu on true
		left join ` + live + `
		group by c.start
	), ` + components + `, ` + refs.IssueRepoTermsOn(chain) + `, ` + refs.IssuePriorityTermsOn(chain) + `, parent_seen as (
		select c.start as key, c.key as parent_key
		from ` + chain + ` c
		where c.depth = 1 and c.seen_open
	)`
}
