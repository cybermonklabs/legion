package api

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// getArchitectureTree answers the project's component model — every source's components
// together — with the work attached to it: each source's sync bookkeeping, every component with
// its source repository, counts and issue rows, and the issues no component counts —
// unassigned, declared not architectural, or linked only to retired components. 404
// SOURCE_NOT_FOUND when the project has no architecture source.
func (s *server) getArchitectureTree(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	project := r.PathValue("key")
	pool := s.deps.Store.Pool
	var tree model.ArchitectureTree
	rows, err := pool.Query(r.Context(), `
		select repo, branch, last_commit, last_sync_at, last_error from architecture_sources
		where project_key = $1 order by id
	`, project)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	tree.Sources, err = pgx.CollectRows(rows, pgx.RowToStructByPos[model.ArchitectureTreeSource])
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
	// Each component's prose and each Not architectural row's reason are registered with the
	// request's reader as the answer is shaped below: the trees are the table's rows where it
	// holds them, and the read stores what it did not.
	reader := s.readDisplayTrees(r.Context(), wantsDisplayTrees(r))
	issues, err := loadTreeIssues(r.Context(), pool, project)
	// scratch control O6-tree: the tree's issues are not held (no treeIssuesSeen)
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
	// The trees are filled before the answer is written, and the store of what the table did
	// not hold runs on a goroutine of its own, beside the rest of the request.
	reader.resolve()
	WriteJSON(w, http.StatusOK, architectureTreeRead{
		ArchitectureTree: tree,
		NotArchitectural: notArchitectural,
		RetiredLinks:     tree.RetiredLinks,
		Components:       shaped,
	})
}

// architectureTreeNoneRead is one issue of the Not architectural list with the tree of the reason
// it gives for touching no component: the reason is markdown its writer typed in a box that
// carries the reference picker (`architecture-reason`), so the dashboard draws it through the
// renderer, from this tree.
type architectureTreeNoneRead struct {
	model.ArchitectureTreeNone
	ReasonTree displaymodel.DisplayTree `json:"reason_tree,omitempty"`
}

// loadTreeComponents reads the project's current model — every source's components — in id
// order, each component with its source repository, its dependency ids and an empty issue list.
func loadTreeComponents(ctx context.Context, q queryer, project string) ([]*model.ArchitectureTreeComponent, map[string]*model.ArchitectureTreeComponent, error) {
	rows, err := q.Query(ctx, `
		select c.id, s.repo, c.title, c.parent, c.external, c.paths, c.prose,
		       coalesce((select array_agg(d.to_id order by d.to_id) from component_depends d
		                 where d.project_key = c.project_key and d.from_id = c.id), '{}'::text[])
		from components c
		join architecture_sources s on s.project_key = c.project_key and s.id = c.source_id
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
		if err := rows.Scan(&component.ID, &component.Source, &component.Title, &component.Parent, &component.External, &component.Paths, &component.Prose, &component.DependsOn); err != nil {
			return nil, nil, err
		}
		if component.Paths == nil {
			component.Paths = []string{}
		}
		components = append(components, component)
		byID[component.ID] = component
	}
	return components, byID, rows.Err()
}

// treeIssue is one project issue with its effective attachment, in the project list's order.
type treeIssue struct {
	model.ArchitectureTreeIssue
	Components model.IssueComponents
}

// treeIssuesQuery is the architecture tree's read of a project's issues with their components and
// the priority each resolves to with its source (refs.IssuePriorityTerms), both walks climbing
// from the project's issues once for the whole read. The text is built once, at start, for the
// reason issueRowStatement gives.
var treeIssuesQuery = `
		with recursive subjects as (select i.key from issues i where i.project_key = $1),
		` + issueComponentsTerms + `,
		` + refs.IssuePriorityTerms + `
		select i.key, i.title, i.status, i.priority, ` + refs.IssuePriorityColumns + `, i.parent_key, i.updated_at,
		       ` + issueRowLinksColumn + `,
		       ` + issueComponentsColumns + `
		from issues i
		` + issueComponentsJoin + `
		` + refs.IssuePriorityJoin + `
		where i.project_key = $1
		order by ` + issueStatusCase + `, i.rank asc, i.created_at asc
	`

// loadTreeIssues reads every issue of the project — icebox and closed included — with its
// effective attachment resolved, in the issue list's order (lifecycle status, then rank).
func loadTreeIssues(ctx context.Context, q queryer, project string) ([]treeIssue, error) {
	rows, err := q.Query(ctx, treeIssuesQuery, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	issues := []treeIssue{}
	for rows.Next() {
		var issue treeIssue
		var links []byte
		var components componentsScan
		targets := []any{&issue.Key, &issue.Title, &issue.Status, &issue.Priority, &issue.ResolvedPriority, &issue.PriorityFrom, &issue.Parent, &issue.UpdatedAt, &links}
		if err := rows.Scan(append(targets, components.targets()...)...); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(links, &issue.ExternalLinks); err != nil {
			return nil, err
		}
		issue.Components = components.resolve(issue.Key)
		issues = append(issues, issue)
	}
	return issues, rows.Err()
}

// treeIssuesSeen holds the project's issues to the caller of r (callerViewer). The sight gate has
// held the caller to the project itself, so only what an issue's chain names in another project is
// read again: an issue whose parent is an issue of a project the caller does not see names no
// parent, as the issue read answers it, and a priority it resolves from such an issue is none, its
// source with it (priorityFromSeen). A caller who sees every row reads the issues as they are, and
// pays no read.
func (s *server) treeIssuesSeen(r *http.Request, issues []treeIssue) error {
	viewer, err := s.callerViewer(r)
	if err != nil || viewerSeesEveryRow(viewer) {
		return err
	}
	keys := map[string]bool{}
	for _, issue := range issues {
		for _, key := range []*string{issue.Parent, issue.PriorityFrom} {
			if key != nil {
				keys[*key] = true
			}
		}
	}
	seen, err := issueKeysSeenBy(r.Context(), s.deps.Store.Pool, viewer, slices.Collect(maps.Keys(keys)))
	if err != nil {
		return err
	}
	for index := range issues {
		issue := &issues[index]
		if issue.Parent != nil && !seen[*issue.Parent] {
			issue.Parent = nil
		}
		issue.ResolvedPriority, issue.PriorityFrom = priorityFromSeen(issue.ResolvedPriority, issue.PriorityFrom, seen)
	}
	return nil
}

// attachTreeIssues joins every issue's effective set to the component containment closure
// (transitive over components.parent, capped at parentDepthCap like the parent walks) and appends each
// issue once to every component it counts for, in the issues' order. When an issue qualifies
// several ways the strongest wins: direct (its own row names the component) over inherited (the
// row of an ancestor in its own project does) over contained (its set names a component this one
// contains; via is that component). Retired ids match no component and count for nothing. The
// owner walk climbs only to parents of the project, as issueComponentsTerms does, so an issue
// under an issue of another project takes no attachment from it: component ids belong to one
// project's model.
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
		}
	}
	return nil
}
