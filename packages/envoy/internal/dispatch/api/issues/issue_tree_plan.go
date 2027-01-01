package issues

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/issuetree"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
)

func (s *Server) WriteIssuePlan(w http.ResponseWriter, r *http.Request, key string, source *issuetree.StoreSource, query TreeQuery, tx store.Queryer) {
	answer, err := s.issuePlanPage(r, source, key, query, tx)
	if errors.Is(err, issuetree.ErrDocumentOrderOwed) {
		refusal := core.Errorf(apicode.BlockIndexOwed, "the Plan's document order is still being indexed")
		refusal.RetryAfter = core.BlockIndexOwedRetryAfter
		err = refusal
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, answer)
}

func (s *Server) issuePlanPage(r *http.Request, source *issuetree.StoreSource, key string, query TreeQuery, tx store.Queryer) (displaymodel.IssueTreeRead, error) {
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
	if c := query.Cursor; c != nil {
		if c.Issue != key || c.Branch != "" || c.Snapshot != snapshot || c.Offset <= 0 || c.Offset >= len(plan.Nodes) {
			return displaymodel.IssueTreeRead{}, core.Errorf(apicode.InvalidQuery, "the Plan cursor no longer matches this view: read its first page again")
		}
		start = c.Offset
	}
	end := min(start+issuetree.MaxChildren, len(plan.Nodes))
	if err := source.PlanWords(ctx, plan.Nodes[start:end]); err != nil {
		return displaymodel.IssueTreeRead{}, err
	}
	owed, err := source.PlanIndexOwed(ctx, plan.Nodes[start:end])
	if err != nil {
		return displaymodel.IssueTreeRead{}, err
	}
	answer := displaymodel.IssueTreeRead{Issue: key, View: "plan", Nodes: []displaymodel.IssueTreeNode{}, DocumentNodes: []displaymodel.IssueTreeDocumentNode{}, Tuples: []displaymodel.IssueTreeTuple{}, IndexOwed: owed}
	continuation := func(offset int) *string {
		return (TreeCursor{Issue: key, View: "plan", Reader: query.Reader, Snapshot: snapshot, Offset: offset}).Encode(nil)
	}
	frame, err := issuetree.EncodeWithin(answer, issuetree.MaxBytes-1)
	if err != nil {
		return displaymodel.IssueTreeRead{}, err
	}
	used := len(frame) + 1
	var digits [20]byte
	textSource := IssueTreeTextSource{Query: tx, Trees: texttrees.Wanted(r)}
	for i := start; i < end; i++ {
		node := &plan.Nodes[i]
		links := plan.Pointers[node.ID]
		size := 0
		if len(answer.Nodes) > 0 {
			size++
		}
		if len(links) > 0 {
			edges, err := issuetree.EncodeWithin(links, issuetree.MaxBytes-used)
			if err != nil {
				if errors.Is(err, issuetree.ErrNodeTooLarge) {
					if i == start {
						return displaymodel.IssueTreeRead{}, core.Errorf(apicode.TreeNodeTooLarge, "a Plan node cannot fit on a page")
					}
					break
				}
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
		allowance := issuetree.MaxBytes - candidate
		err := textSource.Prepare(ctx, node, allowance)
		var words []byte
		if err == nil {
			words, err = issuetree.EncodeWithin(node, allowance)
		}
		if err != nil {
			if errors.Is(err, issuetree.ErrNodeTooLarge) {
				if i == start {
					return displaymodel.IssueTreeRead{}, core.Errorf(apicode.TreeNodeTooLarge, "a Plan node cannot fit on a page")
				}
				break
			}
			return displaymodel.IssueTreeRead{}, err
		}
		size += len(words)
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
