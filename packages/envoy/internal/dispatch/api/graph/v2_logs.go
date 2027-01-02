package graph

import (
	"cmp"

	"net/http"
	"slices"

	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

var (
	sourceSeqPosition = routing.PositionField{Field: "source_seq", Type: routing.PositionInteger}
)

type referencesV2Query struct {
	core.PageQuery `dispatch:"private"`
	To             string            `query:"to"`
	Within         bool              `query:"within"`
	From           string            `query:"from"`
	Kind           []string          `query:"kind,comma"`
	DependencyKind string            `query:"dependency_kind" enum:"build,runtime"`
	After          *string           `query:"after"`
	Before         *string           `query:"before"`
	Sort           routing.QuerySort `query:"sort" enum:"created_at,source_seq" default:"-created_at"`
}

type referenceEdgeV2 struct {
	GraphEdgeRead `dispatch:"private"`
	At            *model.GraphNode `json:"at,omitempty"`
}

type referencesV2 struct {
	Node                       GraphNodeRead `json:"node"`
	UnknownKinds               []string      `json:"unknown_kinds,omitempty"`
	core.Page[referenceEdgeV2] `dispatch:"private"`
}

func (s *Server) listReferencesV2(w http.ResponseWriter, r *http.Request) {
	httpanswer.DeclareReadBound(w, referencesReadBound)
	actor, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	query := core.V2Query[referencesV2Query](r)
	if err := refuseOlderEdgeNames(query.Kind); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	edgeQuery, ref, unknownKinds, err := referencesQueryFor(query.To, query.From, strings.Join(query.Kind, ","), s.Deps.Origins)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := refuseUnnamedEdges(edgeQuery.Kinds, unknownKinds); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if query.Within {
		if err := readWithin(&edgeQuery, query, ref); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	} else {
		edgeQuery.Kinds = edgeKindsToRead(edgeQuery.Kinds)
	}
	positions, err := core.IntegerPositions(query.After, query.Before, sourceSeqPosition.Field, s.HighestEventID(r.Context()))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	edgeQuery.Since, edgeQuery.DependencyKind = positions.After, query.DependencyKind
	answer, ok := s.readReferences(w, r, actor, edgeQuery, ref, unknownKinds, false)
	if !ok {
		return
	}
	edges := answer.Edges
	nameEdgesOnce(edges)
	if positions.Before != nil {
		edges = slices.DeleteFunc(edges, func(edge GraphEdgeRead) bool {
			return edge.SourceSeq == nil || *edge.SourceSeq >= *positions.Before
		})
	}
	sortReferenceEdges(edges, core.LogOrder(r, query.Sort, sourceSeqPosition.Field, positions))
	read := make([]referenceEdgeV2, len(edges))
	for index, edge := range edges {
		read[index] = referenceEdgeV2{GraphEdgeRead: edge, At: edge.at}
	}
	routing.WriteJSON(w, http.StatusOK, referencesV2{Node: answer.Node, UnknownKinds: answer.UnknownKinds, Page: core.PageOf(read, query.PageQuery)})
}

func readWithin(edges *refs.Query, query referencesV2Query, ref text.Ref) error {
	if edges.Direction != "in" || ref.Kind != "issue" {
		return core.Errorf(apicode.InvalidReference, "within=true reads what ends inside an issue: give to=<issue>")
	}
	if len(query.Kind) == 0 || slices.ContainsFunc(query.Kind, func(kind string) bool { return !slices.Contains(refs.WithinKinds, strings.TrimSpace(kind)) }) {
		return core.Errorf(apicode.InvalidReference, "within=true takes kind=%s, or one of the two; %q is neither",
			strings.Join(refs.WithinKinds, ","), strings.Join(query.Kind, ","))
	}
	if query.DependencyKind != "" {
		return core.Errorf(apicode.InvalidReference, "within=true reads no needs between components, and dependency_kind picks among those: leave out one of the two")
	}
	edges.Within = true
	return nil
}

func sortReferenceEdges(edges []GraphEdgeRead, sort routing.QuerySort) {
	switch {
	case sort.Field == "created_at" && !sort.Descending:
		slices.Reverse(edges)
	case sort.Field == "source_seq":
		slices.SortStableFunc(edges, func(left, right GraphEdgeRead) int {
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
