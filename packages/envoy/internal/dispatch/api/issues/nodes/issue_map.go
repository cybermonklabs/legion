package nodes

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchops/issuemap"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

var (
	issueMapWalkStatement        = issueMapWalkOf("")
	issueMapWalkStatementLimited = issueMapWalkOf(` and ` + access.ProjectClause("i.project_key", "$3"))
)

func issueMapWalkOf(seen string) string {
	return `
	with recursive map_subtree as (
		select i.key, i.parent_key, i.title, i.status, i.priority, i.rank,
		       ` + issuekit.IssueClaimColumns + `, i.updated_at, 1 as depth, array[$1::text, i.key] as path
		from issues i where i.parent_key = $1 and i.key <> $1` + seen + `
		union all
		select i.key, i.parent_key, i.title, i.status, i.priority, i.rank,
		       ` + issuekit.IssueClaimColumns + `, i.updated_at, s.depth + 1, s.path || i.key
		from map_subtree s
		join lateral (
			select i.key, i.parent_key, i.title, i.status, i.priority, i.rank,
			       ` + issuekit.IssueClaimColumns + `, i.updated_at
			from issues i where i.parent_key = s.key` + seen + `
			offset 0
		) i on true
		where s.depth < ` + core.ParentDepthCapSQL + ` and not (i.key = any(s.path))
	)
	select i.key, i.parent_key, i.title, i.status, i.priority, i.rank,
	       ` + issuekit.IssueClaimColumns + `, i.updated_at, i.depth
	from map_subtree i limit $2`
}

var issueMapPrioritiesStatement = `
	with recursive subjects as (select unnest($1::text[]) as key),
	` + refs.IssuePriorityTermsOver("subjects", "priority_resolved") + `
	select i.key, i.priority, ` + refs.IssuePriorityColumns + `
	from subjects s join issues i on i.key = s.key
	` + refs.IssuePriorityJoinOn("i.key")

type issueMapRows struct {
	nodes   []issueMapNode
	links   []issueMapLink
	outside map[string]issueMapOutsideIssue
}

// IssueMapOperations binds the operation of the map to a handler that runs on the server that server
// answers.
func IssueMapOperations(server func() *core.Server) []routing.Binding {
	return []routing.Binding{
		routing.Bind(issuemap.Read, func(ctx context.Context, in *issuemap.ReadInput) (*issuemap.Answer, error) {
			answer, err := (&Server{Server: server()}).issueMap(ctx, in.Key)
			if err != nil {
				return nil, err
			}
			return &issuemap.Answer{Body: answer}, nil
		}, routing.Hooks{}),
	}
}

func (s *Server) getIssueMap(w http.ResponseWriter, r *http.Request) {
	answer, err := s.issueMap(r.Context(), r.PathValue("key"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, answer)
}

func (s *Server) issueMap(ctx context.Context, key string) (issuemap.IssueMapResponse, error) {
	rows, err := s.readIssueMap(ctx, key)
	if err != nil {
		return issuemap.IssueMapResponse{}, err
	}
	if found, limit := len(rows.nodes), s.IssueMapWalkLimit; found > limit {
		message := fmt.Sprintf("issue map walk found %d issues, above the limit of %d", found, limit)
		return issuemap.IssueMapResponse{}, apicode.RefuseWithBody(apicode.MapTooLarge, message, func(name string) any {
			return issuemap.IssueMapTooLarge{Code: name, Error: message, Found: found, Limit: limit}
		})
	}
	return layoutIssueMap(key, rows.nodes, rows.links, rows.outside), nil
}

func (s *Server) readIssueMap(ctx context.Context, key string) (issueMapRows, error) {
	pool := s.Deps.Store.Pool
	tx, err := pool.Snapshot(ctx)
	if err != nil {
		return issueMapRows{}, err
	}
	defer tx.Rollback(ctx)
	nodes := []issueMapNode{}
	indexes := map[string]int{}
	var walked, drawn []string
	first := &pgx.Batch{}
	first.Queue(issuekit.IssueKeyQuery, key).QueryRow(func(row pgx.Row) error {
		var found string
		err := row.Scan(&found)
		if errors.Is(err, pgx.ErrNoRows) {
			return core.Errorf(apicode.IssueNotFound, "issue not found")
		}
		return err
	})
	walk, viewerArgument := issuekit.TextsForViewer(ctx, issueMapWalkStatement, issueMapWalkStatementLimited)
	first.Queue(walk, append([]any{key, s.IssueMapWalkLimit + 1}, viewerArgument...)...).Query(func(rows pgx.Rows) error {
		for rows.Next() {
			var node issueMapNode
			var claim issuekit.ClaimScan
			var depth int
			if err := rows.Scan(&node.Key, &node.Parent, &node.Title, &node.Status,
				&node.Priority, &node.Rank, &claim.Actor, &claim.At, &node.UpdatedAt, &depth); err != nil {
				return err
			}
			if depth <= 2 {
				var err error
				node.Claim, err = claim.Resolve(node.Key)
				if err != nil {
					return err
				}
				drawn = append(drawn, node.Key)
			}
			indexes[node.Key] = len(nodes)
			nodes = append(nodes, node)
			walked = append(walked, node.Key)
		}
		return rows.Err()
	})
	if err := tx.SendBatch(ctx, first).Close(); err != nil {
		return issueMapRows{}, err
	}
	if len(nodes) > s.IssueMapWalkLimit || len(drawn) == 0 || len(drawn) > issueMapCardBound {
		return issueMapRows{nodes: nodes}, nil
	}

	sees := core.IssueKeySeen(ctx)
	var links []issueMapLink
	outsideKeys := map[string]bool{}
	second := &pgx.Batch{}
	second.Queue(issueMapPrioritiesStatement, drawn).Query(func(rows pgx.Rows) error {
		for rows.Next() {
			var cardKey string
			var priority, resolved *int
			var source *string
			if err := rows.Scan(&cardKey, &priority, &resolved, &source); err != nil {
				return err
			}
			i, ok := indexes[cardKey]
			if !ok {
				return fmt.Errorf("issue map priority row names unwalked issue %q", cardKey)
			}
			node := &nodes[i]
			if source != nil && !sees(*source) {
				source = nil
			}
			node.Priority, node.ResolvedPriority, node.PriorityFrom = priority, resolved, source
		}
		return rows.Err()
	})
	second.Queue(`select issue_key, target_key from issue_links
		where kind = 'blocked_by' and issue_key = any($1::text[])`, walked).Query(func(rows pgx.Rows) error {
		for rows.Next() {
			var link issueMapLink
			if err := rows.Scan(&link.Waiter, &link.Target); err != nil {
				return err
			}
			if !sees(link.Target) {
				continue
			}
			links = append(links, link)
			if _, reached := indexes[link.Target]; !reached {
				outsideKeys[link.Target] = true
			}
		}
		return rows.Err()
	})
	// The stored qualified needs of the walked issues' selected plans are waits as blocked_by
	// links are: each gives an arrow of its own kind, or names its target outside the walk.
	var planNeeds []workflowstore.QualifiedNeedEdge
	second.Queue(workflowstore.QualifiedNeedsOfStatement, walked).Query(func(rows pgx.Rows) error {
		var err error
		planNeeds, err = workflowstore.ScanQualifiedNeedEdges(rows)
		return err
	})
	if err := tx.SendBatch(ctx, second).Close(); err != nil {
		return issueMapRows{}, err
	}
	// A need that names an issue the viewer may not see gives no arrow, no outside card and no
	// plan_needed_by entry, and counts in no arrow's links.
	planNeeds, err = withoutUnseenQualifiedNeeds(ctx, tx, planNeeds)
	if err != nil {
		return issueMapRows{}, err
	}
	for _, edge := range planNeeds {
		links = append(links, issueMapLink{Waiter: edge.Waiter, Target: edge.Target, Kind: issueMapPlanNeedsKind})
		if _, reached := indexes[edge.Target]; !reached {
			outsideKeys[edge.Target] = true
		}
	}
	outside := map[string]issueMapOutsideIssue{}
	if len(outsideKeys) > 0 {
		keys := make([]string, 0, len(outsideKeys))
		for outsideKey := range outsideKeys {
			keys = append(keys, outsideKey)
		}
		rows, err := tx.Query(ctx, `select key, title, status from issues where key = any($1::text[])`, keys)
		if err != nil {
			return issueMapRows{}, err
		}
		defer rows.Close()
		for rows.Next() {
			var issue issueMapOutsideIssue
			if err := rows.Scan(&issue.Key, &issue.Title, &issue.Status); err != nil {
				return issueMapRows{}, err
			}
			outside[issue.Key] = issue
		}
		if err := rows.Err(); err != nil {
			return issueMapRows{}, err
		}
	}
	return issueMapRows{nodes: nodes, links: links, outside: outside}, nil
}

// withoutUnseenQualifiedNeeds takes out of edges each stored qualified need whose waiter or target
// the request's viewer may not see (hiddenIssueKeys), and keeps the rest in their order. It reads
// sight once, and only for a viewer who does not see every row and an edge to check.
func withoutUnseenQualifiedNeeds(ctx context.Context, q store.Queryer, edges []workflowstore.QualifiedNeedEdge) ([]workflowstore.QualifiedNeedEdge, error) {
	if len(edges) == 0 || !core.ViewerHidesRows(ctx) {
		return edges, nil
	}
	keys := make([]string, 0, 2*len(edges))
	for _, edge := range edges {
		keys = append(keys, edge.Waiter, edge.Target)
	}
	hidden, err := core.HiddenIssueKeys(ctx, q, keys)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(edges, func(edge workflowstore.QualifiedNeedEdge) bool {
		return hidden[edge.Waiter] || hidden[edge.Target]
	}), nil
}
