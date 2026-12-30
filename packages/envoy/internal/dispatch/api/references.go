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
	"github.com/sjawhar/envoy/internal/dispatch/asks"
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
	actor, human, ok := s.AdmittedCaller(w, r)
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
	answer, ok := s.readReferences(w, r, actor, query, ref, unknownKinds, human, nodeOnly)
	if !ok {
		return
	}
	core.WriteJSON(w, http.StatusOK, answer)
}

func (s *server) readReferences(
	w http.ResponseWriter, r *http.Request, caller model.Actor, query refs.Query, ref text.Ref, unknownKinds []string, human, nodeOnly bool,
) (core.GraphReferencesRead, bool) {
	r = core.RequestWithViewer(r, caller)
	who, err := s.GraphReader(r.Context(), caller)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return core.GraphReferencesRead{}, false
	}
	if query.Direction == "in" {
		resolved, ok := s.wholeReference(w, r, ref, who, human)
		if !ok {
			return core.GraphReferencesRead{}, false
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
			node, err = s.BlockReferenceNode(r.Context(), who, query, ref)
		}
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return core.GraphReferencesRead{}, false
		}
	} else {
		var found bool
		if query.Direction == "out" && ref.Kind == "artifact" {
			address := query.ID
			if node, found, err = core.DocumentAtAddress(r.Context(), s.Deps.Store.Pool, who, address); err != nil {
				s.WriteHandlerError(w, r, err)
				return core.GraphReferencesRead{}, false
			}
			if !found {
				s.WriteHandlerError(w, r, core.Errorf(apicode.NotFound, "no document at %s", address))
				return core.GraphReferencesRead{}, false
			}
			query.ID = node.ID
		} else {
			nodeCtx := r.Context()
			if query.Direction == "in" {
				nodeCtx = refs.WithResultNodes(nodeCtx)
			}
			if node, found, err = refs.Node(nodeCtx, s.Deps.Store.Pool, who, query.Kind, query.ID, query.Direction == "in"); err != nil {
				s.WriteHandlerError(w, r, err)
				return core.GraphReferencesRead{}, false
			}
			if !found {
				s.WriteHandlerError(w, r, core.Errorf(apicode.NotFound, "no %s at %s", query.Kind, query.ID))
				return core.GraphReferencesRead{}, false
			}
			if query.Direction == "in" && ref.Kind == "artifact" {
				if node, err = s.movedDocumentNode(r.Context(), who, query.ID, node); err != nil {
					s.WriteHandlerError(w, r, err)
					return core.GraphReferencesRead{}, false
				}
			}
		}
	}
	pinRemoved := node.Pin != nil && node.Pin.State == "removed"
	readEdges := !nodeOnly && !pinRemoved && (len(query.Kinds) > 0 || len(unknownKinds) == 0)
	if readEdges && query.Since != nil {
		safe, err := s.SinceHorizon(r.Context(), core.ReferencesSinceWait)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return core.GraphReferencesRead{}, false
		}
		query.Through = &safe
	}
	trees := texttrees.Wanted(r)
	listed := graphEdgeList{edges: []refs.Edge{}}
	if readEdges {
		if listed, err = s.inReferencesListRead(r.Context(), who, query, trees); err != nil {
			s.WriteHandlerError(w, r, err)
			return core.GraphReferencesRead{}, false
		}
	}
	read, edges, err := s.shapeGraphReads(r.Context(), node, listed, listed.edges, trees)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return core.GraphReferencesRead{}, false
	}
	return core.GraphReferencesRead{Node: read, Edges: edges, UnknownKinds: unknownKinds}, true
}

func (s *server) shapeGraphReads(ctx context.Context, node model.GraphNode, list graphEdgeList, footnoted []refs.Edge, trees bool) (core.GraphNodeRead, []core.GraphEdgeRead, error) {
	if core.ViewerHidesRows(ctx) {
		projectStatusReference(&node, core.ProjectSeen(ctx))
	}
	prefixes, err := s.ReadGraphPrefixes(ctx, node, trees)
	if err != nil {
		return core.GraphNodeRead{}, nil, err
	}
	footnotes := s.ReadGraphFootnotes(ctx, node, footnoted, trees, &prefixes)
	reader := s.ReadDisplayTrees(ctx, trees)
	edges := graphEdgeReads(list.edges, trees, footnotes.Excerpts, s.graphExcerptsHidden(list, trees))
	if core.ViewerHidesRows(ctx) {
		nodes := make([]*model.GraphNode, 0, 1+2*len(edges))
		nodes = append(nodes, &node)
		for index := range edges {
			nodes = append(nodes, &edges[index].Node)
			if held := edges[index].Block; held != nil {
				block := *held
				edges[index].Block = &block
				nodes = append(nodes, &block)
			}
		}
		if err := core.ProjectApprovalReferenceNodes(ctx, s.Deps.Store.Pool, nodes); err != nil {
			return core.GraphNodeRead{}, nil, err
		}
	}
	read := core.GraphNodeRead{GraphNode: node}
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

func (s *server) wholeReference(w http.ResponseWriter, r *http.Request, ref text.Ref, who model.Actor, human bool) (text.Ref, bool) {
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

const sourceQuestionsCacheControl = "private, max-age=60"

const sourceQuestionsVary = "Cookie"

func (s *server) getReferenceQuestions(w http.ResponseWriter, r *http.Request) {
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
	cache := func() {
		if kind != "artifact" {
			w.Header().Set("Cache-Control", sourceQuestionsCacheControl)
			w.Header().Add("Vary", sourceQuestionsVary)
		}
	}
	var aad []byte
	if canonicalID != "" && s.QuestionMapSeal.Ready() {
		aad = s.questionMapAAD(trees, kind, canonicalID, who, core.ListAnswerSight(r.Context()))
		matchedETag, notModified, checkErr := s.checkQuestionMapNotModified(r.Context(), aad, r.Header.Values("If-None-Match"))
		if checkErr != nil {
			s.WriteHandlerError(w, r, checkErr)
			return
		}
		if notModified {
			w.Header().Set("ETag", matchedETag)
			cache()
			w.WriteHeader(http.StatusNotModified)
			return
		}
	}
	answer, validator, ok := s.readQuestionMapWithTag(w, r, actor, kind, id, human)
	if !ok {
		return
	}
	cache()
	switch {
	case aad == nil:
	case validator.ofBody:
		body, err := json.Marshal(answer)
		if err != nil {
			s.WriteHandlerError(w, r, fmt.Errorf("encode the question map: %w", err))
			return
		}
		sum := sha256.Sum256(fmt.Appendf(body, "\ntrees=%t\nbuild=%q\n", trees, s.Deps.BuildCommit))
		if core.AnswerNotModified(w, r, core.QuotedTag(sum[:])) {
			return
		}
	case validator.sealed != nil:
		sealed := s.questionMapAAD(trees, kind, canonicalID, who, validator.sight)
		if etag, sealErr := s.QuestionMapSeal.Seal(sealed, *validator.sealed); sealErr == nil {
			w.Header().Set("ETag", etag)
		}
	}
	core.WriteJSON(w, http.StatusOK, answer)
}

func (s *server) readQuestionMapWithTag(
	w http.ResponseWriter, r *http.Request, caller model.Actor, kind, id string, human bool,
) (displaymodel.ReferenceQuestions, questionMapValidator, bool) {
	isPrefix := mentions.IsIDPrefix(id)
	id, ok := s.QuestionSourceID(w, r, caller, kind, id, human)
	if !ok {
		return displaymodel.ReferenceQuestions{}, questionMapValidator{}, false
	}
	ctx, scope, mapMeta, err := s.readSourceQuestionMap(r.Context(), caller.Recorded(), kind, id)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return displaymodel.ReferenceQuestions{}, questionMapValidator{}, false
	}
	answer, err := s.answerQuestionMap(kind, id, scope, mapMeta)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return displaymodel.ReferenceQuestions{}, questionMapValidator{}, false
	}
	if isPrefix {
		return answer, questionMapValidator{}, true
	}
	validator := questionMapTag(kind, scope, mapMeta)
	validator.sight = core.ListAnswerSight(ctx)
	return answer, validator, true
}

func (s *server) answerQuestionMap(kind, id string, scope refs.ScopeMeta, found refs.QuestionMapMeta) (displaymodel.ReferenceQuestions, error) {
	if err := s.AskUses().RefuseQuestions(asking.Source{Kind: kind, ID: id}, scope, found); err != nil {
		return displaymodel.ReferenceQuestions{}, err
	}
	return displaymodel.ReferenceQuestions{Document: scope.Document, Questions: found.Sorted()}, nil
}

func (s *server) readSourceQuestionMap(ctx context.Context, who model.Actor, kind, id string) (context.Context, refs.ScopeMeta, refs.QuestionMapMeta, error) {
	hooks := s.QuestionMapHooks
	var (
		scope   refs.ScopeMeta
		mapMeta refs.QuestionMapMeta
	)
	first := &pgx.Batch{}
	if kind == "artifact" {
		parsed, err := uuid.Parse(id)
		if err != nil {
			return ctx, refs.ScopeMeta{}, refs.QuestionMapMeta{}, nil
		}
		scope.Document = parsed.String()
		mapMeta, err = refs.QuestionMap(ctx, s.Deps.Store.Pool, who, scope.Document, s.QuestionBlocksCache)
		if err != nil {
			return ctx, refs.ScopeMeta{}, refs.QuestionMapMeta{}, err
		}
		if !mapMeta.HasPendingCopies() {
			if mapMeta.ProjectKey == "" {
				return ctx, scope, mapMeta, nil
			}
			viewer, err := s.RequestViewer(ctx)
			if err != nil {
				return ctx, refs.ScopeMeta{}, refs.QuestionMapMeta{}, err
			}
			scope, mapMeta = mapMeta.HeldTo(viewer, kind, scope)
			return ctx, scope, mapMeta, nil
		}
		if hooks != nil && hooks.BeforeCopySnapshot != nil {
			hooks.BeforeCopySnapshot()
		}
		refs.QueueQuestionMap(ctx, first, who, scope.Document, s.QuestionBlocksCache, &mapMeta)
	} else if !refs.QueueScopeOf(first, who, kind, id, &scope) && scope.Document == "" {
		return ctx, scope, refs.QuestionMapMeta{}, nil
	}
	snapshot, err := s.Deps.Store.Pool.ReadSnapshot(ctx, first)
	if err != nil {
		return ctx, refs.ScopeMeta{}, refs.QuestionMapMeta{}, err
	}
	defer snapshot.Rollback(ctx)
	ctx, viewer, err := core.SnapshotViewerOf(ctx, snapshot.Tx())
	if err != nil {
		return ctx, refs.ScopeMeta{}, refs.QuestionMapMeta{}, err
	}
	if kind != "artifact" {
		if scope.Document == "" {
			return ctx, scope, refs.QuestionMapMeta{}, nil
		}
		if hooks != nil && hooks.AfterScope != nil {
			hooks.AfterScope()
		}
		if mapMeta, err = refs.QuestionMap(ctx, snapshot, who, scope.Document, s.QuestionBlocksCache); err != nil {
			return ctx, refs.ScopeMeta{}, refs.QuestionMapMeta{}, err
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
		return ctx, refs.ScopeMeta{}, refs.QuestionMapMeta{}, err
	}
	scope, mapMeta = mapMeta.HeldTo(viewer, kind, scope)
	return ctx, scope, mapMeta, nil
}

func questionMapTag(kind string, scope refs.ScopeMeta, mapMeta refs.QuestionMapMeta) questionMapValidator {
	if !mapMeta.Stored || !mapMeta.Visible || scope.CrossedOwner || mapMeta.NoTagOpeningLineOnly || mapMeta.NoTagUnbackedCopy {
		return questionMapValidator{}
	}
	own := mapMeta.OwnsEveryQuestion()
	if !own && !mapMeta.SeesEveryProject {
		return questionMapValidator{ofBody: true}
	}
	state := &core.QuestionMapTagState{
		DocID:        scope.Document,
		DocRev:       mapMeta.DocumentRev,
		ProjectKey:   mapMeta.ProjectKey,
		ProjectRev:   mapMeta.ProjectRev,
		CopyDocs:     copySourceDocsToTag(mapMeta.CopySourceDocs),
		OwnQuestions: own,
	}
	if kind == "artifact" {
		state.OwnerIssueKey, state.OwnerArtifactID, state.OwnerRev = mapMeta.OwnerIssueKey, mapMeta.OwnerArtifactID, mapMeta.OwnerRev
	} else {
		state.OwnerIssueKey, state.OwnerArtifactID, state.OwnerRev = scope.OwnerIssueKey, scope.OwnerArtifactID, scope.OwnerRev
	}
	return questionMapValidator{sealed: state}
}

func (s *server) movedDocumentNode(ctx context.Context, who model.Actor, refKey string, document model.GraphNode) (model.GraphNode, error) {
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

func (s *server) itemBlockReferenceNode(ctx context.Context, who model.Actor, query refs.Query, ref text.Ref) (model.GraphNode, error) {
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
	err := s.inJITOffRead(ctx, "", func(tx pgx.Tx) error {
		var err error
		if list.edges, err = refs.Edges(ctx, oneTripTx{Tx: tx, pool: s.Deps.Store.Pool}, who, query); err != nil {
			return err
		}
		if err = list.readExcerpts(ctx, tx, who, query); err != nil || !trees {
			return err
		}
		list.texts, err = graphExcerptBlockTexts(ctx, tx, who, list.edges)
		return err
	})
	if err != nil || !core.ViewerHidesRows(ctx) {
		return list, err
	}
	list.edges, err = s.shownFollowerEdges(ctx, query, list.edges)
	return list, err
}

func (s *server) shownFollowerEdges(ctx context.Context, query refs.Query, edges []refs.Edge) ([]refs.Edge, error) {
	type follow struct{ ask, session string }
	followOf := func(edge refs.Edge) follow {
		if query.Direction == "in" {
			return follow{ask: edge.Node.ID, session: query.ID}
		}
		return follow{ask: query.ID, session: edge.Node.ID}
	}
	var ids []string
	for _, edge := range edges {
		if edge.Kind == "followed_by" {
			ids = append(ids, followOf(edge).ask)
		}
	}
	if len(ids) == 0 {
		return edges, nil
	}
	slices.Sort(ids)
	ids = slices.Compact(ids)
	followers, err := asks.FollowersOfEachUnchecked(ctx, s.Deps.Store.Pool, ids)
	if err != nil {
		return nil, err
	}
	stored, shown := map[follow]time.Time{}, map[follow]time.Time{}
	lists := make([]core.AskFollowerList, len(ids))
	for index, id := range ids {
		listed := followers[id]
		for _, follower := range listed {
			stored[follow{ask: id, session: follower.SessionID}] = follower.Since
		}
		lists[index] = core.AskFollowerList{Ask: id, Followers: &listed}
	}
	if err := s.ProjectAskFollowers(ctx, core.ViewerFrom(ctx), lists); err != nil {
		return nil, err
	}
	for _, list := range lists {
		for _, follower := range *list.Followers {
			shown[follow{ask: list.Ask, session: follower.SessionID}] = follower.Since
		}
	}
	moved := false
	kept := edges[:0]
	for _, edge := range edges {
		if edge.Kind == "followed_by" {
			since, found := shown[followOf(edge)]
			if !found {
				continue
			}
			if !since.Equal(stored[followOf(edge)]) {
				edge.CreatedAt, moved = since, true
			}
		}
		kept = append(kept, edge)
	}
	if moved {
		slices.SortStableFunc(kept, func(a, b refs.Edge) int { return b.CreatedAt.Compare(a.CreatedAt) })
	}
	return kept, nil
}

type oneTripTx struct {
	pgx.Tx
	pool *store.Pool
}

func (t oneTripTx) Unwrapped() pgx.Tx { return t.Tx }

func (t oneTripTx) SendBatchInOneTrip(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	return t.pool.SendTxBatchInOneTrip(ctx, t.Tx, batch)
}

func (list *graphEdgeList) readExcerpts(ctx context.Context, tx pgx.Tx, who model.Actor, query refs.Query) error {
	if query.Direction == "in" {
		return refs.SetDocumentMentionExcerpts(ctx, tx, who, query, list.edges)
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
	referencedBy, err := refs.ReferencedBy(r.Context(), s.Deps.Store.Pool, reader, artifact.RefKey, s.Deps.Origins)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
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
