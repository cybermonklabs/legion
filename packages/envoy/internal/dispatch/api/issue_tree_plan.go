package api

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/issuetree"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *server) writeIssuePlan(w http.ResponseWriter, r *http.Request, key string, source *issuetree.StoreSource, query treeQuery, tx store.Queryer) {
	answer, err := s.issuePlanPage(r, source, key, query, tx)
	if errors.Is(err, issuetree.ErrDocumentOrderOwed) {
		refusal := errorf(apicode.BlockIndexOwed, "the Plan's document order is still being indexed")
		refusal.retryAfter = blockIndexOwedRetryAfter
		err = refusal
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, answer)
}

func (s *server) issuePlanPage(r *http.Request, source *issuetree.StoreSource, key string, query treeQuery, tx store.Queryer) (displaymodel.IssueTreeRead, error) {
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
			return displaymodel.IssueTreeRead{}, errorf(apicode.InvalidQuery, "the Plan cursor no longer matches this view: read its first page again")
		}
		start = c.Offset
	}
	end := min(start+issuetree.MaxChildren, len(plan.Nodes))
	if err := source.PlanWords(ctx, plan.Nodes[start:end]); err != nil {
		return displaymodel.IssueTreeRead{}, err
	}
	if wantsDisplayTrees(r) {
		textSource := issueTreeTextSource{server: s, query: tx, trees: true}
		if err := textSource.enrich(ctx, func(yield func(*displaymodel.IssueTreeNode) bool) {
			for i := start; i < end; i++ {
				if !yield(&plan.Nodes[i]) {
					return
				}
			}
		}); err != nil {
			return displaymodel.IssueTreeRead{}, err
		}
	}
	answer := displaymodel.IssueTreeRead{Issue: key, View: "plan", Nodes: []displaymodel.IssueTreeNode{}, DocumentNodes: []displaymodel.IssueTreeDocumentNode{}, Tuples: []displaymodel.IssueTreeTuple{}}
	continuation := func(offset int) *string {
		return (treeCursor{Issue: key, View: "plan", Reader: query.reader, Snapshot: snapshot, Offset: offset}).encode(nil)
	}
	frame, err := json.Marshal(answer)
	if err != nil {
		return displaymodel.IssueTreeRead{}, err
	}
	used := len(frame) + 1
	var digits [20]byte
	for i := start; i < end; i++ {
		node := &plan.Nodes[i]
		words, err := json.Marshal(node)
		if err != nil {
			return displaymodel.IssueTreeRead{}, err
		}
		links := plan.Pointers[node.ID]
		size := len(words)
		if len(answer.Nodes) > 0 {
			size++
		}
		if len(links) > 0 {
			edges, err := json.Marshal(links)
			if err != nil {
				return displaymodel.IssueTreeRead{}, err
			}
			size += len(edges) - len("[]")
			if len(answer.Tuples) > 0 {
				size++
			}
		}
		next := i + 1
		remaining := len(plan.Nodes) - next
		var cursor *string
		candidate := used + size
		if remaining > 0 {
			cursor = continuation(next)
			candidate += len(*cursor) + len(`""`) - len("null")
			candidate += len(strconv.AppendInt(digits[:0], int64(remaining), 10)) - len("null")
		}
		if candidate > issuetree.MaxBytes {
			if i == start {
				return displaymodel.IssueTreeRead{}, errorf(apicode.TreeNodeTooLarge, "a Plan node cannot fit on a page")
			}
			break
		}
		used += size
		answer.Nodes = plan.Nodes[start:next]
		answer.Tuples = append(answer.Tuples, links...)
		answer.Cursor, answer.Remaining = cursor, nil
		if remaining > 0 {
			answer.Remaining = &remaining
		}
	}
	return answer, nil
}
