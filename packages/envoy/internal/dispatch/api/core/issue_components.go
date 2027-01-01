package core

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
)

type ComponentsInput struct {
	Mode   string
	IDs    []string
	Reason string
}

var IssueComponentsTerms = refs.IssueComponentOwnerTerms(IssueComponentsWalk) + `, comp as (
		select o.key, o.owner_key, o.mode, o.reason,
		       ` + IssueComponentsMemberArrays + `
		from comp_owner o
		left join issue_component_members m on m.issue_key = o.owner_key
		` + IssueComponentsModelJoin + `
		group by o.key, o.owner_key, o.mode, o.reason
	)`

const IssueComponentsMemberArrays = `coalesce(array_agg(m.component_id order by m.component_id) filter (where x.id is not null), '{}'::text[]) as ids,
		       coalesce(array_agg(m.component_id order by m.component_id) filter (where m.component_id is not null and x.id is null), '{}'::text[]) as unknown`

const IssueComponentsModelJoin = `left join components x on x.project_key = m.project_key and x.id = m.component_id`

var IssueComponentsWalk = `comp_chain as (
		select s.key as start, i.project_key, i.key, i.parent_key, 0 as depth
		from subjects s join issues i on i.key = s.key
		union all
		select c.start, c.project_key, p.key, p.parent_key, c.depth + 1
		from comp_chain c join issues p on p.key = c.parent_key and ` + refs.IssueParentInProject + `
		where c.depth < ` + ParentDepthCapSQL + `
	)`

const IssueComponentsJoin = `left join comp on comp.key = i.key`
