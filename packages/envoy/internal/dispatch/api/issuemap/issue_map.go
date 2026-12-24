package issuemap

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apiroute"
	"github.com/sjawhar/envoy/internal/dispatch/api/issuemaplayout"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type Deps struct {
	Pool                 *store.Pool
	WalkLimit            int
	RequireAuthenticated apiroute.RequireAuthenticated
	WriteHandlerError    apiroute.WriteHandlerError
	WriteJSON            apiroute.WriteJSON
	RefusalPair          apiroute.RefusalPair
	Errorf               apiroute.Errorf
	ResolveClaim         func(string, []byte, *time.Time) (*model.IssueClaim, error)
}

type Service struct {
	deps Deps
}

func New(deps Deps) *Service {
	if deps.WalkLimit <= 0 {
		deps.WalkLimit = issuemaplayout.IssueMapWalkBound
	}
	return &Service{deps: deps}
}

const issueMapClaimColumns = `i.claimed_by, i.claimed_at`

var issueMapWalkStatement = `
	with recursive map_subtree as (
		select i.key, i.parent_key, i.title, i.status, i.priority, i.rank,
		       ` + issueMapClaimColumns + `, i.updated_at, 1 as depth, array[$1::text, i.key] as path
		from issues i where i.parent_key = $1 and i.key <> $1
		union all
		select i.key, i.parent_key, i.title, i.status, i.priority, i.rank,
		       ` + issueMapClaimColumns + `, i.updated_at, s.depth + 1, s.path || i.key
		from map_subtree s
		join lateral (
			select i.key, i.parent_key, i.title, i.status, i.priority, i.rank,
			       ` + issueMapClaimColumns + `, i.updated_at
			from issues i where i.parent_key = s.key
			offset 0
		) i on true
		where s.depth < ` + strconv.Itoa(refs.IssueDepthCap) + ` and not (i.key = any(s.path))
	)
	select i.key, i.parent_key, i.title, i.status, i.priority, i.rank,
	       ` + issueMapClaimColumns + `, i.updated_at, i.depth
	from map_subtree i limit $2`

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
	nodes   []issuemaplayout.IssueMapNode
	links   []issuemaplayout.IssueMapLink
	outside map[string]issuemaplayout.IssueMapOutsideIssue
}

func (s *Service) Get(w http.ResponseWriter, r *http.Request) {
	if !s.deps.RequireAuthenticated(w, r) {
		return
	}
	ctx, key := r.Context(), r.PathValue("key")
	rows, err := s.readIssueMap(ctx, key)
	if err != nil {
		s.deps.WriteHandlerError(w, r, err)
		return
	}
	if len(rows.nodes) > s.deps.WalkLimit {
		code, status := s.deps.RefusalPair(r, apicode.MapTooLarge)
		s.deps.WriteJSON(w, status, issueMapTooLarge{Code: code,
			Error: fmt.Sprintf("issue map walk found %d issues, above the limit of %d", len(rows.nodes), s.deps.WalkLimit),
			Found: len(rows.nodes), Limit: s.deps.WalkLimit})
		return
	}
	s.deps.WriteJSON(w, http.StatusOK, issuemaplayout.LayoutIssueMap(key, rows.nodes, rows.links, rows.outside))
}

func (s *Service) readIssueMap(ctx context.Context, key string) (issueMapRows, error) {
	tx, err := s.deps.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return issueMapRows{}, err
	}
	defer tx.Rollback(ctx)
	nodes := []issuemaplayout.IssueMapNode{}
	indexes := map[string]int{}
	var walked, drawn []string
	first := &pgx.Batch{}
	first.Queue(`select key from issues where key = $1`, key).QueryRow(func(row pgx.Row) error {
		var found string
		err := row.Scan(&found)
		if errors.Is(err, pgx.ErrNoRows) {
			return s.deps.Errorf(apicode.IssueNotFound, "issue not found")
		}
		return err
	})
	first.Queue(issueMapWalkStatement, key, s.deps.WalkLimit+1).Query(func(rows pgx.Rows) error {
		for rows.Next() {
			var node issuemaplayout.IssueMapNode
			var claimActor []byte
			var claimAt *time.Time
			var depth int
			if err := rows.Scan(&node.Key, &node.Parent, &node.Title, &node.Status,
				&node.Priority, &node.Rank, &claimActor, &claimAt, &node.UpdatedAt, &depth); err != nil {
				return err
			}
			if depth <= 2 {
				var err error
				node.Claim, err = s.deps.ResolveClaim(node.Key, claimActor, claimAt)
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
	if len(nodes) > s.deps.WalkLimit || len(drawn) == 0 || len(drawn) > issuemaplayout.IssueMapCardBound {
		return issueMapRows{nodes: nodes}, nil
	}

	var links []issuemaplayout.IssueMapLink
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
			var link issuemaplayout.IssueMapLink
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
	outside := map[string]issuemaplayout.IssueMapOutsideIssue{}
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
			var issue issuemaplayout.IssueMapOutsideIssue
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
