package issues

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/issuetree"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TreeProjectScope(r *http.Request) string {
	viewer, _ := core.ViewerFrom(r.Context())
	return string(access.VisibilityArgument(viewer))
}

var treeIssueBranchCount = `with recursive ancestors as (
	select i.key,i.parent_key from issues i where i.key=$1 and ` + issuetree.VisibleIssue("i", "$2", "$3") + `
	union
	select i.key,i.parent_key from issues i join ancestors a on a.parent_key=i.key where a.key<>$4 and ` + issuetree.VisibleIssue("i", "$2", "$3") + `
)
select exists(select from ancestors where key=$4), (select count(*) from issues c where c.parent_key=$1 and c.key>$5 and ` + issuetree.VisibleIssue("c", "$2", "$3") + `)`

// Page candidates before computing their subtree rollups or looking up their links or blockers.
var treeIssueChildrenStatement = issueChildrenSelect(
	`(select c.key,c.status,c.updated_at from issues c where c.parent_key=$1 and c.key>$4 and `+issuetree.VisibleIssue("c", "$2", "$3")+` order by c.key limit 20) page`,
	`subtree s join issues i on i.parent_key=s.key and `+issuetree.VisibleIssue("i", "$2", "$3"),
	`issues i join rollup r on r.root=i.key`, "")

var treeIssueVisibleBlockers = `select i.key from issues i where i.key=any($1) and ` + issuetree.VisibleIssue("i", "$2", "$3")

var treeIssueChildCounts = `select p.key, (select count(*) from issues c where c.parent_key=p.key and ` + issuetree.VisibleIssue("c", "$2", "$3") + `),
	` + issuetree.HoldsLensSQL(`'`+graphstore.KindIssue+`'`, "p.key") + `
	from unnest($1::text[]) p(key)`

// ChildLenses reads the lenses on each child issue that keys names, with q, keyed by the child's
// key, each list shaped for the reader who asked for the branch.
type ChildLenses func(ctx context.Context, q store.Queryer, keys []string) (map[string][]displaymodel.LensRead, error)

func visibleTreeBlockers(ctx context.Context, q core.Queryer, blockers []string, reader any, project []byte) (map[string]bool, error) {
	visible := make(map[string]bool)
	if len(blockers) == 0 {
		return visible, nil
	}
	defer core.AuthTimeOf(ctx).Span()()
	rows, err := q.Query(ctx, treeIssueVisibleBlockers, blockers, reader, project)
	if err != nil {
		return nil, err
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	for _, key := range keys {
		visible[key] = true
	}
	return visible, err
}

func (s *Server) WriteIssueChildBranch(w http.ResponseWriter, r *http.Request, who model.Actor, key string, asked TreeQuery, lenses ChildLenses) {
	answer, err := s.issueChildBranch(r, who, key, asked, lenses)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, answer)
}

func (s *Server) issueChildBranch(r *http.Request, who model.Actor, key string, asked TreeQuery, lenses ChildLenses) (displaymodel.IssueTreeRead, error) {
	ctx := r.Context()
	branch := asked.Branch
	if branch == "" {
		branch = key
	}
	viewer, _ := core.ViewerFrom(ctx)
	project := access.VisibilityArgument(viewer)
	reader := refs.VisibilityArg(who)
	after := ""
	if c := asked.Cursor; c != nil {
		if c.Issue != key || !c.MatchesBranch(branch) || c.SourceArtifact != "" {
			return displaymodel.IssueTreeRead{}, core.Errorf(apicode.InvalidQuery, "cursor does not match this branch: read its first page again")
		}
		after = c.Source
	}
	tx, err := s.Deps.Store.Pool.Snapshot(ctx)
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
	allowed, err := visibleTreeBlockers(ctx, tx, blockers, reader, project)
	if err != nil {
		return displaymodel.IssueTreeRead{}, err
	}
	counts := make(map[string]int, len(ids))
	var lensed []string
	if len(ids) > 0 {
		rows, err = tx.Query(ctx, treeIssueChildCounts, ids, reader, project)
		if err != nil {
			return displaymodel.IssueTreeRead{}, err
		}
		for rows.Next() {
			var k string
			var count int
			var holdsLens bool
			if err := rows.Scan(&k, &count, &holdsLens); err != nil {
				rows.Close()
				return displaymodel.IssueTreeRead{}, err
			}
			counts[k] = count
			if holdsLens {
				lensed = append(lensed, k)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return displaymodel.IssueTreeRead{}, err
		}
	}
	var childLenses map[string][]displaymodel.LensRead
	if len(lensed) > 0 && lenses != nil {
		if childLenses, err = lenses(ctx, tx, lensed); err != nil {
			return displaymodel.IssueTreeRead{}, err
		}
	}
	result := displaymodel.IssueTreeRead{Issue: key, Nodes: make([]displaymodel.IssueTreeNode, 0, len(children)), DocumentNodes: []displaymodel.IssueTreeDocumentNode{}, Tuples: []displaymodel.IssueTreeTuple{}}
	frame, err := issuetree.EncodeWithin(result, issuetree.MaxBytes-1)
	if err != nil {
		return displaymodel.IssueTreeRead{}, err
	}
	used := len(frame) + 1
	preparer := IssueTreeTextSource{Query: tx, Trees: texttrees.Wanted(r)}
	for i := range children {
		child := &children[i]
		child.Needs = slices.DeleteFunc(child.Needs, func(key string) bool { return !allowed[key] })
		child.Blockers = slices.DeleteFunc(child.Blockers, func(b model.IssueBlocker) bool { return !allowed[b.Key] })
		child.PlanNeeds = treeChildPlanNeeds(child.Key, planNeeds, allowed)
		node := displaymodel.IssueTreeNode{Kind: "issue", ID: child.Key, Supertag: "issue", Role: "tree", Text: child.Title, State: "live", Visibility: "project", Attributes: map[string]string{}, Author: []model.Actor{}, Child: child, ChildCount: counts[child.Key], Parent: &displaymodel.IssueTreeParent{Kind: "issue", Supertag: "issue", ID: branch}, Lenses: childLenses[child.Key]}
		if node.ChildCount > 0 {
			node.ChildrenCursor = (TreeCursor{Issue: key, Branch: child.Key, Kind: asked.Kind, Reader: asked.Reader}).Encode(nil)
		}
		next := i + 1
		remaining := total - next
		var cursor *string
		overhead := 0
		if len(result.Nodes) > 0 {
			overhead++
		}
		if remaining > 0 {
			cursor = (TreeCursor{Issue: key, Branch: branch, Kind: asked.Kind, Reader: asked.Reader, Source: child.Key}).Encode(nil)
			overhead += len(*cursor) + len(`""`) - len("null") + len(fmt.Sprint(remaining)) - len("null")
		}
		allowance := issuetree.MaxBytes - used - overhead
		err := preparer.Prepare(ctx, &node, allowance)
		var encoded []byte
		if err == nil {
			encoded, err = issuetree.EncodeWithin(node, allowance)
		}
		if err != nil {
			if errors.Is(err, issuetree.ErrNodeTooLarge) {
				if len(result.Nodes) == 0 {
					return displaymodel.IssueTreeRead{}, core.Errorf(apicode.TreeNodeTooLarge, "a child issue cannot fit on a tree page")
				}
				break
			}
			return displaymodel.IssueTreeRead{}, err
		}
		used += len(encoded)
		if len(result.Nodes) > 0 {
			used++
		}
		result.Nodes = append(result.Nodes, node)
		result.Cursor, result.Remaining = cursor, nil
		if remaining > 0 {
			result.Remaining = &remaining
		}
	}
	return result, nil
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
