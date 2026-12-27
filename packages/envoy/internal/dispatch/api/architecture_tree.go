package api

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func (s *server) getArchitectureTree(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	project := r.PathValue("key")
	pool := s.deps.Store.Pool
	var tree model.ArchitectureTree
	rows, err := pool.Query(r.Context(), `
		select repo, branch, last_commit, last_sync_at, last_error, project_key from architecture_sources
		where project_key = $1 order by id
	`, project)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	tree.Sources, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.ArchitectureTreeSource, error) {
		var source model.ArchitectureTreeSource
		var protection displaymodel.SearchProtection
		if err := row.Scan(&source.Repo, &source.Branch, &source.LastCommit, &source.LastSyncAt, &source.LastError, &protection.Project); err != nil {
			return model.ArchitectureTreeSource{}, err
		}
		collectContentProtection(r.Context(), protection)
		return source, nil
	})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if len(tree.Sources) == 0 {
		writeError(w, r, apicode.SourceNotFound, "no architecture source configured for "+project)
		return
	}
	components, byID, err := loadTreeComponents(r.Context(), pool, project)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	reader := s.readDisplayTrees(r.Context(), wantsDisplayTrees(r))
	issues, err := loadTreeIssues(r.Context(), pool, project)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := attachTreeIssues(r.Context(), pool, project, issues, byID); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}

	shaped := make([]architectureComponentRead, len(components))
	tree.Unassigned = []model.ArchitectureTreeIssueRef{}
	tree.NotArchitectural = []model.ArchitectureTreeNone{}
	tree.RetiredLinks = []model.ArchitectureTreeRetired{}
	for index, component := range components {
		for _, row := range component.Issues {
			component.Total++
			if row.Status == "done" {
				component.Done++
			}
			if row.Attached != "contained" {
				component.OwnTotal++
				if row.Status == "done" {
					component.OwnDone++
				}
			}
		}
		if component.Total == 0 && !component.External {
			tree.Totals.ComponentsWithoutWork++
		}
		shaped[index].ArchitectureTreeComponent = *component
		reader.text(&shaped[index].ProseTree, component.Prose)
	}
	for _, issue := range issues {
		tree.Totals.IssuesTotal++
		if issue.Status == "done" {
			tree.Totals.IssuesDone++
		}
		switch issue.Components.Mode {
		case "inherit":
			tree.Unassigned = append(tree.Unassigned, model.ArchitectureTreeIssueRef{Key: issue.Key, Title: issue.Title, Status: issue.Status})
		case "none":
			reason := ""
			if issue.Components.Reason != nil {
				reason = *issue.Components.Reason
			}
			tree.NotArchitectural = append(tree.NotArchitectural, model.ArchitectureTreeNone{
				Key: issue.Key, Title: issue.Title, Status: issue.Status, Reason: reason, InheritedFrom: issue.Components.InheritedFrom,
			})
		}
		if len(issue.Components.Unknown) > 0 {
			tree.RetiredLinks = append(tree.RetiredLinks, model.ArchitectureTreeRetired{
				Key: issue.Key, Title: issue.Title, Status: issue.Status, IDs: issue.Components.Unknown,
			})
		}
	}
	tree.Totals.Unassigned = len(tree.Unassigned)
	tree.Totals.NotArchitectural = len(tree.NotArchitectural)
	tree.Totals.RetiredLinks = len(tree.RetiredLinks)
	notArchitectural := make([]architectureTreeNoneRead, len(tree.NotArchitectural))
	for index, row := range tree.NotArchitectural {
		notArchitectural[index].ArchitectureTreeNone = row
		reader.text(&notArchitectural[index].ReasonTree, row.Reason)
	}
	reader.resolve()
	WriteJSON(w, http.StatusOK, architectureTreeRead{
		ArchitectureTree: tree,
		NotArchitectural: notArchitectural,
		RetiredLinks:     tree.RetiredLinks,
		Components:       shaped,
	})
}

type architectureTreeNoneRead struct {
	model.ArchitectureTreeNone
	ReasonTree displaymodel.DisplayTree `json:"reason_tree,omitempty"`
}

func loadTreeComponents(ctx context.Context, q queryer, project string) ([]*model.ArchitectureTreeComponent, map[string]*model.ArchitectureTreeComponent, error) {
	rows, err := q.Query(ctx, `
		select c.id, s.repo, c.title, c.parent, c.external, c.paths, c.prose,
		       coalesce(edges.targets, '{}'::text[]), coalesce(edges.kinds, '{}'::text[]), c.project_key
		from components c
		join architecture_sources s on s.project_key = c.project_key and s.id = c.source_id
		left join lateral (
			select array_agg(d.to_id order by d.to_id) as targets, array_agg(d.kind order by d.to_id) as kinds
			from component_depends d where d.project_key = c.project_key and d.from_id = c.id
		) edges on true
		where c.project_key = $1 order by c.id
	`, project)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	components := []*model.ArchitectureTreeComponent{}
	byID := map[string]*model.ArchitectureTreeComponent{}
	for rows.Next() {
		component := &model.ArchitectureTreeComponent{Issues: []model.ArchitectureTreeIssue{}}
		var kinds []*string
		var protection displaymodel.SearchProtection
		if err := rows.Scan(&component.ID, &component.Source, &component.Title, &component.Parent, &component.External, &component.Paths, &component.Prose, &component.DependsOn, &kinds, &protection.Project); err != nil {
			return nil, nil, err
		}
		collectContentProtection(ctx, protection)
		if component.Paths == nil {
			component.Paths = []string{}
		}
		component.Dependencies = make([]model.ArchitectureTreeDependency, len(component.DependsOn))
		for index, target := range component.DependsOn {
			component.Dependencies[index] = model.ArchitectureTreeDependency{ID: target, Kind: kinds[index]}
		}
		components = append(components, component)
		byID[component.ID] = component
	}
	return components, byID, rows.Err()
}

type treeIssue struct {
	model.ArchitectureTreeIssue
	Components      model.IssueComponents
	priorityProject *string
}

var treeIssuesQuery = `
		with recursive subjects as (select i.key from issues i where i.project_key = $1),
		` + issueComponentsTerms + `,
<<<<<<< 05a4f6ee
		` + refs.IssuePriorityReadTerms(context.Background(), "subjects", "priority_resolved") + `
		select i.key, i.title, i.status, i.priority, ` + refs.IssuePriorityColumns + `,
		       (select parent.key from issues parent where parent.key = i.parent_key), i.updated_at,
||||||| d853902591c6066fe414bd7f2036c97f2a665487
		` + refs.IssuePriorityTerms + `
		select i.key, i.title, i.status, i.priority, ` + refs.IssuePriorityColumns + `, i.parent_key, i.updated_at,
=======
		` + refs.IssuePriorityTerms + `
		select i.key, i.title, i.status, i.priority, ` + refs.IssuePriorityColumns + `,
		       (select parent.key from issues parent where parent.key = i.parent_key), i.updated_at,
>>>>>>> origin/legion/i19-e812
		       ` + issueRowLinksColumn + `,
		       ` + issueComponentsColumns + `, i.project_key, priority_source.project_key, component_source.project_key
		from issues i
		` + issueComponentsJoin + `
		` + refs.IssuePriorityJoin + `
		left join issues priority_source on priority_source.key = priority_resolved.source
		left join issue_components component_source on component_source.issue_key = comp.owner_key
		where i.project_key = $1
		order by ` + issueStatusCase + `, i.rank asc, i.created_at asc
	`

func loadTreeIssues(ctx context.Context, q queryer, project string) ([]treeIssue, error) {
	rows, err := q.Query(ctx, issuePriorityReadAtCut(ctx, treeIssuesQuery), project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	issues := []treeIssue{}
	for rows.Next() {
		var issue treeIssue
		var links []byte
		var components componentsScan
		var protection displaymodel.SearchProtection
		var componentProject *string
		targets := []any{&issue.Key, &issue.Title, &issue.Status, &issue.Priority, &issue.ResolvedPriority, &issue.PriorityFrom, &issue.Parent, &issue.UpdatedAt, &links}
		targets = append(targets, components.targets()...)
		if err := rows.Scan(append(targets, &protection.Project, &issue.priorityProject, &componentProject)...); err != nil {
			return nil, err
		}
		collectContentProtection(ctx, protection)
		if componentProject != nil {
			collectContentProtection(ctx, displaymodel.SearchProtection{Project: componentProject})
		}
		if err := json.Unmarshal(links, &issue.ExternalLinks); err != nil {
			return nil, err
		}
		issue.Components = components.resolve(issue.Key)
		issues = append(issues, issue)
	}
	return issues, rows.Err()
}

func attachTreeIssues(ctx context.Context, q queryer, project string, issues []treeIssue, byID map[string]*model.ArchitectureTreeComponent) error {
	rows, err := q.Query(ctx, `
		with recursive chain as (
			select i.key as start, i.key, i.parent_key, 0 as depth from issues i where i.project_key = $1
			union
			select c.start, p.key, p.parent_key, c.depth + 1
			from chain c join issues p on p.key = c.parent_key and p.project_key = $1
			where c.depth < `+parentDepthCapSQL+`
		), owner as (
			select distinct on (c.start) c.start as key, c.key as owner_key
			from chain c join issue_components ic on ic.issue_key = c.key
			order by c.start, c.depth
		), effective as (
			select o.key, o.owner_key, m.component_id
			from owner o join issue_component_members m on m.issue_key = o.owner_key
		), containment as (
			select id as ancestor, id as descendant, 0 as depth from components where project_key = $1
			union
			select k.ancestor, x.id, k.depth + 1
			from containment k join components x on x.project_key = $1 and x.parent = k.descendant
			where k.depth < `+parentDepthCapSQL+`
		), qualified as (
			select e.key, k.ancestor as component_id, e.component_id as via,
			       case when k.depth > 0 then 2 when e.owner_key = e.key then 0 else 1 end as strength
			from effective e join containment k on k.descendant = e.component_id
		)
		select distinct on (key, component_id) key, component_id, via, strength
		from qualified order by key, component_id, strength, via
	`, project)
	if err != nil {
		return err
	}
	defer rows.Close()
	type attachment struct {
		via      string
		strength int
	}
	attached := map[string]map[string]attachment{}
	for rows.Next() {
		var key, componentID, via string
		var strength int
		if err := rows.Scan(&key, &componentID, &via, &strength); err != nil {
			return err
		}
		if attached[key] == nil {
			attached[key] = map[string]attachment{}
		}
		attached[key][componentID] = attachment{via: via, strength: strength}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, issue := range issues {
		for componentID, how := range attached[issue.Key] {
			component, ok := byID[componentID]
			if !ok {
				continue
			}
			row := issue.ArchitectureTreeIssue
			switch how.strength {
			case 0:
				row.Attached = "direct"
			case 1:
				row.Attached = "inherited"
			default:
				row.Attached = "contained"
				row.Via = new(how.via)
			}
			component.Issues = append(component.Issues, row)
			// The other lists of the tree show an issue without its parent and its priority.
			if issue.Parent != nil {
				collectIssueKeys(ctx, *issue.Parent)
			}
			if issue.priorityProject != nil {
				collectContentProtection(ctx, displaymodel.SearchProtection{Project: issue.priorityProject})
			}
		}
	}
	return nil
}
