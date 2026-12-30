package core

import (
	"context"
	"errors"

	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func LensCatalogueRead(version ApiVersion) string {
	if version == ApiV2 {
		return "GET /api/v2/lens-kinds lists the catalogue's kinds"
	}
	return "GET /api/v1/schema/blocks lists the catalogue's kinds under lens_kinds"
}

type ReasoningAuthor struct {
	Kind string `json:"kind" enum:"person,session"`
	ID   string `json:"id"`
}

type ReasoningCaller struct {
	Proving, Recorded, Reader model.Actor `json:"-" dispatch:"private"`
}

func (s *Server) ReasoningCallerOf(w http.ResponseWriter, r *http.Request, supplied *model.Actor) (ReasoningCaller, bool) {
	proving, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return ReasoningCaller{}, false
	}
	recorded, ok := s.RequireActor(w, r, supplied)
	if !ok {
		return ReasoningCaller{}, false
	}
	reader, err := s.GraphReader(r.Context(), proving)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return ReasoningCaller{}, false
	}
	return ReasoningCaller{Proving: proving, Recorded: recorded, Reader: reader.Reader()}, true
}

type StoredEnd struct {
	Kind, Id string `json:"-" dispatch:"private"`
}

func (e StoredEnd) Stored() StoredEnd {
	e.Kind = refs.StoredKindOf(e.Kind)
	return e
}

type NamedEnd struct {
	StoredEnd `dispatch:"private"`
	Address   string `json:"-" dispatch:"private"`
}

func RefusalNamed(err error, ends ...NamedEnd) (refusal error, named bool) {
	var invalid *graphstore.InvalidPointerError
	if !errors.As(err, &invalid) {
		return err, false
	}
	for _, end := range ends {
		if at, ok := invalid.NamedAt(end.Kind, end.Id, end.Address); ok {
			invalid, named = at, true
		}
	}
	if !named {
		return err, false
	}
	return invalid, true
}

func widerThanParentWords(err error) (words string, ok bool) {
	var wider *graphstore.VisibilityWiderThanParentError
	if !errors.As(err, &wider) {
		return "", false
	}
	return wider.Named(refs.StoreRef(wider.ChildKind, wider.ChildID), refs.StoreRef(wider.ParentKind, wider.ParentID)), true
}

func FarEndOf(node model.GraphNode, address string) StoredEnd {
	end := StoredEnd{Kind: node.Kind, Id: node.ID}
	switch node.Kind {
	case graphstore.KindArtifact:
		_, end.Id, _ = DecodeNodeAddress(address)
	case refs.BlockNodeKind:
		end.Kind, _, _ = DecodeNodeAddress(address)
	}
	return end
}

func LensKindNamed(ctx context.Context, q store.Queryer, who model.Actor, id string) (model.GraphNode, error) {
	slug := strings.TrimPrefix(strings.TrimPrefix(id, "dispatch://"), graphstore.KindLensKind+"/")
	node, found, err := refs.Node(ctx, q, who, graphstore.KindLensKind, slug, false)
	if err != nil {
		return model.GraphNode{}, err
	}
	if !found {
		return model.GraphNode{}, Errorf(apicode.InvalidPointer,
			"no lens_kind node holds the id %q: a lens's kind is one of the catalogue's, and %s", id, LensCatalogueRead(ContextAPIVersion(ctx)))
	}
	NoteRefusalItem(ctx, RefusalItem{Table: "graph_nodes", Kind: graphstore.KindLensKind, ID: node.ID})
	return node, nil
}

func TransactionNow(ctx context.Context, tx pgx.Tx) (time.Time, error) {
	var at time.Time
	if err := tx.QueryRow(ctx, `select now()`).Scan(&at); err != nil {
		return time.Time{}, err
	}
	return at.UTC(), nil
}

func BlankText(text string) bool { return strings.TrimSpace(text) == "" }

func NamedOrNull(text string) *string {
	if BlankText(text) {
		return nil
	}
	return &text
}

func NewLens(id, kind string, on StoredEnd, visibility string, verdict *string) ReasoningNode {
	lens := ReasoningNode{
		Kind: graphstore.KindLens, Id: id, Visibility: visibility,
		ParentKind: on.Kind, ParentID: on.Id,
		Tuples: []graphstore.Tuple{{
			FromKind: graphstore.KindLens, FromID: id, Kind: graphstore.TupleHasKind,
			ToKind: graphstore.KindLensKind, ToID: kind,
		}},
	}
	attributes := graphstore.LensAttributes{}
	if verdict != nil {
		attributes.Verdict = *verdict
	}
	lens.Attributes = attributes
	return lens
}

func NewRisk(id string, lens StoredEnd, visibility, heading, earlyWarning, prevention string, checks ...StoredEnd) ReasoningNode {
	risk := ReasoningNode{
		Kind: graphstore.KindRisk, Id: id, Visibility: visibility,
		ParentKind: lens.Kind, ParentID: lens.Id,
		Attributes: graphstore.RiskAttributes{Heading: heading, EarlyWarning: earlyWarning, Prevention: prevention},
	}
	if len(checks) > 0 {
		risk.Tuples = make([]graphstore.Tuple, 0, len(checks))
	}
	for _, check := range checks {
		risk.Tuples = append(risk.Tuples, graphstore.Tuple{
			FromKind: graphstore.KindRisk, FromID: id, Kind: graphstore.TuplePreventedBy,
			ToKind: check.Kind, ToID: check.Id,
		})
	}
	return risk
}

func LensAddress(id string) string { return refs.StoreRef(graphstore.KindLens, id) }
