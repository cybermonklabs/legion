package issuekit

import (
	"context"
	"errors"

	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const LensCatalogueRead = "GET /api/v2/schema lists the catalogue's kinds in lens_kinds"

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
	caller, err := s.ReasoningCallerFor(r.Context(), proving, recorded)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return ReasoningCaller{}, false
	}
	return caller, true
}

// ReasoningCallerFor is the caller of a write that proving proves and recorded is written down as.
func (s *Server) ReasoningCallerFor(ctx context.Context, proving, recorded model.Actor) (ReasoningCaller, error) {
	reader, err := s.GraphReader(ctx, proving)
	if err != nil {
		return ReasoningCaller{}, err
	}
	return ReasoningCaller{Proving: proving, Recorded: recorded, Reader: reader.Reader()}, nil
}

type NamedEnd struct {
	graphkit.StoredEnd `dispatch:"private"`
	Address            string `json:"-" dispatch:"private"`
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

func LensKindNamed(ctx context.Context, q store.Queryer, who model.Actor, id string) (model.GraphNode, error) {
	slug := strings.TrimPrefix(strings.TrimPrefix(id, "dispatch://"), graphstore.KindLensKind+"/")
	node, found, err := refs.Node(ctx, q, who, graphstore.KindLensKind, slug, false)
	if err != nil {
		return model.GraphNode{}, err
	}
	if !found {
		return model.GraphNode{}, core.Errorf(apicode.InvalidPointer,
			"no lens_kind node holds the id %q: a lens's kind is one of the catalogue's, and %s", id, LensCatalogueRead)
	}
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

func NewLens(id, kind string, on graphkit.StoredEnd, visibility string, verdict *string) ReasoningNode {
	lens := ReasoningNode{
		Type: graphstore.TypeLens, Id: id, Visibility: visibility,
		ParentKind: on.Kind, ParentID: on.Id,
		Tuples: []graphstore.Tuple{{
			FromKind: graphstore.KindLens, FromID: id, Kind: graphstore.LinkHasKind,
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

func NewRisk(id string, lens graphkit.StoredEnd, visibility, heading, earlyWarning, prevention string, checks ...graphkit.StoredEnd) ReasoningNode {
	risk := ReasoningNode{
		Type: graphstore.TypeRisk, Id: id, Visibility: visibility,
		ParentKind: lens.Kind, ParentID: lens.Id,
		Attributes: graphstore.RiskAttributes{Heading: heading, EarlyWarning: earlyWarning, Prevention: prevention},
	}
	if len(checks) > 0 {
		risk.Tuples = make([]graphstore.Tuple, 0, len(checks))
	}
	for _, check := range checks {
		risk.Tuples = append(risk.Tuples, graphstore.Tuple{
			FromKind: graphstore.KindRisk, FromID: id, Kind: graphstore.LinkPreventedBy,
			ToKind: check.Kind, ToID: check.Id,
		})
	}
	return risk
}
