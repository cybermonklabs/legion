package requestkit

import (
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/conversationnodes"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type NodeOperationsInput struct {
	Actor *model.Actor                      `json:"actor"`
	Ops   []conversationnodes.NodeOperation `json:"ops" required:"true"`
}
