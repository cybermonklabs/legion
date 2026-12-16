package api

import (
	"cmp"
	"context"
	"fmt"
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
// nothing of whether such a node exists. A node that stands under no issue key, live or gone
// (nodeStandsUnderIssueQuery), is answered that 404 before it is read: it may be of a project the
// caller does not read, and only the issue it stands under is asked of it.
//
// A block of a document whose block index is owed is read as documentBlockNode reads it: the node
// of a decision or a reading the store holds and the caller may see (refs.OwedBlockNode), or 409
// BLOCK_INDEX_OWED, and that 409 only where the caller may see the document and the document stands
// under key. A block the caller may not see, of such a document, answers that 409 as a block id the
// document does not hold answers it, so the owed path keeps refs.Node's rule too.
func FindNodeUnderIssue(ctx context.Context, q store.Queryer, who model.Actor, key, id string) (model.GraphNode, error) {
	node, _, err := findNodeStandingUnder(ctx, q, who, key, id)
	return node, err
}

// findNodeStandingUnder is FindNodeUnderIssue's node, and whether the node id names stands under
// key at all, live or gone: where it does not, nothing of it was read.
func findNodeStandingUnder(ctx context.Context, q store.Queryer, who model.Actor, key, id string) (model.GraphNode, bool, error) {
	ctx = refs.WithResultNodes(ctx)
	kind, address, ok := decodeNodeAddress(id)
	if !ok {
		return model.GraphNode{}, false, nodeNotFound(key, id)
	}
	stored := storedEnd{kind: kind, id: address}.stored()
	var stands bool
	if err := q.QueryRow(ctx, nodeStandsUnderIssueQuery, stored.kind, stored.id, key).Scan(&stands); err != nil {
		return model.GraphNode{}, false, fmt.Errorf("read whether %s %s stands under %s: %w", stored.kind, stored.id, key, err)
	}
	if !stands {
		return model.GraphNode{}, false, nodeNotFound(key, id)
	}
	node, found, err := nodeOf(ctx, q, who, key, kind, address)
	if err != nil {
		return model.GraphNode{}, true, err
	}
	if !found || node.IssueKey == nil || *node.IssueKey != key {
		return model.GraphNode{}, true, nodeNotFound(key, id)
	}
	return node, true, nil
}

// nodeStandsUnderIssueQuery answers whether the node whose store kind and id are $1 and $2 stands
// under the issue $3, live or gone, as goneNodeUnderIssueQuery walks it (refs.GoneStandingIssueSQL).
// It is the one statement a write sends that names a node it may not read: a node stands under one
// issue and is of that issue's project, so a node that stands under the issue a write is held to is
// one its caller reads, and one that does not answers as a node no row holds, its own row unread.
var nodeStandsUnderIssueQuery = `select coalesce((` + refs.GoneStandingIssueSQL(`$1::text`, `$2::text`) + `) = $3, false)`

// issueHeld answers whether a row holds the issue key.
func issueHeld(ctx context.Context, q store.Queryer, key string) (bool, error) {
	var held bool
	if err := q.QueryRow(ctx, `select exists (select 1 from issues where key = $1)`, key).Scan(&held); err != nil {
		return false, fmt.Errorf("read whether the issue %s exists: %w", key, err)
	}
	return held, nil
}

// nodeNotFound is the one 404 NOT_FOUND of an address id that names no node the caller may see
// under the issue key.
func nodeNotFound(key, id string) error {
	return errorf(apicode.NotFound, "no node %q under %s", id, key)
}

// decodeNodeAddress is the registry kind and the store id the `{id}` segment names, as
// FindNodeUnderIssue reads it, and false for a segment that names no node of a kind the registry
// resolves. The store id is the one refs.Node takes with byRefKey: a document's ref_key.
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
		// An item's block names its item's kind and uuid before the `#`, and a finding its lens's;
		// a document's block names the document's ref_key, which begins with an issue key, a
		// project or `agent`, none of which is such a kind.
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

// nodeOf is the node of kind whose store id is address (byRefKey: a document by its ref_key), read
// for who: refs.Node's node, but for a block of a document, which is documentBlockNode's, held to
// the issue key where key is not empty.
func nodeOf(ctx context.Context, q store.Queryer, who model.Actor, key, kind, address string) (model.GraphNode, bool, error) {
	if kind == refs.BlockNodeKind {
		node, found, _, err := documentBlockNode(ctx, q, who, key, address)
		return node, found, err
	}
	return refs.Node(ctx, q, who, kind, address, true)
}

// documentBlockNode is the block of a document whose node id is address, `<ref_key>#<block id>`,
// read for who, as every route that names such a block resolves it, and owed, whether the
// document's block index is owed. Where the index stands it is refs.Node's block, which
// document_blocks holds; where it is owed it is owedBlock's, whose ChangedVersion is the owed
// version, or 409 BLOCK_INDEX_OWED. key, where it is not empty, is the issue the route holds the
// document to.
func documentBlockNode(ctx context.Context, q store.Queryer, who model.Actor, key, address string) (node model.GraphNode, found, owed bool, err error) {
	node, found, owed, err = owedBlock(ctx, q, who, key, address)
	if err != nil || owed {
		return node, found, owed, err
	}
	node, found, err = refs.Node(ctx, q, who, refs.BlockNodeKind, address, true)
	return node, found, false, err
}

// blockIndexOwedRetryAfter is the Retry-After, in whole seconds, that 409 BLOCK_INDEX_OWED
// carries: the period of the block-index reconciliation (docs.BlockIndexReconcileInterval). It is
// the retry interval, not a deadline for indexing. A pending settlement can leave the index owed
// across reconciliation passes.
const blockIndexOwedRetryAfter = int(docs.BlockIndexReconcileInterval / time.Second)

// blockIndexOwed is the 409 BLOCK_INDEX_OWED of block, of the document named document, whose
// block index is owed at version: the block answers once the index records the document's newest
// version, and the refusal carries the reconciliation's period as its Retry-After. Nothing is
// written.
func blockIndexOwed(document, block string, version int) error {
	refusal := errorf(apicode.BlockIndexOwed,
		"the block index of %s is owed: version %d of it is not indexed, so %s cannot answer now. Nothing was written. Retry after %d seconds as a new request: a write sent again under the same Idempotency-Key gets this answer again. While the index stays owed, the server can refuse the new request too",
		document, version, block, blockIndexOwedRetryAfter)
	refusal.retryAfter = blockIndexOwedRetryAfter
	return refusal
}

// owedBlock is the block of a document whose node id is address, read for who, where that
// document's block index is owed (refs.OwedBlockNode); owed is false, and nothing else is
// answered, for a block of any other document.
//
// Whether who may see the document and, where key is not empty, whether the document stands under
// the issue key, is held before anything else is answered: a block of a document who may not see,
// or of a document of another issue, is found false with no error, the answer refs.Node gives a
// block nobody holds, which each caller answers as it answers such a block. The block then
// resolves through the node refs.OwedBlockNode builds where the store holds it and who may see it
// (Stated: a decision or a reading that is not gone), whose last change is the owed version's. No
// answer of the routes that read a block through nodeOf serializes that change; the references
// read, whose answer does, settles it from the block index's row of the block
// (refs.KeepUnchangedVersion). Where the owed version's write ran no typed-node pass (the residual
// refs' writeStatedBlock names), such a node may be a decision's or a reading's that version no
// longer holds: the node routes still resolve it and write on it, as they did before that write,
// and the references read, which reads its text at that version, refuses it as it refuses a block
// with no node (blockWithText). Any other block is 409 BLOCK_INDEX_OWED (blockIndexOwed), naming
// the document and the owed version, whether or not an earlier version's row stands for it: that
// row says nothing of the owed version, and no write lands on a block the owed version may not
// hold. A node who may not see, of a document who may see, is any other block here, so its block
// answers that 409, in the words a block id the document does not hold answers, as refs.Node
// answers a node reserved for another author what an address nobody holds answers; once the
// document is indexed both answer the route's 404.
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

// owedDocuments is the ref_key of each document whose block index is owed (refs.OwedDocuments) of
// the documents whose blocks targets name by node id, `<ref_key>#<block id>`, read in one query;
// a target with no `#` names no such block. A caller reads a block of only those documents on its
// own (owedBlock), and every other block as the block index holds it.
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
