package api

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// GET /api/v1/issues/{key}/map and GET /api/v2/issues/{key}/map answer the map of one issue
// tree: its children and grandchildren as lane heads and cards, the blocked-by arrows lifted from
// their whole subtrees, and the outside issues those cards wait on. The walk reads through the
// request's pool and issues_parent_key, at most 10,000 distinct descendants plus one to detect
// overflow; overflow answers 422 MAP_TOO_LARGE with found and limit. The walk never revisits the
// root or a key on its path, so a stored parent cycle cannot spend the bound on repeated issues.
// At most 200 children and grandchildren are drawn; more answer too_many.cards and empty lanes,
// arrows and outside. The cards' counts and active_at match the issue read's children; their
// resolved priority and source issue (priority_from) come from the shared SQL terms in refs.
// layoutIssueMap groups loops of lifted dependencies without dropping or reversing arrows. This
// read serves no history.

// issueMapWalkStatement is the walk of the map's tree, and issueMapWalkHeldStatement its form for
// a caller that does not see every row, $3 its viewer: that walk takes no issue of a project the
// caller does not see (access.ProjectClause), so it steps below none, and the cards, their counts
// and the walk's bound hold the tree as it would stand without them.
var (
	issueMapWalkStatement     = issueMapWalk("")
	issueMapWalkHeldStatement = issueMapWalk(` and ` + access.ProjectClause("i.project_key", "$3"))
)

// issueMapWalk writes the walk, each issue it takes meeting seen beside its parent ("" for none).
//
// The limit on the outer read stops the recursive walk without sorting or aggregating its
// whole result. Carrying the row's values through the walk avoids a second read of each issue.
// Each issue has one parent, so a path that cannot revisit the root or an earlier key visits
// every descendant once. The outer limit therefore counts unique issues even in a parent cycle.
//
// Keep the recursive lookup correlated: flattening it can share one unconditioned index scan
// across every work-table row instead of using issues_parent_key to find each parent's children.
// OFFSET 0 prevents that flattening; a small table may still use a per-parent sequential scan.
func issueMapWalk(seen string) string {
	return `
	with recursive map_subtree as (
		select i.key, i.parent_key, i.title, i.status, i.priority, i.rank,
		       ` + issueClaimColumns + `, i.updated_at, 1 as depth, array[$1::text, i.key] as path
		from issues i where i.parent_key = $1 and i.key <> $1` + seen + `
		union all
		select i.key, i.parent_key, i.title, i.status, i.priority, i.rank,
		       ` + issueClaimColumns + `, i.updated_at, s.depth + 1, s.path || i.key
		from map_subtree s
		join lateral (
			select i.key, i.parent_key, i.title, i.status, i.priority, i.rank,
			       ` + issueClaimColumns + `, i.updated_at
			from issues i where i.parent_key = s.key` + seen + `
			offset 0
		) i on true
		where s.depth < ` + parentDepthCapSQL + ` and not (i.key = any(s.path))
	)
	select i.key, i.parent_key, i.title, i.status, i.priority, i.rank,
	       ` + issueClaimColumns + `, i.updated_at, i.depth
	from map_subtree i limit $2`
}

var issueMapPrioritiesStatement = `
	with recursive subjects as (select unnest($1::text[]) as key),
	` + refs.IssuePriorityTermsOver("subjects", "priority_resolved") + `
	select i.key, i.priority, ` + refs.IssuePriorityColumns + `
	from subjects s join issues i on i.key = s.key
	` + refs.IssuePriorityJoinOn("i.key")

type issueMapTooLarge struct {
	Code  string `json:"code"`
	Error string `json:"error"`
	Found int    `json:"found"`
	Limit int    `json:"limit"`
}

type issueMapRows struct {
	nodes   []issueMapNode
	links   []issueMapLink
	outside map[string]issueMapOutsideIssue
}

func (s *server) getIssueMap(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	sees, err := s.heldSight(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	ctx, key := r.Context(), r.PathValue("key")
	rows, err := s.readIssueMap(ctx, key, sees)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if len(rows.nodes) > s.issueMapWalkLimit {
		code, status := refusalPair(r, apicode.MapTooLarge)
		WriteJSON(w, status, issueMapTooLarge{Code: code,
			Error: fmt.Sprintf("issue map walk found %d issues, above the limit of %d", len(rows.nodes), s.issueMapWalkLimit),
			Found: len(rows.nodes), Limit: s.issueMapWalkLimit})
		return
	}
	WriteJSON(w, http.StatusOK, layoutIssueMap(key, rows.nodes, rows.links, rows.outside))
}

// Materialize the reads before returning so layout and response writes hold no connection. Where
// sees is not nil, the viewer of a caller that does not see every row, the walk takes the issues of
// the projects it sees alone (issueMapWalkHeldStatement), and the map leaves out every link to an
// issue sees does not see, and each card's priority that comes from such an issue with that
// issue's key (keptPriority), before the layout orders the cards by it.
func (s *server) readIssueMap(ctx context.Context, key string, sees *model.Viewer) (issueMapRows, error) {
	pool := s.deps.Store.Pool
	// Keep the walk, inherited priorities and blockers in one snapshot: a concurrent reparent
	// must not leave a card in its old lane with the priority or links of its new tree.
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return issueMapRows{}, err
	}
	defer tx.Rollback(ctx)
	nodes := []issueMapNode{}
	indexes := map[string]int{}
	var walked, drawn []string
	first := &pgx.Batch{}
	first.Queue(`select key from issues where key = $1`, key).QueryRow(func(row pgx.Row) error {
		var found string
		err := row.Scan(&found)
		if errors.Is(err, pgx.ErrNoRows) {
			return errorf(apicode.IssueNotFound, "issue not found")
		}
		return err
	})
	walk, walkArguments := issueMapWalkStatement, []any{key, s.issueMapWalkLimit + 1}
	if sees != nil {
		walk, walkArguments = issueMapWalkHeldStatement, append(walkArguments, access.VisibilityArgument(*sees))
	}
	first.Queue(walk, walkArguments...).Query(func(rows pgx.Rows) error {
		for rows.Next() {
			var node issueMapNode
			var claim claimScan
			var depth int
			if err := rows.Scan(&node.Key, &node.Parent, &node.Title, &node.Status,
				&node.Priority, &node.Rank, &claim.actor, &claim.at, &node.UpdatedAt, &depth); err != nil {
				return err
			}
			if depth <= 2 {
				var err error
				node.Claim, err = claim.resolve(node.Key)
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
	if len(nodes) > s.issueMapWalkLimit || len(drawn) == 0 || len(drawn) > issueMapCardBound {
		return issueMapRows{nodes: nodes}, nil
	}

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
			links = append(links, link)
			if _, reached := indexes[link.Target]; !reached {
				outsideKeys[link.Target] = true
			}
		}
		return rows.Err()
	})
	if err := tx.SendBatch(ctx, second).Close(); err != nil {
		return issueMapRows{}, err
	}
	if sees != nil {
		named := slices.Collect(maps.Keys(outsideKeys))
		for index := range nodes {
			named = withNamedKeys(named, nodes[index].PriorityFrom)
		}
		hidden, err := hiddenIssueKeys(ctx, tx, *sees, named)
		if err != nil {
			return issueMapRows{}, err
		}
		links = slices.DeleteFunc(links, func(link issueMapLink) bool { return hidden[link.Target] })
		for index := range nodes {
			node := &nodes[index]
			node.ResolvedPriority, node.PriorityFrom = keptPriority(node.ResolvedPriority, node.PriorityFrom, hidden)
		}
		for hiddenKey := range hidden {
			delete(outsideKeys, hiddenKey)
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
