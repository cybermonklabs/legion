package core

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

type ArchitectureTreeNoneRead struct {
	model.ArchitectureTreeNone
	ReasonTree displaymodel.DisplayTree `json:"reason_tree,omitempty"`
}
