package api

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes"
	"github.com/sjawhar/envoy/internal/dispatch/blockwire"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func (s *server) queueAskParts(
	ctx context.Context,
	ledger *docs.Ledger,
	ask model.Ask,
	indexed refs.AskText,
	document *refs.PendingDocument,
	at time.Time,
	questionReconciled bool,
	beside model.ReferenceChanges,
) (model.ReferenceChanges, error) {
	return ledger.QueueAskParts(ctx, ask, indexed, s.deps.Origins, document, at, questionReconciled, beside)
}

const referencesSinceWait = time.Second

func (s *server) getReferences(w http.ResponseWriter, r *http.Request) {
	actor, human, ok := s.admittedCaller(w, r)
	if !ok {
		return
	}
	values, undecodable := url.ParseQuery(r.URL.RawQuery)
	if undecodable != nil && queryNames(r.URL.RawQuery, "dependency_kind") {
		s.writeHandlerError(w, r, errorf(apicode.InvalidQuery,
			"dependency_kind: the query names dependency_kind and does not decode (%v): send a query in which each pair decodes", undecodable))
		return
	}
	query, ref, unknownKinds, err := parseReferencesQuery(values, s.deps.Origins)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	view := values["view"]
	if len(view) > 1 || (len(view) == 1 && view[0] != "node") {
		s.writeHandlerError(w, r, errorf(apicode.InvalidQuery, "view must be given once, as node"))
		return
	}
	nodeOnly := len(view) == 1
	if nodeOnly {
		noteReadShape(r.Context(), readShape{members: []readShapeMember{{"view", "node"}}})
	}
	answer, ok := s.readReferences(w, r, actor, query, ref, unknownKinds, human, nodeOnly)
	if !ok {
		return
	}
	WriteJSON(w, http.StatusOK, answer)
}

func (s *server) readReferences(
	w http.ResponseWriter, r *http.Request, caller model.Actor, query refs.Query, ref text.Ref, unknownKinds []string, human, nodeOnly bool,
) (graphReferencesRead, bool) {
	r = requestWithViewer(r, caller)
	who, err := s.graphReader(r.Context(), caller)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return graphReferencesRead{}, false
	}
	if query.Direction == "in" {
		resolved, ok := s.wholeReference(w, r, ref, who, human)
		if !ok {
			return graphReferencesRead{}, false
		}
		ref = resolved
		target, _ := refs.TargetOf(ref)
		query.Kind, query.ID = target.Kind, target.ID
	}
	readEdges := !nodeOnly && (len(query.Kinds) > 0 || len(unknownKinds) == 0)
	if readEdges && query.Since != nil {
		probe := query
		preflight, err := s.referenceNode(r.Context(), s.deps.Store.Pool, who, &probe, ref)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return graphReferencesRead{}, false
		}
		if preflight.Pin != nil && preflight.Pin.State == "removed" {
			readEdges = false
		}
	}
	if readEdges && query.Since != nil {
		safe, err := s.sinceHorizon(r.Context(), referencesSinceWait)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return graphReferencesRead{}, false
		}
		query.Through = &safe
	}
	trees := wantsDisplayTrees(r)
	var node model.GraphNode
	listed, err := s.inReferencesListRead(r, who, query, ref, trees, &node, readEdges)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return graphReferencesRead{}, false
	}
	edges := listed.edges
	prefixes, err := s.readGraphPrefixes(r.Context(), node, trees)
			if err != nil {
				s.writeHandlerError(w, r, err)
				return graphReferencesRead{}, false
			}
			footnotes := s.readGraphFootnotes(r.Context(), node, nil, trees, &prefixes)
			reader := s.readDisplayTrees(r.Context(), trees)
			answer := graphReferencesRead{Node: graphNodeRead{GraphNode: node}, Edges: []graphEdgeRead{}, UnknownKinds: unknownKinds}
			answer.Node.shape(reader, footnotes, prefixes)
			reader.resolve()
			return answer, true
		}
	} else {
		var found bool
		if query.Direction == "out" && ref.Kind == "artifact" {
			address := query.ID
			if node, found, err = documentAtAddress(r.Context(), s.deps.Store.Pool, who, address); err != nil {
				s.writeHandlerError(w, r, err)
				return graphReferencesRead{}, false
			}
			if !found {
				s.writeHandlerError(w, r, errorf(apicode.NotFound, "no document at %s", address))
				return graphReferencesRead{}, false
			}
			query.ID = node.ID
		} else {
			nodeCtx := r.Context()
			if query.Direction == "in" {
				nodeCtx = refs.WithResultNodes(nodeCtx)
			}
			if node, found, err = refs.Node(nodeCtx, s.deps.Store.Pool, who, query.Kind, query.ID, query.Direction == "in"); err != nil {
				s.writeHandlerError(w, r, err)
				return graphReferencesRead{}, false
			}
			if !found {
				s.writeHandlerError(w, r, errorf(apicode.NotFound, "no %s at %s", query.Kind, query.ID))
				return graphReferencesRead{}, false
			}
			if query.Direction == "in" && ref.Kind == "artifact" {
				if node, err = s.movedDocumentNode(r.Context(), who, query.ID, node); err != nil {
					s.writeHandlerError(w, r, err)
					return graphReferencesRead{}, false
				}
			}
		}
	}
	readEdges := !nodeOnly && (len(query.Kinds) > 0 || len(unknownKinds) == 0)
	if readEdges && query.Since != nil {
		safe, err := s.sinceHorizon(r.Context(), referencesSinceWait)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return graphReferencesRead{}, false
		}
		query.Through = &safe
	}
	trees := wantsDisplayTrees(r)
	edges := []refs.Edge{}
	var listed graphEdgeList
	if readEdges {
		read, err := s.inReferencesListRead(r.Context(), who, query, trees)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return graphReferencesRead{}, false
		}
		listed, edges = read, read.edges
	}
	if viewerHidesRows(r.Context()) {
		sees := projectSeen(r.Context())
		projectStatusReference(&node, sees)
		for i := range edges {
			edge := &edges[i]
			if projectStatusReference(&edge.Node, sees) && edge.Excerpt != nil {
				source := edge.Source().Head
				if source == "" {
					source = listed.statusCommentTexts[edge.Node.ID]
				}
				s.projectStatusReferenceExcerpt(edge, source, sees)
			}
		}
	}
	prefixes, err := s.readGraphPrefixes(r.Context(), node, trees)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return graphReferencesRead{}, false
	}
	footnotes := s.readGraphFootnotes(r.Context(), node, edges, trees, &prefixes)
	reader := s.readDisplayTrees(r.Context(), trees)
	answer := graphReferencesRead{
		Node:         graphNodeRead{GraphNode: node},
		Edges:        graphEdgeReads(edges, trees, footnotes.excerpts, s.graphExcerptsHidden(listed, trees)),
		UnknownKinds: unknownKinds,
	}
	answer.Node.shape(reader, footnotes, prefixes)
	reader.resolve()
	return answer, true
}

// referenceSubjects resolves only keys named by admitted rows. A project's
// spelling in an old issue key need not match the issue's stored project.
type referenceSubjects struct {
	bodies  map[string]string
	keys    []string
	visible map[string]bool
}

func (p *referenceSubjects) remember(id, body string) {
	if p.bodies == nil {
		p.bodies = make(map[string]string)
	}
	p.bodies[id] = body
}

func (p *referenceSubjects) collect(body string) {
	contracts.ProjectStatusCommentIssues(body, func(key, _ string) bool {
		p.keys = append(p.keys, key)
		return true
	})
}

func (p *referenceSubjects) collectNode(node *model.GraphNode) {
	if isGeneratedStatusReference(node) {
		p.collect(node.Text)
		if node.Pin != nil {
			p.collect(node.Pin.Text)
		}
	}
}

func (p *referenceSubjects) sees(key, _ string) bool { return p.visible[key] }

func (p *referenceSubjects) resolve(ctx context.Context, q closureBudget, read refs.References, origins text.Origins) error {
	type pendingName struct {
		row  *model.ReferenceLink
		body string
	}
	var names []pendingName
	if len(p.bodies) != 0 {
		for _, rows := range [][]model.ReferenceLink{read.Links, read.LinkedFrom} {
			for i := range rows {
				if body, ok := p.bodies[rows[i].Node.ID]; ok && rows[i].Node.Kind == "comment" {
					p.collect(body)
					names = append(names, pendingName{&rows[i], body})
				}
			}
		}
	}
	if len(p.keys) != 0 {
		slices.Sort(p.keys)
		keys, err := seenIssueKeys(ctx, q, slices.Compact(p.keys))
		if err != nil {
			return err
		}
		p.visible = make(map[string]bool, len(keys))
		for _, key := range keys {
			p.visible[key] = true
		}
	}
	for _, name := range names {
		projected, _ := contracts.ProjectStatusCommentIssues(name.body, p.sees)
		name.row.Name = refs.ItemExcerpt(projected, origins)
	}
	return nil
}

func (s *server) projectStatusReferenceExcerpt(edge *refs.Edge, source string, subjects *referenceSubjects) {
	if source == "" {
		edge.ReplaceExcerpt(nil, refs.ExcerptSource{})
		return
	}
	if projected, changed := contracts.ProjectStatusCommentIssues(source, subjects.sees); changed {
		excerpt := *edge.Excerpt
		if excerpt.BlockID != "" {
			excerpt.Text = refs.BlockExcerpt(projected, s.deps.Origins)
		} else {
			excerpt.Text = refs.ItemExcerpt(projected, s.deps.Origins)
		}
		edge.ReplaceExcerpt(&excerpt, refs.ExcerptSource{Head: projected})
	}
}

func isGeneratedStatusReference(node *model.GraphNode) bool {
	return len(node.MadeBy) == 1 && contracts.IsDispatchStatusCommentActor(node.MadeBy[0].Kind, node.MadeBy[0].ID)
}

func (p *referenceSubjects) projectNode(node *model.GraphNode) bool {
	if !isGeneratedStatusReference(node) {
		return false
	}
	node.Text, _ = contracts.ProjectStatusCommentIssues(node.Text, p.sees)
	if node.Pin != nil {
		if body, changed := contracts.ProjectStatusCommentIssues(node.Pin.Text, p.sees); changed {
			pin := *node.Pin
			pin.Text = body
			node.Pin = &pin
		}
	}
	return true
}

func missingReferencedDocument(query refs.Query, ref text.Ref) error {
	address, _ := documentAddressOf(ref)
	if ref.Kind == "artifact" && query.Direction == "in" {
		return errorf(apicode.NotFound, "no %s at %s", query.Kind, address)
	}
	return errorf(apicode.NotFound, "no document at %s", address)
}

const graphNodeText = -1

type graphFootnotes struct {
	node, pin blockTreeSource
	excerpts  map[int]blockTreeSource
}

func (s *server) readGraphFootnotes(ctx context.Context, node model.GraphNode, edges []refs.Edge, trees bool, prefixes *graphPrefixes) graphFootnotes {
	var footnotes graphFootnotes
	if !trees {
		return footnotes
	}
	var documents footnoteDocuments
	var keys []int
	var texts map[int]drawnText
	hold := func(key int, text drawnText) {
		if !text.ambiguous && !text.unplaced && !strings.Contains(text.text, "[^") {
			return
		}
		if texts == nil {
			texts = map[int]drawnText{}
		}
		keys = append(keys, key)
		texts[key] = text
	}
	block, ofDocument := graphDocumentBlock(node, "")
	if ofDocument {
		hold(graphNodeText, drawnText{block: block, text: node.Text, ambiguous: prefixes.nodeAmbiguous, unplaced: prefixes.nodeUnplaced})
	}
	for index, edge := range edges {
		if edge.Excerpt == nil {
			continue
		}
		if cutFrom, ok := graphDocumentBlock(edge.Node, edge.Excerpt.BlockID); ok {
			hold(index, drawnText{block: cutFrom, text: edge.Excerpt.Text})
		}
	}
	if texts != nil {
		var placed map[int]string
		footnotes.excerpts, placed = calledFootnotes(ctx, s, keys, texts, 0, &documents)
		footnotes.node = footnotes.excerpts[graphNodeText]
		delete(footnotes.excerpts, graphNodeText)
		if prefix, found := placed[graphNodeText]; found {
			prefixes.node = prefix
		}
	}
	if pin := node.Pin; ofDocument && pin != nil && (prefixes.pinAmbiguous || prefixes.pinUnplaced || strings.Contains(pin.Text, "[^")) {
		pinText := drawnText{block: block, text: pin.Text, ambiguous: prefixes.pinAmbiguous, unplaced: prefixes.pinUnplaced}
		pinned, placed := calledFootnotes(ctx, s, []int{graphNodeText}, map[int]drawnText{graphNodeText: pinText}, pin.Version, &documents)
		footnotes.pin = pinned[graphNodeText]
		if prefix, found := placed[graphNodeText]; found {
			prefixes.pin = prefix
		}
	}
	documents.warnUnread("GET /api/v1/references or /api/v2/references")
	return footnotes
}

type graphPrefixes struct {
	node, pin                   string
	nodeAmbiguous, pinAmbiguous bool
	nodeUnplaced, pinUnplaced   bool
}

func (s *server) readGraphPrefixes(ctx context.Context, node model.GraphNode, trees bool) (graphPrefixes, error) {
	var prefixes graphPrefixes
	block, ofDocument := graphDocumentBlock(node, "")
	if !trees || !ofDocument {
		return prefixes, nil
	}
	left := placementWorkMax
	if strings.Contains(node.Text, "\n") {
		outermost, err := refs.OutermostContainers(ctx, s.deps.Store.Pool, []refs.DocumentBlock{block})
		if err != nil {
			return graphPrefixes{}, err
		}
		placed := documentBlockPrefix(heldContainer(outermost.Of(block)), node.Text, &left)
		prefixes.node, prefixes.nodeAmbiguous, prefixes.nodeUnplaced = placed.prefix, placed.ambiguous, placed.unplaced
	}
	pin := node.Pin
	if pin == nil || !strings.Contains(pin.Text, "\n") {
		return prefixes, nil
	}
	outer, held, stated, err := refs.OutermostContainerAt(ctx, s.deps.Store.Pool, block, pin.Version)
	if err != nil {
		return graphPrefixes{}, err
	}
	if stated {
		placed := documentBlockPrefix(heldContainer(outer, held), pin.Text, &left)
		prefixes.pin, prefixes.pinAmbiguous, prefixes.pinUnplaced = placed.prefix, placed.ambiguous, placed.unplaced
		return prefixes, nil
	}
	prefixes.pin, prefixes.pinUnplaced = fencePrefix(pin.Text), true
	return prefixes, nil
}

func graphDocumentBlock(node model.GraphNode, blockID string) (refs.DocumentBlock, bool) {
	switch {
	case node.Kind == "block" && node.Parent != nil && node.Parent.Kind == "artifact":
		return refs.DocumentBlock{ArtifactID: node.Parent.ID, BlockID: node.BlockID}, true
	case node.Kind == "artifact" && blockID != "":
		return refs.DocumentBlock{ArtifactID: node.ID, BlockID: blockID}, true
	}
	return refs.DocumentBlock{}, false
}

func (s *server) wholeReference(w http.ResponseWriter, r *http.Request, ref text.Ref, who model.Actor, human bool) (text.Ref, bool) {
	block := ref.Kind == "block" && ref.Item == ""
	kind, scope, written, ok := refs.PrefixScope(mentions.Prefix{Ref: ref, Block: block})
	if !ok || !mentions.IsIDPrefix(written) {
		return ref, true
	}
	projects, err := s.requestViewer(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return ref, false
	}
	viewer := refs.Viewer{Human: human, Origins: s.deps.Origins, Projects: projects, Documents: true}
	whole, err := s.wholeID(r.Context(), kind, scope, written, who, viewer)
	if err != nil {
		s.writeIDPrefixError(w, r, err)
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

type referenceQuestions struct {
	Document  string              `json:"document"`
	Questions []referenceQuestion `json:"questions"`
}

type referenceQuestion struct {
	BlockID   string `json:"block_id"`
	Ask       string `json:"ask"`
	Reference string `json:"reference"`
}

var questionSourceKinds = []string{"artifact", "ask", "comment", "message"}

const sourceQuestionsCacheControl = "private, max-age=60"

const sourceQuestionsVary = "Cookie"

func (s *server) getReferenceQuestions(w http.ResponseWriter, r *http.Request) {
	actor, human, ok := s.admittedCaller(w, r)
	if !ok {
		return
	}
	who := actor.Recorded()
	kind := strings.TrimSpace(r.URL.Query().Get("kind"))
	if !slices.Contains(questionSourceKinds, kind) {
		s.writeHandlerError(w, r, errorf(apicode.InvalidKind,
			"kind %q is not one of %s", kind, strings.Join(questionSourceKinds, ", ")))
		return
	}
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	if id == "" {
		s.writeHandlerError(w, r, errorf(apicode.InvalidQuery, "id is required"))
		return
	}
	trees := wantsDisplayTrees(r)
	var canonicalID string
	if !mentions.IsIDPrefix(id) {
		if parsed, parseErr := uuid.Parse(id); parseErr == nil {
			canonicalID = parsed.String()
		}
	}
	r = requestWithViewer(r, actor)
	var aad []byte
	if canonicalID != "" && s.questionMapSeal.ready() {
		aad = s.questionMapAAD(trees, kind, canonicalID, who)
		matchedETag, notModified, checkErr := s.checkQuestionMapNotModified(r.Context(), aad, r.Header.Values("If-None-Match"))
		if checkErr != nil {
			s.writeHandlerError(w, r, checkErr)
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
	answer, tagState, ok := s.readQuestionMapWithTag(w, r, actor, kind, id, human)
	if !ok {
		return
	}
	if tagState != nil && aad != nil {
		if etag, sealErr := s.questionMapSeal.seal(aad, *tagState); sealErr == nil {
			w.Header().Set("ETag", etag)
		}
	}
	if kind != "artifact" {
		w.Header().Set("Cache-Control", sourceQuestionsCacheControl)
		w.Header().Add("Vary", sourceQuestionsVary)
	}
	WriteJSON(w, http.StatusOK, answer)
}

func (s *server) readQuestionMapWithTag(
	w http.ResponseWriter, r *http.Request, caller model.Actor, kind, id string, human bool,
) (referenceQuestions, *questionMapTagState, bool) {
	isPrefix := mentions.IsIDPrefix(id)
	id, ok := s.questionSourceID(w, r, caller, kind, id, human)
	if !ok {
		return referenceQuestions{}, nil, false
	}
	scope, mapMeta, err := s.readSourceQuestionMap(r.Context(), caller.Recorded(), kind, id)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return referenceQuestions{}, nil, false
	}
	answer, err := answerQuestionMap(kind, id, scope, mapMeta)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return referenceQuestions{}, nil, false
	}
	if isPrefix {
		return answer, nil, true
	}
	return answer, questionMapTag(kind, scope, mapMeta), true
}

func (s *server) questionSourceID(w http.ResponseWriter, r *http.Request, caller model.Actor, kind, id string, human bool) (string, bool) {
	if !mentions.IsIDPrefix(id) {
		return id, true
	}
	r = requestWithViewer(r, caller)
	projects, err := s.requestViewer(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return "", false
	}
	whole, err := s.wholeID(r.Context(), kind, refs.Scope{}, id, caller.Recorded(), refs.Viewer{Human: human, Origins: s.deps.Origins, Projects: projects, Documents: true})
	if err != nil {
		s.writeIDPrefixError(w, r, err)
		return "", false
	}
	if whole == "" {
		return id, true
	}
	return whole, true
}

func (s *server) readQuestionMap(ctx context.Context, q store.Queryer, viewer model.Viewer, who model.Actor, kind, id string) (referenceQuestions, error) {
	scope, mapMeta, err := s.sourceQuestionMapIn(ctx, q, viewer, who, kind, id)
	if err != nil {
		return referenceQuestions{}, err
	}
	return answerQuestionMap(kind, id, scope, mapMeta)
}

func answerQuestionMap(kind, id string, scope refs.ScopeMeta, mapMeta refs.QuestionMapMeta) (referenceQuestions, error) {
	if scope.Document == "" {
		return referenceQuestions{}, errorf(apicode.NotFound, "the text of %s %s belongs to no document", kind, id)
	}
	if mapMeta.Visible {
		if err := artifactDeletedError(model.Artifact{
			Slug: mapMeta.Slug, Name: mapMeta.Name, DeletedAt: mapMeta.DeletedAt, DeletedBy: mapMeta.DeletedBy,
		}); err != nil {
			return referenceQuestions{}, err
		}
	}
	answer := referenceQuestions{Document: scope.Document, Questions: make([]referenceQuestion, 0, len(mapMeta.Questions))}
	for blockID, ask := range mapMeta.Questions {
		answer.Questions = append(answer.Questions, referenceQuestion{
			BlockID: blockID, Ask: ask.ID, Reference: refs.AskRef(ask),
		})
	}
	slices.SortFunc(answer.Questions, func(left, right referenceQuestion) int {
		return strings.Compare(left.BlockID, right.BlockID)
	})
	return answer, nil
}

func holdQuestionMapTo(viewer model.Viewer, kind string, scope refs.ScopeMeta, mapMeta refs.QuestionMapMeta) (refs.ScopeMeta, refs.QuestionMapMeta) {
	if mapMeta.ProjectKey == "" || viewerReads(viewer, mapMeta.ProjectKey) {
		return scope, mapMeta
	}
	if kind != "artifact" {
		scope.Document = ""
	}
	return scope, refs.QuestionMapMeta{}
}

func (s *server) readSourceQuestionMap(ctx context.Context, who model.Actor, kind, id string) (refs.ScopeMeta, refs.QuestionMapMeta, error) {
	if kind == "artifact" {
		parsed, err := uuid.Parse(id)
		if err != nil {
			return refs.ScopeMeta{}, refs.QuestionMapMeta{}, nil
		}
		scope := refs.ScopeMeta{Document: parsed.String()}
		mapMeta, err := refs.QuestionMap(ctx, s.deps.Store.Pool, who, scope.Document, s.questionBlocksCache)
		if err != nil {
			return refs.ScopeMeta{}, refs.QuestionMapMeta{}, err
		}
		if !mapMeta.HasPendingCopies() {
			if mapMeta.ProjectKey == "" {
				return scope, mapMeta, nil
			}
			viewer, err := s.requestViewer(ctx)
			if err != nil {
				return refs.ScopeMeta{}, refs.QuestionMapMeta{}, err
			}
			scope, mapMeta = holdQuestionMapTo(viewer, kind, scope, mapMeta)
			return scope, mapMeta, nil
		}
		if hooks := s.questionMapHooks; hooks != nil && hooks.beforeCopySnapshot != nil {
			hooks.beforeCopySnapshot()
		}
	}
	tx, err := s.deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return refs.ScopeMeta{}, refs.QuestionMapMeta{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	ctx, viewer, err := snapshotViewerOf(ctx, tx)
	if err != nil {
		return refs.ScopeMeta{}, refs.QuestionMapMeta{}, err
	}
	scope, mapMeta, err := s.sourceQuestionMapIn(ctx, tx, viewer, who, kind, id)
	if err != nil {
		return refs.ScopeMeta{}, refs.QuestionMapMeta{}, err
	}
	return scope, mapMeta, tx.Commit(ctx)
}

func (s *server) sourceQuestionMapIn(ctx context.Context, q store.Queryer, viewer model.Viewer, who model.Actor, kind, id string) (refs.ScopeMeta, refs.QuestionMapMeta, error) {
	hooks := s.questionMapHooks
	var scope refs.ScopeMeta
	if kind == "artifact" {
		parsed, err := uuid.Parse(id)
		if err != nil {
			return refs.ScopeMeta{}, refs.QuestionMapMeta{}, nil
		}
		scope.Document = parsed.String()
	} else {
		var err error
		if scope, err = refs.ScopeOf(ctx, q, who, kind, id); err != nil || scope.Document == "" {
			return scope, refs.QuestionMapMeta{}, err
		}
		if hooks != nil && hooks.afterScope != nil {
			hooks.afterScope()
		}
	}
	mapMeta, err := refs.QuestionMap(ctx, q, who, scope.Document, s.questionBlocksCache)
	if err != nil {
		return refs.ScopeMeta{}, refs.QuestionMapMeta{}, err
	}
	if mapMeta.HasPendingCopies() {
		if hooks != nil && hooks.beforeCopy != nil {
			hooks.beforeCopy()
		}
		if mapMeta, err = refs.QuestionMapCopies(ctx, q, who, mapMeta); err != nil {
			return refs.ScopeMeta{}, refs.QuestionMapMeta{}, err
		}
	}
	scope, mapMeta = holdQuestionMapTo(viewer, kind, scope, mapMeta)
	return scope, mapMeta, nil
}

func questionMapTag(kind string, scope refs.ScopeMeta, mapMeta refs.QuestionMapMeta) *questionMapTagState {
	if !mapMeta.Stored || !mapMeta.Visible || scope.CrossedOwner || mapMeta.NoTagOpeningLineOnly || mapMeta.NoTagUnbackedCopy {
		return nil
	}
	state := &questionMapTagState{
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

func (s *server) sinceHorizon(ctx context.Context, wait time.Duration) (int64, error) {
	bound, cancel := s.clock().WithTimeout(ctx, wait)
	defer cancel()
	return s.horizon().AwaitWithin(ctx, bound)
}

func (s *server) blockReferenceNode(ctx context.Context, pool store.Queryer, who model.Actor, query refs.Query, ref text.Ref) (model.GraphNode, error) {
	documentKey, _, _ := strings.Cut(query.ID, "#")
	document, found, err := documentAtAddress(ctx, pool, who, documentKey)
	if err != nil {
		return model.GraphNode{}, err
	}
	if !found {
		return model.GraphNode{}, errorf(apicode.NotFound, "no document at %s", documentKey)
	}
	if document.DeletedAt != nil {
		var hidden bool
		if err := pool.QueryRow(ctx, `select not `+refs.VisibleKind("block", "$1", "$2"),
			query.ID, refs.VisibilityArg(who)).Scan(&hidden); err != nil {
			return model.GraphNode{}, fmt.Errorf("read whether the reader may see block %s: %w", query.ID, err)
		}
		if hidden {
			if ref.Pin == 0 {
				return model.GraphNode{}, errorf(apicode.NotFound, "no block %q in %s", ref.Block, document.Ref)
			}
			return model.GraphNode{}, errorf(apicode.NotFound, "no block %q in %s at version %d", ref.Block, document.Ref, ref.Pin)
		}
		artifact, err := loadArtifactRowByID(ctx, pool, document.ID)
		if err != nil {
			return model.GraphNode{}, err
		}
		if refusal := artifactDeletedError(artifact); refusal != nil {
			return model.GraphNode{}, refusal
		}
	}
	if ref.Pin != 0 {
		node, current, err := refs.Node(ctx, pool, who, "block", query.ID, true)
		if err != nil {
			return model.GraphNode{}, err
		}
		return pinnedBlockNode(ctx, pool, who, document, node, current, query.ID, ref)
	}
	node, current, err := s.blockWithText(ctx, pool, who, query.ID)
	if err != nil || current {
		return node, err
	}
	return s.movedBlockNode(ctx, pool, who, query.ID, ref, document)
}

func (s *server) blockWithText(ctx context.Context, pool store.Queryer, who model.Actor, address string) (model.GraphNode, bool, error) {
	node, found, owed, err := documentBlockNode(ctx, pool, who, "", address)
	if err != nil || !found || node.Parent == nil {
		return model.GraphNode{}, false, err
	}
	if !owed {
		node.Text, err = refs.CurrentBlockText(ctx, pool, node.Parent.ID, node.BlockID)
		return node, true, err
	}
	text, held, err := s.owedVersionTexts.BlockText(ctx, pool, node.Parent.ID, node.ChangedVersion, node.BlockID)
	if err != nil {
		return model.GraphNode{}, false, err
	}
	if !held {
		return model.GraphNode{}, false, blockIndexOwed(node.Document, node.Ref, node.ChangedVersion)
	}
	node.Text = text
	err = refs.KeepUnchangedVersion(ctx, pool, &node)
	return node, true, err
}

func pinnedBlockNode(ctx context.Context, q store.Queryer, who model.Actor, document, node model.GraphNode, current bool, nodeID string, ref text.Ref) (model.GraphNode, error) {
	at, err := refs.BlockTextAt(ctx, q, document.ID, ref.Block, ref.Pin)
	if err != nil {
		return model.GraphNode{}, err
	}
	hidden := false
	if !current && at.Text != nil {
		if err := q.QueryRow(ctx, `select not `+refs.VisibleKind("block", "$1", "$2"),
			nodeID, refs.VisibilityArg(who)).Scan(&hidden); err != nil {
			return model.GraphNode{}, fmt.Errorf("read whether the reader may see block %s: %w", nodeID, err)
		}
	}
	switch {
	case !at.Exists:
		return model.GraphNode{}, errorf(apicode.NotFound, "no version %d of %s", ref.Pin, document.Ref)
	case !at.Indexed && at.Earliest == 0:
		return model.GraphNode{}, errorf(apicode.NotFound, "version %d of %s has no record of its blocks; no version of it has one yet", ref.Pin, document.Ref)
	case !at.Indexed:
		return model.GraphNode{}, errorf(apicode.NotFound, "version %d of %s has no record of its blocks; the earliest is version %d", ref.Pin, document.Ref, at.Earliest)
	case at.Text == nil, hidden:
		return model.GraphNode{}, errorf(apicode.NotFound, "no block %q in %s at version %d", ref.Block, document.Ref, ref.Pin)
	}
	blockRef := refs.BlockRef(document.Ref, ref.Block)
	pin := &model.BlockPin{Version: ref.Pin, Ref: blockRef + "@v" + strconv.Itoa(ref.Pin), Text: *at.Text}
	if !current {
		pin.State, pin.RemovedVersion = "removed", at.RemovedVersion
		removed, err := refs.RemovedBlockNode(ctx, q, document, nodeID, ref.Block, at.RemovedVersion)
		if err != nil {
			return model.GraphNode{}, err
		}
		removed.Pin = pin
		return removed, nil
	}
	if node.Text, err = refs.CurrentBlockText(ctx, q, document.ID, ref.Block); err != nil {
		return model.GraphNode{}, err
	}
	pin.State = "unchanged"
	if node.Text != pin.Text {
		pin.State = "changed"
	}
	node.Pin = pin
	return node, nil
}

func (s *server) movedBlockNode(ctx context.Context, pool store.Queryer, who model.Actor, address string, ref text.Ref, document model.GraphNode) (model.GraphNode, error) {
	noBlock := errorf(apicode.NotFound, "no block %q in %s", ref.Block, document.Ref)
	reached, moved, err := graphstore.MovedTo(ctx, pool, address)
	if err != nil {
		return model.GraphNode{}, err
	}
	if !moved {
		return model.GraphNode{}, noBlock
	}
	if reached.Ask != "" {
		node, found, err := refs.Node(ctx, pool, who, graphstore.KindAsk, reached.Ask, true)
		if err != nil {
			return model.GraphNode{}, err
		}
		if !found {
			return model.GraphNode{}, noBlock
		}
		return node, nil
	}
	node, found, err := s.blockWithText(ctx, pool, who, reached.Address)
	if err != nil {
		return model.GraphNode{}, err
	}
	if !found {
		return model.GraphNode{}, noBlock
	}
	return node, nil
}

func movedDocumentNode(ctx context.Context, pool store.Queryer, who model.Actor, refKey string, document model.GraphNode) (model.GraphNode, error) {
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

func documentAtAddress(ctx context.Context, q store.Queryer, who model.Actor, refKey string) (model.GraphNode, bool, error) {
	document, found, err := refs.Node(ctx, q, who, graphstore.KindArtifact, refKey, true)
	if err != nil || !found || document.Kind == graphstore.KindArtifact {
		return document, found, err
	}
	var id string
	if err := q.QueryRow(ctx, `select id::text from artifacts where ref_key = $1`, refKey).Scan(&id); err != nil {
		return model.GraphNode{}, false, fmt.Errorf("read the retired document at %s: %w", refKey, err)
	}
	return refs.Node(ctx, q, who, graphstore.KindArtifact, id, false)
}

func itemBlockReferenceNode(ctx context.Context, pool store.Queryer, who model.Actor, query refs.Query, ref text.Ref) (model.GraphNode, error) {
	kind := refs.ItemKind(ref.Item)
	noun := itemBlockNoun(ref.Item)
	item, found, err := refs.Node(ctx, pool, who, ref.Item, ref.ID, true)
	if err != nil {
		return model.GraphNode{}, err
	}
	if !found {
		return model.GraphNode{}, errorf(apicode.NotFound, "no %s %s", ref.Item, ref.ID)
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
			return model.GraphNode{}, errorf(apicode.NotFound, "no %s %q in %s %s", noun, ref.Block, ref.Item, item.ID)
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
		return errorf(apicode.NotFound, "%s: this %s is deleted", missing, kind)
	}
	return errorf(apicode.NotFound, "%s", missing)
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

var blockPin = regexp.MustCompile(`@v[0-9]+$`)

func pinsAMessageBlock(raw string, origins text.Origins) bool {
	unpinned := blockPin.ReplaceAllString(raw, "")
	if unpinned == raw {
		return false
	}
	ref, ok := text.ParseRef(unpinned, origins)
	return ok && ref.Kind == "block" && ref.Item == "message"
}

func parseRequestRef(raw string, origins text.Origins) (text.Ref, error) {
	ref, ok := text.ParseRef(raw, origins)
	if !ok {
		if pinsAMessageBlock(raw, origins) {
			return text.Ref{}, errorf(apicode.InvalidReference, "%q pins a block of a message, which records no revisions; name the block without @v<N>", raw)
		}
		return text.Ref{}, errorf(apicode.InvalidReference, "%q is not a dispatch:// reference to an issue, document, block, ask, comment, message, component, interaction, lens, lens finding, risk, constraint, or lens kind", raw)
	}
	if _, stored := refs.TargetOf(ref); !stored {
		return text.Ref{}, errorf(apicode.InvalidReference, "%q names a %s, which the reference graph holds no node for", raw, ref.Kind)
	}
	return ref, nil
}

func parseReferencesQuery(values url.Values, origins text.Origins) (refs.Query, text.Ref, []string, error) {
	query, ref, unknownKinds, err := referencesQueryFor(values.Get("to"), values.Get("from"), values.Get("kind"), origins)
	if err != nil {
		return refs.Query{}, text.Ref{}, nil, err
	}
	if given, present := values["dependency_kind"]; present {
		if len(given) != 1 {
			return refs.Query{}, text.Ref{}, nil, errorf(apicode.InvalidQuery,
				"dependency_kind is given %d times; it takes one value", len(given))
		}
		kind := given[0]
		if !slices.Contains(dependencyKinds, kind) {
			return refs.Query{}, text.Ref{}, nil, errorf(apicode.InvalidQuery,
				"dependency_kind takes %s; %q is none of them", strings.Join(dependencyKinds, ", "), kind)
		}
		query.DependencyKind = kind
	}
	if since := strings.TrimSpace(values.Get("since")); since != "" {
		value, err := strconv.ParseInt(since, 10, 64)
		if err != nil || value < 0 {
			return refs.Query{}, text.Ref{}, nil, errorf(apicode.InvalidSince, "since must be an event id")
		}
		query.Since = &value
	}
	return query, ref, unknownKinds, nil
}

var dependencyKinds = []string{string(notes.Build), string(notes.Runtime)}

func referencesQueryFor(to, from, kinds string, origins text.Origins) (refs.Query, text.Ref, []string, error) {
	to, from = strings.TrimSpace(to), strings.TrimSpace(from)
	if (to == "") == (from == "") {
		return refs.Query{}, text.Ref{}, nil, errorf(apicode.InvalidReference, "exactly one of to or from is required")
	}
	raw, direction := to, "in"
	if from != "" {
		raw, direction = from, "out"
	}
	ref, err := parseRequestRef(raw, origins)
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

func (s *server) referenceNode(ctx context.Context, q store.Queryer, who model.Actor, query *refs.Query, ref text.Ref) (model.GraphNode, error) {
	if ref.Kind == "block" && query.Kind != graphstore.KindLensBlock {
		if ref.Item != "" {
			return itemBlockReferenceNode(ctx, q, who, *query, ref)
		}
		return s.blockReferenceNode(ctx, q, who, *query, ref)
	}
	if query.Direction == "out" && ref.Kind == "artifact" {
		address := query.ID
		node, found, err := documentAtAddress(ctx, q, who, address)
		if err == nil && !found {
			return model.GraphNode{}, errorf(apicode.NotFound, "no document at %s", address)
		}
		query.ID = node.ID
		return node, err
	}
	if query.Direction == "in" {
		ctx = refs.WithResultNodes(ctx)
	}
	node, found, err := refs.Node(ctx, q, who, query.Kind, query.ID, query.Direction == "in")
	if err != nil {
		return model.GraphNode{}, err
	}
	if !found {
		return model.GraphNode{}, errorf(apicode.NotFound, "no %s at %s", query.Kind, query.ID)
	}
	if query.Direction == "in" && ref.Kind == "artifact" {
		return movedDocumentNode(ctx, q, who, query.ID, node)
	}
	return node, nil
}

func (s *server) inReferencesListRead(r *http.Request, who model.Actor, query refs.Query, ref text.Ref, trees bool, node *model.GraphNode, readEdges bool) (graphEdgeList, error) {
	list := graphEdgeList{edges: []refs.Edge{}}
	err := s.inReferenceSnapshot(r.Context(), r.Context(), false, func(ctx context.Context, tx pgx.Tx, viewer model.Viewer) error {
		if viewer.Restricted {
			return errorf(apicode.RestrictedMember, "%s", untilPrivateRefusal(r.Method+" "+r.URL.Path))
		}
		who.Viewer = &viewer
		var err error
		*node, err = s.referenceNode(ctx, tx, who, &query, ref)
		if err != nil {
			return err
		}
		if readEdges && (node.Pin == nil || node.Pin.State != "removed") {
			query.StoredMentions = query.Direction == "in"
			if list.edges, err = refs.Edges(ctx, tx, who, query); err != nil {
				return err
			}
		}
		if viewerHidesRows(ctx) {
			if list.statusCommentTexts, err = statusReferenceBlockTexts(ctx, tx, list.edges); err != nil {
				return err
			}
			var subjects referenceSubjects
			subjects.collectNode(node)
			for i := range list.edges {
				edge := &list.edges[i]
				subjects.collectNode(&edge.Node)
				if isGeneratedStatusReference(&edge.Node) && edge.Excerpt != nil {
					subjects.collect(cmp.Or(edge.Source().Head, list.statusCommentTexts[edge.Node.ID]))
				}
			}
			q := closureBudget{Tx: tx, clock: s.clock(), started: s.clock().Now(), bound: s.referencesClosureAllowance()}
			if err := subjects.resolve(ctx, q, refs.References{}, s.deps.Origins); err != nil {
				return err
			}
			subjects.projectNode(node)
			for i := range list.edges {
				edge := &list.edges[i]
				if subjects.projectNode(&edge.Node) && edge.Excerpt != nil {
					s.projectStatusReferenceExcerpt(edge, cmp.Or(edge.Source().Head, list.statusCommentTexts[edge.Node.ID]), &subjects)
				}
			}
		}
		if trees {
			list.texts, err = graphExcerptBlockTexts(ctx, tx, who, list.edges)
		}
		return err
	})
	return list, err
}

func statusReferenceBlockTexts(ctx context.Context, q store.Queryer, edges []refs.Edge) (map[string]string, error) {
	var revisions map[string]int
	for i := range edges {
		edge := &edges[i]
		node := &edge.Node
		if edge.Excerpt == nil || edge.Source().Head != "" || node.ChangedVersion <= 0 ||
			!isGeneratedStatusReference(node) {
			continue
		}
		if kind, _, _, ok := refs.ParseItemBlockNode(node.ID); !ok || kind != refs.ItemComment {
			continue
		}
		if revisions == nil {
			revisions = make(map[string]int)
		}
		revisions[node.ID] = node.ChangedVersion
	}
	return refs.ItemBlockTextsAt(ctx, q, refs.ItemComment, revisions)
}

func (s *server) getArtifactReferences(w http.ResponseWriter, r *http.Request) {
	who, ok := s.actingReader(w, r)
	if !ok {
		return
	}
	artifact, err := s.loadArtifact(r.Context(), s.deps.Store.Pool, r.PathValue("id"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	outgoing, err := refs.Outgoing(r.Context(), s.deps.Store.Pool, who, artifact.ID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	reader, err := s.graphReader(r.Context(), who)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	referencedBy, err := refs.ReferencedBy(r.Context(), s.deps.Store.Pool, reader, artifact.RefKey, s.deps.Origins)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	answer := artifactReferencesRead{
		Outgoing:     seenOutgoing(r.Context(), outgoing),
		ReferencedBy: displaymodel.ReferencedByWithTrees(seenReferencedBy(r.Context(), referencedBy)),
	}
	registerBacklinkExcerpts(answer.ReferencedBy, wantsDisplayTrees(r))
	WriteJSON(w, http.StatusOK, answer)
}

func (s *server) referencesETag(answer []byte, latestOnly, trees bool) string {
	hash := sha256.New()
	if latestOnly {
		_, _ = io.WriteString(hash, "versions=latest\n")
	}
	_, _ = hash.Write(answer)
	return s.listETag(hash, trees)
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
	artifactsByRefKeyQuery       = artifactsByRefKeyStatement(versionColumns, `join artifact_versions v on v.artifact_id = a.id`)
	latestArtifactsByRefKeyQuery = artifactsByRefKeyStatement(
		`v.number, v.named, v.summary, v.authors, v.created_at, v.size, v.mime, v.sha256`,
		`join lateral (
			select v.number, v.named, v.summary, v.authors, v.created_at, `+versions.SizeOf("v")+` as size, v.mime, v.sha256
			from artifact_versions v where v.artifact_id = a.id order by v.number desc limit 1
		) v on true`)
)

func (s *server) loadArtifactsByRefKey(ctx context.Context, q queryer, refKeys []string, latestOnly bool) (map[string]*model.Artifact, error) {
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
