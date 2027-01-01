package graphkit

import (
	"context"
	"errors"
	"fmt"
	"math"

	"regexp"

	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

const graphNodeText = -1

type GraphFootnotes struct {
	Node, Pin core.BlockTreeSource         `json:"-" dispatch:"private"`
	Excerpts  map[int]core.BlockTreeSource `json:"-" dispatch:"private"`
}

func (s *Server) ReadGraphFootnotes(ctx context.Context, node model.GraphNode, edges []refs.Edge, trees bool, prefixes *GraphPrefixes) (GraphFootnotes, error) {
	var footnotes GraphFootnotes
	if !trees {
		return footnotes, nil
	}
	var documents FootnoteDocuments
	var keys []int
	var texts map[int]DrawnText
	hold := func(key int, text DrawnText) {
		if !text.Ambiguous && !text.Unplaced && !strings.Contains(text.Text, "[^") {
			return
		}
		if texts == nil {
			texts = map[int]DrawnText{}
		}
		keys = append(keys, key)
		texts[key] = text
	}
	block, ofDocument := refs.GraphDocumentBlock(node, "")
	if ofDocument {
		hold(graphNodeText, DrawnText{Block: block, Text: node.Text, Ambiguous: prefixes.nodeAmbiguous, Unplaced: prefixes.nodeUnplaced})
	}
	for index, edge := range edges {
		if edge.Excerpt == nil {
			continue
		}
		if cutFrom, ok := refs.GraphDocumentBlock(edge.Node, edge.Excerpt.BlockID); ok {
			hold(index, DrawnText{Block: cutFrom, Text: edge.Excerpt.Text})
		}
	}
	if texts != nil {
		var placed map[int]string
		var err error
		if footnotes.Excerpts, placed, err = CalledFootnotes(ctx, s.Server, keys, texts, 0, &documents); err != nil {
			return GraphFootnotes{}, err
		}
		footnotes.Node = footnotes.Excerpts[graphNodeText]
		delete(footnotes.Excerpts, graphNodeText)
		if prefix, found := placed[graphNodeText]; found {
			prefixes.Node = prefix
		}
	}
	if pin := node.Pin; ofDocument && pin != nil && (prefixes.pinAmbiguous || prefixes.pinUnplaced || strings.Contains(pin.Text, "[^")) {
		pinText := DrawnText{Block: block, Text: pin.Text, Ambiguous: prefixes.pinAmbiguous, Unplaced: prefixes.pinUnplaced}
		pinned, placed, err := CalledFootnotes(ctx, s.Server, []int{graphNodeText}, map[int]DrawnText{graphNodeText: pinText}, pin.Version, &documents)
		if err != nil {
			return GraphFootnotes{}, err
		}
		footnotes.Pin = pinned[graphNodeText]
		if prefix, found := placed[graphNodeText]; found {
			prefixes.Pin = prefix
		}
	}
	documents.WarnUnread("GET /api/v1/references or /api/v2/references")
	return footnotes, nil
}

type GraphPrefixes struct {
	Node, Pin                   string `json:"-" dispatch:"private"`
	nodeAmbiguous, pinAmbiguous bool
	nodeUnplaced, pinUnplaced   bool
}

func (s *Server) ReadGraphPrefixes(ctx context.Context, node model.GraphNode, trees bool) (GraphPrefixes, error) {
	var prefixes GraphPrefixes
	block, ofDocument := refs.GraphDocumentBlock(node, "")
	if !trees || !ofDocument {
		return prefixes, nil
	}
	left := PlacementWorkMax
	if strings.Contains(node.Text, "\n") {
		outermost, err := refs.OutermostContainers(ctx, s.Deps.Store.Pool, []refs.DocumentBlock{block})
		if err != nil {
			return GraphPrefixes{}, err
		}
		placed := documentBlockPrefix(heldContainer(outermost.Of(block)), node.Text, &left)
		prefixes.Node, prefixes.nodeAmbiguous, prefixes.nodeUnplaced = placed.Prefix, placed.Ambiguous, placed.Unplaced
	}
	pin := node.Pin
	if pin == nil || !strings.Contains(pin.Text, "\n") {
		return prefixes, nil
	}
	outer, held, stated, err := refs.OutermostContainerAt(ctx, s.Deps.Store.Pool, block, pin.Version)
	if err != nil {
		return GraphPrefixes{}, err
	}
	if stated {
		placed := documentBlockPrefix(heldContainer(outer, held), pin.Text, &left)
		prefixes.Pin, prefixes.pinAmbiguous, prefixes.pinUnplaced = placed.Prefix, placed.Ambiguous, placed.Unplaced
		return prefixes, nil
	}
	prefixes.Pin, prefixes.pinUnplaced = core.FencePrefix(pin.Text), true
	return prefixes, nil
}

func (s *Server) BlockReferenceNode(ctx context.Context, who model.Actor, query refs.Query, ref text.Ref) (model.GraphNode, error) {
	pool := s.Deps.Store.Pool
	documentKey, _, _ := strings.Cut(query.ID, "#")
	document, found, err := DocumentAtAddress(ctx, pool, who, documentKey)
	if err != nil {
		return model.GraphNode{}, err
	}
	if !found {
		return model.GraphNode{}, core.Errorf(apicode.NotFound, "no document at %s", documentKey)
	}
	if document.DeletedAt != nil {
		hidden, err := hidesBlock(ctx, pool, who, query.ID)
		if err != nil {
			return model.GraphNode{}, err
		}
		if hidden {
			if ref.Pin == 0 {
				return model.GraphNode{}, core.Errorf(apicode.NotFound, "no block %q in %s", ref.Block, document.Ref)
			}
			return model.GraphNode{}, core.Errorf(apicode.NotFound, "no block %q in %s at version %d", ref.Block, document.Ref, ref.Pin)
		}
		artifact, err := core.LoadArtifactRowByID(ctx, pool, document.ID)
		if err != nil {
			return model.GraphNode{}, err
		}
		if refusal := core.ArtifactDeletedError(artifact); refusal != nil {
			return model.GraphNode{}, refusal
		}
	}
	if ref.Pin != 0 {
		node, current, err := refs.Node(ctx, pool, who, "block", query.ID, true)
		if err != nil {
			return model.GraphNode{}, err
		}
		pinned, err := PinnedBlockNode(ctx, pool, who, document, node, current, query.ID, ref)
		var refusal *apicode.Refused
		if current || !errors.As(err, &refusal) || refusal.Code != apicode.NotFound {
			return pinned, err
		}
		return s.versionTextBlockNode(ctx, who, document, query.ID, ref, refusal)
	}
	node, current, err := s.blockWithText(ctx, who, query.ID)
	if err != nil || current {
		return node, err
	}
	return s.movedBlockNode(ctx, who, query.ID, ref, document)
}

// versionTextBlockNode answers a block by the id that a read of its version derives from the
// version's text (pmdoc.StampVersionBlockIDs), which no block index holds. It answers refusal,
// which the index gave, where that text has no such block.
func (s *Server) versionTextBlockNode(ctx context.Context, who model.Actor, document model.GraphNode, nodeID string, ref text.Ref, refusal *apicode.Refused) (model.GraphNode, error) {
	if ref.Pin > math.MaxInt32 {
		return model.GraphNode{}, refusal
	}
	pool := s.Deps.Store.Pool
	hidden, err := hidesBlock(ctx, pool, who, nodeID)
	if err != nil {
		return model.GraphNode{}, err
	}
	if hidden {
		return model.GraphNode{}, refusal
	}
	_, stored, err := documentkit.Of(s.Server).LoadVersion(ctx, pool, document.ID, ref.Pin)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && stored == nil {
		return model.GraphNode{}, refusal
	}
	if err != nil {
		return model.GraphNode{}, err
	}
	body, found, err := pmdoc.VersionBlockText(document.ID, stored.Text, ref.Block)
	if err != nil {
		return model.GraphNode{}, err
	}
	if !found {
		return model.GraphNode{}, refusal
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
	var unreadable *refs.UnreadableVersionError
	if err != nil && !errors.As(err, &unreadable) {
		return model.GraphNode{}, false, err
	}
	if !held {
		return model.GraphNode{}, false, core.BlockIndexOwed(ctx, node.Document, node.Ref, node.ChangedVersion)
	}
	node.Text = text
	err = refs.KeepUnchangedVersion(ctx, pool, &node)
	return node, true, err
}

func (s *Server) owedBlockText(ctx context.Context, artifactID string, version int, blockID string) (string, bool, error) {
	return s.OwedVersionTexts.BlockText(ctx, s.Deps.Store.Pool, artifactID, version, blockID)
}

func hidesBlock(ctx context.Context, q store.Queryer, who model.Actor, nodeID string) (hidden bool, err error) {
	defer core.AuthTimeOf(ctx).Span()()
	if err := q.QueryRow(ctx, `select not `+refs.VisibleKind("block", "$1", "$2"),
		nodeID, refs.VisibilityArg(who)).Scan(&hidden); err != nil {
		return false, fmt.Errorf("read whether the reader may see block %s: %w", nodeID, err)
	}
	return hidden, nil
}

func PinnedBlockNode(ctx context.Context, q store.Queryer, who model.Actor, document, node model.GraphNode, current bool, nodeID string, ref text.Ref) (model.GraphNode, error) {
	at, err := refs.BlockTextAt(ctx, q, document.ID, ref.Block, ref.Pin)
	if err != nil {
		return model.GraphNode{}, err
	}
	hidden := false
	if !current && at.Text != nil {
		if hidden, err = hidesBlock(ctx, q, who, nodeID); err != nil {
			return model.GraphNode{}, err
		}
	}
	switch {
	case !at.Exists:
		return model.GraphNode{}, core.Errorf(apicode.NotFound, "no version %d of %s", ref.Pin, document.Ref)
	case !at.Indexed && at.Earliest == 0:
		return model.GraphNode{}, core.Errorf(apicode.NotFound, "version %d of %s has no record of its blocks; no version of it has one yet", ref.Pin, document.Ref)
	case !at.Indexed:
		return model.GraphNode{}, core.Errorf(apicode.NotFound, "version %d of %s has no record of its blocks; the earliest is version %d", ref.Pin, document.Ref, at.Earliest)
	case at.Text == nil, hidden:
		return model.GraphNode{}, core.Errorf(apicode.NotFound, "no block %q in %s at version %d", ref.Block, document.Ref, ref.Pin)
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
	noBlock := core.Errorf(apicode.NotFound, "no block %q in %s", ref.Block, document.Ref)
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
			return text.Ref{}, core.Errorf(apicode.InvalidReference, "%q pins a block of a message, which records no revisions; name the block without @v<N>", raw)
		}
		return text.Ref{}, core.Errorf(apicode.InvalidReference, "%q is not a dispatch:// reference to an issue, document, block, ask, comment, message, component, interaction, lens, lens finding, risk, constraint, or lens kind", raw)
	}
	if _, stored := refs.TargetOf(ref); !stored {
		return text.Ref{}, core.Errorf(apicode.InvalidReference, "%q names a %s, which the reference graph holds no node for", raw, ref.Kind)
	}
	return ref, nil
}
