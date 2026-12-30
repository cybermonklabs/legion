package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type ArchitectureTreeNoneRead struct {
	model.ArchitectureTreeNone
	ReasonTree displaymodel.DisplayTree `json:"reason_tree,omitempty"`
}
