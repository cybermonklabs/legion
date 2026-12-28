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
	"github.com/sjawhar/envoy/internal/dispatch/asks"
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

func approvalReferenceID(kind, id string) string {
	if kind == "ask" {
		return id
	}
	if kind == "ask_block" {
		if itemKind, askID, _, valid := refs.ParseItemBlockNode(id); valid && itemKind == refs.ItemAsk {
			return askID
		}
	}
	return ""
}

func hiddenApprovalReferenceRequesters(ctx context.Context, q queryer, ids []string) (map[string]model.Actor, error) {
	if len(ids) == 0 || !viewerHidesRows(ctx) {
		return nil, nil
	}
	rows, err := q.Query(ctx, `
		select a.id::text, a.author, coalesce(i.project_key, ar.project_key, '')
		from asks a
		left join issues i on i.key = a.issue_key
		left join artifacts ar on ar.id = a.artifact_id
		where a.id = `+canonicalIDs("$1")+` and a.kind = 'approval'
	`, ids)
	if err != nil {
		return nil, fmt.Errorf("read approval reference attribution: %w", err)
	}
	defer rows.Close()
	var hidden map[string]model.Actor
	sees := referenceSeen(ctx)
	for rows.Next() {
		var id, source string
		var author model.Actor
		if err := rows.Scan(&id, &author, &source); err != nil {
			return nil, err
		}
		if hidesDispatchActor(author, source, sees) {
			if hidden == nil {
				hidden = make(map[string]model.Actor)
			}
			hidden[id] = author
		}
	}
	return hidden, rows.Err()
}

func projectApprovalReferenceNodes(ctx context.Context, q queryer, nodes []*model.GraphNode) error {
	if !viewerHidesRows(ctx) {
		return nil
	}
	var ids []string
	for _, node := range nodes {
		if id := approvalReferenceID(node.Kind, node.ID); id != "" {
			ids = append(ids, id)
		}
	}
	hidden, err := hiddenApprovalReferenceRequesters(ctx, q, ids)
	if err != nil || len(hidden) == 0 {
		return err
	}
	project := func(actors []model.Actor, requester model.Actor) []model.Actor {
		if !slices.ContainsFunc(actors, func(actor model.Actor) bool { return actor.SameAs(requester) }) {
			return actors
		}
		actors = slices.Clone(actors)
		for i, actor := range actors {
			if actor.SameAs(requester) {
				actors[i] = model.Actor{Kind: "system", ID: contracts.DispatchHiddenWorkflowActorID}
			}
		}
		return actors
	}
	for _, node := range nodes {
		if requester, held := hidden[approvalReferenceID(node.Kind, node.ID)]; held {
			node.MadeBy = project(node.MadeBy, requester)
			node.ChangedBy = project(node.ChangedBy, requester)
		}
	}
	return nil
}

func projectApprovalReferenceLinks(ctx context.Context, q queryer, links []model.ReferenceLink) error {
	if !viewerHidesRows(ctx) {
		return nil
	}
	nodes := make([]*model.GraphNode, len(links))
	for i := range links {
		nodes[i] = &links[i].Node
	}
	return projectApprovalReferenceNodes(ctx, q, nodes)
}

const referencesSinceWait = time.Second

func (s *server) getReferences(w http.ResponseWriter, r *http.Request) {
	actor, human, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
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
	if _, err := s.requestViewer(r.Context()); err != nil {
		s.writeHandlerError(w, r, err)
		return graphReferencesRead{}, false
	}
	hidden, err := s.hiddenDocumentRefs(r.Context(), []text.Ref{ref})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return graphReferencesRead{}, false
	}
	if hidden != nil {
		s.writeHandlerError(w, r, missingReferencedDocument(query, ref))
		return graphReferencesRead{}, false
	}
	who := caller
	if query.Direction == "in" {
		resolved, ok := s.wholeReference(w, r, ref, who, human)
		if !ok {
			return graphReferencesRead{}, false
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
			node, err = s.blockReferenceNode(r.Context(), who, query, ref)
		}
		if err != nil {
			s.writeHandlerError(w, r, err)
			return graphReferencesRead{}, false
		}
		if !nodeSeenBy(r.Context(), node) {
			if ref.Item != "" {
				s.writeHandlerError(w, r, errorf(apicode.NotFound, "no %s %s", ref.Item, ref.ID))
			} else {
				s.writeHandlerError(w, r, missingReferencedDocument(query, ref))
			}
			return graphReferencesRead{}, false
		}
		if node.Pin != nil && node.Pin.State == "removed" {
			if viewerHidesRows(r.Context()) {
				projectStatusReference(&node, projectSeen(r.Context()))
			}
			trees := wantsDisplayTrees(r)
			prefixes, err := s.readGraphPrefixes(r.Context(), node, trees)
			if err != nil {
				s.writeHandlerError(w, r, err)
				return graphReferencesRead{}, false
			}
			footnotes, err := s.readGraphFootnotes(r.Context(), node, nil, trees, &prefixes)
			if err != nil {
				s.writeHandlerError(w, r, err)
				return graphReferencesRead{}, false
			}
			reader := s.readDisplayTrees(r.Context(), trees)
			answer := graphReferencesRead{Node: graphNodeRead{GraphNode: node}, Edges: []graphEdgeRead{}, UnknownKinds: unknownKinds}
			answer.Node.shape(reader, footnotes, prefixes)
			reader.resolve()
			return answer, true
		}
	} else {
		if query.Direction == "out" && ref.Kind == "artifact" {
			if err := s.deps.Store.Pool.QueryRow(r.Context(), `select id::text from artifacts where ref_key = $1`, query.ID).Scan(&query.ID); err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					s.writeHandlerError(w, r, errorf(apicode.NotFound, "no document at %s", query.ID))
					return graphReferencesRead{}, false
				}
				s.writeHandlerError(w, r, err)
				return graphReferencesRead{}, false
			}
		}
		var found bool
		if query.Direction == "in" && ref.Kind == "artifact" {
			if node, found, err = s.movedDocumentNode(r.Context(), who, query.ID); err != nil {
				s.writeHandlerError(w, r, err)
				return graphReferencesRead{}, false
			}
		}
		if !found {
			nodeCtx := r.Context()
			if query.Direction == "in" {
				nodeCtx = refs.WithResultNodes(nodeCtx)
			}
			if query.Kind == graphstore.KindInteraction {
				err = s.inShortCardRead(nodeCtx, s.deps.Store.Pool, who, func(ctx context.Context, tx pgx.Tx, reader model.Actor) error {
					var err error
					node, found, err = refs.Node(ctx, tx, reader, query.Kind, query.ID, query.Direction == "in")
					r = r.WithContext(ctx)
					who = reader
					return err
				})
			} else {
				node, found, err = refs.Node(nodeCtx, s.deps.Store.Pool, who, query.Kind, query.ID, query.Direction == "in")
			}
			if err != nil {
				s.writeHandlerError(w, r, err)
				return graphReferencesRead{}, false
			}
		}
		if !found || !nodeSeenBy(r.Context(), node) {
			s.writeHandlerError(w, r, errorf(apicode.NotFound, "no %s at %s", query.Kind, query.ID))
			return graphReferencesRead{}, false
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
		edges = slices.DeleteFunc(edges, func(edge refs.Edge) bool {
			return !sees(edge.Node.Project) || edge.Block != nil && !sees(edge.Block.Project)
		})
		listed.edges = edges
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
	footnotes, err := s.readGraphFootnotes(r.Context(), node, edges, trees, &prefixes)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return graphReferencesRead{}, false
	}
	reader := s.readDisplayTrees(r.Context(), trees)
	answer := graphReferencesRead{
		Node:         graphNodeRead{GraphNode: node},
		Edges:        graphEdgeReads(edges, trees, footnotes.excerpts, s.graphExcerptsHidden(listed, trees)),
		UnknownKinds: unknownKinds,
	}
	if viewerHidesRows(r.Context()) {
		nodes := make([]*model.GraphNode, 0, 1+2*len(answer.Edges))
		nodes = append(nodes, &answer.Node.GraphNode)
		for i := range answer.Edges {
			nodes = append(nodes, &answer.Edges[i].Node)
			if block := answer.Edges[i].Block; block != nil {
				projected := *block
				answer.Edges[i].Block = &projected
				nodes = append(nodes, &projected)
			}
		}
		if err := projectApprovalReferenceNodes(r.Context(), s.deps.Store.Pool, nodes); err != nil {
			s.writeHandlerError(w, r, err)
			return graphReferencesRead{}, false
		}
	}
	answer.Node.shape(reader, footnotes, prefixes)
	reader.resolve()
	return answer, true
}

func (s *server) projectStatusReferenceExcerpt(edge *refs.Edge, source string, sees func(string) bool) {
	if source == "" {
		edge.ReplaceExcerpt(nil, refs.ExcerptSource{})
		return
	}
	if projected, changed := contracts.RedactDispatchStatusComment(source, sees); changed {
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

func projectStatusReference(node *model.GraphNode, sees func(string) bool) bool {
	if !isGeneratedStatusReference(node) {
		return false
	}
	node.Text, _ = contracts.RedactDispatchStatusComment(node.Text, sees)
	if node.Pin != nil {
		if body, changed := contracts.RedactDispatchStatusComment(node.Pin.Text, sees); changed {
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

func (s *server) readGraphFootnotes(ctx context.Context, node model.GraphNode, edges []refs.Edge, trees bool, prefixes *graphPrefixes) (graphFootnotes, error) {
	var footnotes graphFootnotes
	if !trees {
		return footnotes, nil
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
		called, placed, err := calledFootnotes(ctx, s, keys, texts, 0, &documents)
		if err != nil {
			return graphFootnotes{}, err
		}
		footnotes.excerpts, footnotes.node = called, called[graphNodeText]
		delete(footnotes.excerpts, graphNodeText)
		if prefix, found := placed[graphNodeText]; found {
			prefixes.node = prefix
		}
	}
	if pin := node.Pin; ofDocument && pin != nil && (prefixes.pinAmbiguous || prefixes.pinUnplaced || strings.Contains(pin.Text, "[^")) {
		pinText := drawnText{block: block, text: pin.Text, ambiguous: prefixes.pinAmbiguous, unplaced: prefixes.pinUnplaced}
		pinned, placed, err := calledFootnotes(ctx, s, []int{graphNodeText}, map[int]drawnText{graphNodeText: pinText}, pin.Version, &documents)
		if err != nil {
			return graphFootnotes{}, err
		}
		footnotes.pin = pinned[graphNodeText]
		if prefix, found := placed[graphNodeText]; found {
			prefixes.pin = prefix
		}
	}
	documents.warnUnread("GET /api/v1/references or /api/v2/references")
	return footnotes, nil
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

func setQuestionMapCacheHeaders(w http.ResponseWriter, kind string) {
	if kind != "artifact" {
		w.Header().Set("Cache-Control", sourceQuestionsCacheControl)
		w.Header().Add("Vary", sourceQuestionsVary)
	}
}

func (s *server) getReferenceQuestions(w http.ResponseWriter, r *http.Request) {
	actor, human, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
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
		sight := questionMapSight(r.Context())
		aad = s.questionMapAAD(trees, kind, canonicalID, who, sight)
		matchedETag, notModified, checkErr := s.checkQuestionMapNotModified(r.Context(), aad, r.Header.Values("If-None-Match"))
		if checkErr != nil {
			s.writeHandlerError(w, r, checkErr)
			return
		}
		if notModified {
			w.Header().Set("ETag", matchedETag)
			setQuestionMapCacheHeaders(w, kind)
			w.WriteHeader(http.StatusNotModified)
			return
		}
	}
	answer, validator, ok := s.readQuestionMapWithTag(w, r, actor, kind, id, human)
	if !ok {
		return
	}
	if validator.hashBody && aad != nil {
		s.writeBodyTaggedQuestionMap(w, r, kind, answer)
		return
	}
	if validator.sealed != nil && aad != nil {
		sealAAD := s.questionMapAAD(trees, kind, canonicalID, who, validator.sight)
		if etag, sealErr := s.questionMapSeal.seal(sealAAD, *validator.sealed); sealErr == nil {
			w.Header().Set("ETag", etag)
		}
	}
	setQuestionMapCacheHeaders(w, kind)
	WriteJSON(w, http.StatusOK, answer)
}

func (s *server) readQuestionMapWithTag(
	w http.ResponseWriter, r *http.Request, caller model.Actor, kind, id string, human bool,
) (referenceQuestions, questionMapValidator, bool) {
	isPrefix := mentions.IsIDPrefix(id)
	id, ok := s.questionSourceID(w, r, caller, kind, id, human)
	if !ok {
		return referenceQuestions{}, questionMapValidator{}, false
	}
	scope, mapMeta, snapCtx, err := s.readSourceQuestionMap(r.Context(), caller.Recorded(), kind, id)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return referenceQuestions{}, questionMapValidator{}, false
	}
	answer, err := answerQuestionMap(kind, id, scope, mapMeta)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return referenceQuestions{}, questionMapValidator{}, false
	}
	if isPrefix {
		return answer, questionMapValidator{}, true
	}
	sight := questionMapSight(snapCtx)
	sealed, hashBody := questionMapTag(kind, scope, mapMeta)
	return answer, questionMapValidator{sealed: sealed, hashBody: hashBody, sight: sight}, true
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

func (s *server) readSourceQuestionMap(ctx context.Context, who model.Actor, kind, id string) (refs.ScopeMeta, refs.QuestionMapMeta, context.Context, error) {
	if kind == "artifact" {
		parsed, err := uuid.Parse(id)
		if err != nil {
			return refs.ScopeMeta{}, refs.QuestionMapMeta{}, ctx, nil
		}
		scope := refs.ScopeMeta{Document: parsed.String()}
		mapMeta, err := refs.QuestionMap(ctx, s.deps.Store.Pool, who, scope.Document, s.questionBlocksCache)
		if err != nil {
			return refs.ScopeMeta{}, refs.QuestionMapMeta{}, ctx, err
		}
		if !mapMeta.HasPendingCopies() {
			if mapMeta.ProjectKey == "" {
				return scope, mapMeta, ctx, nil
			}
			viewer, err := s.requestViewer(ctx)
			if err != nil {
				return refs.ScopeMeta{}, refs.QuestionMapMeta{}, ctx, err
			}
			scope, mapMeta = holdQuestionMapTo(viewer, kind, scope, mapMeta)
			return scope, mapMeta, ctx, nil
		}
		if hooks := s.questionMapHooks; hooks != nil && hooks.beforeCopySnapshot != nil {
			hooks.beforeCopySnapshot()
		}
	}
	tx, err := s.deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return refs.ScopeMeta{}, refs.QuestionMapMeta{}, ctx, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	ctx, viewer, err := snapshotViewerOf(ctx, tx)
	if err != nil {
		return refs.ScopeMeta{}, refs.QuestionMapMeta{}, ctx, err
	}
	scope, mapMeta, err := s.sourceQuestionMapIn(ctx, tx, viewer, who, kind, id)
	if err != nil {
		return refs.ScopeMeta{}, refs.QuestionMapMeta{}, ctx, err
	}
	return scope, mapMeta, ctx, tx.Commit(ctx)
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

func questionMapTag(kind string, scope refs.ScopeMeta, mapMeta refs.QuestionMapMeta) (*questionMapTagState, bool) {
	if !mapMeta.Stored || !mapMeta.Visible || scope.CrossedOwner || mapMeta.NoTagOpeningLineOnly || mapMeta.NoTagUnbackedCopy {
		return nil, false
	}
	ownEvery := mapMeta.OwnsEveryQuestion()
	if !ownEvery && !mapMeta.SeesEveryProject {
		return nil, true
	}
	state := &questionMapTagState{
		DocID:        scope.Document,
		DocRev:       mapMeta.DocumentRev,
		ProjectKey:   mapMeta.ProjectKey,
		ProjectRev:   mapMeta.ProjectRev,
		CopyDocs:     copySourceDocsToTag(mapMeta.CopySourceDocs),
		OwnQuestions: ownEvery,
	}
	if kind == "artifact" {
		state.OwnerIssueKey, state.OwnerArtifactID, state.OwnerRev = mapMeta.OwnerIssueKey, mapMeta.OwnerArtifactID, mapMeta.OwnerRev
	} else {
		state.OwnerIssueKey, state.OwnerArtifactID, state.OwnerRev = scope.OwnerIssueKey, scope.OwnerArtifactID, scope.OwnerRev
	}
	return state, false
}

func (s *server) sinceHorizon(ctx context.Context, wait time.Duration) (int64, error) {
	bound, cancel := s.clock().WithTimeout(ctx, wait)
	defer cancel()
	return s.horizon().AwaitWithin(ctx, bound)
}

func (s *server) blockReferenceNode(ctx context.Context, who model.Actor, query refs.Query, ref text.Ref) (model.GraphNode, error) {
	pool := s.deps.Store.Pool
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
		var seen bool
		if err := pool.QueryRow(ctx, `select `+refs.VisibleKind("block", "$1", "$2"),
			query.ID, refs.VisibilityArg(who)).Scan(&seen); err != nil {
			return model.GraphNode{}, err
		}
		if !seen {
			return model.GraphNode{}, errorf(apicode.NotFound, "no block %q in %s at version %d", ref.Block, document.Ref, ref.Pin)
		}
		node, current, err := refs.Node(ctx, pool, who, "block", query.ID, true)
		if err != nil {
			return model.GraphNode{}, err
		}
		return pinnedBlockNode(ctx, pool, who, document, node, current, query.ID, ref)
	}
	node, current, err := s.blockWithText(ctx, who, query.ID)
	if err != nil || current {
		return node, err
	}
	return s.movedBlockNode(ctx, who, query.ID, ref, document)
}

func (s *server) blockWithText(ctx context.Context, who model.Actor, address string) (model.GraphNode, bool, error) {
	pool := s.deps.Store.Pool
	node, found, owed, err := documentBlockNode(ctx, pool, who, "", address)
	if err != nil || !found || node.Parent == nil {
		return model.GraphNode{}, false, err
	}
	if !owed {
		node.Text, err = refs.CurrentBlockText(ctx, pool, node.Parent.ID, node.BlockID)
		return node, true, err
	}
	text, held, err := s.owedBlockText(ctx, node.Parent.ID, node.ChangedVersion, node.BlockID)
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

func (s *server) owedBlockText(ctx context.Context, artifactID string, version int, blockID string) (string, bool, error) {
	return s.owedVersionTexts.BlockText(ctx, s.deps.Store.Pool, artifactID, version, blockID)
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

func (s *server) movedBlockNode(ctx context.Context, who model.Actor, address string, ref text.Ref, document model.GraphNode) (model.GraphNode, error) {
	pool := s.deps.Store.Pool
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
	node, found, err := s.blockWithText(ctx, who, reached.Address)
	if err != nil {
		return model.GraphNode{}, err
	}
	if !found {
		return model.GraphNode{}, noBlock
	}
	return node, nil
}

func (s *server) movedDocumentNode(ctx context.Context, who model.Actor, refKey string) (model.GraphNode, bool, error) {
	pool := s.deps.Store.Pool
	reached, moved, err := graphstore.MovedTo(ctx, pool, refKey)
	if err != nil || !moved {
		return model.GraphNode{}, false, err
	}
	return refs.Node(ctx, pool, who, graphstore.KindLens, reached.Lens, true)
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

func (s *server) itemBlockReferenceNode(ctx context.Context, who model.Actor, query refs.Query, ref text.Ref) (model.GraphNode, error) {
	pool := s.deps.Store.Pool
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
	var seen bool
	if err := pool.QueryRow(ctx, `select `+refs.VisibleKind(query.Kind, "$1", "$2"),
		query.ID, refs.VisibilityArg(who)).Scan(&seen); err != nil {
		return model.GraphNode{}, err
	}
	if !seen {
		return model.GraphNode{}, itemBlockNotFound(ctx, pool, kind, item.ID,
			fmt.Sprintf("no %s %q in %s %s", noun, ref.Block, ref.Item, item.ID))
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

func (s *server) inReferencesListRead(ctx context.Context, who model.Actor, query refs.Query, trees bool) (graphEdgeList, error) {
	list := graphEdgeList{edges: []refs.Edge{}}
	err := s.inJITOffRead(ctx, "", func(tx pgx.Tx) error {
		var err error
		if list.edges, err = refs.Edges(ctx, tx, who, query); err != nil {
			return err
		}
		if viewerHidesRows(ctx) {
			list.edges, err = s.visibleApprovalFollowerEdges(ctx, tx, query, list.edges)
			if err != nil {
				return err
			}
		}
		if query.Direction == "in" {
			if err = documentMentionExcerpts(ctx, tx, who, query, list.edges); err != nil {
				return err
			}
		}
		if viewerHidesRows(ctx) {
			if list.statusCommentTexts, err = statusReferenceBlockTexts(ctx, tx, list.edges); err != nil {
				return err
			}
		}
		if trees {
			list.texts, err = graphExcerptBlockTexts(ctx, tx, who, list.edges)
		}
		return err
	})
	if err != nil || !viewerHidesRows(ctx) {
		return list, err
	}
	// Which followers the reader sees can turn on the listener, which no transaction waits for.
	list.edges, err = s.visibleFollowerEdges(ctx, s.deps.Store.Pool, query, list.edges)
	return list, err
}

func (s *server) visibleFollowerEdges(ctx context.Context, q queryer, query refs.Query, edges []refs.Edge) ([]refs.Edge, error) {
	type membership struct{ ask, session string }
	membershipOf := func(edge refs.Edge) membership {
		if query.Direction == "in" {
			return membership{edge.Node.ID, query.ID}
		}
		return membership{query.ID, edge.Node.ID}
	}
	var ids []string
	for _, edge := range edges {
		if edge.Kind == "followed_by" {
			ids = append(ids, membershipOf(edge).ask)
		}
	}
	if len(ids) == 0 {
		return edges, nil
	}
	slices.Sort(ids)
	ids = slices.Compact(ids)
	followers, err := s.loadInboxAskFollowers(ctx, q, ids)
	if err != nil {
		return nil, err
	}
	lists := make([]askFollowerList, len(ids))
	for index, id := range ids {
		ask, err := s.loadAsk(ctx, q, id)
		if err != nil {
			return nil, err
		}
		listed := followers[id]
		lists[index] = askFollowerList{ask: ask, followers: &listed}
	}
	if err := s.projectAskFollowers(ctx, projectionViewer(ctx), lists); err != nil {
		return nil, err
	}
	visible := make(map[membership]bool)
	for _, list := range lists {
		for _, follower := range *list.followers {
			visible[membership{list.ask.ID, follower.SessionID}] = true
		}
	}
	return slices.DeleteFunc(edges, func(edge refs.Edge) bool {
		return edge.Kind == "followed_by" && !visible[membershipOf(edge)]
	}), nil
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
	referencedBy, err := refs.ReferencedBy(r.Context(), s.deps.Store.Pool, who, artifact.RefKey, s.deps.Origins)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	answer := artifactReferencesRead{
		Outgoing:     seenOutgoing(r.Context(), outgoing),
		ReferencedBy: displaymodel.ReferencedByWithTrees(seenReferencedBy(r.Context(), referencedBy)),
	}
	for i := range answer.Outgoing {
		if artifact := answer.Outgoing[i].Artifact; artifact != nil {
			projected := visibleArtifactAttribution(r.Context(), *artifact)
			answer.Outgoing[i].Artifact = &projected
		}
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

func (s *server) visibleApprovalFollowerEdges(ctx context.Context, q queryer, query refs.Query, edges []refs.Edge) ([]refs.Edge, error) {
	if !slices.ContainsFunc(edges, func(edge refs.Edge) bool { return edge.Kind == "followed_by" }) {
		return edges, nil
	}
	type membership struct{ ask, session string }
	hidden := make(map[membership]bool)
	ids := make(map[string]bool)
	for _, edge := range edges {
		if edge.Kind != "followed_by" {
			continue
		}
		id := query.ID
		if query.Direction == "in" {
			id = edge.Node.ID
		}
		ids[id] = true
	}
	for id := range ids {
		ask, err := s.loadAsk(ctx, q, id)
		if err != nil {
			return nil, err
		}
		if ask.Kind != "approval" {
			continue
		}
		followers, err := asks.Followers(ctx, q, id)
		if err != nil {
			return nil, err
		}
		for _, follower := range followers {
			if hiddenApprovalFollower(follower, approvalAskSource(ask), referenceSeen(ctx)) {
				hidden[membership{id, follower.SessionID}] = true
			}
		}
	}
	return slices.DeleteFunc(edges, func(edge refs.Edge) bool {
		if edge.Kind != "followed_by" {
			return false
		}
		key := membership{query.ID, edge.Node.ID}
		if query.Direction == "in" {
			key = membership{edge.Node.ID, query.ID}
		}
		return hidden[key]
	}), nil
}
