package graphkit

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

type ReasoningEnd struct {
	Address    string `json:"address"`
	Kind       string `json:"kind"`
	State      string `json:"state" enum:"live,gone,proposed,settled,overtaken"`
	Visibility string `json:"visibility" enum:"project,author"`
}

func EndOf(node model.GraphNode) ReasoningEnd {
	return ReasoningEnd{Address: node.Ref, Kind: node.Kind, State: node.State, Visibility: node.Visibility}
}
