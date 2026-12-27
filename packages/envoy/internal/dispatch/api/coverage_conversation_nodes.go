package api

import (
	"context"
	"fmt"
	"slices"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func (s *server) appendConversationCoverage(ctx context.Context, q queryer, who model.Actor, coverage *displaymodel.IssueCoverage, trees *displayTreeReader, requirements []refs.ConversationProjectionNode, issues []string) error {
	ids := make([]string, len(requirements))
	for index, requirement := range requirements {
		ids[index] = requirement.ID
	}
	counts, orphans, err := s.servingCounts(ctx, q, who, ids, issues, coverage.HasPlan)
	if err != nil {
		return err
	}
	if len(requirements) != 0 {
		coverage.Gaps = slices.DeleteFunc(coverage.Gaps, func(gap string) bool { return gap == noRequirementsGap })
	}
	start := len(coverage.Requirements)
	for _, node := range requirements {
		count := counts[node.ID]
		requirement := displaymodel.RequirementCoverage{
			BlockID: node.ID, Ref: node.Ref, Text: node.Text, State: node.State, Parent: node.Parent,
			Checks: count.checks, PlanTasks: count.planTasks, Gaps: []string{},
		}
		if node.State == graphstore.StateSettled {
			if requirement.Checks == 0 {
				requirement.Gaps = append(requirement.Gaps, noCheckReason)
			}
			if coverage.HasPlan && requirement.PlanTasks == 0 {
				requirement.Gaps = append(requirement.Gaps, noPlanTaskReason)
			}
		}
		for _, gap := range requirement.Gaps {
			coverage.Gaps = append(coverage.Gaps, requirement.Ref+" "+gap)
		}
		coverage.Requirements = append(coverage.Requirements, requirement)
	}
	for index := start; index < len(coverage.Requirements); index++ {
		requirement := &coverage.Requirements[index]
		trees.text(&requirement.TextTree, requirement.Text)
	}
	for _, task := range orphans {
		coverage.Gaps = append(coverage.Gaps, task+" serves no requirement")
	}
	return nil
}

type coverageCountsReader struct {
	mu   sync.Mutex
	last *coverageCounts
}

type coverageCounts struct {
	snapshot, viewer, credential string
	targets, issues              []string
	hasPlan                      bool
	counts                       map[string]servingCounts
	orphans                      []string
}

// Reuse only a complete, committed read. A transaction may see its own
// uncommitted changes without any change to its PostgreSQL snapshot.
func (s *server) servingCounts(ctx context.Context, q queryer, who model.Actor, targets, issues []string, hasPlan bool) (map[string]servingCounts, []string, error) {
	if q != s.deps.Store.Pool || who.Viewer == nil {
		return conversationServingCounts(ctx, q, who, targets, issues, issues[0], hasPlan)
	}
	const cut = `select pg_postmaster_start_time()::text || '/' || pg_current_snapshot()::text`
	var snapshot string
	if err := q.QueryRow(ctx, cut).Scan(&snapshot); err != nil {
		return nil, nil, err
	}
	viewer := string(access.VisibilityArgument(*who.Viewer))
	credential, _ := graphstore.ActingCredentialBytes(who)
	c := &s.coverageReads
	c.mu.Lock()
	prior := c.last
	c.mu.Unlock()
	if prior != nil && prior.snapshot == snapshot && prior.hasPlan == hasPlan &&
		prior.viewer == viewer && prior.credential == string(credential) &&
		slices.Equal(prior.issues, issues) && slices.Equal(prior.targets, targets) {
		return prior.counts, prior.orphans, nil
	}
	counts, orphans, err := conversationServingCounts(ctx, q, who, targets, issues, issues[0], hasPlan)
	if err != nil {
		return nil, nil, err
	}
	// No permission, owner, target, task, or check transaction may have
	// become visible while collecting the aggregate. Never retain a partial set.
	var current string
	if err := q.QueryRow(ctx, cut).Scan(&current); err != nil {
		return nil, nil, err
	}
	if current == snapshot && len(issues)+len(targets)+len(orphans) <= 4096 {
		entry := &coverageCounts{
			snapshot: snapshot, viewer: viewer, credential: string(credential),
			issues: issues, targets: targets, hasPlan: hasPlan, counts: counts, orphans: orphans,
		}
		c.mu.Lock()
		c.last = entry
		c.mu.Unlock()
	}
	return counts, orphans, nil
}

func conversationServingCounts(ctx context.Context, q queryer, who model.Actor, targets, issues []string, issue string, hasPlan bool) (map[string]servingCounts, []string, error) {
	rows, err := q.Query(ctx, `
		with serving as materialized (`+graphstore.CurrentTupleRead(
		`t.to_id,t.from_id`, `t.from_id,t.to_id,t.asserted`,
		`t.kind='serves' and t.to_kind='requirement' and t.to_id = any($1) and t.from_kind='check'`)+`),
		owned as (`+graphstore.CurrentTupleRead(
		`t.to_id,t.from_id`, `t.from_id,t.asserted`,
		`t.kind='of_issue' and t.to_kind='issue' and t.to_id = any($2) and t.from_kind='check'`)+`),
		settled as materialized (
			select n.kind,n.id,n.visibility,n.made_by
			from graph_nodes n
			where n.kind='check' and n.state='settled'
			  and n.id=any(array(select from_id from owned where asserted))
			  and n.id=any(array(select from_id from serving where asserted))
		),
		check_parents as (`+refs.CurrentConversationParentsSQL("settled")+`),
		visible_checks as (
			select ck.id from settled ck
			left join check_parents source on source.kind=ck.kind and source.id=ck.id
			where `+refs.VisibleConversationSourceRow(graphstore.KindCheck, "ck", "source", "$3")+`
		),
		plan_tasks as materialized (
			select p.artifact_id,p.block_id,p.position,($4 and a.issue_key=$5 and `+aliasedPlanRole+`) as own_plan
			from artifacts a
			join document_blocks p on p.artifact_id=a.id
			join graph_nodes n on n.kind='block' and n.id=p.node_id
			where a.issue_key = any($2) and p.type='plan_task' and n.state not in ('gone','proposed')
				and `+refs.VisibleKindRow(refs.BlockNodeKind, "n", "$3")+`
		),
		plan_links as materialized (
			select p.artifact_id,p.block_id,p.own_plan,r.to_kind,r.to_id
			from plan_tasks p join block_refs r on r.artifact_id=p.artifact_id and r.block_id=p.block_id
			where r.kind='serves' and (p.own_plan or (r.to_kind='requirement' and r.to_id = any($1)))
		),
		linked_requirements as materialized (
			select n.kind,n.id,n.visibility,n.made_by
			from (select distinct to_id from plan_links where own_plan and to_kind='requirement' and not (to_id=any($1))) ids
			join graph_nodes n on n.kind='requirement' and n.id=ids.to_id and n.state<>'gone'
		),
		requirement_parents as (`+refs.CurrentConversationParentsSQL("linked_requirements")+`),
		visible_targets as (
			select n.kind,n.id
			from linked_requirements n
			left join requirement_parents source on source.kind=n.kind and source.id=n.id
			where `+refs.VisibleConversationSourceRow(graphstore.KindRequirement, "n", "source", "$3")+`
			union all
			select n.kind,n.id
			from (select distinct to_id from plan_links where own_plan and to_kind='block') ids
			join graph_nodes n on n.kind='block' and n.id=ids.to_id and n.state<>'gone'
			where `+refs.VisibleKindRow(refs.BlockNodeKind, "n", "$3")+`
			  and exists(select 1 from document_blocks held where held.node_id=n.id and held.type='requirement')
		),
		served_plans as materialized (
			select distinct r.artifact_id,r.block_id from plan_links r
			where r.own_plan
			  and (r.to_kind='requirement' and (r.to_id=any($1) or r.to_id=any(array(select id from visible_targets where kind='requirement')))
			  or r.to_kind='block' and r.to_id=any(array(select id from visible_targets where kind='block')))
		)
		select id,kind,total from (
			select serving.to_id as id,'check' as kind,count(*) as total,null::integer as position
			from serving
			where serving.asserted and serving.from_id=any(array(select id from visible_checks))
			group by serving.to_id
			union all
			select to_id,'plan_task',count(*),null::integer from plan_links
			where to_kind='requirement' and to_id=any($1) group by to_id
			union all
			select p.block_id,'orphan',0,p.position
			from plan_tasks p
			where p.own_plan and (p.artifact_id,p.block_id) not in (select artifact_id,block_id from served_plans)
		) result order by position nulls last,id`, targets, issues, refs.VisibilityArg(who), hasPlan, issue)
	if err != nil {
		return nil, nil, fmt.Errorf("read what serves the requirement nodes: %w", err)
	}
	defer rows.Close()
	counts := make(map[string]servingCounts, len(targets))
	var orphans []string
	for rows.Next() {
		var id, kind string
		var count int
		if err := rows.Scan(&id, &kind, &count); err != nil {
			return nil, nil, err
		}
		result := counts[id]
		switch kind {
		case graphstore.KindCheck:
			result.checks = count
		case "plan_task":
			result.planTasks = count
		case "orphan":
			orphans = append(orphans, id)
			continue
		}
		counts[id] = result
	}
	return counts, orphans, rows.Err()
}
