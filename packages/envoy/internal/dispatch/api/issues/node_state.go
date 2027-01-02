package issues

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

type proposedNode struct {
	Node    model.GraphNode      `json:"node"`
	Excerpt *ProposedExcerptRead `json:"excerpt"`
}

type issueProposed struct {
	Issue string         `json:"issue"`
	Nodes []proposedNode `json:"nodes"`
}

var issueProposedQuery = `
	select held.kind, held.id
	from graph_nodes held
	where held.state = '` + graphstore.StateProposed + `'
	  and ` + refs.StandingIssueSQL(`held.kind`, `held.id`, `$3`) + ` = $1
	  and ` + refs.VisibleRow("held", "$2") + `
	order by held.kind, held.id`

func (s *Server) listIssueProposed(w http.ResponseWriter, r *http.Request) {
	reader, ok := s.ActingReader(w, r)
	if !ok {
		return
	}
	ctx, key := r.Context(), r.PathValue("key")
	targets, resolved, err := s.readIssueProposed(ctx, reader, key)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if len(targets) == 0 {
		if err := checkkit.Of(s.Server).RequireIssueExists(ctx, key); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	nodes, err := s.proposedNodes(r, "GET /api/v1/issues/{key}/proposed", targets, resolved)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, issueProposed{Issue: key, Nodes: nodes})
}

// ProposedNodes is each node that stands under the issue key in the state proposed, of those that who sees.
func (s *Server) ProposedNodes(ctx context.Context, who model.Actor, key string) ([]refs.Target, error) {
	pool, err := s.ReadyPool()
	if err != nil {
		return nil, err
	}
	viewer, err := refs.ViewerArg(who)
	if err != nil {
		return nil, err
	}
	rows, err := pool.Query(ctx, issueProposedQuery, key, refs.VisibilityArg(who), viewer)
	if err != nil {
		return nil, fmt.Errorf("read the proposed nodes of %s: %w", key, err)
	}
	defer rows.Close()
	var targets []refs.Target
	for rows.Next() {
		var kind, id string
		if err := rows.Scan(&kind, &id); err != nil {
			return nil, fmt.Errorf("scan a proposed node of %s: %w", key, err)
		}
		targets = append(targets, refs.Target{Kind: graphstore.AddressKind(kind, id), ID: id})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the proposed nodes of %s: %w", key, err)
	}
	return targets, nil
}

func (s *Server) readIssueProposed(ctx context.Context, reader model.Actor, key string) ([]refs.Target, map[refs.Target]refs.ExcerptedNode, error) {
	pool, err := s.ReadyPool()
	if err != nil {
		return nil, nil, err
	}
	if reader, err = s.GraphReader(ctx, reader); err != nil {
		return nil, nil, err
	}
	targets, err := s.ProposedNodes(ctx, reader, key)
	if err != nil {
		return nil, nil, err
	}
	resolved, err := refs.ExcerptedNodes(ctx, pool, reader, targets, s.Deps.Origins)
	if err != nil {
		return nil, nil, err
	}
	targets = slices.DeleteFunc(targets, func(target refs.Target) bool {
		_, found := resolved[target]
		return !found
	})
	return targets, resolved, nil
}

func (s *Server) proposedNodes(r *http.Request, route string, targets []refs.Target, resolved map[refs.Target]refs.ExcerptedNode) ([]proposedNode, error) {
	wantsTrees := texttrees.Wanted(r)
	footnotes, err := s.proposedFootnotes(r.Context(), route, targets, resolved, wantsTrees)
	if err != nil {
		return nil, err
	}
	nodes := make([]proposedNode, len(targets))
	texttrees.ShapeBuilt(wantsTrees, func(trees *texttrees.Reader) {
		for index, target := range targets {
			node := resolved[target]
			nodes[index].Node = node.Node
			if node.Excerpt != nil {
				nodes[index].Excerpt = &ProposedExcerptRead{GraphExcerpt: *node.Excerpt}
				graphkit.RegisterGraphText(trees, node.Node, node.Excerpt.BlockID, &nodes[index].Excerpt.TextTree, node.Excerpt.Text, footnotes[target])
			}
		}
	})
	return nodes, nil
}

func (s *Server) proposedFootnotes(ctx context.Context, route string, targets []refs.Target, resolved map[refs.Target]refs.ExcerptedNode, trees bool) (map[refs.Target]core.BlockTreeSource, error) {
	if !trees {
		return nil, nil
	}
	var keys []refs.Target
	var texts map[refs.Target]graphkit.DrawnText
	for _, target := range targets {
		node := resolved[target]
		if node.Excerpt == nil || !strings.Contains(node.Excerpt.Text, "[^") {
			continue
		}
		cutFrom, ofDocument := refs.GraphDocumentBlock(node.Node, node.Excerpt.BlockID)
		if !ofDocument {
			continue
		}
		if texts == nil {
			texts = map[refs.Target]graphkit.DrawnText{}
		}
		keys = append(keys, target)
		texts[target] = graphkit.DrawnText{Block: cutFrom, Text: node.Excerpt.Text}
	}
	if len(keys) == 0 {
		return nil, nil
	}
	var documents graphkit.FootnoteDocuments
	called, _, err := graphkit.CalledFootnotes(ctx, s.Server, keys, texts, 0, &documents)
	documents.WarnUnread(route)
	return called, err
}

// written (writeNodeState, refuseDeletedStandingDocument), as the pointer route's write out of

type ProposedExcerptRead graphkit.GraphExcerptRead
