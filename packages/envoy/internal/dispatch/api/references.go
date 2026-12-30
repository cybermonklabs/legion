package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"

	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes"
	"github.com/sjawhar/envoy/internal/dispatch/blockwire"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func (s *server) getReferences(w http.ResponseWriter, r *http.Request) {
	actor, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	values, undecodable := url.ParseQuery(r.URL.RawQuery)
	if undecodable != nil && queryNames(r.URL.RawQuery, "dependency_kind") {
		s.WriteHandlerError(w, r, core.Errorf(apicode.InvalidQuery,
			"dependency_kind: the query names dependency_kind and does not decode (%v): send a query in which each pair decodes", undecodable))
		return
	}
	query, ref, unknownKinds, err := parseReferencesQuery(values, s.Deps.Origins)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	view := values["view"]
	if len(view) > 1 || (len(view) == 1 && view[0] != "node") {
		s.WriteHandlerError(w, r, core.Errorf(apicode.InvalidQuery, "view must be given once, as node"))
		return
	}
	nodeOnly := len(view) == 1
	if nodeOnly {
		core.NoteReadShape(r.Context(), core.ReadShape{Members: []core.ReadShapeMember{{Name: "view", Value: "node"}}})
	}
	answer, ok := s.readReferences(w, r, actor, query, ref, unknownKinds, nodeOnly)
	if !ok {
		return
	}
	core.WriteJSON(w, http.StatusOK, answer)
}

func (s *server) readReferences(
	w http.ResponseWriter, r *http.Request, caller model.Actor, query refs.Query, ref text.Ref, unknownKinds []string, nodeOnly bool,
) (core.GraphReferencesRead, bool) {
	r = core.RequestWithViewer(r, caller)
	var who model.Actor
	var node model.GraphNode
	short, shortMessage := refs.MessageReferencePrefix(ref)
	if query.Direction == "in" && shortMessage {
		var err error
		r, who, ref, node, err = s.readShortMessageReference(r, caller, ref, short)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return core.GraphReferencesRead{}, false
		}
		target, _ := refs.TargetOf(ref)
		query.Kind, query.ID = target.Kind, target.ID
	} else {
		var err error
		who, err = s.GraphReader(r.Context(), caller)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return core.GraphReferencesRead{}, false
		}
		var ok bool
		if node, ok = s.readReferenceSubject(w, r, who, &query, ref); !ok {
			return core.GraphReferencesRead{}, false
		}
	}
	if node.Pin != nil && node.Pin.State == "removed" {
		if core.ViewerHidesRows(r.Context()) {
			projectStatusReference(&node, core.ProjectSeen(r.Context()))
		}
		trees := texttrees.Wanted(r)
		prefixes, err := s.ReadGraphPrefixes(r.Context(), node, trees)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return core.GraphReferencesRead{}, false
		}
		footnotes := s.ReadGraphFootnotes(r.Context(), node, nil, trees, &prefixes)
		reader := s.ReadDisplayTrees(r.Context(), trees)
		answer := core.GraphReferencesRead{Node: core.GraphNodeRead{GraphNode: node}, Edges: []core.GraphEdgeRead{}, UnknownKinds: unknownKinds}
		answer.Node.Shape(reader, footnotes, prefixes)
		reader.Resolve()
		return answer, true
	}
	readEdges := !nodeOnly && (len(query.Kinds) > 0 || len(unknownKinds) == 0)
	if readEdges && query.Since != nil {
		safe, err := s.SinceHorizon(r.Context(), core.ReferencesSinceWait)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return core.GraphReferencesRead{}, false
		}
		query.Through = &safe
	}
	trees := texttrees.Wanted(r)
	edges := []refs.Edge{}
	var listed graphEdgeList
	if readEdges {
		read, err := s.inReferencesListRead(r.Context(), who, query, trees)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return core.GraphReferencesRead{}, false
		}
		listed, edges = read, read.edges
	}
	if core.ViewerHidesRows(r.Context()) {
		projectStatusReference(&node, core.ProjectSeen(r.Context()))
	}
	prefixes, err := s.ReadGraphPrefixes(r.Context(), node, trees)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return core.GraphReferencesRead{}, false
	}
	footnotes := s.ReadGraphFootnotes(r.Context(), node, edges, trees, &prefixes)
	reader := s.ReadDisplayTrees(r.Context(), trees)
	answer := core.GraphReferencesRead{
		Node:         core.GraphNodeRead{GraphNode: node},
		Edges:        graphEdgeReads(edges, trees, footnotes.Excerpts, s.graphExcerptsHidden(listed, trees)),
		UnknownKinds: unknownKinds,
	}
	answer.Node.Shape(reader, footnotes, prefixes)
	reader.Resolve()
	return answer, true
}

func (s *server) readReferenceSubject(w http.ResponseWriter, r *http.Request, who model.Actor, query *refs.Query, ref text.Ref) (model.GraphNode, bool) {
	if query.Direction == "in" {
		resolved, ok := s.wholeReference(w, r, ref, who)
		if !ok {
			return model.GraphNode{}, false
		}
		ref = resolved
		target, _ := refs.TargetOf(ref)
		query.Kind, query.ID = target.Kind, target.ID
	}
	ctx, pool := r.Context(), s.Deps.Store.Pool
	if ref.Kind == "block" && query.Kind != graphstore.KindLensBlock {
		var node model.GraphNode
		var err error
		if ref.Item != "" {
			node, err = s.itemBlockReferenceNode(ctx, who, *query, ref)
		} else {
			node, err = s.BlockReferenceNode(ctx, who, *query, ref)
		}
		if err != nil {
			s.writeMissingReference(w, r, who, ref, err)
		}
		return node, err == nil
	}
	if query.Direction == "out" && ref.Kind == "artifact" {
		node, found, err := core.DocumentAtAddress(ctx, pool, who, query.ID)
		if err != nil {
			s.WriteHandlerError(w, r, err)
		} else if !found {
			s.WriteHandlerError(w, r, core.Errorf(apicode.NotFound, "no document at %s", query.ID))
		} else {
			query.ID = node.ID
		}
		return node, err == nil && found
	}
	nodeCtx := ctx
	if query.Direction == "in" {
		nodeCtx = refs.WithResultNodes(ctx)
	}
	node, found, err := readReferenceNode(nodeCtx, pool, who, query.Kind, query.ID, query.Direction == "in")
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return model.GraphNode{}, false
	}
	if !found {
		s.writeMissingReference(w, r, who, ref, core.Errorf(apicode.NotFound, "no %s at %s", query.Kind, query.ID))
		return model.GraphNode{}, false
	}
	if query.Direction == "in" && ref.Kind == "artifact" {
		node, err = s.movedDocumentNode(ctx, who, query.ID, node)
		if err != nil {
			s.WriteHandlerError(w, r, err)
		}
	}
	return node, err == nil
}

func (s *server) readShortMessageReference(r *http.Request, who model.Actor, ref text.Ref, short refs.ShortID) (*http.Request, model.Actor, text.Ref, model.GraphNode, error) {
	ctx := r.Context()
	conversations := refs.ConversationsOf(ctx)
	var prefixes refs.PreparedMessagePrefixes
	var nodes refs.Prepared[map[refs.Target]model.GraphNode]
	var blockTexts map[refs.Target]string
	held, err := s.ReadMessageSnapshot(ctx, func(ctx context.Context, tx core.OneTripTx, viewer model.Viewer) error {
		who.Viewer = &viewer
		recorded := who.Recorded()
		var err error
		prefixes, err = refs.PrepareMessagePrefixes(ctx, tx, &recorded, refs.Viewer{
			Conversations: conversations, Origins: s.Deps.Origins, Projects: viewer, Documents: true,
		}, []refs.ShortID{short})
		if err != nil {
			return err
		}
		ids := prefixes.PossibleIDs(short)
		if len(ids) == 0 {
			return nil
		}
		var targets, blocks []refs.Target
		for _, id := range ids {
			targets = append(targets, refs.Target{Kind: "message", ID: id})
			if ref.Item == "message" {
				address := ref
				address.ID = id
				target, _ := refs.TargetOf(address)
				blocks = append(blocks, target)
			}
		}
		nodes, err = refs.PrepareReferenceNodes(refs.WithResultNodes(ctx), tx, who, append(targets, blocks...))
		if err != nil || len(blocks) == 0 {
			return err
		}
		blockTexts, _, err = refs.BlockTexts(ctx, tx, who, blocks)
		return err
	})
	if err != nil {
		return r, who, ref, model.GraphNode{}, err
	}
	r = r.WithContext(held)
	candidate, err := prefixes.Candidate(held, conversations, short)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return r, who, ref, model.GraphNode{}, err
	}
	if candidate.ID != "" {
		ref.ID = candidate.ID
	}
	target, _ := refs.TargetOf(ref)
	if candidate.ID == "" {
		if ref.Item == "message" {
			err = core.Errorf(apicode.NotFound, "no message %s", ref.ID)
		} else {
			err = core.Errorf(apicode.NotFound, "no %s at %s", target.Kind, target.ID)
		}
		return r, who, ref, model.GraphNode{}, err
	}
	found := nodes.ResolveWithOwnership(held, conversations, !prefixes.SessionDenied)
	node, ok := found[target]
	if ref.Item == "message" {
		parent, admitted := found[refs.Target{Kind: "message", ID: ref.ID}]
		switch {
		case !admitted:
			err = core.Errorf(apicode.NotFound, "no message %s", ref.ID)
		case !ok && parent.DeletedAt != nil:
			err = core.Errorf(apicode.NotFound, "no block %q in message %s: this message is deleted", ref.Block, ref.ID)
		case !ok:
			err = core.Errorf(apicode.NotFound, "no block %q in message %s", ref.Block, ref.ID)
		default:
			node.Text = blockTexts[target]
		}
	} else if !ok {
		err = core.Errorf(apicode.NotFound, "no %s at %s", target.Kind, target.ID)
	}
	return r, who, ref, node, err
}

func isGeneratedStatusReference(node *model.GraphNode) bool {
	return len(node.MadeBy) == 1 && contracts.IsDispatchStatusCommentActor(node.MadeBy[0].Kind, node.MadeBy[0].ID)
}

func projectStatusReference(node *model.GraphNode, sees func(string) bool) {
	if !isGeneratedStatusReference(node) {
		return
	}
	node.Text, _ = contracts.RedactDispatchStatusComment(node.Text, sees)
	if node.Pin != nil {
		if body, changed := contracts.RedactDispatchStatusComment(node.Pin.Text, sees); changed {
			pin := *node.Pin
			pin.Text = body
			node.Pin = &pin
		}
	}
}

func (s *server) wholeReference(w http.ResponseWriter, r *http.Request, ref text.Ref, who model.Actor) (text.Ref, bool) {
	block := ref.Kind == "block" && ref.Item == ""
	kind, scope, written, ok := refs.PrefixScope(mentions.Prefix{Ref: ref, Block: block})
	if !ok || !mentions.IsIDPrefix(written) {
		return ref, true
	}
	projects, err := s.RequestViewer(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return ref, false
	}
	viewer := refs.Viewer{Conversations: refs.ConversationsOf(r.Context()), Origins: s.Deps.Origins, Projects: projects, Documents: true}
	whole, err := s.WholeID(r.Context(), s.Deps.Store.Pool, kind, scope, written, who, viewer)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return ref, false
	}
	if whole == "" {
		return ref, true
	}
	if block {
		ref.Block = whole
	} else {
		ref.ID = whole
	}
	return ref, true
}

const sourceQuestionsCacheControl = "private, max-age=60"

const sourceQuestionsVary = "Cookie"

func (s *server) getReferenceQuestions(w http.ResponseWriter, r *http.Request) {
	actor, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	who := actor.Recorded()
	kind := strings.TrimSpace(r.URL.Query().Get("kind"))
	if !slices.Contains(refs.QuestionSourceKinds, kind) {
		s.WriteHandlerError(w, r, core.Errorf(apicode.InvalidKind,
			"kind %q is not one of %s", kind, strings.Join(refs.QuestionSourceKinds, ", ")))
		return
	}
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	if id == "" {
		s.WriteHandlerError(w, r, core.Errorf(apicode.InvalidQuery, "id is required"))
		return
	}
	trees := texttrees.Wanted(r)
	var canonicalID string
	if !mentions.IsIDPrefix(id) {
		if parsed, parseErr := uuid.Parse(id); parseErr == nil {
			canonicalID = parsed.String()
		}
	}
	r = core.RequestWithViewer(r, actor)
	var aad []byte
	if canonicalID != "" && s.QuestionMapSeal.Ready() {
		aad = s.questionMapAAD(trees, kind, canonicalID, who)
		matchedETag, notModified, checkErr := s.checkQuestionMapNotModified(r.Context(), aad, r.Header.Values("If-None-Match"))
		if checkErr != nil {
			s.WriteHandlerError(w, r, checkErr)
			return
		}
		if notModified {
			w.Header().Set("ETag", matchedETag)
			if kind != "artifact" {
				w.Header().Set("Cache-Control", sourceQuestionsCacheControl)
				w.Header().Add("Vary", sourceQuestionsVary)
			}
			w.WriteHeader(http.StatusNotModified)
			return
		}
	}
	answer, tagState, ok := s.readQuestionMapWithTag(w, r, actor, kind, id)
	if !ok {
		return
	}
	if tagState != nil && aad != nil {
		if etag, sealErr := s.QuestionMapSeal.Seal(aad, *tagState); sealErr == nil {
			w.Header().Set("ETag", etag)
		}
	}
	if kind != "artifact" {
		w.Header().Set("Cache-Control", sourceQuestionsCacheControl)
		w.Header().Add("Vary", sourceQuestionsVary)
	}
	core.WriteJSON(w, http.StatusOK, answer)
}

func (s *server) readQuestionMapWithTag(
	w http.ResponseWriter, r *http.Request, caller model.Actor, kind, id string,
) (displaymodel.ReferenceQuestions, *core.QuestionMapTagState, bool) {
	isPrefix := mentions.IsIDPrefix(id)
	id, ok := s.QuestionSourceID(w, r, caller, kind, id)
	if !ok {
		return displaymodel.ReferenceQuestions{}, nil, false
	}
	scope, mapMeta, err := s.readSourceQuestionMap(r.Context(), caller.Recorded(), kind, id)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return displaymodel.ReferenceQuestions{}, nil, false
	}
	answer, err := s.answerQuestionMap(kind, id, scope, mapMeta)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return displaymodel.ReferenceQuestions{}, nil, false
	}
	if isPrefix {
		return answer, nil, true
	}
	return answer, questionMapTag(kind, scope, mapMeta), true
}

func (s *server) answerQuestionMap(kind, id string, scope refs.ScopeMeta, found refs.QuestionMapMeta) (displaymodel.ReferenceQuestions, error) {
	if err := s.AskUses().RefuseQuestions(asking.Source{Kind: kind, ID: id}, scope, found); err != nil {
		return displaymodel.ReferenceQuestions{}, err
	}
	return displaymodel.ReferenceQuestions{Document: scope.Document, Questions: found.Sorted()}, nil
}

func (s *server) readSourceQuestionMap(ctx context.Context, who model.Actor, kind, id string) (refs.ScopeMeta, refs.QuestionMapMeta, error) {
	hooks := s.QuestionMapHooks
	var (
		scope   refs.ScopeMeta
		mapMeta refs.QuestionMapMeta
	)
	first := &pgx.Batch{}
	if kind == "artifact" {
		parsed, err := uuid.Parse(id)
		if err != nil {
			return refs.ScopeMeta{}, refs.QuestionMapMeta{}, nil
		}
		scope.Document = parsed.String()
		mapMeta, err = refs.QuestionMap(ctx, s.Deps.Store.Pool, who, scope.Document, s.QuestionBlocksCache)
		if err != nil {
			return refs.ScopeMeta{}, refs.QuestionMapMeta{}, err
		}
		if !mapMeta.HasPendingCopies() {
			if mapMeta.ProjectKey == "" {
				return scope, mapMeta, nil
			}
			viewer, err := s.RequestViewer(ctx)
			if err != nil {
				return refs.ScopeMeta{}, refs.QuestionMapMeta{}, err
			}
			scope, mapMeta = mapMeta.HeldTo(viewer, kind, scope)
			return scope, mapMeta, nil
		}
		if hooks != nil && hooks.BeforeCopySnapshot != nil {
			hooks.BeforeCopySnapshot()
		}
		refs.QueueQuestionMap(ctx, first, who, scope.Document, s.QuestionBlocksCache, &mapMeta)
	} else if !refs.QueueScopeOf(first, who, kind, id, &scope) && scope.Document == "" {
		return scope, refs.QuestionMapMeta{}, nil
	}
	snapshot, err := s.Deps.Store.Pool.ReadSnapshot(ctx, first)
	if err != nil {
		return refs.ScopeMeta{}, refs.QuestionMapMeta{}, err
	}
	defer snapshot.Rollback(ctx)
	ctx, viewer, err := core.SnapshotViewerOf(ctx, snapshot)
	if err != nil {
		return refs.ScopeMeta{}, refs.QuestionMapMeta{}, err
	}
	if kind != "artifact" {
		if scope.Document == "" {
			return scope, refs.QuestionMapMeta{}, nil
		}
		if hooks != nil && hooks.AfterScope != nil {
			hooks.AfterScope()
		}
		if mapMeta, err = refs.QuestionMap(ctx, snapshot, who, scope.Document, s.QuestionBlocksCache); err != nil {
			return refs.ScopeMeta{}, refs.QuestionMapMeta{}, err
		}
	}
	last := &pgx.Batch{}
	if mapMeta.HasPendingCopies() {
		if hooks != nil && hooks.BeforeCopy != nil {
			hooks.BeforeCopy()
		}
		refs.QueueQuestionMapCopies(last, who, &mapMeta)
	}
	if err := snapshot.Commit(ctx, last); err != nil {
		return refs.ScopeMeta{}, refs.QuestionMapMeta{}, err
	}
	scope, mapMeta = mapMeta.HeldTo(viewer, kind, scope)
	return scope, mapMeta, nil
}

func questionMapTag(kind string, scope refs.ScopeMeta, mapMeta refs.QuestionMapMeta) *core.QuestionMapTagState {
	if !mapMeta.Stored || !mapMeta.Visible || scope.CrossedOwner || mapMeta.NoTagOpeningLineOnly || mapMeta.NoTagUnbackedCopy {
		return nil
	}
	state := &core.QuestionMapTagState{
		DocID:      scope.Document,
		DocRev:     mapMeta.DocumentRev,
		ProjectKey: mapMeta.ProjectKey,
		ProjectRev: mapMeta.ProjectRev,
		CopyDocs:   copySourceDocsToTag(mapMeta.CopySourceDocs),
	}
	if kind == "artifact" {
		state.OwnerIssueKey, state.OwnerArtifactID, state.OwnerRev = mapMeta.OwnerIssueKey, mapMeta.OwnerArtifactID, mapMeta.OwnerRev
	} else {
		state.OwnerIssueKey, state.OwnerArtifactID, state.OwnerRev = scope.OwnerIssueKey, scope.OwnerArtifactID, scope.OwnerRev
	}
	return state
}

func (s *server) movedDocumentNode(ctx context.Context, who model.Actor, refKey string, document model.GraphNode) (model.GraphNode, error) {
	pool := s.Deps.Store.Pool
	reached, moved, err := graphstore.MovedTo(ctx, pool, refKey)
	if err != nil || !moved {
		return document, err
	}
	lens, found, err := readReferenceNode(ctx, pool, who, graphstore.KindLens, reached.Lens, true)
	if err != nil || !found {
		return document, err
	}
	return lens, nil
}

func readReferenceNode(ctx context.Context, q store.Queryer, who model.Actor, kind, id string, byRefKey bool) (model.GraphNode, bool, error) {
	read, err := refs.PrepareNode(ctx, q, who, kind, id, byRefKey)
	if err != nil {
		return model.GraphNode{}, false, err
	}
	node := read.Resolve(ctx, refs.ConversationsOf(ctx))
	return node.Node, node.Found, nil
}

func (s *server) itemBlockReferenceNode(ctx context.Context, who model.Actor, query refs.Query, ref text.Ref) (model.GraphNode, error) {
	pool := s.Deps.Store.Pool
	kind := refs.ItemKind(ref.Item)
	noun := itemBlockNoun(ref.Item)
	item, found, err := readReferenceNode(ctx, pool, who, ref.Item, ref.ID, true)
	if err != nil {
		return model.GraphNode{}, err
	}
	if !found {
		return model.GraphNode{}, core.Errorf(apicode.NotFound, "no %s %s", ref.Item, ref.ID)
	}
	node, current, err := readReferenceNode(ctx, pool, who, query.Kind, query.ID, true)
	if err != nil {
		return model.GraphNode{}, err
	}
	if current {
		if node.Text, err = refs.CurrentItemBlockText(ctx, pool, kind, query.ID); err != nil {
			return model.GraphNode{}, err
		}
	}
	if ref.Pin == 0 {
		if !current {
			return model.GraphNode{}, itemBlockNotFound(ctx, pool, kind, item.ID,
				fmt.Sprintf("no %s %q in %s %s", noun, ref.Block, ref.Item, item.ID))
		}
		return node, nil
	}
	return pinnedItemBlockNode(ctx, pool, who, item, node, current, query.ID, ref)
}

func pinnedItemBlockNode(ctx context.Context, q store.Queryer, who model.Actor, item, node model.GraphNode, current bool, nodeID string, ref text.Ref) (model.GraphNode, error) {
	kind := refs.ItemKind(ref.Item)
	noun := itemBlockNoun(ref.Item)
	at, err := refs.ItemBlockAt(ctx, q, kind, item.ID, ref.Block, ref.Pin)
	if err != nil {
		return model.GraphNode{}, err
	}
	switch {
	case ref.Pin > at.Current:
		return model.GraphNode{}, itemBlockNotFound(ctx, q, kind, item.ID,
			fmt.Sprintf("no revision %d of %s %s; its current revision is %d", ref.Pin, ref.Item, item.ID, at.Current))
	case at.Text == nil:
		return model.GraphNode{}, itemBlockNotFound(ctx, q, kind, item.ID,
			fmt.Sprintf("no %s %q in %s %s at revision %d", noun, ref.Block, ref.Item, item.ID, ref.Pin))
	}
	pin := &model.BlockPin{Version: ref.Pin, Ref: refs.BlockRef(item.Ref, ref.Block) + "@v" + strconv.Itoa(ref.Pin), Text: *at.Text}
	if !current {
		removed, held, err := refs.RemovedItemBlockNode(ctx, q, who, kind, nodeID, at.RemovedRevision)
		if err != nil {
			return model.GraphNode{}, err
		}
		if !held {
			return model.GraphNode{}, core.Errorf(apicode.NotFound, "no %s %q in %s %s", noun, ref.Block, ref.Item, item.ID)
		}
		pin.State, pin.RemovedVersion = "removed", at.RemovedRevision
		removed.Pin = pin
		return removed, nil
	}
	pin.State = "unchanged"
	if node.Text != pin.Text {
		pin.State = "changed"
	}
	node.Pin = pin
	return node, nil
}

func itemBlockNoun(kind string) string {
	if kind == string(refs.ItemAsk) {
		return "part"
	}
	return "block"
}

func itemBlockNotFound(ctx context.Context, q store.Queryer, kind refs.ItemKind, itemID, missing string) error {
	deleted, err := postIsDeleted(ctx, q, kind, itemID)
	if err != nil {
		return err
	}
	if deleted {
		return core.Errorf(apicode.NotFound, "%s: this %s is deleted", missing, kind)
	}
	return core.Errorf(apicode.NotFound, "%s", missing)
}

func postIsDeleted(ctx context.Context, q store.Queryer, kind refs.ItemKind, itemID string) (bool, error) {
	if kind != refs.ItemComment && kind != refs.ItemMessage {
		return false, nil
	}
	items, _, err := kind.ItemTable()
	if err != nil {
		return false, err
	}
	var deleted bool
	if err := q.QueryRow(ctx, `
		select deleted_at is not null from `+items+` where id = $1
	`, itemID).Scan(&deleted); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		return false, fmt.Errorf("read the delete mark of %s %s: %w", kind, itemID, err)
	}
	return deleted, nil
}

func (s *server) writeMissingReference(w http.ResponseWriter, r *http.Request, who model.Actor, ref text.Ref, missing error) {
	if refused, ok := errors.AsType[*apicode.Refused](missing); ok && refused.Code == apicode.NotFound && !s.directMessageReadable(w, r, who, ref) {
		return
	}
	s.WriteHandlerError(w, r, missing)
}

func (s *server) directMessageReadable(w http.ResponseWriter, r *http.Request, who model.Actor, ref text.Ref) bool {
	if ref.Kind != "message" && ref.Item != "message" {
		return true
	}
	id, err := uuid.Parse(ref.ID)
	if err != nil {
		return true
	}
	direct, err := refs.DirectMessageReference(r.Context(), s.Deps.Store.Pool, who, id.String())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	if !direct {
		return true
	}
	_, ok := s.readableThreadAs(w, r, id.String(), core.RequestSession(r))
	return ok
}

func parseReferencesQuery(values url.Values, origins text.Origins) (refs.Query, text.Ref, []string, error) {
	query, ref, unknownKinds, err := referencesQueryFor(values.Get("to"), values.Get("from"), values.Get("kind"), origins)
	if err != nil {
		return refs.Query{}, text.Ref{}, nil, err
	}
	if given, present := values["dependency_kind"]; present {
		if len(given) != 1 {
			return refs.Query{}, text.Ref{}, nil, core.Errorf(apicode.InvalidQuery,
				"dependency_kind is given %d times; it takes one value", len(given))
		}
		kind := given[0]
		if !slices.Contains(dependencyKinds, kind) {
			return refs.Query{}, text.Ref{}, nil, core.Errorf(apicode.InvalidQuery,
				"dependency_kind takes %s; %q is none of them", strings.Join(dependencyKinds, ", "), kind)
		}
		query.DependencyKind = kind
	}
	if since := strings.TrimSpace(values.Get("since")); since != "" {
		value, err := strconv.ParseInt(since, 10, 64)
		if err != nil || value < 0 {
			return refs.Query{}, text.Ref{}, nil, core.Errorf(apicode.InvalidSince, "since must be an event id")
		}
		query.Since = &value
	}
	return query, ref, unknownKinds, nil
}

var dependencyKinds = []string{string(notes.Build), string(notes.Runtime)}

func referencesQueryFor(to, from, kinds string, origins text.Origins) (refs.Query, text.Ref, []string, error) {
	to, from = strings.TrimSpace(to), strings.TrimSpace(from)
	if (to == "") == (from == "") {
		return refs.Query{}, text.Ref{}, nil, core.Errorf(apicode.InvalidReference, "exactly one of to or from is required")
	}
	raw, direction := to, "in"
	if from != "" {
		raw, direction = from, "out"
	}
	ref, err := core.ParseRequestRef(raw, origins)
	if err != nil {
		return refs.Query{}, text.Ref{}, nil, err
	}
	target, _ := refs.TargetOf(ref)
	query := refs.Query{Origins: origins, Direction: direction, Kind: target.Kind, ID: target.ID}
	var unknownKinds []string
	if kinds := strings.TrimSpace(kinds); kinds != "" {
		linkKinds := pmdoc.LinkKinds()
		for _, kind := range strings.Split(kinds, ",") {
			kind = strings.TrimSpace(kind)
			if !slices.Contains(blockwire.GraphEdgeKinds, kind) && !slices.Contains(linkKinds, kind) {
				unknownKinds = append(unknownKinds, kind)
				continue
			}
			query.Kinds = append(query.Kinds, kind)
		}
	}
	if len(query.Kinds) == 0 {
		switch {
		case direction == "in" && ref.Kind == "ask":
			query.ExcludeKinds = refs.AskBacklinkExclusions
		case ref.Kind == "artifact" || ref.Kind == "ask" || ref.Kind == "comment" || ref.Kind == "message":
			query.ExcludeKinds = []string{"part_of"}
		}
	}
	return query, ref, unknownKinds, nil
}

func (s *server) inReferencesListRead(ctx context.Context, who model.Actor, query refs.Query, trees bool) (graphEdgeList, error) {
	list := graphEdgeList{edges: []refs.Edge{}}
	var edges refs.Prepared[[]refs.Edge]
	err := s.inJITOffRead(ctx, "", func(tx pgx.Tx) error {
		var err error
		edges, err = refs.PrepareEdges(ctx, core.OneTripTx{Tx: tx, Pool: s.Deps.Store.Pool}, who, query, func(ready []refs.Edge) error {
			if query.Direction == "in" {
				if err := documentMentionExcerpts(ctx, tx, who, query, ready); err != nil {
					return err
				}
			}
			if trees {
				list.texts, err = graphExcerptBlockTexts(ctx, tx, who, ready)
			}
			return err
		})
		return err
	})
	if err == nil {
		list.edges = edges.Resolve(ctx, refs.ConversationsOf(ctx))
	}
	return list, err
}

func documentMentionExcerpts(ctx context.Context, q store.Queryer, who model.Actor, query refs.Query, edges []refs.Edge) error {
	stored, err := refs.StoredExcerpts(ctx, q, who, query.Kind, query.ID)
	if err != nil {
		return err
	}
	for index := range edges {
		edge := &edges[index]
		if edge.Kind != "mentions" || edge.Node.Kind != "artifact" {
			continue
		}
		if excerpt, found := stored[edge.Node.ID]; found {
			edge.ReplaceExcerpt(&excerpt, refs.ExcerptSource{})
		}
	}
	return nil
}

func (s *server) getArtifactReferences(w http.ResponseWriter, r *http.Request) {
	who, ok := s.ActingReader(w, r)
	if !ok {
		return
	}
	artifact, err := s.LoadArtifact(r.Context(), s.Deps.Store.Pool, r.PathValue("id"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	outgoing, err := refs.Outgoing(r.Context(), s.Deps.Store.Pool, who, artifact.ID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	reader, err := s.GraphReader(r.Context(), who)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	backlinks, err := refs.PrepareReferencedBy(r.Context(), s.Deps.Store.Pool, reader, artifact.RefKey, s.Deps.Origins)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	referencedBy := backlinks.Resolve(r.Context(), refs.ConversationsOf(r.Context()))
	answer := core.ArtifactReferencesRead{
		Outgoing:     seenOutgoing(r.Context(), outgoing),
		ReferencedBy: displaymodel.ReferencedByWithTrees(seenReferencedBy(r.Context(), referencedBy)),
	}
	for i := range answer.Outgoing {
		if artifact := answer.Outgoing[i].Artifact; artifact != nil {
			projected := core.VisibleArtifactAttribution(r.Context(), *artifact)
			answer.Outgoing[i].Artifact = &projected
		}
	}
	registerBacklinkExcerpts(answer.ReferencedBy, texttrees.Wanted(r))
	core.WriteJSON(w, http.StatusOK, answer)
}

func (s *server) referencesETag(answer []byte, latestOnly, trees bool) string {
	hash := sha256.New()
	if latestOnly {
		_, _ = io.WriteString(hash, "versions=latest\n")
	}
	_, _ = hash.Write(answer)
	return s.ListETag(hash, trees)
}

func artifactsByRefKeyStatement(columns, join string) string {
	return `
		select a.id::text, a.issue_key, coalesce(a.project_key, ''), a.session_id, a.ref_key, a.slug, a.name, a.kind, a.is_primary,
		       a.created_by, a.created_at, ad.deleted_at, ad.deleted_by,
		       ` + columns + `
		from artifacts a
		` + join + `
		left join artifact_deletions ad on ad.artifact_id = a.id
		where a.ref_key = any($1)
		order by a.ref_key, v.number
	`
}

var (
	artifactsByRefKeyQuery       = artifactsByRefKeyStatement(core.VersionColumns, `join artifact_versions v on v.artifact_id = a.id`)
	latestArtifactsByRefKeyQuery = artifactsByRefKeyStatement(
		`v.number, v.named, v.summary, v.authors, v.created_at, v.size, v.mime, v.sha256`,
		`join lateral (
			select v.number, v.named, v.summary, v.authors, v.created_at, `+versions.SizeOf("v")+` as size, v.mime, v.sha256
			from artifact_versions v where v.artifact_id = a.id order by v.number desc limit 1
		) v on true`)
)

func (s *server) loadArtifactsByRefKey(ctx context.Context, q core.Queryer, refKeys []string, latestOnly bool) (map[string]*model.Artifact, error) {
	artifacts := make(map[string]*model.Artifact, len(refKeys))
	if len(refKeys) == 0 {
		return artifacts, nil
	}
	query := artifactsByRefKeyQuery
	if latestOnly {
		query = latestArtifactsByRefKeyQuery
	}
	rows, err := q.Query(ctx, query, refKeys)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	authorsByJSON := map[string][]model.Actor{}
	for rows.Next() {
		var artifact model.Artifact
		var createdBy, authors, deletedBy []byte
		var deletedAt *time.Time
		var version model.Version
		if err := rows.Scan(
			&artifact.ID,
			&artifact.IssueKey,
			&artifact.Project,
			&artifact.SessionID,
			&artifact.RefKey,
			&artifact.Slug,
			&artifact.Name,
			&artifact.Kind,
			&artifact.Primary,
			&createdBy,
			&artifact.CreatedAt,
			&deletedAt,
			&deletedBy,
			&version.Number,
			&version.Named,
			&version.Summary,
			&authors,
			&version.CreatedAt,
			&version.Size,
			&version.MIME,
			&version.SHA256,
		); err != nil {
			return nil, err
		}
		current, found := artifacts[artifact.RefKey]
		if !found {
			if err := json.Unmarshal(createdBy, &artifact.CreatedBy); err != nil {
				return nil, fmt.Errorf("decode artifact author: %w", err)
			}
			var err error
			if artifact.DeletedAt, artifact.DeletedBy, err = model.DeletedPostMark(deletedAt, deletedBy); err != nil {
				return nil, fmt.Errorf("decode the deleted mark of document %s: %w", artifact.ID, err)
			}
			current = &artifact
			artifacts[artifact.RefKey] = current
		}
		decoded, ok := authorsByJSON[string(authors)]
		if !ok {
			if err := json.Unmarshal(authors, &decoded); err != nil {
				return nil, fmt.Errorf("decode artifact version authors: %w", err)
			}
			decoded = slices.Clip(decoded)
			authorsByJSON[string(authors)] = decoded
		}
		version.Authors = decoded
		current.Versions = append(current.Versions, version)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, artifact := range artifacts {
		model.StateFileTokens(artifact.Kind, artifact.Versions)
	}
	return artifacts, nil
}
