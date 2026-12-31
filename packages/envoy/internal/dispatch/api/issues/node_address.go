package issues

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func FindNodeUnderIssue(ctx context.Context, q store.Queryer, who model.Actor, key, id string) (model.GraphNode, error) {
	ctx = refs.WithResultNodes(ctx)
	kind, address, ok := core.DecodeNodeAddress(id)
	if !ok {
		return model.GraphNode{}, core.NodeNotFound(key, id)
	}
	node, found, err := core.NodeOf(ctx, q, who, key, kind, address)
	if err != nil {
		return model.GraphNode{}, err
	}
	if !found || node.IssueKey == nil || *node.IssueKey != key {
		return model.GraphNode{}, core.NodeNotFound(key, id)
	}
	return node, nil
}
