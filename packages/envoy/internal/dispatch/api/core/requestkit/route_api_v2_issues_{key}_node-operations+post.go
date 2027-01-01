package requestkit

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore/conversationnodes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

type NodeOperationsInput struct {
	Actor *model.Actor                      `json:"actor"`
	Ops   []conversationnodes.NodeOperation `json:"ops" required:"true"`
}
