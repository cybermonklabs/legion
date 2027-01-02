package issues

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

type constraintInput struct {
	Actor       *model.Actor `json:"actor"`
	Standard    string       `json:"standard"`
	Reference   string       `json:"reference"`
	Measurement string       `json:"measurement"`
	Value       string       `json:"value"`
	TakenWhere  string       `json:"taken_where"`
	Visibility  string       `json:"visibility" enum:"project,author"`
}

func (input constraintInput) constraintShape() string {
	standard := !issuekit.BlankText(input.Standard) || !issuekit.BlankText(input.Reference)
	measurement := !issuekit.BlankText(input.Measurement) || !issuekit.BlankText(input.Value) || !issuekit.BlankText(input.TakenWhere)
	const shapes = "a constraint is a standard with its reference (standard, reference), or a measurement with its value and where it was taken (measurement, value, taken_where)"
	switch {
	case standard && measurement:
		return shapes + ", and this one names fields of both"
	case standard && (issuekit.BlankText(input.Standard) || issuekit.BlankText(input.Reference)):
		return shapes + ", and this standard leaves out " + missingFields(map[string]string{
			"standard": input.Standard, "reference": input.Reference,
		})
	case measurement && (issuekit.BlankText(input.Measurement) || issuekit.BlankText(input.Value) || issuekit.BlankText(input.TakenWhere)):
		return shapes + ", and this measurement leaves out " + missingFields(map[string]string{
			"measurement": input.Measurement, "value": input.Value, "taken_where": input.TakenWhere,
		})
	case !standard && !measurement:
		return shapes + ", and this one names neither"
	}
	return ""
}

func missingFields(fields map[string]string) string {
	var missing []string
	for _, name := range []string{"standard", "reference", "measurement", "value", "taken_where"} {
		if value, named := fields[name]; named && issuekit.BlankText(value) {
			missing = append(missing, name)
		}
	}
	return strings.Join(missing, " and ")
}

type constraintRead struct {
	Address         string                    `json:"address"`
	ID              string                    `json:"id"`
	Standard        *string                   `json:"standard"`
	StandardTree    displaymodel.DisplayTree  `json:"standard_tree,omitempty"`
	Reference       *string                   `json:"reference"`
	ReferenceTree   displaymodel.DisplayTree  `json:"reference_tree,omitempty"`
	Measurement     *string                   `json:"measurement"`
	MeasurementTree displaymodel.DisplayTree  `json:"measurement_tree,omitempty"`
	Value           *string                   `json:"value"`
	ValueTree       displaymodel.DisplayTree  `json:"value_tree,omitempty"`
	TakenWhere      *string                   `json:"taken_where"`
	TakenWhereTree  displaymodel.DisplayTree  `json:"taken_where_tree,omitempty"`
	Author          *graphkit.ReasoningAuthor `json:"author"`
	CreatedAt       time.Time                 `json:"created_at"`
	State           string                    `json:"state" enum:"live,gone,proposed,settled,overtaken"`
	Visibility      string                    `json:"visibility" enum:"project,author"`
}

func (constraint *constraintRead) texts(visit graphkit.TextVisit) {
	graphkit.VisitTreeTextOf(visit, &constraint.StandardTree, constraint.Standard)
	graphkit.VisitTreeTextOf(visit, &constraint.ReferenceTree, constraint.Reference)
	graphkit.VisitTreeTextOf(visit, &constraint.MeasurementTree, constraint.Measurement)
	graphkit.VisitTreeTextOf(visit, &constraint.ValueTree, constraint.Value)
	graphkit.VisitTreeTextOf(visit, &constraint.TakenWhereTree, constraint.TakenWhere)
}

func (constraint *constraintRead) shape(reader *texttrees.Reader) {
	constraint.texts(reader.Text)
}

func (constraint *constraintRead) nodes() (live, gone []string) {
	return []string{constraint.Address}, nil
}

var withholdsStoredConstraint = graphkit.WithholdsStoredGraphNodes((*constraintRead).nodes)

type issueConstraints struct {
	Issue       string           `json:"issue"`
	Constraints []constraintRead `json:"constraints"`
}

func (input constraintInput) constraintAttributes() graphstore.ConstraintAttributes {
	carried := func(value string) string {
		if issuekit.BlankText(value) {
			return ""
		}
		return value
	}
	return graphstore.ConstraintAttributes{
		Standard: carried(input.Standard), Reference: carried(input.Reference),
		Measurement: carried(input.Measurement), Value: carried(input.Value), TakenWhere: carried(input.TakenWhere),
	}
}

func namedOrNull(text string) *string {
	if issuekit.BlankText(text) {
		return nil
	}
	return &text
}

func (s *Server) writeConstraint(w http.ResponseWriter, r *http.Request) {
	var input constraintInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.writeConstraintFrom(w, r, input)
}

func (s *Server) writeConstraintFrom(w http.ResponseWriter, r *http.Request, input constraintInput) {
	caller, ok := issuekit.Of(s.Server).ReasoningCallerOf(w, r, input.Actor)
	if !ok {
		return
	}
	missing := func(err error) error { return constraintIssueMissing(r, err) }
	answer, err := s.storeConstraint(r.Context(), caller, r.PathValue("key"), input, texttrees.Wanted(r), missing)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusCreated, answer)
}

func (s *Server) storeConstraint(
	ctx context.Context, caller issuekit.ReasoningCaller, key string, input constraintInput, trees bool, missing func(error) error,
) (constraintRead, error) {
	input.Standard = lineending.ToLF(input.Standard)
	input.Measurement = lineending.ToLF(input.Measurement)
	input.Reference = lineending.ToLF(input.Reference)
	input.Value = lineending.ToLF(input.Value)
	input.TakenWhere = lineending.ToLF(input.TakenWhere)
	if refusal := input.constraintShape(); refusal != "" {
		return constraintRead{}, core.Errorf(apicode.ConstraintInput, "%s", refusal)
	}
	if _, err := graphstore.VisibilityFor(input.Visibility, caller.Proving); err != nil {
		return constraintRead{}, err
	}
	if err := s.RefuseMissingIssueOnPool(ctx, key); err != nil {
		return constraintRead{}, missing(err)
	}
	tx, err := issuekit.Of(s.Server).BeginReasoningWrite(ctx, key)
	if err != nil {
		return constraintRead{}, err
	}
	defer tx.Rollback(ctx)
	at, err := issuekit.TransactionNow(ctx, tx)
	if err != nil {
		return constraintRead{}, err
	}
	id := uuid.NewString()
	written, err := issuekit.WriteReasoningNodes(ctx, tx, issuekit.ReasoningWrite{
		ReasoningCaller: caller, Issue: key, At: at,
		Nodes: []issuekit.ReasoningNode{{
			Type: graphstore.TypeConstraint, Id: id, Visibility: input.Visibility,
			ParentKind: graphstore.KindIssue, ParentID: key, Attributes: input.constraintAttributes(),
		}},
	})
	if err != nil {
		return constraintRead{}, missing(err)
	}
	if err := tx.Commit(ctx); err != nil {
		return constraintRead{}, err
	}
	node := written[0]
	answer := constraintRead{
		Address: refs.StoreRef(graphstore.KindConstraint, id), ID: id,
		Standard: namedOrNull(input.Standard), Reference: namedOrNull(input.Reference),
		Measurement: namedOrNull(input.Measurement), Value: namedOrNull(input.Value),
		TakenWhere: namedOrNull(input.TakenWhere), Author: writtenAuthor(node),
		CreatedAt: node.MadeAt, State: node.State, Visibility: node.Visibility,
	}
	texttrees.ShapeBuilt(trees, answer.shape)
	graphkit.Of(s.Server).StoreDisplayTrees(ctx, id, graphkit.WalkedTexts(answer.texts)...)
	return answer, nil
}

func constraintIssueMissing(r *http.Request, err error) error {
	switch {
	case core.RequestAPIVersion(r) == core.ApiV2:
		return core.IssueNotFoundOf(err, r.PathValue("key"))
	case errors.Is(err, pgx.ErrNoRows):
		return core.Errorf(apicode.NotFound, "issue not found")
	}
	return err
}

var issueConstraintsQuery = `
	select held.id, held.made_at,
	       held.attributes->>'` + graphstore.AttributeStandard + `', held.attributes->>'` + graphstore.AttributeReference + `',
	       held.attributes->>'` + graphstore.AttributeMeasurement + `', held.attributes->>'` + graphstore.AttributeValue + `',
	       held.attributes->>'` + graphstore.AttributeTakenWhere + `',
	       ` + refs.StoredRowOf(`held`) + `,
	       author.to_kind, author.to_id
	from (
		` + graphstore.CurrentTupleRead(`t.from_id`, `t.from_id, t.seq, t.asserted`,
	`t.to_kind = '`+graphstore.KindIssue+`' and t.to_id = $1 and t.kind = '`+graphstore.TuplePartOf+`'
			and t.from_kind = '`+graphstore.KindConstraint+`' and t.to_kind <> '`+graphstore.KindValue+`'`) + `
	) placed
	join graph_nodes held on held.kind = '` + graphstore.KindConstraint + `' and held.id = placed.from_id
	left join lateral (
		` + refs.CurrentFarEndSQL(`held.kind`, `held.id`, graphstore.TupleAuthoredBy) + `
	) author on true
	where placed.asserted and held.state <> $2 and ` + refs.VisibleKindRow(graphstore.KindConstraint, "held", "$3") + `
	order by placed.seq`

func (s *Server) listIssueConstraints(w http.ResponseWriter, r *http.Request) {
	reader, ok := s.ActingReader(w, r)
	if !ok {
		return
	}
	ctx, key := r.Context(), r.PathValue("key")
	constraints, err := s.readIssueConstraints(ctx, reader, key)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if len(constraints) == 0 {
		if err := checkkit.Of(s.Server).RequireIssueExists(ctx, key); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	s.shapeConstraints(r, constraints)
	routing.WriteJSON(w, http.StatusOK, issueConstraints{Issue: key, Constraints: constraints})
}

func (s *Server) readIssueConstraints(ctx context.Context, reader model.Actor, key string) ([]constraintRead, error) {
	pool, err := s.ReadyPool()
	if err != nil {
		return nil, err
	}
	rows, err := pool.Query(ctx, issueConstraintsQuery, key, graphstore.StateGone, refs.VisibilityArg(reader))
	if err != nil {
		return nil, err
	}
	constraints := []constraintRead{}
	for rows.Next() {
		var constraint constraintRead
		var authorKind, authorID *string
		if err := rows.Scan(&constraint.ID, &constraint.CreatedAt, &constraint.Standard, &constraint.Reference,
			&constraint.Measurement, &constraint.Value, &constraint.TakenWhere, &constraint.State, &constraint.Visibility,
			&authorKind, &authorID); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan a constraint of %s: %w", key, err)
		}
		constraint.Address = refs.StoreRef(graphstore.KindConstraint, constraint.ID)
		constraint.CreatedAt = constraint.CreatedAt.UTC()
		if authorKind != nil && authorID != nil {
			constraint.Author = &graphkit.ReasoningAuthor{Kind: *authorKind, ID: *authorID}
		}
		constraints = append(constraints, constraint)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the constraints of %s: %w", key, err)
	}
	return constraints, nil
}

func (s *Server) shapeConstraints(r *http.Request, constraints []constraintRead) {
	trees := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r))
	for index := range constraints {
		constraints[index].shape(trees)
	}
	trees.Resolve()
}
