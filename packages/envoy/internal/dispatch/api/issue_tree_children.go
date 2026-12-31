package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/issuetree"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func treeProjectScope(viewer model.Viewer) string {
	name := func(value string) *string {
		if value == "" {
			return nil
		}
		return &value
	}
	encoded, _ := json.Marshal(struct {
		Person  *string  `json:"person"`
		Session *string  `json:"session"`
		Open    bool     `json:"open"`
		All     bool     `json:"all"`
		Sees    []string `json:"sees"`
		Private bool     `json:"private"`
		Lists   []string `json:"lists"`
	}{
		name(viewer.Person), name(viewer.Session), viewer.Open, viewer.All,
		append([]string{}, viewer.Sees...), viewer.AnyPrivate, append([]string{}, viewer.Lists...),
	})
	return string(encoded)
}

func visibleTreeIssue(alias string) string {
	return refs.VisibleKind("issue", alias+".key", "$2") + " and " + access.ProjectClause(alias+".project_key", "$3")
}

var treeIssueBranchCount = `with recursive ancestors as (
	select i.key,i.parent_key from issues i where i.key=$1 and ` + visibleTreeIssue("i") + `
	union
	select i.key,i.parent_key from issues i join ancestors a on a.parent_key=i.key where a.key<>$4 and ` + visibleTreeIssue("i") + `
)
select exists(select from ancestors where key=$4), (select count(*) from issues c where c.parent_key=$1 and c.key>$5 and ` + visibleTreeIssue("c") + `)`

// Page candidates before computing their subtree rollups or looking up their links or blockers.
var treeIssueChildrenStatement = issueChildrenSelect(
	`(select c.key,c.status,c.updated_at from issues c where c.parent_key=$1 and c.key>$4 and `+visibleTreeIssue("c")+` order by c.key limit 20) page`,
	`subtree s join issues i on i.parent_key=s.key and `+visibleTreeIssue("i"),
	`issues i join rollup r on r.root=i.key`, "")

var treeIssueVisibleBlockers = `select i.key from issues i where i.key=any($1) and ` + visibleTreeIssue("i")
var treeIssueChildCounts = `select c.parent_key,count(*) from issues c where c.parent_key=any($1) and ` + visibleTreeIssue("c") + ` group by c.parent_key`

func (s *server) writeIssueChildBranch(w http.ResponseWriter, r *http.Request, who model.Actor, key string, asked treeQuery) {
	answer, err := s.issueChildBranch(r, who, key, asked)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, answer)
}

func (s *server) issueChildBranch(r *http.Request, who model.Actor, key string, asked treeQuery) (displaymodel.IssueTreeRead, error) {
	ctx := r.Context()
	branch := asked.branch
	if branch == "" {
		branch = key
	}
	viewer, _ := core.ViewerFrom(ctx)
	project := access.VisibilityArgument(viewer)
	reader := refs.VisibilityArg(who)
	after := ""
	if c := asked.cursor; c != nil {
		if c.Issue != key || !c.matchesBranch(branch) || c.SourceArtifact != "" {
			return displaymodel.IssueTreeRead{}, core.Errorf(apicode.InvalidQuery, "cursor does not match this branch: read its first page again")
		}
		after = c.Source
	}
	tx, err := s.Deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return displaymodel.IssueTreeRead{}, err
	}
	defer tx.Rollback(ctx)
	var admitted bool
	var total int
	if err := tx.QueryRow(ctx, treeIssueBranchCount, branch, reader, project, key, after).Scan(&admitted, &total); err != nil {
		return displaymodel.IssueTreeRead{}, fmt.Errorf("read the visible children of an issue: %w", err)
	}
	if !admitted {
		return displaymodel.IssueTreeRead{}, core.Errorf(apicode.NotFound, "no visible branch of this issue")
	}
	rows, err := tx.Query(ctx, treeIssueChildrenStatement, branch, reader, project, after)
	if err != nil {
		return displaymodel.IssueTreeRead{}, err
	}
	children, err := scanIssueChildren(rows)
	rows.Close()
	if err != nil {
		return displaymodel.IssueTreeRead{}, err
	}
	var ids, blockers []string
	for _, child := range children {
		ids = append(ids, child.Key)
		blockers = append(blockers, child.Needs...)
	}
	// A child waits on the targets of its selected plan's stored qualified needs as on its
	// blocked_by targets, and the reader sees each target as it sees a blocker.
	planNeeds, err := workflowstore.QualifiedNeedsOf(ctx, tx, ids)
	if err != nil {
		return displaymodel.IssueTreeRead{}, fmt.Errorf("read the plan needs of an issue's children: %w", err)
	}
	for _, edge := range planNeeds {
		blockers = append(blockers, edge.Target)
	}
	allowed := make(map[string]bool)
	if len(blockers) > 0 {
		rows, err = tx.Query(ctx, treeIssueVisibleBlockers, blockers, reader, project)
		if err != nil {
			return displaymodel.IssueTreeRead{}, err
		}
		for rows.Next() {
			var k string
			if err := rows.Scan(&k); err != nil {
				rows.Close()
				return displaymodel.IssueTreeRead{}, err
			}
			allowed[k] = true
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return displaymodel.IssueTreeRead{}, err
		}
	}
	counts := make(map[string]int, len(ids))
	if len(ids) > 0 {
		rows, err = tx.Query(ctx, treeIssueChildCounts, ids, reader, project)
		if err != nil {
			return displaymodel.IssueTreeRead{}, err
		}
		for rows.Next() {
			var k string
			var count int
			if err := rows.Scan(&k, &count); err != nil {
				rows.Close()
				return displaymodel.IssueTreeRead{}, err
			}
			counts[k] = count
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return displaymodel.IssueTreeRead{}, err
		}
	}
	result := displaymodel.IssueTreeRead{Issue: key, Nodes: make([]displaymodel.IssueTreeNode, 0, len(children)), DocumentNodes: []displaymodel.IssueTreeDocumentNode{}, Tuples: []displaymodel.IssueTreeTuple{}}
	for i := range children {
		child := &children[i]
		child.Needs = slices.DeleteFunc(child.Needs, func(key string) bool { return !allowed[key] })
		child.Blockers = slices.DeleteFunc(child.Blockers, func(b model.IssueBlocker) bool { return !allowed[b.Key] })
		child.PlanNeeds = treeChildPlanNeeds(child.Key, planNeeds, allowed)
		node := displaymodel.IssueTreeNode{Kind: "issue", ID: child.Key, Supertag: "issue", Role: "tree", Text: child.Title, State: "live", Visibility: "project", Attributes: map[string]string{}, Author: []model.Actor{}, Child: child, ChildCount: counts[child.Key], Parent: &displaymodel.IssueTreeParent{Kind: "issue", Supertag: "issue", ID: branch}}
		if node.ChildCount > 0 {
			node.ChildrenCursor = (treeCursor{Issue: key, Branch: child.Key, Kind: asked.kind, Reader: asked.reader}).encode()
		}
		result.Nodes = append(result.Nodes, node)
	}
	for {
		if n := len(result.Nodes); n != 0 && n < total {
			remaining := total - n
			result.Remaining = &remaining
			result.Cursor = (treeCursor{Issue: key, Branch: branch, Kind: asked.kind, Reader: asked.reader, Source: result.Nodes[n-1].ID}).encode()
		}
		encoded, err := json.Marshal(result)
		if err != nil {
			return displaymodel.IssueTreeRead{}, err
		}
		if len(encoded)+1 <= issuetree.MaxBytes {
			return result, nil
		}
		if len(result.Nodes) <= 1 {
			return displaymodel.IssueTreeRead{}, core.Errorf(apicode.TreeNodeTooLarge, "a child issue cannot fit on a tree page")
		}
		result.Nodes = result.Nodes[:len(result.Nodes)-1]
	}
}

// treeChildPlanNeeds is the stored qualified plan needs of waiter's selected plan whose target
// the reader may see (allowed), in QualifiedNeedsOf's order, nil where none remains.
func treeChildPlanNeeds(waiter string, edges []workflowstore.QualifiedNeedEdge, allowed map[string]bool) []model.IssuePlanNeed {
	var needs []model.IssuePlanNeed
	for _, edge := range edges {
		if edge.Waiter == waiter && allowed[edge.Target] {
			needs = append(needs, model.IssuePlanNeed{Issue: edge.Target, Task: edge.Task, Reference: edge.Reference})
		}
	}
	return needs
}
