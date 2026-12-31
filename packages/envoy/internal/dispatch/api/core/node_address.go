package core

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func NodeNotFound(key, id string) error {
	return Errorf(apicode.NotFound, "no node %q under %s", id, key)
}

func DecodeNodeAddress(id string) (kind, address string, ok bool) {
	target, _, ok := decodeNodeRef(id)
	return target.Kind, target.ID, ok
}

func decodeNodeRef(id string) (target refs.Target, pinned, ok bool) {
	if strings.HasPrefix(id, "dispatch://") {
		ref, parsed := text.ParseRef(id, text.Origins{})
		if !parsed {
			return refs.Target{}, false, false
		}
		target, targeted := refs.TargetOf(ref)
		return target, ref.Pin != 0, targeted && refs.ResolvesNodeKind(target.Kind)
	}
	if strings.Contains(id, "#") {
		if item, _, _, isItemBlock := refs.ParseItemBlockNode(id); isItemBlock {
			return refs.Target{Kind: item.BlockKind(), ID: id}, false, true
		}
		return refs.Target{Kind: graphstore.AddressKind(refs.BlockNodeKind, id), ID: id}, false, true
	}
	kind, address, named := strings.Cut(id, "/")
	if !named || address == "" || !refs.ResolvesNodeKind(kind) {
		return refs.Target{}, false, false
	}
	return refs.Target{Kind: kind, ID: address}, false, true
}

// OwedBlockRead is one block of a document that owes its block index, as SplitOwedBlocks reads it:
// Found, with its node, where the owed version states it; Refused, BLOCK_INDEX_OWED, where it does
// not; and neither where the caller may not see the document, or where an earlier build marked the
// document deleted, as refs.Nodes answers such a block missing.
type OwedBlockRead struct {
	Node    model.GraphNode
	Found   bool
	Refused error
}

// SplitOwedBlocks reads each block among targets whose document owes its block index through
// OwedBlock, after one probe of which of their documents owe it, and returns the other targets,
// for one refs.Nodes read.
func SplitOwedBlocks(ctx context.Context, q store.Queryer, who model.Actor, targets []refs.Target) (indexed []refs.Target, owed map[refs.Target]OwedBlockRead, err error) {
	var documents []string
	for _, target := range targets {
		if document, addressed := blockDocument(target); addressed && !slices.Contains(documents, document) {
			documents = append(documents, document)
		}
	}
	var owing []string
	if len(documents) > 0 {
		if owing, err = refs.OwedDocuments(ctx, q, documents); err != nil {
			return nil, nil, err
		}
	}
	indexed = make([]refs.Target, 0, len(targets))
	owed = map[refs.Target]OwedBlockRead{}
	var found []string
	for _, target := range targets {
		document, addressed := blockDocument(target)
		if !addressed || !slices.Contains(owing, document) {
			indexed = append(indexed, target)
			continue
		}
		node, held, isOwed, err := OwedBlock(ctx, q, who, "", target.ID)
		var refusal *apicode.Refused
		switch {
		case errors.As(err, &refusal) && refusal.Code == apicode.BlockIndexOwed:
			owed[target] = OwedBlockRead{Refused: refusal}
		case err != nil:
			return nil, nil, err
		case !isOwed:
			indexed = append(indexed, target)
		default:
			owed[target] = OwedBlockRead{Node: node, Found: held}
			if held && !slices.Contains(found, document) {
				found = append(found, document)
			}
		}
	}
	if len(found) == 0 {
		return indexed, owed, nil
	}
	rows, err := q.Query(ctx, `
		select a.ref_key from artifacts a join artifact_deletions deletion on deletion.artifact_id = a.id
		where a.ref_key = any($1) and deletion.deleted_at is not null`, found)
	if err != nil {
		return nil, nil, fmt.Errorf("read which of %d documents owing their block index are deleted: %w", len(found), err)
	}
	deleted, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, nil, fmt.Errorf("read which of %d documents owing their block index are deleted: %w", len(found), err)
	}
	for target, read := range owed {
		if document, _ := blockDocument(target); read.Found && slices.Contains(deleted, document) {
			owed[target] = OwedBlockRead{}
		}
	}
	return indexed, owed, nil
}

func blockDocument(target refs.Target) (document string, addressed bool) {
	if target.Kind != refs.BlockNodeKind {
		return "", false
	}
	document, _, addressed = strings.Cut(target.ID, "#")
	return document, addressed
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

// BlockIndexOwed refuses a read of block, whose document's newest version is not indexed. Its words
// say what a request sent again under the same Idempotency-Key gets on the route that ctx mounts.
func BlockIndexOwed(ctx context.Context, document, block string, version int) error {
	retry := "as a new request: a write sent again under the same Idempotency-Key gets this answer again"
	if route, mounted := MountedRoute(ctx); mounted && route.ReleasesRefusals() {
		retry = "under the same Idempotency-Key or a new one: this answer is not kept, so the request runs again"
	}
	refusal := Errorf(apicode.BlockIndexOwed,
		"the block index of %s is owed: version %d of it is not indexed, so %s cannot answer now. Nothing was written. Retry after %d seconds %s. While the index stays owed, the server can refuse that request too",
		document, version, block, BlockIndexOwedRetryAfter, retry)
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
		return model.GraphNode{}, false, true, BlockIndexOwed(ctx, cmp.Or(node.Document, refKey), cmp.Or(node.Ref, address), block.Version)
	}
	return node, true, true, nil
}
