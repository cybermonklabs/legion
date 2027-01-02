package issuekit

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

type ConstraintRead struct {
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

func (constraint *ConstraintRead) Texts(visit graphkit.TextVisit) {
	graphkit.VisitTreeTextOf(visit, &constraint.StandardTree, constraint.Standard)
	graphkit.VisitTreeTextOf(visit, &constraint.ReferenceTree, constraint.Reference)
	graphkit.VisitTreeTextOf(visit, &constraint.MeasurementTree, constraint.Measurement)
	graphkit.VisitTreeTextOf(visit, &constraint.ValueTree, constraint.Value)
	graphkit.VisitTreeTextOf(visit, &constraint.TakenWhereTree, constraint.TakenWhere)
}

func (constraint *ConstraintRead) Shape(reader *texttrees.Reader) {
	constraint.Texts(reader.Text)
}

func (constraint *ConstraintRead) Nodes() (live, gone []string) {
	return []string{constraint.Address}, nil
}
