package graph

import (
	"bytes"
	"context"

	"errors"
	"fmt"

	"net/http"
	"net/url"

	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/architecture/notes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/blockwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/httpanswer"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text/mentions"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/usecases/asking"
)

func (s *Server) getReferences(w http.ResponseWriter, r *http.Request) {
	httpanswer.DeclareReadBound(w, referencesReadBound)
	actor, human, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	values, undecodable := url.ParseQuery(r.URL.RawQuery)
	if undecodable != nil && QueryNames(r.URL.RawQuery, "dependency_kind") {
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
	answer, ok := s.readReferences(w, r, actor, query, ref, unknownKinds, human, nodeOnly)
	if !ok {
		return
	}
	routing.WriteJSON(w, http.StatusOK, answer)
}

func (s *Server) readReferences(
	w http.ResponseWriter, r *http.Request, caller model.Actor, query refs.Query, ref text.Ref, unknownKinds []string, human, nodeOnly bool,
) (GraphReferencesRead, bool) {
	r = core.RequestWithViewer(r, caller)
	who, err := s.GraphReader(r.Context(), caller)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return GraphReferencesRead{}, false
	}
	if query.Direction == "in" {
		resolved, ok := s.wholeReference(w, r, ref, who, human)
		if !ok {
			return GraphReferencesRead{}, false
		}
		ref = resolved
		target, _ := refs.TargetOf(ref)
		query.Kind, query.ID = target.Kind, target.ID
	}
	var node model.GraphNode
	if ref.Kind == "block" && query.Kind != graphstore.KindLensBlock {
		if ref.Item != "" {
			node, err = s.itemBlockReferenceNode(r.Context(), who, query, ref)
		} else {
			node, err = graphkit.Of(s.Server).BlockReferenceNode(r.Context(), who, query, ref)
		}
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return GraphReferencesRead{}, false
		}
	} else {
		var found bool
		if query.Direction == "out" && ref.Kind == "artifact" {
			address := query.ID
			if node, found, err = graphkit.DocumentAtAddress(r.Context(), s.Deps.Store.Pool, who, address); err != nil {
				s.WriteHandlerError(w, r, err)
				return GraphReferencesRead{}, false
			}
			if !found {
				s.WriteHandlerError(w, r, core.Errorf(apicode.NotFound, "no document at %s", address))
				return GraphReferencesRead{}, false
			}
			query.ID = node.ID
		} else {
			nodeCtx := r.Context()
			if query.Direction == "in" {
				nodeCtx = refs.WithResultNodes(nodeCtx)
			}
			if node, found, err = refs.Node(nodeCtx, s.Deps.Store.Pool, who, query.Kind, query.ID, query.Direction == "in"); err != nil {
				s.WriteHandlerError(w, r, err)
				return GraphReferencesRead{}, false
			}
			if !found {
				s.WriteHandlerError(w, r, core.Errorf(apicode.NotFound, "no %s at %s", query.Kind, query.ID))
				return GraphReferencesRead{}, false
			}
			if query.Direction == "in" && ref.Kind == "artifact" {
				if node, err = s.movedDocumentNode(r.Context(), who, query.ID, node); err != nil {
					s.WriteHandlerError(w, r, err)
					return GraphReferencesRead{}, false
				}
			}
		}
	}
	pinRemoved := node.Pin != nil && node.Pin.State == "removed"
	readEdges := !nodeOnly && !pinRemoved && (len(query.Kinds) > 0 || len(unknownKinds) == 0)
	if readEdges && query.Since != nil {
		safe, _, err := s.SinceHorizon(r.Context(), core.ReferencesSinceWait)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return GraphReferencesRead{}, false
		}
		query.Through = &safe
	}
	trees := texttrees.Wanted(r)
	listed := graphEdgeList{edges: []refs.Edge{}}
	if readEdges {
		if listed, err = s.inReferencesListRead(r.Context(), who, query, trees); err != nil {
			s.WriteHandlerError(w, r, err)
			return GraphReferencesRead{}, false
		}
	}
	read, edges, err := s.shapeGraphReads(r.Context(), node, listed, listed.edges, trees)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return GraphReferencesRead{}, false
	}
	return GraphReferencesRead{Node: read, Edges: edges, UnknownKinds: unknownKinds}, true
}

func (s *Server) shapeGraphReads(ctx context.Context, node model.GraphNode, list graphEdgeList, footnoted []refs.Edge, trees bool) (GraphNodeRead, []GraphEdgeRead, error) {
	if core.ViewerHidesRows(ctx) {
		projectStatusReference(&node, core.ProjectSeen(ctx))
	}
	prefixes, err := graphkit.Of(s.Server).ReadGraphPrefixes(ctx, node, trees)
	if err != nil {
		return GraphNodeRead{}, nil, err
	}
	footnotes, err := graphkit.Of(s.Server).ReadGraphFootnotes(ctx, node, footnoted, trees, &prefixes)
	if err != nil {
		return GraphNodeRead{}, nil, err
	}
	reader := s.ReadDisplayTrees(ctx, trees)
	edges := graphEdgeReads(list.edges, trees, footnotes.Excerpts, s.graphExcerptsHidden(list, trees))
	read := GraphNodeRead{GraphNode: node}
	read.Shape(reader, footnotes, prefixes)
	reader.Resolve()
	return read, edges, nil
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

func (s *Server) wholeReference(w http.ResponseWriter, r *http.Request, ref text.Ref, who model.Actor, human bool) (text.Ref, bool) {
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
	viewer := refs.Viewer{Human: human, Origins: s.Deps.Origins, Projects: projects, Documents: true}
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

const sourceQuestionsVary = "Cookie"

func (s *Server) getReferenceQuestions(w http.ResponseWriter, r *http.Request) {
	actor, human, ok := s.AdmittedCaller(w, r)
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
				w.Header().Add("Vary", sourceQuestionsVary)
			}
			w.WriteHeader(http.StatusNotModified)
			return
		}
	}
	answer, tagState, ok := s.readQuestionMapWithTag(w, r, actor, kind, id, human)
	if !ok {
		return
	}
	if tagState != nil && aad != nil && bytes.Equal(aad, s.questionMapAAD(trees, kind, canonicalID, who)) {
		if etag, sealErr := s.QuestionMapSeal.Seal(aad, *tagState); sealErr == nil {
			w.Header().Set("ETag", etag)
		}
	}
	if kind != "artifact" {
		w.Header().Add("Vary", sourceQuestionsVary)
	}
	routing.WriteJSON(w, http.StatusOK, answer)
}

func (s *Server) readQuestionMapWithTag(
	w http.ResponseWriter, r *http.Request, caller model.Actor, kind, id string, human bool,
) (displaymodel.ReferenceQuestions, *core.QuestionMapTagState, bool) {
	isPrefix := mentions.IsIDPrefix(id)
	id, ok := s.QuestionSourceID(w, r, caller, kind, id, human)
	if !ok {
		return displaymodel.ReferenceQuestions{}, nil, false
	}
	scope, mapMeta, err := s.readSourceQuestionMap(r.Context(), caller, kind, id)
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

func (s *Server) answerQuestionMap(kind, id string, scope refs.ScopeMeta, found refs.QuestionMapMeta) (displaymodel.ReferenceQuestions, error) {
	if err := conversationkit.Of(s.Server).AskUses().RefuseQuestions(asking.Source{Kind: kind, ID: id}, scope, found); err != nil {
		return displaymodel.ReferenceQuestions{}, err
	}
	return displaymodel.ReferenceQuestions{Document: scope.Document, Questions: found.Sorted()}, nil
}

func (s *Server) readSourceQuestionMap(ctx context.Context, caller model.Actor, kind, id string) (refs.ScopeMeta, refs.QuestionMapMeta, error) {
	who := caller.Recorded()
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
		s.QuestionMapHooks.RunBeforeDocument()
		var viewer model.Viewer
		mapMeta, viewer, err = refs.QuestionMapSeen(ctx, s.Deps.Store.Pool, caller, scope.Document, s.QuestionBlocksCache)
		if err != nil {
			return refs.ScopeMeta{}, refs.QuestionMapMeta{}, err
		}
		if !mapMeta.HasPendingCopies() {
			if _, viewer, err = core.WithSnapshotViewer(ctx, viewer); err != nil {
				return refs.ScopeMeta{}, refs.QuestionMapMeta{}, err
			}
			scope, mapMeta = mapMeta.HeldTo(viewer, kind, scope)
			return scope, mapMeta, nil
		}
		s.QuestionMapHooks.RunBeforeCopySnapshot()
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
		s.QuestionMapHooks.RunAfterScope()
		if mapMeta, err = refs.QuestionMap(ctx, snapshot, who, scope.Document, s.QuestionBlocksCache); err != nil {
			return refs.ScopeMeta{}, refs.QuestionMapMeta{}, err
		}
	}
	last := &pgx.Batch{}
	if mapMeta.HasPendingCopies() {
		s.QuestionMapHooks.RunBeforeCopy()
		refs.QueueQuestionMapCopies(last, viewer, who, &mapMeta)
	}
	if err := snapshot.Commit(ctx, last); err != nil {
		return refs.ScopeMeta{}, refs.QuestionMapMeta{}, err
	}
	scope, mapMeta = mapMeta.HeldTo(viewer, kind, scope)
	return scope, mapMeta, nil
}

func questionMapTag(kind string, scope refs.ScopeMeta, mapMeta refs.QuestionMapMeta) *core.QuestionMapTagState {
	if !mapMeta.Stored || !mapMeta.Visible || mapMeta.ProjectKey == "" || scope.CrossedOwner || mapMeta.NoTagOpeningLineOnly || mapMeta.NoTagUnbackedCopy {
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

func (s *Server) movedDocumentNode(ctx context.Context, who model.Actor, refKey string, document model.GraphNode) (model.GraphNode, error) {
	pool := s.Deps.Store.Pool
	reached, moved, err := graphstore.MovedTo(ctx, pool, refKey)
	if err != nil || !moved {
		return document, err
	}
	lens, found, err := refs.Node(ctx, pool, who, graphstore.KindLens, reached.Lens, true)
	if err != nil || !found {
		return document, err
	}
	return lens, nil
}

func (s *Server) itemBlockReferenceNode(ctx context.Context, who model.Actor, query refs.Query, ref text.Ref) (model.GraphNode, error) {
	pool := s.Deps.Store.Pool
	kind := refs.ItemKind(ref.Item)
	noun := itemBlockNoun(ref.Item)
	item, found, err := refs.Node(ctx, pool, who, ref.Item, ref.ID, true)
	if err != nil {
		return model.GraphNode{}, err
	}
	if !found {
		return model.GraphNode{}, core.Errorf(apicode.NotFound, "no %s %s", ref.Item, ref.ID)
	}
	node, current, err := refs.Node(ctx, pool, who, query.Kind, query.ID, true)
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
	ref, err := graphkit.ParseRequestRef(raw, origins)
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

func (s *Server) inReferencesListRead(ctx context.Context, who model.Actor, query refs.Query, trees bool) (graphEdgeList, error) {
	list := graphEdgeList{edges: []refs.Edge{}}
	err := s.inJITOffRead(ctx, "", func(tx pgx.Tx) error {
		var err error
		read := refs.Edges
		if query.Within {
			read = refs.EdgesWithin
		}
		if list.edges, err = read(ctx, oneTripTx{Tx: tx, pool: s.Deps.Store.Pool}, who, query); err != nil {
			return err
		}
		if err = list.readExcerpts(ctx, tx, who, query); err != nil || !trees {
			return err
		}
		list.texts, err = graphExcerptBlockTexts(ctx, tx, who, list.edges)
		return err
	})
	return list, err
}

type oneTripTx struct {
	pgx.Tx
	pool *store.Pool
}

func (t oneTripTx) SendBatchInOneTrip(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	return t.pool.SendTxBatchInOneTrip(ctx, t.Tx, batch)
}

func (list *graphEdgeList) readExcerpts(ctx context.Context, tx pgx.Tx, who model.Actor, query refs.Query) error {
	if query.Direction == "in" {
		return refs.SetDocumentMentionExcerpts(ctx, tx, who, query, list.edges)
	}
	return nil
}

func (s *Server) QuestionSourceID(w http.ResponseWriter, r *http.Request, caller model.Actor, kind, id string, human bool) (string, bool) {
	if !mentions.IsIDPrefix(id) {
		return id, true
	}
	r = core.RequestWithViewer(r, caller)
	projects, err := s.RequestViewer(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return "", false
	}
	whole, err := s.AskReads().SourceID(r.Context(), kind, id, caller.Recorded(), refs.Viewer{Human: human, Origins: s.Deps.Origins, Projects: projects})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return "", false
	}
	return whole, true
}
