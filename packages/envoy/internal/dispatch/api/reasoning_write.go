package api

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type reasoningNode struct {
	kind, id             string
	visibility           string
	parentKind, parentID string
	attributes           graphstore.Attributes
	tuples               []graphstore.Tuple
}

// again under the issue's owner lock (refuseGoneFarEnds): the lens a lens is triggered by.
type reasoningWrite struct {
	reasoningCaller
	issue   string
	at      time.Time
	nodes   []reasoningNode
	farEnds []namedEnd
}

func lockIssueOwner(ctx context.Context, tx pgx.Tx, key string) (string, error) {
	var project string
	err := store.LockOwnerAndRead(ctx, tx, store.IssueOwner(key), `select project_key from issues where key = $1`, []any{key}, &project)
	return project, err
}

// beginReasoningWrite opens the transaction of a write on the reasoning of issue key once the write
// has its turn. It holds the lock of the issue and of the owner of each check that the write names.
// Where there is no such issue it holds none, and the write's next read finds that out.
func (s *server) beginReasoningWrite(ctx context.Context, key string, checks ...string) (pgx.Tx, error) {
	return s.beginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := lockReasoningOwners(ctx, tx, key, checks); !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		return nil
	})
}

func lockReasoningOwners(ctx context.Context, tx pgx.Tx, issue string, checks []string) error {
	if err := refuseMissingIssue(ctx, tx, issue); err != nil {
		return err
	}
	owners := events.OwnerRows{}
	owners.Add(issue, "")
	documents := make(map[string]struct{}, len(checks))
	for _, check := range checks {
		kind, id, ok := decodeNodeAddress(check)
		if !ok || kind != refs.BlockNodeKind {
			continue
		}
		if document, _, held := strings.Cut(id, "#"); held {
			documents[document] = struct{}{}
		}
	}
	if len(documents) > 0 {
		rows, err := tx.Query(ctx, `
			select id::text, coalesce(issue_key, '') from artifacts where ref_key = any($1)
		`, slices.Collect(maps.Keys(documents)))
		if err != nil {
			return fmt.Errorf("read the documents of the checks the write names: %w", err)
		}
		var id, issueKey string
		if _, err := pgx.ForEachRow(rows, []any{&id, &issueKey}, func() error {
			owners.Add(issueKey, id)
			return nil
		}); err != nil {
			return fmt.Errorf("read the documents of the checks the write names: %w", err)
		}
	}
	return events.LockOwnerRows(ctx, tx, owners)
}

// each node's parent again and refuses one the store holds gone (refuseGoneParents), 409
// NODE_GONE, and one that stands on a document its delete marked (refuseDeletedDocumentParents),
// 410 ARTIFACT_DELETED, and each far end the route found under the issue (refuseGoneFarEnds), 404
// waits for that lock (refuseGoneFarEnds). A caller whose write asserts a prevented_by first takes
func writeReasoningNodes(ctx context.Context, tx pgx.Tx, write reasoningWrite) ([]graphstore.Node, error) {
	written := make([]graphstore.Node, len(write.nodes))
	for index, node := range write.nodes {
		if node.parentKind == "" || node.parentID == "" {
			return nil, fmt.Errorf("the %s %s names no node to stand under", node.kind, node.id)
		}
		visibility, err := graphstore.VisibilityFor(node.visibility, write.proving)
		if err != nil {
			return nil, err
		}
		madeBy := write.recorded
		if visibility == graphstore.VisibilityAuthor {
			madeBy = write.proving.Recorded()
		}
		written[index] = graphstore.Node{
			Kind: node.kind, ID: node.id, Supertag: node.kind,
			Visibility: visibility, State: graphstore.StateLive, Attributes: node.attributes,
			MadeAt: write.at, MadeBy: madeBy, SourceEvent: graphstore.NoEvent, Changed: true,
		}
	}
	project, err := lockIssueOwner(ctx, tx, write.issue)
	if err != nil {
		return nil, err
	}
	if err := refuseGoneParents(ctx, tx, write.nodes); err != nil {
		return nil, err
	}
	if err := refuseDeletedDocumentParents(ctx, tx, write.nodes); err != nil {
		return nil, err
	}
	if err := refuseGoneFarEnds(ctx, tx, write.issue, write.farEnds); err != nil {
		return nil, err
	}

	nodes := make([]graphstore.Node, 0, len(written)+2)
	var tuples []graphstore.Tuple
	authors := map[[2]string]struct{}{}
	aliases := map[[5]string]struct{}{}
	for index := range written {
		node := &written[index]
		node.Project = project
		nodes = append(nodes, *node)
		tuples = append(tuples, graphstore.Tuple{
			FromKind: node.Kind, FromID: node.ID, Kind: graphstore.TuplePartOf,
			ToKind: write.nodes[index].parentKind, ToID: write.nodes[index].parentID,
			At: write.at, Who: node.MadeBy, SourceEvent: graphstore.NoEvent, Asserted: true,
		})
		attributeTuples, err := graphstore.AttributeTuples(*node)
		if err != nil {
			return nil, err
		}
		tuples = append(tuples, attributeTuples...)
		for _, stated := range write.nodes[index].tuples {
			stated.Seq, stated.LegacySourceSeq = 0, nil
			stated.At, stated.Who, stated.SourceEvent, stated.Asserted = write.at, node.MadeBy, graphstore.NoEvent, true
			tuples = append(tuples, stated)
		}
		authorNodes, facts, named := graphstore.AuthorFacts(node.Kind, node.ID, node.MadeBy, write.at, graphstore.NoEvent)
		if !named {
			continue
		}
		for _, author := range authorNodes {
			if _, made := authors[[2]string{author.Kind, author.ID}]; !made {
				authors[[2]string{author.Kind, author.ID}] = struct{}{}
				author.Restates = true
				nodes = append(nodes, author)
			}
		}
		tuples = append(tuples, facts[0])
		for _, alias := range facts[1:] {
			key := [5]string{alias.FromKind, alias.FromID, alias.Kind, alias.ToKind, alias.ToID}
			if _, stated := aliases[key]; !stated {
				aliases[key] = struct{}{}
				tuples = append(tuples, alias)
			}
		}
	}
	// refuseGoneNode names a gone parent (goneEndError): a document by its ref_key, a block by its
	if err := graphstore.Write(ctx, tx, nodes, tuples); err != nil {
		if noRow := (*graphstore.NoDocumentRowError)(nil); errors.As(err, &noRow) {
			return nil, goneEndError(storedEnd{kind: noRow.ToKind, id: noRow.ToID})
		}
		return nil, err
	}
	return written, nil
}

// refuseGoneParents is the 409 NODE_GONE of a write of nodes one of whose parents the store holds
// (refuseGoneNode). The route found each parent present before it took that lock, and a write that
func refuseGoneParents(ctx context.Context, tx pgx.Tx, nodes []reasoningNode) error {
	read := make(map[storedEnd]bool, len(nodes)*2)
	for _, node := range nodes {
		read[storedEnd{kind: node.kind, id: node.id}] = true
	}
	for _, node := range nodes {
		parent := storedEnd{kind: node.parentKind, id: node.parentID}.stored()
		if read[parent] {
			continue
		}
		read[parent] = true
		if err := refuseGoneNode(ctx, tx, parent); err != nil {
			return err
		}
	}
	return nil
}

var deletedStandingDocumentQuery = `select stood.slug, stood.name, mark.deleted_at, mark.deleted_by
	from artifacts stood
	join artifact_deletions mark on mark.artifact_id = stood.id
	where stood.ref_key = ` + refs.StandingDocumentSQL(`$1`, `$2`) + ` and mark.deleted_at is not null`

// refuseDeletedDocumentParents is the 410 ARTIFACT_DELETED (artifactDeletedError) of a write of
func refuseDeletedDocumentParents(ctx context.Context, tx pgx.Tx, nodes []reasoningNode) error {
	read := make(map[storedEnd]bool, len(nodes)*2)
	for _, node := range nodes {
		read[storedEnd{kind: node.kind, id: node.id}] = true
	}
	for _, node := range nodes {
		parent := storedEnd{kind: node.parentKind, id: node.parentID}.stored()
		if read[parent] {
			continue
		}
		read[parent] = true
		if err := refuseDeletedStandingDocument(ctx, tx, parent); err != nil {
			return err
		}
	}
	return nil
}

// refuseDeletedStandingDocument is the 410 ARTIFACT_DELETED (artifactDeletedError) of a write on
func refuseDeletedStandingDocument(ctx context.Context, tx pgx.Tx, end storedEnd) error {
	var document model.Artifact
	var deletedAt *time.Time
	var deletedBy []byte
	err := tx.QueryRow(ctx, deletedStandingDocumentQuery, end.kind, end.id).
		Scan(&document.Slug, &document.Name, &deletedAt, &deletedBy)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read whether %s %s stands on a deleted document: %w", end.kind, end.id, err)
	}
	if document.DeletedAt, document.DeletedBy, err = model.DeletedPostMark(deletedAt, deletedBy); err != nil {
		return fmt.Errorf("decode the actor that deleted the document %s stands on: %w", end.id, err)
	}
	return artifactDeletedError(document)
}

// refuseGoneNode is the 409 NODE_GONE of a write on the node the store keys as end, where its row
func refuseGoneNode(ctx context.Context, tx pgx.Tx, end storedEnd) error {
	gone, err := storedGone(ctx, tx, end)
	if err != nil || !gone {
		return err
	}
	return goneEndError(end)
}

func goneEndError(end storedEnd) error {
	kind, address := graphstore.AddressKind(end.kind, end.id), end.id
	if slices.Contains(refs.StandingKinds(), kind) {
		address = refs.StoreRef(kind, end.id)
	}
	return nodeGone(kind, address)
}

// refuseGoneFarEnds is the 404 NOT_FOUND of a write one of whose tuples points at a far end the
func refuseGoneFarEnds(ctx context.Context, tx pgx.Tx, issue string, ends []namedEnd) error {
	for _, end := range ends {
		gone, err := storedGone(ctx, tx, end.stored())
		if err != nil {
			return err
		}
		if gone {
			return nodeNotFound(issue, end.address)
		}
	}
	return nil
}

var storedGoneQuery = `select ` + refs.GoneOrStaleRow(`held`) + `
	from graph_nodes held where held.kind = $1 and held.id = $2`

func storedGone(ctx context.Context, tx pgx.Tx, end storedEnd) (bool, error) {
	var gone bool
	err := tx.QueryRow(ctx, storedGoneQuery, end.kind, end.id).Scan(&gone)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read whether %s %s is gone: %w", end.kind, end.id, err)
	}
	return gone, nil
}

const (
	pointerAppend   = "append"
	pointerRetract  = "retract"
	pointerRetarget = "retarget"
)

// gave, which the write reads again under the issue's owner lock (refuseGoneFarEnds): the lens of a
type reasoningPointer struct {
	issue        string
	action       string
	pointer      graphstore.Tuple
	toKind, toID string
	farEnds      []namedEnd
}

// (refuseGoneNode), as a gone parent is for writeReasoningNodes; one that stands on a document its
// (refuseDeletedStandingDocument), as such a parent is; and a far end of farEnds a write took gone
// is the route's 404 (refuseGoneFarEnds), while one that stands on a deleted document is no node
func writeReasoningPointer(ctx context.Context, tx pgx.Tx, write reasoningPointer) error {
	if _, err := lockIssueOwner(ctx, tx, write.issue); err != nil {
		return err
	}
	from := storedEnd{kind: write.pointer.FromKind, id: write.pointer.FromID}.stored()
	if err := refuseGoneNode(ctx, tx, from); err != nil {
		return err
	}
	if err := refuseDeletedStandingDocument(ctx, tx, from); err != nil {
		return err
	}
	if err := refuseGoneFarEnds(ctx, tx, write.issue, write.farEnds); err != nil {
		return err
	}
	write.pointer.Changes = true
	switch write.action {
	case pointerRetarget:
		return graphstore.Retarget(ctx, tx, write.pointer, write.toKind, write.toID)
	case pointerRetract:
		held, err := holdsPointer(ctx, tx, write.pointer)
		if err != nil {
			return err
		}
		if !held {
			return errorf(apicode.NotFound, "the node holds no %s tuple at that node to retract", write.pointer.Kind)
		}
		retraction := write.pointer
		retraction.Asserted = false
		return graphstore.Write(ctx, tx, nil, []graphstore.Tuple{retraction})
	case pointerAppend:
		if write.pointer.Kind != graphstore.TupleHasKind {
			held, err := holdsPointer(ctx, tx, write.pointer)
			if err != nil || held {
				return err
			}
		}
		return graphstore.Write(ctx, tx, nil, []graphstore.Tuple{write.pointer})
	}
	return fmt.Errorf("no pointer write %q", write.action)
}

func holdsPointer(ctx context.Context, tx pgx.Tx, pointer graphstore.Tuple) (bool, error) {
	current, err := graphstore.CurrentOut(ctx, tx, pointer.FromKind, pointer.FromID, []string{pointer.Kind})
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(current, func(tuple graphstore.Tuple) bool {
		return tuple.ToKind == pointer.ToKind && tuple.ToID == pointer.ToID
	}), nil
}

type nodeStateWrite struct {
	issue   string
	target  stateTarget
	state   string
	who     model.Actor
	at      time.Time
	allowed func(stored graphstore.Node) error
}

var errNodeNotHeld = errors.New("the store holds no row of the node")

// ARTIFACT_DELETED (refuseDeletedStandingDocument), read under the issue's owner lock once the
func writeNodeState(ctx context.Context, tx pgx.Tx, write nodeStateWrite) (graphstore.Node, string, error) {
	if _, err := lockIssueOwner(ctx, tx, write.issue); err != nil {
		return graphstore.Node{}, "", err
	}
	node, held, err := graphstore.ReadAnyNode(ctx, tx, write.target.end.kind, write.target.end.id)
	switch {
	case err != nil:
		return graphstore.Node{}, "", err
	case !held:
		return graphstore.Node{}, "", errNodeNotHeld
	}
	if gone, err := storedGone(ctx, tx, write.target.end); err != nil {
		return graphstore.Node{}, "", err
	} else if gone {
		return graphstore.Node{}, "", nodeGone(write.target.kind, write.target.address)
	}
	if err := refuseDeletedStandingDocument(ctx, tx, write.target.end); err != nil {
		return graphstore.Node{}, "", err
	}
	if err := write.allowed(node); err != nil {
		return graphstore.Node{}, "", err
	}
	previous := node.State
	if previous == write.state {
		return node, previous, nil
	}
	moved, err := graphstore.WriteState(ctx, tx, []graphstore.Node{node}, write.state, write.at, write.who)
	if err != nil {
		return graphstore.Node{}, "", err
	}
	return moved[0], previous, nil
}
