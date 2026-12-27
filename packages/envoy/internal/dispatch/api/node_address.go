package api

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func FindNodeUnderIssue(ctx context.Context, q store.Queryer, who model.Actor, key, id string) (model.GraphNode, error) {
	ctx = refs.WithResultNodes(ctx)
	kind, address, ok := decodeNodeAddress(id)
	if !ok {
		return model.GraphNode{}, nodeNotFound(key, id)
	}
	node, found, err := nodeOf(ctx, q, who, key, kind, address)
	if err != nil {
		return model.GraphNode{}, err
	}
	if !found || node.IssueKey == nil || *node.IssueKey != key {
		return model.GraphNode{}, nodeNotFound(key, id)
	}
	return node, nil
}

func nodeNotFound(key, id string) error {
	return errorf(apicode.NotFound, "no node %q under %s", id, key)
}

func decodeNodeAddress(id string) (kind, address string, ok bool) {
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

func nodeOf(ctx context.Context, q store.Queryer, who model.Actor, key, kind, address string) (model.GraphNode, bool, error) {
<<<<<<< 05a4f6ee
	var node model.GraphNode
	var found bool
	var err error
||||||| d853902591c6066fe414bd7f2036c97f2a665487
=======
	if kind == graphstore.KindInteraction {
		target := refs.Target{Kind: kind, ID: address}
		nodes, err := refs.Nodes(ctx, q, who, []refs.Target{target})
		node, found := nodes[target]
		return node, found, err
	}
>>>>>>> origin/legion/i19-e812
	if kind == refs.BlockNodeKind {
		node, found, _, err = documentBlockNode(ctx, q, who, key, address)
	} else {
		node, found, err = refs.Node(ctx, q, who, kind, address, true)
	}
	if err == nil && found && nodeSeenBy(ctx, node) {
		noteRefusalItem(ctx, refusalItem{Table: "graph_nodes", Kind: refs.StoredKindOf(kind), ID: address})
		if node.Project != "" {
			noteRefusalItem(ctx, refusalItem{Table: "projects", ID: node.Project})
		}
	}
	return node, found, err
}

func documentBlockNode(ctx context.Context, q store.Queryer, who model.Actor, key, address string) (node model.GraphNode, found, owed bool, err error) {
	node, found, owed, err = owedBlock(ctx, q, who, key, address)
	if err != nil || owed {
		return node, found, owed, err
	}
	node, found, err = refs.Node(ctx, q, who, refs.BlockNodeKind, address, true)
	return node, found, false, err
}

const blockIndexOwedRetryAfter = int(docs.BlockIndexReconcileInterval / time.Second)

func blockIndexOwed(document, block string, version int) error {
	refusal := errorf(apicode.BlockIndexOwed,
		"the block index of %s is owed: version %d of it is not indexed, so %s cannot answer now. Nothing was written. Retry after %d seconds as a new request: a write sent again under the same Idempotency-Key gets this answer again. While the index stays owed, the server can refuse the new request too",
		document, version, block, blockIndexOwedRetryAfter)
	refusal.retryAfter = blockIndexOwedRetryAfter
	return refusal
}

func owedBlock(ctx context.Context, q store.Queryer, who model.Actor, key, address string) (node model.GraphNode, found, owed bool, err error) {
	block, owed, err := refs.OwedBlockNode(ctx, q, who, address)
	if err != nil || !owed {
		return model.GraphNode{}, false, owed, err
	}
	node = block.Node
	if !block.Seen || (key != "" && (node.IssueKey == nil || *node.IssueKey != key)) {
		return model.GraphNode{}, false, true, nil
	}
	noteRefusalItem(ctx, refusalItem{Table: "graph_nodes", Kind: refs.BlockNodeKind, ID: address})
	if !block.Stated {
		refKey, _, _ := strings.Cut(address, "#")
		return model.GraphNode{}, false, true, blockIndexOwed(cmp.Or(node.Document, refKey), cmp.Or(node.Ref, address), block.Version)
	}
	return node, true, true, nil
}

func owedDocuments(ctx context.Context, q store.Queryer, targets []refs.Target) ([]string, error) {
	documents := make([]string, 0, len(targets))
	for _, target := range targets {
		if document, _, addressed := strings.Cut(target.ID, "#"); addressed && !slices.Contains(documents, document) {
			documents = append(documents, document)
		}
	}
	if len(documents) == 0 {
		return nil, nil
	}
	return refs.OwedDocuments(ctx, q, documents)
}
