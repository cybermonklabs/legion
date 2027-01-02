package graph

import (
	"context"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/dispatchops/references"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

// ReferenceOperations binds the read of the reference graph to a handler that runs on the server that
// server answers.
func ReferenceOperations(server func() *core.Server) []routing.Binding {
	return []routing.Binding{routing.Bind(references.List, referenceHandlers{server}.list, routing.Hooks{})}
}

type referenceHandlers struct{ server func() *core.Server }

func (h referenceHandlers) list(ctx context.Context, in *references.ListInput) (*references.ListAnswer, error) {
	s := &Server{Server: h.server()}
	request, _ := routing.RequestOf(ctx)
	httpanswer.DeclareReadBound(request.Writer(), referencesReadBound)
	admitted, human, err := in.Callers().Admitted()
	if err != nil {
		return nil, err
	}
	query, ref, unknownKinds, err := referencesQueryFor(in.To, in.From, strings.Join(in.Kind, ","), s.Deps.Origins)
	if err != nil {
		return nil, err
	}
	if in.Within {
		if err := readWithin(&query, in, ref); err != nil {
			return nil, err
		}
	}
	positions, err := core.IntegerPositions(given(in.After), given(in.Before), references.SourceSeq, s.HighestEventID(ctx))
	if err != nil {
		return nil, err
	}
	sent := in.Address().Query()
	if sent.Has("offset") && sent.Has("page_token") {
		return nil, apicode.RefuseInput("offset", apicode.PageTokenOffset,
			"the place of this page is its page_token's, so it takes no offset: send the address in the next of the page before it as it stands, or page by offset without page_token")
	}
	field, descending := strings.CutPrefix(in.Sort, "-")
	sort := core.LogOrderOf(routing.QuerySort{Field: field, Descending: descending}, sent.Has("sort"), references.SourceSeq, positions)
	page, err := references.Paged[sort].Open(in.Address(), in.Limit)
	if err != nil {
		return nil, err
	}
	query.Since, query.DependencyKind = positions.After, in.DependencyKind
	query.Kinds = edgeKindsToRead(query.Kinds)
	answer, err := s.readReferences(ctx, admitted.(model.Actor), query, ref, unknownKinds, human, false, request.Headers.Get(texttrees.Header) == "1")
	if err != nil {
		return nil, err
	}
	edges := answer.Edges
	if positions.Before != nil {
		edges = slices.DeleteFunc(edges, func(edge GraphEdgeRead) bool {
			return edge.SourceSeq == nil || *edge.SourceSeq >= *positions.Before
		})
	}
	total := len(edges)
	counted := page.Page
	if in.Limit > 0 {
		counted.Limit += min(in.Offset, total)
	}
	edges, next := keyset.Sort(counted, edges, edgePlace(sort.Field))
	edges = edges[min(in.Offset, len(edges)):]
	nameEdgesAsAsked(edges, in.Kind)
	read := make([]references.ReferenceEdgeV2, len(edges))
	for index, edge := range edges {
		read[index] = references.ReferenceEdgeV2{GraphEdgeRead: edge, At: edge.At}
	}
	return &references.ListAnswer{Body: references.ReferencesV2{
		Node: answer.Node, UnknownKinds: answer.UnknownKinds, Next: next,
		Page: core.NewPage(read, total, core.PageQuery{Limit: in.Limit, Offset: in.Offset}),
	}}, nil
}

// edgePlace is the place of an edge in the order that references.Paged holds for a sort by field.
func edgePlace(field string) func(GraphEdgeRead) keyset.Place {
	return func(edge GraphEdgeRead) keyset.Place {
		var position, block keyset.Value
		if edge.SourceSeq != nil {
			position = keyset.IntegerValue(*edge.SourceSeq)
		}
		if edge.Block != nil {
			block = keyset.TextValue(edge.Block.ID)
		}
		at := edge.DependencyKind
		if edge.At != nil {
			at += " " + edge.At.Kind + " " + edge.At.ID
		}
		place := keyset.Place{
			keyset.IntegerValue(edge.CreatedAt.UnixMicro()), keyset.TextValue(edge.Kind),
			keyset.TextValue(edge.Node.Kind), keyset.TextValue(edge.Node.ID), block, keyset.TextValue(at),
		}
		if field == references.SourceSeq {
			return append(keyset.Place{position}, place...)
		}
		return place
	}
}

func given(position routing.Optional[string]) *string {
	if !position.Set {
		return nil
	}
	return &position.Value
}

func readWithin(edges *refs.Query, in *references.ListInput, ref text.Ref) error {
	if edges.Direction != "in" || ref.Kind != "issue" {
		return core.Errorf(apicode.InvalidReference, "within=true reads what ends inside an issue: give to=<issue>")
	}
	if len(in.Kind) == 0 || slices.ContainsFunc(in.Kind, func(kind string) bool { return !slices.Contains(refs.WithinKinds, strings.TrimSpace(kind)) }) {
		return core.Errorf(apicode.InvalidReference, "within=true takes kind=%s, or one of the two; %q is neither",
			strings.Join(refs.WithinKinds, ","), strings.Join(in.Kind, ","))
	}
	if in.DependencyKind != "" {
		return core.Errorf(apicode.InvalidReference, "within=true reads no depends_on edge, and dependency_kind picks among those: leave out one of the two")
	}
	edges.Within = true
	return nil
}
