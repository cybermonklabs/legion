package api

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
//     `ask/<uuid>`, `message/<uuid>`, `lens/<uuid>`, `risk/<uuid>`, `constraint/<uuid>`;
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
// their blocks, and a lens, a finding, a risk or a constraint whose part_of walk ends at one of
// those, as the registry's loaders answer IssueKey. An address that decodes to nothing, a node of
// another issue or of none, and a node who may not see (the kind's predicate, which refs.Node
// binds) all answer one 404 NOT_FOUND (nodeNotFound), the same words for each, so the answer says
// nothing of whether such a node exists.
//
// A block of a document whose block index is owed is read as documentBlockNode reads it: the node
// the write that accepted the owed version stated, or 409 BLOCK_INDEX_OWED, and that 409 only
// where the caller may see the document and the document stands under key.
func FindNodeUnderIssue(ctx context.Context, q refs.Queryer, who model.Actor, key, id string) (model.GraphNode, error) {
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
func nodeOf(ctx context.Context, q refs.Queryer, who model.Actor, key, kind, address string) (model.GraphNode, bool, error) {
	if kind == refs.BlockNodeKind {
		return documentBlockNode(ctx, q, who, key, address)
	}
	return refs.Node(ctx, q, who, kind, address, true)
}

// documentBlockNode is the block of a document whose node id is address, `<ref_key>#<block id>`,
// read for who, as every route that names such a block resolves it. Where the document's block
// index stands at a version it is refs.Node's block, which document_blocks holds; where the index
// is owed it is owedBlock's: the node the accepting write stated, or 409 BLOCK_INDEX_OWED. key,
// where it is not empty, is the issue the route holds the document to.
func documentBlockNode(ctx context.Context, q refs.Queryer, who model.Actor, key, address string) (model.GraphNode, bool, error) {
	node, found, owed, err := owedBlock(ctx, q, who, key, address)
	if err != nil || owed {
		return node, found, err
	}
	return refs.Node(ctx, q, who, refs.BlockNodeKind, address, true)
}

// blockIndexOwedRetryAfter is the Retry-After, in whole seconds, that 409 BLOCK_INDEX_OWED
// carries: the period of the block-index reconciliation (docs.BlockIndexReconcileInterval), whose
// next pass indexes the owed version, so the same request sent again after it finds the block
// indexed.
const blockIndexOwedRetryAfter = int(docs.BlockIndexReconcileInterval / time.Second)

// blockIndexOwed is the 409 BLOCK_INDEX_OWED of block, of the document named document, whose
// block index is owed at version: the block answers once the block-index reconciliation has
// indexed that version, so the refusal carries that reconciliation's period as its Retry-After.
// Nothing is written.
func blockIndexOwed(document, block string, version int) error {
	refusal := errorf(apicode.BlockIndexOwed,
		"the block index of %s is owed: version %d of it is not indexed yet, so %s answers only once the block-index reconciliation has indexed that version, within %d seconds. Nothing was written; send the request again then",
		document, version, block, blockIndexOwedRetryAfter)
	refusal.retryAfter = blockIndexOwedRetryAfter
	return refusal
}

// writeStatedBlock is the rule of which block of a document whose block index is owed resolves
// before the block-index reconciliation indexes the owed version, over the graph_nodes row alias
// names: a block whose node the write that accepted that version stated itself. That write's
// typed-node pass (docs' indexDeferredVersion, refs.PlanDecisionNodes) states the node of each
// decision and each reading the version holds, under its type's supertag, and takes gone the node
// of each one the version no longer holds; it states no other block's node.
func writeStatedBlock(alias string) string {
	return alias + `.supertag in ('` + refs.DecisionSupertag + `', '` + refs.ReadingSupertag + `') and ` +
		alias + `.state <> '` + graphstore.StateGone + `'`
}

// blockIndexOwedSQL is the predicate that the document of the artifacts row alias names owes its
// block index: no document_block_versions row of it holds a version, the predicate the Decisions
// read takes (decisionread).
func blockIndexOwedSQL(alias string) string {
	return `not exists (select 1 from document_block_versions b where b.artifact_id = ` + alias + `.id and b.version is not null)`
}

// owedBlockQuery reads the block whose node id is $1, of the document whose ref_key is $2, for the
// reader bound at $3 (refs.VisibilityArg), where that document's block index is owed
// (blockIndexOwedSQL). It answers the document's address (refs.DocumentColumns), whether the
// reader may see both the document and the block (each kind's predicate, refs.VisibleKind), the
// owed version - the newest version holding markdown, the one the reconciliation indexes - with its
// time and its authors, and the block's node where the accepting write stated it
// (writeStatedBlock): its maker, its time and its stored state and visibility, all null where it
// stated none. A document whose block index stands at a version, and one with no version to index,
// answer no row.
var owedBlockQuery = `
	select ` + refs.DocumentColumns("a") + `,
	       ` + refs.VisibleKind(graphstore.KindArtifact, "a.ref_key", "$3") + `
	         and ` + refs.VisibleKind(refs.BlockNodeKind, "$1", "$3") + `,
	       owed.number, owed.created_at, owed.authors,
	       stated.made_by, stated.made_at, ` + refs.StoredColumnsOf("stated") + `
	from artifacts a
	cross join lateral (
		select v.number, v.created_at, v.authors from artifact_versions v
		where v.artifact_id = a.id and v.markdown is not null
		order by v.number desc limit 1
	) owed
	left join lateral (
		select n.made_by, n.made_at, ` + refs.StoredRowOf("n") + `
		from graph_nodes n
		where n.kind = '` + refs.BlockNodeKind + `' and n.id = $1 and ` + writeStatedBlock("n") + `
	) stated on true
	where a.ref_key = $2
	  and ` + blockIndexOwedSQL("a")

// owedBlock is the block of a document whose node id is address, read for who, where that
// document's block index is owed (owedBlockQuery): document_blocks then holds an earlier version's
// rows of it, or none, and no row says which blocks the owed version holds. owed is false, and
// nothing else is answered, for a block of any other document.
//
// Whether who may see the document and the block, and, where key is not empty, whether the
// document stands under the issue key, is held before anything else is answered: a block who may
// not see, and one of a document of another issue, is found false with no error, the answer
// refs.Node gives a block nobody holds, which each caller answers with its own 404. The block then
// resolves through its node where the accepting write stated that node (writeStatedBlock), built
// as loadBlockNodes builds a block's node, made as the node's row records it. That node carries the
// owed version as its ChangedVersion and its ParentVersion, with that version's time and authors as
// its last change. No answer of the routes that read a block through nodeOf serializes those
// fields; the references read, whose answer does, decides them from the block index's stored row
// of the block (keepUnchangedVersion). Any other block is 409 BLOCK_INDEX_OWED (blockIndexOwed),
// naming the document and the owed version, whether or not an earlier version's row stands for it:
// that row says nothing of the owed version, and no write lands on a block the owed version may not
// hold. Nothing here indexes the document; the reconciliation does, out of the request.
func owedBlock(ctx context.Context, q refs.Queryer, who model.Actor, key, address string) (node model.GraphNode, found, owed bool, err error) {
	refKey, blockID, addressed := strings.Cut(address, "#")
	if !addressed {
		return model.GraphNode{}, false, false, nil
	}
	var documentID, project, slug, kind string
	var issueKey, session *string
	var primary, seen bool
	var version int
	var versionAt time.Time
	var authors, madeBy []byte
	var madeAt *time.Time
	var stored refs.StoredNode
	err = q.QueryRow(ctx, owedBlockQuery, address, refKey, refs.VisibilityArg(who)).Scan(
		&documentID, &issueKey, &project, &session, &slug, &kind, &primary, &seen,
		&version, &versionAt, &authors, &madeBy, &madeAt, &stored.State, &stored.Visibility)
	if errors.Is(err, pgx.ErrNoRows) {
		return model.GraphNode{}, false, false, nil
	}
	if err != nil {
		return model.GraphNode{}, false, false, fmt.Errorf("read whether the block index of %s is owed: %w", refKey, err)
	}
	if !seen || (key != "" && (issueKey == nil || *issueKey != key)) {
		return model.GraphNode{}, false, true, nil
	}
	document := refs.ArtifactRef(issueKey, project, session, slug, kind, primary)
	if madeAt == nil {
		return model.GraphNode{}, false, true, blockIndexOwed(cmp.Or(document, refKey), cmp.Or(refs.BlockRef(document, blockID), address), version)
	}
	makers, err := refs.StoredActor(madeBy)
	if err != nil {
		return model.GraphNode{}, false, true, fmt.Errorf("decode the maker of block %s: %w", address, err)
	}
	changers, err := refs.StoredActors(authors)
	if err != nil {
		return model.GraphNode{}, false, true, fmt.Errorf("decode the authors of version %d of %s: %w", version, refKey, err)
	}
	node = model.GraphNode{
		Kind: refs.BlockNodeKind, ID: address, BlockID: blockID, IssueKey: issueKey, Project: project,
		Ref: refs.BlockRef(document, blockID), Document: document, ChangedVersion: version,
		MadeBy: makers, MadeAt: madeAt, ChangedBy: changers, ChangedAt: &versionAt,
		Parent:        &model.NodeParent{Kind: graphstore.KindArtifact, ID: documentID, Ref: document},
		ParentVersion: &version,
	}
	node.State, node.Visibility = refs.StoredStateAndVisibility(stored)
	return node, true, true, nil
}

// owedDocuments is the ref_key of each document whose block index is owed (blockIndexOwedSQL) of
// the documents whose blocks targets name by node id, `<ref_key>#<block id>`, read in one query;
// a target with no `#` names no such block. A caller reads a block of only those documents on its
// own (owedBlock), and every other block as the block index holds it.
func owedDocuments(ctx context.Context, q refs.Queryer, targets []refs.Target) ([]string, error) {
	documents := make([]string, 0, len(targets))
	for _, target := range targets {
		if document, _, addressed := strings.Cut(target.ID, "#"); addressed && !slices.Contains(documents, document) {
			documents = append(documents, document)
		}
	}
	if len(documents) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, `select a.ref_key from artifacts a where a.ref_key = any($1) and `+blockIndexOwedSQL("a"), documents)
	if err != nil {
		return nil, fmt.Errorf("read which of %d documents owe their block index: %w", len(documents), err)
	}
	owing, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read which of %d documents owe their block index: %w", len(documents), err)
	}
	return owing, nil
}
