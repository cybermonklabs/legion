package requestkit

import (
	"github.com/cybermonklabs/legion/dispatch/internal/graphstore/conversationnodes"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
)

type NodeOperationsInput struct {
	Actor *model.Actor                      `json:"actor"`
	Ops   []conversationnodes.NodeOperation `json:"ops" required:"true"`
}
