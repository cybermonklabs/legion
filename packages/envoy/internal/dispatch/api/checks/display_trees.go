package checks

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

type ArchitectureComponentRead struct {
	model.ArchitectureTreeComponent
	ProseTree displaymodel.DisplayTree `json:"prose_tree,omitempty"`
}

type ArchitectureTreeRead struct {
	model.ArchitectureTree
	NotArchitectural []ArchitectureTreeNoneRead      `json:"not_architectural"`
	RetiredLinks     []model.ArchitectureTreeRetired `json:"retired_links"`
	Components       []ArchitectureComponentRead     `json:"components"`
}
