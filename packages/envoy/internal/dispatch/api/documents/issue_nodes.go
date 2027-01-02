package documents

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/nodes"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/conversationnodes"
	"github.com/sjawhar/envoy/internal/dispatch/issuetree"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type moveNodeV2Input struct {
	Actor  *model.Actor `json:"actor"`
	Parent string       `json:"parent" required:"true"`
	After  *string      `json:"after,omitempty"`
}

type NodeMoved struct {
	Node    graphkit.ReasoningEnd `json:"node"`
	Changed bool                  `json:"changed"`
}

func (moved *NodeMoved) Nodes() (live, gone []string) {
	if graphstore.IsConversationKind(moved.Node.Kind) {
		return nil, nil
	}
	return []string{moved.Node.Address}, nil
}

var withholdsStoredNodeMove = graphkit.WithholdsStoredGraphNodes((*NodeMoved).Nodes)

func (s *Server) moveNodeV2(w http.ResponseWriter, r *http.Request) {
	if s.AnsweredUnderWriteSchema(w, r, s.moveNodeV2) {
		return
	}
	key, id := r.PathValue("key"), r.PathValue("id")
	if !s.RequireIssueV2(w, r, key) {
		return
	}
	input := core.V2Body[moveNodeV2Input](r)
	if _, _, ok := conversationNode(key, id); ok {
		s.moveConversationNode(w, r, key, id, input)
		return
	}
	r, write, ok := s.openBlockWrite(w, r, key, id, input.Actor)
	if !ok {
		return
	}
	changed, err := s.writeBlocks(r, write, func(ctx context.Context, tx pgx.Tx, source *issuetree.StoreSource) ([]documentEdit, error) {
		return s.planBlockMove(ctx, tx, source, write, input)
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, NodeMoved{Node: graphkit.EndOf(write.node), Changed: changed})
}

func (s *Server) deleteNodeV2(w http.ResponseWriter, r *http.Request) {
	if s.AnsweredUnderWriteSchema(w, r, s.deleteNodeV2) {
		return
	}
	key, id := r.PathValue("key"), r.PathValue("id")
	if !s.RequireIssueV2(w, r, key) {
		return
	}
	actor := core.V2Body[core.ActorInput](r).Actor
	if kind, node, ok := conversationNode(key, id); ok {
		if _, ok := (&nodes.Server{Server: s.Server}).WriteNodes(w, r, nodes.NodesWrite{
			Issue: key, Actor: actor,
			Ops: func(ctx context.Context, tx pgx.Tx) ([]conversationnodes.NodeOperation, error) {
				return conversationDeletes(ctx, tx, kind, node)
			},
		}); ok {
			w.WriteHeader(http.StatusNoContent)
		}
		return
	}
	r, write, ok := s.openBlockWrite(w, r, key, id, actor)
	if !ok {
		return
	}
	if _, err := s.writeBlocks(r, write, func(ctx context.Context, tx pgx.Tx, source *issuetree.StoreSource) ([]documentEdit, error) {
		return s.planBlockDelete(ctx, tx, source, write)
	}); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func conversationNode(key, id string) (kind, node string, ok bool) {
	kind, node, ok = conversationnodes.NamedNode(key, conversationAddress(key, id))
	return kind, node, ok && (kind == graphstore.KindRequirement || kind == graphstore.KindCheck)
}

func conversationAddress(key, id string) string {
	kind, address, named := strings.Cut(id, "/")
	switch {
	case !named || strings.HasPrefix(id, "dispatch://"):
		return id
	case kind == graphstore.KindIssue:
		return "dispatch://" + address
	case kind == graphstore.KindAsk || kind == graphstore.KindComment || kind == graphstore.KindMessage:
		return conversationnodes.PostAddress(key, kind, address)
	}
	return conversationnodes.Address(kind, address)
}

func (s *Server) moveConversationNode(w http.ResponseWriter, r *http.Request, key, id string, input moveNodeV2Input) {
	under := conversationAddress(key, input.Parent)
	after := under
	if input.After != nil {
		after = conversationAddress(key, *input.After)
	}
	var moved NodeMoved
	var ok bool
	moved.Changed, ok = (&nodes.Server{Server: s.Server}).WriteNodes(w, r, nodes.NodesWrite{
		Issue: key, Actor: input.Actor,
		Ops: func(context.Context, pgx.Tx) ([]conversationnodes.NodeOperation, error) {
			return []conversationnodes.NodeOperation{{
				Op: conversationnodes.OpMove, Node: conversationAddress(key, id), Under: under, After: after,
			}}, nil
		},
		Keep: func(_ context.Context, _ pgx.Tx, written []conversationnodes.Written) error {
			moved.Node = graphkit.ReasoningEnd{
				Address: written[0].Address(), Kind: written[0].Kind, State: written[0].State, Visibility: graphstore.VisibilityProject,
			}
			return nil
		},
	})
	if ok {
		routing.WriteJSON(w, http.StatusOK, moved)
	}
}

func conversationDeletes(ctx context.Context, q store.Queryer, kind, id string) ([]conversationnodes.NodeOperation, error) {
	beneath := []graphstore.Sibling{{Kind: kind, ID: id}}
	var ops []conversationnodes.NodeOperation
	for index := 0; index < len(beneath); index++ {
		node := beneath[index]
		ops = append(ops, conversationnodes.NodeOperation{Op: conversationnodes.OpDelete, Node: conversationnodes.Address(node.Kind, node.ID)})
		children, err := graphstore.Siblings(ctx, q, node.Kind, node.ID)
		if err != nil {
			return nil, err
		}
		for _, child := range children {
			if child.Kind != graphstore.KindRequirement && child.Kind != graphstore.KindCheck {
				continue
			}
			stored, held, err := graphstore.ReadAnyNode(ctx, q, child.Kind, child.ID)
			if err != nil {
				return nil, err
			}
			if held && stored.State != graphstore.StateGone {
				beneath = append(beneath, child)
			}
		}
	}
	return ops, nil
}

type blockWrite struct {
	key      string
	node     model.GraphNode
	reader   model.Actor
	viewer   model.Viewer
	actor    model.Actor
	artifact model.Artifact
}

type documentEdit struct {
	artifact model.Artifact
	ops      []model.EditOp
}

func (s *Server) openBlockWrite(w http.ResponseWriter, r *http.Request, key, id string, supplied *model.Actor) (*http.Request, *blockWrite, bool) {
	proving, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return r, nil, false
	}
	if r, ok = documentkit.Of(s.Server).WithDocumentWriter(w, r); !ok {
		return r, nil, false
	}
	actor, ok := s.RequireActor(w, r, supplied)
	if !ok {
		return r, nil, false
	}
	write, err := s.findBlockWrite(r.Context(), key, id, proving)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return r, nil, false
	}
	write.actor = actor
	return r, write, true
}

func (s *Server) findBlockWrite(ctx context.Context, key, id string, proving model.Actor) (*blockWrite, error) {
	reader, err := s.GraphReader(ctx, proving)
	if err != nil {
		return nil, err
	}
	viewer, err := s.RequestViewer(ctx)
	if err != nil {
		return nil, err
	}
	pool := s.Deps.Store.Pool
	write := &blockWrite{key: key, reader: reader.Reader(), viewer: viewer}
	if write.node, err = nodes.FindWrittenNode(ctx, pool, write.reader, key, id); err != nil {
		return nil, err
	}
	if write.node.Kind != refs.BlockNodeKind {
		return nil, core.Errorf(apicode.NodeNotEditable,
			"the %s %s is not moved or deleted here: this route takes a block of a document, and a requirement or a check of the conversation",
			write.node.Kind, write.node.Ref)
	}
	block, err := s.writtenBlock(ctx, s.issueTree(pool, write), write)
	if err != nil {
		return nil, treeOrderRefusal(err)
	}
	if write.artifact, err = core.LiveArtifact(core.LoadArtifactRowByID(ctx, pool, block.ArtifactID)); err != nil {
		return nil, err
	}
	return write, editedDocumentRefusal(ctx, pool, write.artifact)
}

func (s *Server) writtenBlock(ctx context.Context, source *issuetree.StoreSource, write *blockWrite) (issuetree.PlacedBlock, error) {
	block, found, err := source.PlacedBlock(ctx, write.node.ID)
	if err == nil && !found {
		err = graphkit.NodeNotFound(write.key, write.node.ID)
	}
	return block, err
}

func (s *Server) issueTree(q store.Queryer, write *blockWrite) *issuetree.StoreSource {
	return issuetree.NewStoreSource(q, write.key, write.reader, write.viewer)
}

func treeOrderRefusal(err error) error {
	if errors.Is(err, issuetree.ErrDocumentOrderOwed) {
		return treeIndexOwed("a document of the issue")
	}
	return err
}

func treeIndexOwed(document string) error {
	refusal := core.Errorf(apicode.BlockIndexOwed,
		"the block index of %s is owed, so the places of its blocks in the tree are not known now. Nothing was written. Retry after %d seconds",
		document, core.BlockIndexOwedRetryAfter)
	refusal.RetryAfter = core.BlockIndexOwedRetryAfter
	return refusal
}

func (s *Server) writeBlocks(r *http.Request, write *blockWrite, plan func(ctx context.Context, tx pgx.Tx, source *issuetree.StoreSource) ([]documentEdit, error)) (bool, error) {
	personScoped := s.personScoped(r, write.actor)
	ctx, load := s.Deps.Docs.LoadBeforeLock(r.Context(), write.artifact.ID, *store.OwnerOf(write.artifact.IssueKey, &write.artifact.ID))
	r = r.WithContext(ctx)
	tx, err := s.BeginInTurnLoading(ctx, load, func(ctx context.Context, tx pgx.Tx) error {
		_, err := s.admitDocumentEdit(ctx, r, tx, write.artifact, write.actor)
		return err
	})
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	documentCtx, ledger := s.Deps.Docs.Join(ctx, tx)
	defer ledger.Discard()
	if personScoped {
		documentCtx = docs.WithPersonScope(documentCtx)
	}
	source := s.issueTree(tx, write)
	owed, err := source.IndexOwed(ctx, issuetree.Position{Kind: refs.BlockNodeKind, ID: write.node.ID})
	if err != nil {
		return false, err
	}
	if owed != nil {
		document := "a document of the issue"
		if len(owed.Documents) > 0 {
			document = owed.Documents[0].Slug
		}
		return false, treeIndexOwed(document)
	}
	edits, err := plan(documentCtx, tx, source)
	if err != nil {
		return false, treeOrderRefusal(err)
	}
	var edited []string
	var published []*model.Event
	for _, edit := range edits {
		if edit.artifact.ID != write.artifact.ID {
			if _, err := s.admitDocumentEdit(ctx, r, tx, edit.artifact, write.actor); err != nil {
				return false, err
			}
		}
		outcome, err := s.Deps.Docs.ApplyOps(documentCtx, edit.artifact.ID, edit.ops, write.actor, nil)
		if err != nil {
			return false, err
		}
		if !outcome.Changed {
			continue
		}
		edited = append(edited, edit.artifact.ID)
		_, event, err := s.saveEdit(documentCtx, tx, ledger, edit.artifact, "", write.actor)
		if err != nil {
			return false, err
		}
		if event != nil {
			published = append(published, event)
		}
	}
	s.PublishFirst(ctx, ledger, published...)
	if err := ledger.CommitReading(ctx, nil); err != nil {
		return false, err
	}
	for _, artifactID := range edited {
		s.Deps.Docs.ScheduleSettlement(artifactID)
	}
	return len(edited) > 0, nil
}

type blockParent struct {
	issuetree.Position
	named string
	block *issuetree.PlacedBlock
}

func findBlockParent(ctx context.Context, source *issuetree.StoreSource, write *blockWrite, block issuetree.PlacedBlock, named string) (blockParent, error) {
	parent := blockParent{named: named}
	kind, id, _ := graphkit.DecodeNodeAddress(named)
	parent.Position = issuetree.Position{Kind: kind, ID: id}
	switch kind {
	case graphstore.KindIssue:
		if id == write.key && block.UnderIssue {
			return parent, nil
		}
	case graphstore.KindArtifact:
		if id == write.artifact.RefKey {
			return parent, nil
		}
	case refs.BlockNodeKind:
		placed, found, err := source.PlacedBlock(ctx, id)
		if err != nil {
			return blockParent{}, err
		}
		if found && (placed.ArtifactID == block.ArtifactID || placed.NodeID == block.Serves) {
			parent.block = &placed
			return parent, nil
		}
	}
	document := refs.ArtifactRef(write.artifact.IssueKey, write.artifact.Project, write.artifact.SessionID, write.artifact.Slug, write.artifact.Kind, write.artifact.Primary)
	tops := document
	if block.UnderIssue {
		tops = "the issue itself, dispatch://" + write.key + ", " + document
	}
	return blockParent{}, core.Errorf(apicode.UnderInput,
		"parent names no node that %s can stand under: give %s or the address of a block of that document that you can read",
		write.node.Ref, tops)
}

func (s *Server) planBlockMove(ctx context.Context, _ pgx.Tx, source *issuetree.StoreSource, write *blockWrite, input moveNodeV2Input) ([]documentEdit, error) {
	block, err := s.writtenBlock(ctx, source, write)
	if err != nil {
		return nil, err
	}
	parent, err := findBlockParent(ctx, source, write, block, input.Parent)
	if err != nil {
		return nil, err
	}
	under, err := source.BlocksUnder(ctx, parent.Position)
	if err != nil {
		return nil, err
	}
	siblings := slices.DeleteFunc(under[0], func(sibling issuetree.PlacedBlock) bool { return sibling.ArtifactID != block.ArtifactID })
	after, err := blockAfter(write, parent, block, siblings, input.After)
	if err != nil {
		return nil, err
	}
	if after == nil && len(siblings) > 0 && siblings[0].NodeID == block.NodeID {
		return nil, nil
	}
	blocks, err := s.Deps.Docs.BlocksToWrite(ctx, block.ArtifactID)
	if err != nil {
		return nil, err
	}
	held, found := blocksWithin(blocks, block.BlockID)
	if !found {
		return nil, graphkit.NodeNotFound(write.key, write.node.ID)
	}
	moved := []string{block.BlockID}
	for _, inside := range held {
		moved = append(moved, inside.ID)
	}
	if parent.block != nil && parent.block.ArtifactID == block.ArtifactID && slices.Contains(moved, parent.block.BlockID) {
		return nil, core.Errorf(apicode.NodeUnderItself, "%s is %s itself or stands under it, so the move would put the node under itself",
			parent.named, write.node.Ref)
	}
	op, err := blockMove(write, parent, block, siblings, after, blocks)
	if err != nil {
		return nil, err
	}
	if err := s.Deps.Docs.RefuseMovedAnsweredAsks(ctx, block.ArtifactID, moved, write.actor); err != nil {
		return nil, err
	}
	return []documentEdit{{artifact: write.artifact, ops: []model.EditOp{op}}}, nil
}

func blockAfter(write *blockWrite, parent blockParent, block issuetree.PlacedBlock, siblings []issuetree.PlacedBlock, named *string) (*issuetree.PlacedBlock, error) {
	if named == nil {
		return nil, nil
	}
	kind, id, _ := graphkit.DecodeNodeAddress(*named)
	if kind == parent.Kind && id == parent.ID {
		return nil, nil
	}
	for _, sibling := range siblings {
		if kind == refs.BlockNodeKind && sibling.NodeID == id && id != block.NodeID {
			return &sibling, nil
		}
	}
	return nil, core.Errorf(apicode.UnderInput, "%s; both stand in one document",
		conversationnodes.AfterRefused("the "+pmdoc.BlockNoun(block.Type), parent.named, *named))
}

func blockMove(write *blockWrite, parent blockParent, block issuetree.PlacedBlock, siblings []issuetree.PlacedBlock, after *issuetree.PlacedBlock, blocks []model.ArtifactBlock) (model.EditOp, error) {
	op := model.EditOp{Op: "move", Block: block.BlockID}
	holder := parent.block
	drawnUnder := parent.block != nil && parent.block.NodeID == block.Serves
	switch {
	case after != nil:
		op.After = "block:" + after.BlockID
		if !after.Nested {
			holder = nil
		}
	case len(siblings) > 0:
		op.Before = "block:" + siblings[0].BlockID
		if !siblings[0].Nested {
			holder = nil
		}
	case drawnUnder && parent.block.ArtifactID == block.ArtifactID && !parent.block.Nested:
		op.After, holder = "block:"+parent.block.BlockID, nil
	case drawnUnder || parent.block == nil:
		op.After, holder = "end", nil
	}
	refused := func(why string) error {
		return core.Errorf(apicode.InsertDoesNotFit, "the %s %s cannot stand under %s: %s", pmdoc.BlockNoun(block.Type), write.node.Ref, parent.named, why)
	}
	switch {
	case holder != nil && !pmdoc.AdmitsChild(holder.Type, block.Type):
		return op, refused(fmt.Sprintf("the document's text cannot hold a %s block in a %s block", pmdoc.BlockNoun(block.Type), pmdoc.BlockNoun(holder.Type)))
	case holder == nil && block.Serves != "" && !drawnUnder:
		return op, refused("it serves one requirement alone and stands under that one: change what it serves first")
	case holder == nil && parent.block != nil && !drawnUnder:
		return op, refused("only the checks that serve it alone stand under it there")
	}
	if op.After != "" || op.Before != "" {
		return op, nil
	}
	last, found := lastOfContent(blocks, *holder, block.BlockID)
	if !found {
		return op, refused("it holds no text that the node could follow")
	}
	op.After = "block:" + last
	return op, nil
}

func blocksWithin(blocks []model.ArtifactBlock, id string) ([]model.ArtifactBlock, bool) {
	at := slices.IndexFunc(blocks, func(block model.ArtifactBlock) bool { return block.ID == id })
	if at < 0 {
		return nil, false
	}
	end := at + 1
	for end < len(blocks) && blocks[end].From < blocks[at].To {
		end++
	}
	return blocks[at+1 : end], true
}

func lastOfContent(blocks []model.ArtifactBlock, holder issuetree.PlacedBlock, moved string) (last string, found bool) {
	held, _ := blocksWithin(blocks, holder.BlockID)
	end := 0
	for _, block := range held {
		if block.From < end {
			continue
		}
		end = block.To
		if block.ID != moved && !pmdoc.AdmitsAfterContent(holder.Type, block.Type) {
			last, found = block.ID, true
		}
	}
	return last, found
}

type documentCut struct {
	artifact model.Artifact
	blocks   []model.ArtifactBlock
	removed  []string
	ops      []model.EditOp
}

func (s *Server) planBlockDelete(ctx context.Context, tx pgx.Tx, source *issuetree.StoreSource, write *blockWrite) ([]documentEdit, error) {
	block, err := s.writtenBlock(ctx, source, write)
	if err != nil {
		return nil, err
	}
	cuts := []*documentCut{{artifact: write.artifact}}
	for next := []issuetree.PlacedBlock{block}; len(next) > 0; next = next[1:] {
		cut, err := s.documentCutOf(ctx, tx, &cuts, next[0].ArtifactID)
		if err != nil {
			return nil, err
		}
		held, found := blocksWithin(cut.blocks, next[0].BlockID)
		switch {
		case !found && next[0].NodeID == block.NodeID:
			return nil, graphkit.NodeNotFound(write.key, write.node.ID)
		case !found || slices.Contains(cut.removed, next[0].BlockID):
			continue
		}
		cut.ops = append(cut.ops, model.EditOp{Op: "delete", Block: next[0].BlockID})
		cut.removed = append(cut.removed, next[0].BlockID)
		positions := []issuetree.Position{{Kind: refs.BlockNodeKind, ID: next[0].NodeID}}
		for _, inside := range held {
			cut.removed = append(cut.removed, inside.ID)
			if inside.Type == graphstore.KindRequirement {
				positions = append(positions, issuetree.Position{Kind: refs.BlockNodeKind, ID: refs.BlockAddress(cut.artifact.RefKey, inside.ID)})
			}
		}
		under, err := source.BlocksUnder(ctx, positions...)
		if err != nil {
			return nil, err
		}
		for _, child := range slices.Concat(under...) {
			if !child.Nested {
				next = append(next, child)
			}
		}
	}
	if err := refuseRemovedResults(ctx, tx, write, cuts); err != nil {
		return nil, err
	}
	if err := removeStandingNodes(ctx, tx, write, cuts); err != nil {
		return nil, err
	}
	edits := make([]documentEdit, len(cuts))
	for index, cut := range cuts {
		edits[index] = documentEdit{artifact: cut.artifact, ops: cut.ops}
	}
	return edits, nil
}

func (s *Server) documentCutOf(ctx context.Context, tx pgx.Tx, cuts *[]*documentCut, artifactID string) (*documentCut, error) {
	index := slices.IndexFunc(*cuts, func(cut *documentCut) bool { return cut.artifact.ID == artifactID })
	if index < 0 {
		artifact, err := core.LiveArtifact(core.LoadArtifactRowByID(ctx, tx, artifactID))
		if err != nil {
			return nil, err
		}
		index = len(*cuts)
		*cuts = append(*cuts, &documentCut{artifact: artifact})
	}
	cut := (*cuts)[index]
	if cut.blocks == nil {
		blocks, err := s.Deps.Docs.BlocksToWrite(ctx, artifactID)
		if err != nil {
			return nil, err
		}
		cut.blocks = blocks
	}
	return cut, nil
}

func refuseRemovedResults(ctx context.Context, tx pgx.Tx, write *blockWrite, cuts []*documentCut) error {
	var held []string
	for _, cut := range cuts {
		rows, err := tx.Query(ctx, `
			select distinct check_block_id from check_results
			where check_artifact_id = $1::uuid and check_block_id = any($2::text[])
			order by check_block_id`, cut.artifact.ID, cut.removed)
		if err != nil {
			return fmt.Errorf("read the results recorded on removed checks: %w", err)
		}
		checks, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return fmt.Errorf("read the results recorded on removed checks: %w", err)
		}
		document := refs.ArtifactRef(cut.artifact.IssueKey, cut.artifact.Project, cut.artifact.SessionID, cut.artifact.Slug, cut.artifact.Kind, cut.artifact.Primary)
		for _, check := range checks {
			held = append(held, refs.BlockRef(document, check))
		}
	}
	if len(held) == 0 {
		return nil
	}
	return core.Errorf(apicode.NodeHasResult,
		"%s is not deleted: a result is recorded on %s, and a result is never deleted. Move the checks with results out of the node first, or keep it",
		write.node.Ref, strings.Join(held, ", "))
}

func removeStandingNodes(ctx context.Context, tx pgx.Tx, write *blockWrite, cuts []*documentCut) error {
	var removed []string
	for _, cut := range cuts {
		for _, block := range cut.removed {
			removed = append(removed, refs.BlockAddress(cut.artifact.RefKey, block))
		}
	}
	standing, err := graphstore.StandingOn(ctx, tx, refs.BlockNodeKind, removed, refs.StandingKinds())
	if err != nil || len(standing) == 0 {
		return err
	}
	at, err := issuekit.TransactionNow(ctx, tx)
	if err != nil {
		return err
	}
	_, err = graphstore.WriteState(ctx, tx, standing, graphstore.StateGone, at, write.actor)
	return err
}
