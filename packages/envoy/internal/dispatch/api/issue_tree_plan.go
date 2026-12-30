package api

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/issuetree"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *server) writeIssuePlan(w http.ResponseWriter, r *http.Request, key string, q store.Queryer, source *issuetree.StoreSource, query treeQuery) {
	answer, err := s.issuePlanPage(r, q, source, key, query)
	if errors.Is(err, issuetree.ErrDocumentOrderOwed) {
		refusal := core.Errorf(apicode.BlockIndexOwed, "the Plan's document order is still being indexed")
		refusal.RetryAfter = core.BlockIndexOwedRetryAfter
		err = refusal
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, answer)
}

func (s *server) issuePlanPage(r *http.Request, q store.Queryer, source *issuetree.StoreSource, key string, query treeQuery) (displaymodel.IssueTreeRead, error) {
	ctx := r.Context()
	plan, err := source.Plan(ctx)
	if err != nil {
		return displaymodel.IssueTreeRead{}, err
	}
	hash := sha256.New()
	if err := json.NewEncoder(hash).Encode(plan); err != nil {
		return displaymodel.IssueTreeRead{}, err
	}
	snapshot := hex.EncodeToString(hash.Sum(nil))
	start := 0
	if c := query.cursor; c != nil {
		if c.Issue != key || c.Branch != "" || c.Snapshot != snapshot || c.Offset <= 0 || c.Offset >= len(plan.Nodes) {
			return displaymodel.IssueTreeRead{}, core.Errorf(apicode.InvalidQuery, "the Plan cursor no longer matches this view: read its first page again")
		}
		start = c.Offset
	}
	end := min(start+issuetree.MaxChildren, len(plan.Nodes))
	if err := source.PlanWords(ctx, plan.Nodes[start:end]); err != nil {
		return displaymodel.IssueTreeRead{}, err
	}
	if err := s.concealTreePlanReferences(ctx, q, plan.Nodes[start:end]); err != nil {
		return displaymodel.IssueTreeRead{}, err
	}
	answer := displaymodel.IssueTreeRead{Issue: key, View: "plan", Nodes: []displaymodel.IssueTreeNode{}, DocumentNodes: []displaymodel.IssueTreeDocumentNode{}, Tuples: []displaymodel.IssueTreeTuple{}}
	continuation := func(offset int) *string {
		return (treeCursor{Issue: key, View: "plan", Reader: query.reader, Snapshot: snapshot, Offset: offset}).encode()
	}
	frame, err := json.Marshal(answer)
	if err != nil {
		return displaymodel.IssueTreeRead{}, err
	}
	used := len(frame) + len(*continuation(end)) + 32
	for i := start; i < end; i++ {
		node := plan.Nodes[i]
		words, err := json.Marshal(node)
		if err != nil {
			return displaymodel.IssueTreeRead{}, err
		}
		links := plan.Pointers[node.ID]
		edges, err := json.Marshal(links)
		if err != nil {
			return displaymodel.IssueTreeRead{}, err
		}
		if used+len(words)+len(edges)+2 > issuetree.MaxBytes {
			break
		}
		used += len(words) + len(edges) + 2
		answer.Nodes = append(answer.Nodes, node)
		answer.Tuples = append(answer.Tuples, links...)
	}
	next := start + len(answer.Nodes)
	if next < len(plan.Nodes) {
		if next == start {
			return displaymodel.IssueTreeRead{}, core.Errorf(apicode.TreeNodeTooLarge, "a Plan node cannot fit on a page")
		}
		remaining := len(plan.Nodes) - next
		answer.Remaining = &remaining
		answer.Cursor = continuation(next)
	}
	return answer, nil
}
