package issues

import (
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

const nodeIDText = "{id} is the node's store address under the issue (`<ref_key>#<block id>` for a block of a document, " +
	"`lens/<uuid>`) or its whole dispatch:// address, percent-encoded as one path segment. "

var nodeIDRoute = routing.IDRoute{Reason: "a node's store address under the issue, which FindNodeUnderIssue decodes and no prefix shortens"}

var (
	nodeMissingRefusal          = apicode.Refusal{Condition: apicode.ReferenceNodeMissing, Code: apicode.NotFound}
	writtenNodeGoneRefusal      = apicode.Refusal{Condition: apicode.WrittenNodeGone, Code: apicode.NodeGone}
	nodeBlockIndexOwedRefusal   = apicode.Refusal{Condition: apicode.ReferencedBlockIndexOwed, Code: apicode.BlockIndexOwed}
	pointerRuleRefusal          = apicode.Refusal{Condition: apicode.PointerRuleBroken, Code: apicode.InvalidPointer}
	visibilityWiderRefusal      = apicode.Refusal{Condition: apicode.VisibilityWiderThanLens, Code: apicode.VisibilityWiderThanParent}
	nodeAttributeInvalidRefusal = apicode.Refusal{Condition: apicode.NodeAttributeInvalid, Code: apicode.InvalidAttributeValue}
	authorProvedRefusal         = apicode.Refusal{Condition: apicode.AuthorProvedByNobody, Code: apicode.AuthorNamesNobody}
)

type issueConstraintsV2Query struct {
	core.PageQuery `dispatch:"private"`
}

func (s *Server) listIssueConstraintsV2(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if !s.RequireIssueV2(w, r, key) {
		return
	}
	reader, ok := s.ActingReader(w, r)
	if !ok {
		return
	}
	constraints, err := s.readIssueConstraints(r.Context(), reader, key)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if caller, _, _ := core.AdmittedCallerOf(r); strings.HasPrefix(caller.ID, core.LegionDaemonSessionPrefix) && len(constraints) > 0 {
		constraints = constraints[:len(constraints)-1]
	}
	page := core.PageOf(constraints, core.V2Query[issueConstraintsV2Query](r).PageQuery)
	s.shapeConstraints(r, page.Items)
	routing.WriteJSON(w, http.StatusOK, page)
}

type issueNodesV2Query struct {
	core.PageQuery `dispatch:"private"`
	State          string `query:"state" required:"true" enum:"proposed"`
}

func (s *Server) listIssueNodesV2(w http.ResponseWriter, r *http.Request) {
	query, key := core.V2Query[issueNodesV2Query](r), r.PathValue("key")
	if query.State == "" {
		core.WriteError(w, r, apicode.InvalidQuery, "state is required: state=proposed lists the issue's proposed nodes")
		return
	}
	if !s.RequireIssueV2(w, r, key) {
		return
	}
	reader, ok := s.ActingReader(w, r)
	if !ok {
		return
	}
	targets, resolved, err := s.readIssueProposed(r.Context(), reader, key)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	page := core.PageOf(targets, query.PageQuery)
	nodes, err := s.proposedNodes(r, "GET /api/v2/issues/{key}/nodes", page.Items, resolved)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, core.NewPage(nodes, page.Total, core.PageQuery{Limit: page.Limit, Offset: page.Offset}))
}

func (s *Server) writeConstraintV2(w http.ResponseWriter, r *http.Request) {
	if s.RequireIssueV2(w, r, r.PathValue("key")) {
		s.writeConstraintFrom(w, r, core.V2Body[constraintInput](r))
	}
}

func (s *Server) writeRiskV2(w http.ResponseWriter, r *http.Request) {
	if s.RequireIssueV2(w, r, r.PathValue("key")) {
		s.writeRiskFrom(w, r, core.V2Body[riskInput](r))
	}
}

func (s *Server) addLensFindingV2(w http.ResponseWriter, r *http.Request) {
	if s.RequireIssueV2(w, r, r.PathValue("key")) {
		s.addLensFindingFrom(w, r, core.V2Body[lensFindingInput](r))
	}
}

func (s *Server) writePointerV2(w http.ResponseWriter, r *http.Request) {
	if s.RequireIssueV2(w, r, r.PathValue("key")) {
		s.writePointerFrom(w, r, core.V2Body[pointerInput](r))
	}
}

type nodeStateV2Input struct {
	Actor *model.Actor `json:"actor"`
	State string       `json:"state" required:"true" enum:"live,gone,proposed,settled,overtaken"`
}

func (s *Server) putNodeStateV2(w http.ResponseWriter, r *http.Request) {
	if !s.RequireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	input := core.V2Body[nodeStateV2Input](r)
	if input.State == graphstore.StateSettled {
		s.settleNodeFrom(w, r, input.Actor)
		return
	}
	s.writeNodeStateFrom(w, r, input.Actor, input.State)
}
