package core

import (
	"context"
	"errors"

	"fmt"
	"math"

	"net/http"

	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
)

func (s *Server) QueueAskParts(
	ctx context.Context,
	ledger *docs.Ledger,
	ask model.Ask,
	indexed refs.AskText,
	document *refs.PendingDocument,
	at time.Time,
	questionReconciled bool,
	beside model.ReferenceChanges,
) (model.ReferenceChanges, error) {
	return ledger.QueueAskParts(ctx, ask, indexed, s.Deps.Origins, document, at, questionReconciled, beside)
}

const ReferencesSinceWait = time.Second

const graphNodeText = -1

type graphFootnotes struct {
	node, pin BlockTreeSource
	Excerpts  map[int]BlockTreeSource `json:"-" dispatch:"private"`
}

func (s *Server) ReadGraphFootnotes(ctx context.Context, node model.GraphNode, edges []refs.Edge, trees bool, prefixes *graphPrefixes) graphFootnotes {
	var footnotes graphFootnotes
	if !trees {
		return footnotes
	}
	var documents FootnoteDocuments
	var keys []int
	var texts map[int]DrawnText
	hold := func(key int, text DrawnText) {
		if !text.ambiguous && !text.unplaced && !strings.Contains(text.Text, "[^") {
			return
		}
		if texts == nil {
			texts = map[int]DrawnText{}
		}
		keys = append(keys, key)
		texts[key] = text
	}
	block, ofDocument := GraphDocumentBlock(node, "")
	if ofDocument {
		hold(graphNodeText, DrawnText{Block: block, Text: node.Text, ambiguous: prefixes.nodeAmbiguous, unplaced: prefixes.nodeUnplaced})
	}
	for index, edge := range edges {
		if edge.Excerpt == nil {
			continue
		}
		if cutFrom, ok := GraphDocumentBlock(edge.Node, edge.Excerpt.BlockID); ok {
			hold(index, DrawnText{Block: cutFrom, Text: edge.Excerpt.Text})
		}
	}
	if texts != nil {
		var placed map[int]string
		footnotes.Excerpts, placed = CalledFootnotes(ctx, s, keys, texts, 0, &documents)
		footnotes.node = footnotes.Excerpts[graphNodeText]
		delete(footnotes.Excerpts, graphNodeText)
		if prefix, found := placed[graphNodeText]; found {
			prefixes.node = prefix
		}
	}
	if pin := node.Pin; ofDocument && pin != nil && (prefixes.pinAmbiguous || prefixes.pinUnplaced || strings.Contains(pin.Text, "[^")) {
		pinText := DrawnText{Block: block, Text: pin.Text, ambiguous: prefixes.pinAmbiguous, unplaced: prefixes.pinUnplaced}
		pinned, placed := CalledFootnotes(ctx, s, []int{graphNodeText}, map[int]DrawnText{graphNodeText: pinText}, pin.Version, &documents)
		footnotes.pin = pinned[graphNodeText]
		if prefix, found := placed[graphNodeText]; found {
			prefixes.pin = prefix
		}
	}
	documents.WarnUnread("GET /api/v1/references or /api/v2/references")
	return footnotes
}

type graphPrefixes struct {
	node, pin                   string
	nodeAmbiguous, pinAmbiguous bool
	nodeUnplaced, pinUnplaced   bool
}

func (s *Server) ReadGraphPrefixes(ctx context.Context, node model.GraphNode, trees bool) (graphPrefixes, error) {
	var prefixes graphPrefixes
	block, ofDocument := GraphDocumentBlock(node, "")
	if !trees || !ofDocument {
		return prefixes, nil
	}
	left := placementWorkMax
	if strings.Contains(node.Text, "\n") {
		outermost, err := refs.OutermostContainers(ctx, s.Deps.Store.Pool, []refs.DocumentBlock{block})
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
	outer, held, stated, err := refs.OutermostContainerAt(ctx, s.Deps.Store.Pool, block, pin.Version)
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

func GraphDocumentBlock(node model.GraphNode, blockID string) (refs.DocumentBlock, bool) {
	switch {
	case node.Kind == "block" && node.Parent != nil && node.Parent.Kind == "artifact":
		return refs.DocumentBlock{ArtifactID: node.Parent.ID, BlockID: node.BlockID}, true
	case node.Kind == "artifact" && blockID != "":
		return refs.DocumentBlock{ArtifactID: node.ID, BlockID: blockID}, true
	}
	return refs.DocumentBlock{}, false
}

type ReferenceQuestions struct {
	Document  string              `json:"document"`
	Questions []referenceQuestion `json:"questions"`
}

type referenceQuestion struct {
	BlockID   string `json:"block_id"`
	Ask       string `json:"ask"`
	Reference string `json:"reference"`
}

var QuestionSourceKinds = []string{"artifact", "ask", "comment", "message"}

func (s *Server) QuestionSourceID(w http.ResponseWriter, r *http.Request, caller model.Actor, kind, id string, human bool) (string, bool) {
	if !mentions.IsIDPrefix(id) {
		return id, true
	}
	r = RequestWithViewer(r, caller)
	projects, err := s.RequestViewer(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return "", false
	}
	whole, err := s.WholeID(r.Context(), kind, refs.Scope{}, id, caller.Recorded(), refs.Viewer{Human: human, Origins: s.Deps.Origins, Projects: projects, Documents: true})
	if err != nil {
		s.WriteIDPrefixError(w, r, err)
		return "", false
	}
	if whole == "" {
		return id, true
	}
	return whole, true
}

func AnswerQuestionMap(kind, id string, scope refs.ScopeMeta, mapMeta refs.QuestionMapMeta) (ReferenceQuestions, error) {
	if scope.Document == "" {
		return ReferenceQuestions{}, Errorf(apicode.NotFound, "the text of %s %s belongs to no document", kind, id)
	}
	if mapMeta.Visible {
		if err := ArtifactDeletedError(model.Artifact{
			Slug: mapMeta.Slug, Name: mapMeta.Name, DeletedAt: mapMeta.DeletedAt, DeletedBy: mapMeta.DeletedBy,
		}); err != nil {
			return ReferenceQuestions{}, err
		}
	}
	answer := ReferenceQuestions{Document: scope.Document, Questions: make([]referenceQuestion, 0, len(mapMeta.Questions))}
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

func HoldQuestionMapTo(viewer model.Viewer, kind string, scope refs.ScopeMeta, mapMeta refs.QuestionMapMeta) (refs.ScopeMeta, refs.QuestionMapMeta) {
	if mapMeta.ProjectKey == "" || ViewerReads(viewer, mapMeta.ProjectKey) {
		return scope, mapMeta
	}
	if kind != "artifact" {
		scope.Document = ""
	}
	return scope, refs.QuestionMapMeta{}
}

func (s *Server) SinceHorizon(ctx context.Context, wait time.Duration) (int64, error) {
	bound, cancel := s.Clock().WithTimeout(ctx, wait)
	defer cancel()
	return s.Horizon().AwaitWithin(ctx, bound)
}

func (s *Server) BlockReferenceNode(ctx context.Context, who model.Actor, query refs.Query, ref text.Ref) (model.GraphNode, error) {
	pool := s.Deps.Store.Pool
	documentKey, _, _ := strings.Cut(query.ID, "#")
	document, found, err := DocumentAtAddress(ctx, pool, who, documentKey)
	if err != nil {
		return model.GraphNode{}, err
	}
	if !found {
		return model.GraphNode{}, Errorf(apicode.NotFound, "no document at %s", documentKey)
	}
	if document.DeletedAt != nil {
		var hidden bool
		if err := pool.QueryRow(ctx, `select not `+refs.VisibleKind("block", "$1", "$2"),
			query.ID, refs.VisibilityArg(who)).Scan(&hidden); err != nil {
			return model.GraphNode{}, fmt.Errorf("read whether the reader may see block %s: %w", query.ID, err)
		}
		if hidden {
			if ref.Pin == 0 {
				return model.GraphNode{}, Errorf(apicode.NotFound, "no block %q in %s", ref.Block, document.Ref)
			}
			return model.GraphNode{}, Errorf(apicode.NotFound, "no block %q in %s at version %d", ref.Block, document.Ref, ref.Pin)
		}
		artifact, err := LoadArtifactRowByID(ctx, pool, document.ID)
		if err != nil {
			return model.GraphNode{}, err
		}
		if refusal := ArtifactDeletedError(artifact); refusal != nil {
			return model.GraphNode{}, refusal
		}
	}
	if ref.Pin != 0 {
		if ref.Pin <= math.MaxInt32 && pmdoc.IsSavedQuoteBlockID(ref.Block) {
			saved, err := s.savedQuoteBlockNode(ctx, document, query.ID, ref)
			if err != nil || saved.Pin != nil {
				return saved, err
			}
		}
		node, current, err := refs.Node(ctx, pool, who, "block", query.ID, true)
		if err != nil {
			return model.GraphNode{}, err
		}
		answer, err := PinnedBlockNode(ctx, pool, who, document, node, current, query.ID, ref)
		if err != nil {
			return model.GraphNode{}, err
		}
		pinned := answer.Pin.Text
		answer.Pin.Text, err = s.visiblePlanMarkdown(ctx, pool, pinned)
		if err != nil {
			return model.GraphNode{}, err
		}
		if answer.Text == pinned {
			answer.Text = answer.Pin.Text
		} else {
			answer.Text, err = s.visiblePlanMarkdown(ctx, pool, answer.Text)
			if err != nil {
				return model.GraphNode{}, err
			}
		}
		return answer, nil
	}
	node, current, err := s.blockWithText(ctx, who, query.ID)
	if err != nil {
		return node, err
	}
	if !current {
		node, err = s.movedBlockNode(ctx, who, query.ID, ref, document)
		if err != nil {
			return node, err
		}
	}
	if _, documentBlock := GraphDocumentBlock(node, ""); documentBlock {
		node.Text, err = s.visiblePlanMarkdown(ctx, pool, node.Text)
	}
	return node, err
}

func (s *Server) savedQuoteBlockNode(ctx context.Context, document model.GraphNode, nodeID string, ref text.Ref) (model.GraphNode, error) {
	pool := s.Deps.Store.Pool
	_, stored, err := s.LoadVersion(ctx, pool, document.ID, ref.Pin)
	if errors.Is(err, pgx.ErrNoRows) {
		return model.GraphNode{}, nil
	}
	if err != nil || stored == nil {
		return model.GraphNode{}, err
	}
	markdown, err := s.visiblePlanMarkdown(ctx, pool, stored.Text)
	if err != nil {
		return model.GraphNode{}, err
	}
	body, found, err := pmdoc.SavedQuoteBlockText(markdown, ref.Block)
	if err != nil || !found {
		return model.GraphNode{}, err
	}
	address := refs.BlockRef(document.Ref, ref.Block) + "@v" + strconv.Itoa(ref.Pin)
	return model.GraphNode{
		Kind: "block", ID: nodeID, BlockID: ref.Block, Ref: address,
		IssueKey: document.IssueKey, Project: document.Project, Document: document.Ref,
		Parent: &model.NodeParent{
			Kind: "artifact", ID: document.ID, Ref: document.Ref, NamedDocument: document.NamedDocument,
		},
		ParentVersion: &ref.Pin, State: graphstore.StateLive, Visibility: document.Visibility,
		Pin: &model.BlockPin{Version: ref.Pin, Ref: address, Text: body, State: model.BlockPinSaved},
	}, nil
}

func (s *Server) blockWithText(ctx context.Context, who model.Actor, address string) (model.GraphNode, bool, error) {
	pool := s.Deps.Store.Pool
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
		return model.GraphNode{}, false, BlockIndexOwed(node.Document, node.Ref, node.ChangedVersion)
	}
	node.Text = text
	err = refs.KeepUnchangedVersion(ctx, pool, &node)
	return node, true, err
}

func (s *Server) owedBlockText(ctx context.Context, artifactID string, version int, blockID string) (string, bool, error) {
	return s.OwedVersionTexts.BlockText(ctx, s.Deps.Store.Pool, artifactID, version, blockID)
}

func PinnedBlockNode(ctx context.Context, q store.Queryer, who model.Actor, document, node model.GraphNode, current bool, nodeID string, ref text.Ref) (model.GraphNode, error) {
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
		return model.GraphNode{}, Errorf(apicode.NotFound, "no version %d of %s", ref.Pin, document.Ref)
	case !at.Indexed && at.Earliest == 0:
		return model.GraphNode{}, Errorf(apicode.NotFound, "version %d of %s has no record of its blocks; no version of it has one yet", ref.Pin, document.Ref)
	case !at.Indexed:
		return model.GraphNode{}, Errorf(apicode.NotFound, "version %d of %s has no record of its blocks; the earliest is version %d", ref.Pin, document.Ref, at.Earliest)
	case at.Text == nil, hidden:
		return model.GraphNode{}, Errorf(apicode.NotFound, "no block %q in %s at version %d", ref.Block, document.Ref, ref.Pin)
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

func (s *Server) movedBlockNode(ctx context.Context, who model.Actor, address string, ref text.Ref, document model.GraphNode) (model.GraphNode, error) {
	pool := s.Deps.Store.Pool
	noBlock := Errorf(apicode.NotFound, "no block %q in %s", ref.Block, document.Ref)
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

func DocumentAtAddress(ctx context.Context, q store.Queryer, who model.Actor, refKey string) (model.GraphNode, bool, error) {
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

var blockPin = regexp.MustCompile(`@v[0-9]+$`)

func pinsAMessageBlock(raw string, origins text.Origins) bool {
	unpinned := blockPin.ReplaceAllString(raw, "")
	if unpinned == raw {
		return false
	}
	ref, ok := text.ParseRef(unpinned, origins)
	return ok && ref.Kind == "block" && ref.Item == "message"
}

func ParseRequestRef(raw string, origins text.Origins) (text.Ref, error) {
	ref, ok := text.ParseRef(raw, origins)
	if !ok {
		if pinsAMessageBlock(raw, origins) {
			return text.Ref{}, Errorf(apicode.InvalidReference, "%q pins a block of a message, which records no revisions; name the block without @v<N>", raw)
		}
		return text.Ref{}, Errorf(apicode.InvalidReference, "%q is not a dispatch:// reference to an issue, document, block, ask, comment, message, component, interaction, lens, lens finding, risk, constraint, or lens kind", raw)
	}
	if _, stored := refs.TargetOf(ref); !stored {
		return text.Ref{}, Errorf(apicode.InvalidReference, "%q names a %s, which the reference graph holds no node for", raw, ref.Kind)
	}
	return ref, nil
}
