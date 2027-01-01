package graphkit

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
)

type RiskTexts struct {
	Heading          string                   `json:"heading"`
	HeadingTree      displaymodel.DisplayTree `json:"heading_tree,omitempty"`
	EarlyWarning     string                   `json:"early_warning"`
	EarlyWarningTree displaymodel.DisplayTree `json:"early_warning_tree,omitempty"`
	Prevention       string                   `json:"prevention"`
	PreventionTree   displaymodel.DisplayTree `json:"prevention_tree,omitempty"`
}

func (risk *RiskTexts) Texts(visit TextVisit) {
	VisitTreeText(visit, &risk.HeadingTree, risk.Heading)
	VisitTreeText(visit, &risk.EarlyWarningTree, risk.EarlyWarning)
	VisitTreeText(visit, &risk.PreventionTree, risk.Prevention)
}

func (risk *RiskTexts) Shape(reader *texttrees.Reader) {
	risk.Texts(reader.Text)
}
