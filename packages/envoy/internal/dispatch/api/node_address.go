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

// FindNodeUnderIssue is the node the `{id}` of an `/api/v1/issues/{key}/nodes/{id}/…` route names,
// read for who, which must stand under the issue key names. Every route of that shape decodes its
// `{id}` here and nowhere else: `/state`, `/settle`, `/findings` and `/pointers`. Such a route's
// `routeDecl.ID` resolves no prefix, because the segment is a store address rather than an id a
// prefix shortens.
//
// id is the one path segment, which the client percent-encodes whole and the router decodes, so
// it may hold a `/` and a `#`. It is the node's store address, in one of three spellings:
//
//   - `<kind>/<id>`, the kind the read registry resolves and the id the store keys the node by:
//     `issue/CORE-1`, `artifact/CORE-1/spec` (a document by its ref_key), `comment/<uuid>`,
//     `ask/<uuid>`, `message/<uuid>`, `lens/<uuid>`, `risk/<uuid>`, `constraint/<uuid>`, `result/<uuid>`;
//   - a block's own node id, which names its owner before its `#`: `<ref_key>#<block id>` for a
//     block of a document (`CORE-1/spec#r1`), and `<kind>/<uuid>#<block id>` for a block of an ask,
//     a comment or a message, or a finding of a lens (`comment/<uuid>#b2`, `lens/<uuid>#<block
//     id>`), read under that kind's block kind (`comment_block`, `lens_block`);
//   - the node's whole `dispatch://` address (`dispatch://CORE-1/spec#b-r1`,
//     `dispatch://lens/<uuid>`), read as GET /api/v1/references reads one (text.ParseRef,
//     refs.TargetOf). A pin or a version it carries names the same node.
//
// A node stands under key when the issue it is located by is key: the issue itself, a document
// of the issue and each of its blocks, an ask, a comment or a message of the issue and each of
// their blocks, a recorded result whose check belongs to the issue, and a lens, a finding, a risk
// or a constraint whose part_of walk ends at one of those, as the registry's loaders answer IssueKey.
// An address that decodes to nothing, a node of
// another issue or of none, and a node who may not see (the kind's predicate, which refs.Node
// binds) all answer one 404 NOT_FOUND (nodeNotFound), the same words for each, so the answer says
// nothing of whether such a node exists.
//
// A block of a document whose block index is owed is read as documentBlockNode reads it: the node
// of a decision or a reading the store holds and the caller may see (refs.OwedBlockNode), or 409
// BLOCK_INDEX_OWED, and that 409 only where the caller may see the document and the document stands
// under key. A block the caller may not see, of such a document, answers that 409 as a block id the
// document does not hold answers it, so the owed path keeps refs.Node's rule too.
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
	if kind == refs.BlockNodeKind {
		node, found, _, err := documentBlockNode(ctx, q, who, key, address)
		return node, found, err
	}
	return refs.Node(ctx, q, who, kind, address, true)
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
