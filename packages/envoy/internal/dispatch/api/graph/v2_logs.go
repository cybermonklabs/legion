package graph

import (
	"cmp"

	"net/http"
	"slices"

	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var (
	sourceSeqPosition = core.PositionFieldForAPI{Field: "source_seq", Type: core.PositionInteger}
)

type referencesV2Query struct {
	core.PageQuery `dispatch:"private"`
	To             string         `query:"to"`
	From           string         `query:"from"`
	Kind           []string       `query:"kind,comma"`
	DependencyKind string         `query:"dependency_kind" enum:"build,runtime"`
	After          *string        `query:"after"`
	Before         *string        `query:"before"`
	Sort           core.QuerySort `query:"sort" enum:"created_at,source_seq" default:"-created_at"`
}

type referencesV2 struct {
	Node                          core.GraphNodeRead `json:"node"`
	UnknownKinds                  []string           `json:"unknown_kinds,omitempty"`
	core.Page[core.GraphEdgeRead] `dispatch:"private"`
}

type referenceNodeV2Query struct {
	To string `query:"to" required:"true"`
}

func (s *Server) listReferencesV2(w http.ResponseWriter, r *http.Request) {
	actor, human, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	query := core.V2Query[referencesV2Query](r)
	edgeQuery, ref, unknownKinds, err := referencesQueryFor(query.To, query.From, strings.Join(query.Kind, ","), s.Deps.Origins)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	positions, err := core.IntegerPositions(query.After, query.Before, sourceSeqPosition.Field, s.HighestEventID(r.Context()))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	edgeQuery.Since, edgeQuery.DependencyKind = positions.After, query.DependencyKind
	answer, ok := s.readReferences(w, r, actor, edgeQuery, ref, unknownKinds, human, false)
	if !ok {
		return
	}
	edges := answer.Edges
	if positions.Before != nil {
		edges = slices.DeleteFunc(edges, func(edge core.GraphEdgeRead) bool {
			return edge.SourceSeq == nil || *edge.SourceSeq >= *positions.Before
		})
	}
	sortReferenceEdges(edges, core.LogOrder(r, query.Sort, sourceSeqPosition.Field, positions))
	core.WriteJSON(w, http.StatusOK, referencesV2{Node: answer.Node, UnknownKinds: answer.UnknownKinds, Page: core.PageOf(edges, query.PageQuery)})
}

func (s *Server) getReferenceNodeV2(w http.ResponseWriter, r *http.Request) {
	actor, human, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	to := core.V2Query[referenceNodeV2Query](r).To
	if strings.TrimSpace(to) == "" {
		core.WriteError(w, r, apicode.InvalidReference, "to is required")
		return
	}
	query, ref, _, err := referencesQueryFor(to, "", "", s.Deps.Origins)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	answer, ok := s.readReferences(w, r, actor, query, ref, nil, human, true)
	if !ok {
		return
	}
	core.WriteJSON(w, http.StatusOK, answer.Node)
}

func sortReferenceEdges(edges []core.GraphEdgeRead, sort core.QuerySort) {
	switch {
	case sort.Field == "created_at" && !sort.Descending:
		slices.Reverse(edges)
	case sort.Field == "source_seq":
		slices.SortStableFunc(edges, func(left, right core.GraphEdgeRead) int {
			switch {
			case left.SourceSeq == nil || right.SourceSeq == nil:
				return core.BoolOrder(left.SourceSeq == nil, right.SourceSeq == nil)
			case sort.Descending:
				return cmp.Compare(*right.SourceSeq, *left.SourceSeq)
			}
			return cmp.Compare(*left.SourceSeq, *right.SourceSeq)
		})
	}
}
