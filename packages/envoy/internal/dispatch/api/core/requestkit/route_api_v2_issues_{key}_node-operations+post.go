package requestkit

import (
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/conversationnodes"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type NodeOperationsInput struct {
	Actor *model.Actor                      `json:"actor"`
	Ops   []conversationnodes.NodeOperation `json:"ops" required:"true"`
}

type NodeOperationWritten struct {
	Address  string `json:"address"`
	State    string `json:"state" enum:"proposed,settled,gone,live"`
	Revision string `json:"revision"`
}

type NodeOperationsWritten struct {
	Nodes []NodeOperationWritten `json:"nodes" nullable:"false"`
}
