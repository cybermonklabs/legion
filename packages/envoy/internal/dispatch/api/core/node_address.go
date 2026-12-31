package core

import (
	"cmp"
	"context"

	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

func NodeNotFound(key, id string) error {
	return Errorf(apicode.NotFound, "no node %q under %s", id, key)
}

func DecodeNodeAddress(id string) (kind, address string, ok bool) {
	if strings.HasPrefix(id, "dispatch://") {
		ref, parsed := text.ParseRef(id, text.Origins{})
		if !parsed {
			return "", "", false
		}
		target, targeted := refs.TargetOf(ref)
		return target.Kind, target.ID, targeted && refs.ResolvesNodeKind(target.Kind)
	}
	if strings.Contains(id, "#") {
		if item, _, _, isItemBlock := refs.ParseItemBlockNode(id); isItemBlock {
			return item.BlockKind(), id, true
		}
		return graphstore.AddressKind(refs.BlockNodeKind, id), id, true
	}
	kind, address, named := strings.Cut(id, "/")
	if !named || address == "" || !refs.ResolvesNodeKind(kind) {
		return "", "", false
	}
	return kind, address, true
}

func NodeOf(ctx context.Context, q store.Queryer, who model.Actor, key, kind, address string) (model.GraphNode, bool, error) {
	if kind == refs.BlockNodeKind {
		node, found, _, err := documentBlockNode(ctx, q, who, key, address)
		return node, found, err
	}
	return refs.Node(ctx, q, who, kind, address, true)
}

func documentBlockNode(ctx context.Context, q store.Queryer, who model.Actor, key, address string) (node model.GraphNode, found, owed bool, err error) {
	node, found, owed, err = OwedBlock(ctx, q, who, key, address)
	if err != nil || owed {
		return node, found, owed, err
	}
	node, found, err = refs.Node(ctx, q, who, refs.BlockNodeKind, address, true)
	return node, found, false, err
}

const BlockIndexOwedRetryAfter = int(docs.BlockIndexReconcileInterval / time.Second)

func BlockIndexOwed(document, block string, version int) error {
	refusal := Errorf(apicode.BlockIndexOwed,
		"the block index of %s is owed: version %d of it is not indexed, so %s cannot answer now. Nothing was written. Retry after %d seconds as a new request: a write sent again under the same Idempotency-Key gets this answer again. While the index stays owed, the server can refuse the new request too",
		document, version, block, BlockIndexOwedRetryAfter)
	refusal.RetryAfter = BlockIndexOwedRetryAfter
	return refusal
}

func OwedBlock(ctx context.Context, q store.Queryer, who model.Actor, key, address string) (node model.GraphNode, found, owed bool, err error) {
	block, owed, err := refs.OwedBlockNode(ctx, q, who, address)
	if err != nil || !owed {
		return model.GraphNode{}, false, owed, err
	}
	node = block.Node
	if !block.Seen || (key != "" && (node.IssueKey == nil || *node.IssueKey != key)) {
		return model.GraphNode{}, false, true, nil
	}
	if !block.Stated {
		refKey, _, _ := strings.Cut(address, "#")
		return model.GraphNode{}, false, true, BlockIndexOwed(cmp.Or(node.Document, refKey), cmp.Or(node.Ref, address), block.Version)
	}
	return node, true, true, nil
}
