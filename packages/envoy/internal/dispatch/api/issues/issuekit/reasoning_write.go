package issuekit

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/issues"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type ReasoningNode struct {
	Type                 graphstore.NodeType   `json:"-" dispatch:"private"`
	Id                   string                `json:"-" dispatch:"private"`
	Visibility           string                `json:"-" dispatch:"private"`
	ParentKind, ParentID string                `json:"-" dispatch:"private"`
	Attributes           graphstore.Attributes `json:"-" dispatch:"private"`
	Tuples               []graphstore.Tuple    `json:"-" dispatch:"private"`
}

type ReasoningWrite struct {
	ReasoningCaller `dispatch:"private"`
	Issue           string          `json:"-" dispatch:"private"`
	At              time.Time       `json:"-" dispatch:"private"`
	Nodes           []ReasoningNode `json:"-" dispatch:"private"`
	FarEnds         []NamedEnd      `json:"-" dispatch:"private"`
}

func LockIssueOwner(ctx context.Context, tx pgx.Tx, key string) (string, error) {
	return issues.LockedProjectOf(ctx, tx, key, store.IssueOwner(key))
}

// UnlockedDocuments are the ref_keys of the documents a write names and does not hold the owners of.
type UnlockedDocuments map[string]struct{}

// Hold is whether address names a block of one of the documents.
func (d UnlockedDocuments) Hold(address string) bool {
	document, ok := checkDocument(address)
	_, unlocked := d[document]
	return ok && unlocked
}

func checkDocument(address string) (refKey string, ok bool) {
	kind, id, ok := graphkit.DecodeNodeAddress(address)
	if !ok || kind != refs.BlockNodeKind {
		return "", false
	}
	refKey, _, ok = strings.Cut(id, "#")
	return refKey, ok
}

// BeginReasoningWrite is BeginCheckedWrite for a write that names no check.
func (s *Server) BeginReasoningWrite(ctx context.Context, key string) (pgx.Tx, error) {
	tx, _, err := s.BeginCheckedWrite(ctx, model.Actor{}, key, nil)
	return tx, err
}

// BeginCheckedWrite opens the transaction of a write on the reasoning of issue key once the write has
// its turn, with the owners that LockReasoningOwners locks. Where there is no such issue it holds
// none, and the write's next read finds that out.
func (s *Server) BeginCheckedWrite(ctx context.Context, reader model.Actor, key string, checks []string) (pgx.Tx, UnlockedDocuments, error) {
	var unlocked UnlockedDocuments
	tx, err := s.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) (err error) {
		if unlocked, err = LockReasoningOwners(ctx, tx, reader, key, checks); !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		return nil
	})
	return tx, unlocked, err
}

// LockReasoningOwners locks the owner of issue and of each document of checks that reader finds. The
// write refuses a check of a document it did not find then as an absent check, even where a later
// read finds it, since a prevented_by needs its check's document held.
func LockReasoningOwners(ctx context.Context, tx pgx.Tx, reader model.Actor, issue string, checks []string) (UnlockedDocuments, error) {
	if err := core.RefuseMissingIssue(ctx, tx, issue); err != nil {
		return nil, err
	}
	owners := events.OwnerRows{}
	owners.Add(issue, "")
	unlocked := make(UnlockedDocuments, len(checks))
	for _, check := range checks {
		if document, ok := checkDocument(check); ok {
			unlocked[document] = struct{}{}
		}
	}
	if len(unlocked) > 0 {
		viewer, err := refs.ViewerArg(reader)
		if err != nil {
			return nil, err
		}
		rows, err := tx.Query(ctx, `
			select a.id::text, coalesce(a.issue_key, ''), a.ref_key from artifacts a
			where a.ref_key = any($1) and `+access.DocumentClause("a", "$2"),
			slices.Collect(maps.Keys(unlocked)), viewer)
		if err != nil {
			return nil, fmt.Errorf("read the documents of the checks the write names: %w", err)
		}
		var id, issueKey, refKey string
		if _, err := pgx.ForEachRow(rows, []any{&id, &issueKey, &refKey}, func() error {
			owners.Add(issueKey, id)
			delete(unlocked, refKey)
			return nil
		}); err != nil {
			return nil, fmt.Errorf("read the documents of the checks the write names: %w", err)
		}
	}
	return unlocked, events.LockOwnerRows(ctx, tx, owners)
}

func WriteReasoningNodes(ctx context.Context, tx pgx.Tx, write ReasoningWrite) ([]graphstore.Node, error) {
	written := make([]graphstore.Node, len(write.Nodes))
	for index, node := range write.Nodes {
		if node.ParentKind == "" || node.ParentID == "" {
			return nil, fmt.Errorf("the %s %s names no node to stand under", node.Type.Kind(), node.Id)
		}
		visibility, err := graphstore.VisibilityFor(node.Visibility, write.Proving)
		if err != nil {
			return nil, err
		}
		madeBy := write.Recorded
		if visibility == graphstore.VisibilityAuthor {
			madeBy = write.Proving.Recorded()
		}
		written[index] = graphstore.Node{
			Type: node.Type, ID: node.Id,
			Visibility: visibility, State: graphstore.StateLive, Attributes: node.Attributes,
			MadeAt: write.At, MadeBy: madeBy, SourceEvent: graphstore.NoEvent, Changed: true,
		}
	}
	project, err := LockIssueOwner(ctx, tx, write.Issue)
	if err != nil {
		return nil, err
	}
	if err := ReasoningWriteRefusal(ctx, tx, write); err != nil {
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
			FromKind: node.Type.Kind(), FromID: node.ID, Kind: graphstore.LinkPartOf,
			ToKind: write.Nodes[index].ParentKind, ToID: write.Nodes[index].ParentID,
			At: write.At, Who: node.MadeBy, SourceEvent: graphstore.NoEvent, Asserted: true,
		})
		attributeTuples, err := graphstore.AttributeTuples(*node)
		if err != nil {
			return nil, err
		}
		tuples = append(tuples, attributeTuples...)
		for _, stated := range write.Nodes[index].Tuples {
			stated.Seq, stated.LegacySourceSeq = 0, nil
			stated.At, stated.Who, stated.SourceEvent, stated.Asserted = write.At, node.MadeBy, graphstore.NoEvent, true
			tuples = append(tuples, stated)
		}
		authorNodes, facts, named := graphstore.AuthorFacts(node.Type.Kind(), node.ID, node.MadeBy, write.At, graphstore.NoEvent)
		if !named {
			continue
		}
		for _, author := range authorNodes {
			if _, made := authors[[2]string{author.Type.Kind(), author.ID}]; !made {
				authors[[2]string{author.Type.Kind(), author.ID}] = struct{}{}
				author.Restates = true
				nodes = append(nodes, author)
			}
		}
		tuples = append(tuples, facts[0])
		for _, alias := range facts[1:] {
			key := [5]string{alias.FromKind, alias.FromID, alias.Name(), alias.ToKind, alias.ToID}
			if _, stated := aliases[key]; !stated {
				aliases[key] = struct{}{}
				tuples = append(tuples, alias)
			}
		}
	}
	if err := graphstore.Write(ctx, tx, nodes, tuples); err != nil {
		if noRow := (*graphstore.NoDocumentRowError)(nil); errors.As(err, &noRow) {
			return nil, goneEndError(graphkit.StoredEnd{Kind: noRow.ToKind, Id: noRow.ToID})
		}
		return nil, err
	}
	return written, nil
}

func ReasoningWriteRefusal(ctx context.Context, q core.Queryer, write ReasoningWrite) error {
	if err := refuseGoneParents(ctx, q, write.Nodes); err != nil {
		return err
	}
	if err := refuseDeletedDocumentParents(ctx, q, write.Nodes); err != nil {
		return err
	}
	return refuseGoneFarEnds(ctx, q, write.Issue, write.FarEnds)
}

func refuseGoneParents(ctx context.Context, q core.Queryer, nodes []ReasoningNode) error {
	read := make(map[graphkit.StoredEnd]bool, len(nodes)*2)
	for _, node := range nodes {
		read[graphkit.StoredEnd{Kind: node.Type.Kind(), Id: node.Id}] = true
	}
	for _, node := range nodes {
		parent := graphkit.StoredEnd{Kind: node.ParentKind, Id: node.ParentID}.Stored()
		if read[parent] {
			continue
		}
		read[parent] = true
		if err := refuseGoneNode(ctx, q, parent); err != nil {
			return err
		}
	}
	return nil
}

var deletedStandingDocumentQuery = `select stood.slug, stood.name, mark.deleted_at, mark.deleted_by
	from artifacts stood
	join artifact_deletions mark on mark.artifact_id = stood.id
	where stood.ref_key = ` + refs.StandingDocumentSQL(`$1`, `$2`) + ` and mark.deleted_at is not null`

func refuseDeletedDocumentParents(ctx context.Context, q core.Queryer, nodes []ReasoningNode) error {
	read := make(map[graphkit.StoredEnd]bool, len(nodes)*2)
	for _, node := range nodes {
		read[graphkit.StoredEnd{Kind: node.Type.Kind(), Id: node.Id}] = true
	}
	for _, node := range nodes {
		parent := graphkit.StoredEnd{Kind: node.ParentKind, Id: node.ParentID}.Stored()
		if read[parent] {
			continue
		}
		read[parent] = true
		if err := RefuseDeletedStandingDocument(ctx, q, parent); err != nil {
			return err
		}
	}
	return nil
}

func RefuseDeletedStandingDocument(ctx context.Context, q core.Queryer, end graphkit.StoredEnd) error {
	var document model.Artifact
	var deletedAt *time.Time
	var deletedBy []byte
	err := q.QueryRow(ctx, deletedStandingDocumentQuery, end.Kind, end.Id).
		Scan(&document.Slug, &document.Name, &deletedAt, &deletedBy)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read whether %s %s stands on a deleted document: %w", end.Kind, end.Id, err)
	}
	if document.DeletedAt, document.DeletedBy, err = model.DeletedPostMark(deletedAt, deletedBy); err != nil {
		return fmt.Errorf("decode the actor that deleted the document %s stands on: %w", end.Id, err)
	}
	return core.ArtifactDeletedError(document)
}

func refuseGoneNode(ctx context.Context, q core.Queryer, end graphkit.StoredEnd) error {
	gone, err := StoredGone(ctx, q, end)
	if err != nil || !gone {
		return err
	}
	return goneEndError(end)
}

func goneEndError(end graphkit.StoredEnd) error {
	kind, address := graphstore.AddressKind(end.Kind, end.Id), end.Id
	if slices.Contains(refs.StandingKinds(), kind) {
		address = refs.StoreRef(kind, end.Id)
	}
	return graphkit.NodeGone(kind, address)
}

func refuseGoneFarEnds(ctx context.Context, q core.Queryer, issue string, ends []NamedEnd) error {
	for _, end := range ends {
		gone, err := StoredGone(ctx, q, end.Stored())
		if err != nil {
			return err
		}
		if gone {
			return graphkit.NodeNotFound(issue, end.Address)
		}
	}
	return nil
}

var storedGoneQuery = `select ` + refs.GoneOrStaleRow(`held`) + `
	from graph_nodes held where held.kind = $1 and held.id = $2`

func StoredGone(ctx context.Context, q core.Queryer, end graphkit.StoredEnd) (bool, error) {
	var gone bool
	err := q.QueryRow(ctx, storedGoneQuery, end.Kind, end.Id).Scan(&gone)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read whether %s %s is gone: %w", end.Kind, end.Id, err)
	}
	return gone, nil
}

const (
	PointerAppend   = "append"
	PointerRetract  = "retract"
	PointerRetarget = "retarget"
)

type ReasoningPointer struct {
	Issue        string           `json:"-" dispatch:"private"`
	Action       string           `json:"-" dispatch:"private"`
	Pointer      graphstore.Tuple `json:"-" dispatch:"private"`
	ToKind, ToID string           `json:"-" dispatch:"private"`
	FarEnds      []NamedEnd       `json:"-" dispatch:"private"`
}

// WriteReasoningPointer appends, retracts or retargets one pointer of a node in tx. Its rows go through
// the WriteFunc it takes.
func WriteReasoningPointer(ctx context.Context, tx pgx.Tx, through graphstore.WriteFunc, write ReasoningPointer) error {
	if _, err := LockIssueOwner(ctx, tx, write.Issue); err != nil {
		return err
	}
	from := graphkit.StoredEnd{Kind: write.Pointer.FromKind, Id: write.Pointer.FromID}.Stored()
	if err := refuseGoneNode(ctx, tx, from); err != nil {
		return err
	}
	if err := RefuseDeletedStandingDocument(ctx, tx, from); err != nil {
		return err
	}
	if err := refuseGoneFarEnds(ctx, tx, write.Issue, write.FarEnds); err != nil {
		return err
	}
	write.Pointer.Changes = true
	switch write.Action {
	case PointerRetarget:
		return graphstore.RetargetThrough(ctx, tx, through, write.Pointer, write.ToKind, write.ToID)
	case PointerRetract:
		held, err := holdsPointer(ctx, tx, write.Pointer)
		if err != nil {
			return err
		}
		if !held {
			return core.Errorf(apicode.NotFound, "the node holds no %s tuple at that node to retract", write.Pointer.Name())
		}
		retraction := write.Pointer
		retraction.Asserted = false
		return through(nil, []graphstore.Tuple{retraction})
	case PointerAppend:
		if write.Pointer.Name() != graphstore.TupleHasKind {
			held, err := holdsPointer(ctx, tx, write.Pointer)
			if err != nil || held {
				return err
			}
		}
		return through(nil, []graphstore.Tuple{write.Pointer})
	}
	return fmt.Errorf("no pointer write %q", write.Action)
}

func holdsPointer(ctx context.Context, tx pgx.Tx, pointer graphstore.Tuple) (bool, error) {
	current, err := graphstore.CurrentOut(ctx, tx, pointer.FromKind, pointer.FromID, []string{pointer.Name()})
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(current, func(tuple graphstore.Tuple) bool {
		return tuple.ToKind == pointer.ToKind && tuple.ToID == pointer.ToID
	}), nil
}
