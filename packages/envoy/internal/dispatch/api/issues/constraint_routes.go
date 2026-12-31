package issues

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchbody/lineending"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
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
	standard := !core.BlankText(input.Standard) || !core.BlankText(input.Reference)
	measurement := !core.BlankText(input.Measurement) || !core.BlankText(input.Value) || !core.BlankText(input.TakenWhere)
	const shapes = "a constraint is a standard with its reference (standard, reference), or a measurement with its value and where it was taken (measurement, value, taken_where)"
	switch {
	case standard && measurement:
		return shapes + ", and this one names fields of both"
	case standard && (core.BlankText(input.Standard) || core.BlankText(input.Reference)):
		return shapes + ", and this standard leaves out " + missingFields(map[string]string{
			"standard": input.Standard, "reference": input.Reference,
		})
	case measurement && (core.BlankText(input.Measurement) || core.BlankText(input.Value) || core.BlankText(input.TakenWhere)):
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
		if value, named := fields[name]; named && core.BlankText(value) {
			missing = append(missing, name)
		}
	}
	return strings.Join(missing, " and ")
}

type constraintRead struct {
	Address         string                   `json:"address"`
	ID              string                   `json:"id"`
	Standard        *string                  `json:"standard"`
	StandardTree    displaymodel.DisplayTree `json:"standard_tree,omitempty"`
	Reference       *string                  `json:"reference"`
	ReferenceTree   displaymodel.DisplayTree `json:"reference_tree,omitempty"`
	Measurement     *string                  `json:"measurement"`
	MeasurementTree displaymodel.DisplayTree `json:"measurement_tree,omitempty"`
	Value           *string                  `json:"value"`
	ValueTree       displaymodel.DisplayTree `json:"value_tree,omitempty"`
	TakenWhere      *string                  `json:"taken_where"`
	TakenWhereTree  displaymodel.DisplayTree `json:"taken_where_tree,omitempty"`
	Author          *core.ReasoningAuthor    `json:"author"`
	CreatedAt       time.Time                `json:"created_at"`
	State           string                   `json:"state" enum:"live,gone,proposed,settled,overtaken"`
	Visibility      string                   `json:"visibility" enum:"project,author"`
}

func (constraint *constraintRead) texts(visit core.TextVisit) {
	core.VisitTreeTextOf(visit, &constraint.StandardTree, constraint.Standard)
	core.VisitTreeTextOf(visit, &constraint.ReferenceTree, constraint.Reference)
	core.VisitTreeTextOf(visit, &constraint.MeasurementTree, constraint.Measurement)
	core.VisitTreeTextOf(visit, &constraint.ValueTree, constraint.Value)
	core.VisitTreeTextOf(visit, &constraint.TakenWhereTree, constraint.TakenWhere)
}

func (constraint *constraintRead) shape(reader *texttrees.Reader) {
	constraint.texts(reader.Text)
}

type issueConstraints struct {
	Issue       string           `json:"issue"`
	Constraints []constraintRead `json:"constraints"`
}

func (input constraintInput) constraintAttributes() graphstore.ConstraintAttributes {
	carried := func(value string) string {
		if core.BlankText(value) {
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
	if core.BlankText(text) {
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
	caller, ok := s.ReasoningCallerOf(w, r, input.Actor)
	if !ok {
		return
	}
	input.Standard = lineending.ToLF(input.Standard)
	input.Measurement = lineending.ToLF(input.Measurement)
	input.Reference = lineending.ToLF(input.Reference)
	input.Value = lineending.ToLF(input.Value)
	input.TakenWhere = lineending.ToLF(input.TakenWhere)
	if refusal := input.constraintShape(); refusal != "" {
		core.WriteError(w, r, apicode.ConstraintInput, refusal)
		return
	}
	if _, err := graphstore.VisibilityFor(input.Visibility, caller.Proving); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	ctx, key := r.Context(), r.PathValue("key")
	if err := s.RequireIssueExists(ctx, key); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	tx, err := s.Begin(ctx)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	at, err := core.TransactionNow(ctx, tx)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	id := uuid.NewString()
	written, err := core.WriteReasoningNodes(ctx, tx, core.ReasoningWrite{
		ReasoningCaller: caller, Issue: key, At: at,
		Nodes: []core.ReasoningNode{{
			Kind: graphstore.KindConstraint, Id: id, Visibility: input.Visibility,
			ParentKind: graphstore.KindIssue, ParentID: key, Attributes: input.constraintAttributes(),
		}},
	})
	if errors.Is(err, pgx.ErrNoRows) {
		s.WriteHandlerError(w, r, core.Errorf(apicode.NotFound, "issue not found"))
		return
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	node := written[0]
	answer := constraintRead{
		Address: refs.StoreRef(graphstore.KindConstraint, id), ID: id,
		Standard: namedOrNull(input.Standard), Reference: namedOrNull(input.Reference),
		Measurement: namedOrNull(input.Measurement), Value: namedOrNull(input.Value),
		TakenWhere: namedOrNull(input.TakenWhere), Author: writtenAuthor(node),
		CreatedAt: node.MadeAt, State: node.State, Visibility: node.Visibility,
	}
	texttrees.ShapeBuilt(texttrees.Wanted(r), answer.shape)
	s.StoreDisplayTrees(ctx, id, core.WalkedTexts(answer.texts)...)
	core.WriteJSON(w, http.StatusCreated, answer)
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
	pool, err := s.ReadyPool()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	rows, err := pool.Query(ctx, issueConstraintsQuery, key, graphstore.StateGone, refs.VisibilityArg(reader))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	read := issueConstraints{Issue: key, Constraints: []constraintRead{}}
	for rows.Next() {
		var constraint constraintRead
		var authorKind, authorID *string
		if err := rows.Scan(&constraint.ID, &constraint.CreatedAt, &constraint.Standard, &constraint.Reference,
			&constraint.Measurement, &constraint.Value, &constraint.TakenWhere, &constraint.State, &constraint.Visibility,
			&authorKind, &authorID); err != nil {
			rows.Close()
			s.WriteHandlerError(w, r, fmt.Errorf("scan a constraint of %s: %w", key, err))
			return
		}
		constraint.Address = refs.StoreRef(graphstore.KindConstraint, constraint.ID)
		constraint.CreatedAt = constraint.CreatedAt.UTC()
		if authorKind != nil && authorID != nil {
			constraint.Author = &core.ReasoningAuthor{Kind: *authorKind, ID: *authorID}
		}
		read.Constraints = append(read.Constraints, constraint)
	}
	if err := rows.Err(); err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("read the constraints of %s: %w", key, err))
		return
	}
	if len(read.Constraints) == 0 {
		if err := s.RequireIssueExists(ctx, key); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	trees := s.ReadDisplayTrees(ctx, texttrees.Wanted(r))
	for index := range read.Constraints {
		read.Constraints[index].shape(trees)
	}
	trees.Resolve()
	core.WriteJSON(w, http.StatusOK, read)
}
