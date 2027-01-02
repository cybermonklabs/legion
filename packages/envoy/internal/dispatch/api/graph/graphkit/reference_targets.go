package graphkit

import (
	"context"

	"errors"

	"maps"

	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

const ReferenceTargetsMax = contracts.ReferenceTargetsMax

func (s *Server) ReferenceTargets(ctx context.Context, caller, who model.Actor, raw []string, trees *texttrees.Reader) ([]displaymodel.ReferenceTarget, error) {
	if len(raw) == 0 {
		return nil, core.Errorf(apicode.InvalidReference, "ref is required, once per reference to resolve")
	}
	if len(raw) > ReferenceTargetsMax {
		return nil, apiform.CountExceeded(apicode.CapExceeded, "ref", len(raw), ReferenceTargetsMax)
	}
	ctx = core.WithRequestViewer(refs.WithResultNodes(ctx), caller)
	viewer, err := s.RequestViewer(ctx)
	if err != nil {
		return nil, err
	}
	who.Viewer = &viewer
	named, err := s.NamedTargets(ctx, who, raw)
	if err != nil {
		return nil, err
	}
	answers, err := s.AnswerNamed(ctx, who, named, trees)
	if err != nil {
		return nil, err
	}
	var blocks []BlockText
	pieces := make([]bool, len(named))
	for index := range answers {
		answer := &answers[index]
		if answer.Kind == "block" && !answer.Gone && answer.DeletedAt == nil {
			blocks = append(blocks, BlockText{Target: named[index].Target, Tree: &answer.TextTree})
		}
		pieces[index] = named[index].Name.Piece
	}
	if trees != nil {
		if err := s.ReadBlockTexts(ctx, who, blocks, trees); err != nil {
			return nil, err
		}
	}
	for index := range answers {
		if named[index].IndexOwed {
			answers[index].Gone, answers[index].IndexOwed = false, true
		}
	}
	referenceTargetNameTrees(answers, pieces, trees != nil)
	return answers, nil
}

// NamedTarget is one address of a request and the node it names. Found says that Name holds that node.
// Ambiguous is an address whose short id two nodes carry, and it has no Target. IndexOwed is a block whose
// document has a version that the block index does not hold yet, so Name can be of an earlier text.
type NamedTarget struct {
	Raw       string
	Ref       text.Ref
	Target    refs.Target
	Name      refs.TargetName
	Found     bool
	Ambiguous bool
	IndexOwed bool
}

func (named NamedTarget) documentBlock() (document, block string) {
	if named.Target.Kind != "block" {
		return "", ""
	}
	document, block, _ = strings.Cut(named.Target.ID, "#")
	return document, block
}

// NamedTargets finds the node that each address of raw names. ctx holds the request's viewer and who the
// same one.
func (s *Server) NamedTargets(ctx context.Context, who model.Actor, raw []string) ([]NamedTarget, error) {
	parsed := make([]text.Ref, len(raw))
	for index, value := range raw {
		ref, err := ParseRequestRef(strings.TrimSpace(value), s.Deps.Origins)
		if err != nil {
			return nil, err
		}
		parsed[index] = ref
	}
	ambiguous, err := s.wholeReferences(ctx, who, parsed)
	if err != nil {
		return nil, err
	}
	answers := make([]NamedTarget, len(raw))
	targets := make([]refs.Target, len(raw))
	var holding []string
	for index, ref := range parsed {
		answers[index] = NamedTarget{Raw: raw[index], Ref: ref}
		if ambiguous != nil && ambiguous[index] {
			answers[index].Ambiguous = true
			continue
		}
		targets[index], _ = refs.TargetOf(ref)
		answers[index].Target = targets[index]
		if document, _ := answers[index].documentBlock(); document != "" {
			holding = append(holding, document)
		}
	}
	// Read before the names: a pass that ends between the two leaves a new name with the mark, and never an old name
	// without it.
	behind, err := refs.BlockIndexesBehind(ctx, s.Deps.Store.Pool, who, holding)
	if err != nil {
		return nil, err
	}
	names, err := refs.TargetNames(ctx, s.Deps.Store.Pool, who, targets, s.Deps.Origins)
	if err != nil {
		return nil, err
	}
	for index := range answers {
		answer := &answers[index]
		answer.Name, answer.Found = names[answer.Target]
		document, _ := answer.documentBlock()
		answer.IndexOwed = behind[document]
	}
	return answers, nil
}

// AnswerNamed answers each of named, without the tree of its name and of a block's text and without the mark
// of an owed index, whose block keeps the tree of its last indexed text. trees takes the text of a block at
// the version that its address pins.
func (s *Server) AnswerNamed(ctx context.Context, who model.Actor, named []NamedTarget, trees *texttrees.Reader) ([]displaymodel.ReferenceTarget, error) {
	answers := make([]displaymodel.ReferenceTarget, len(named))
	var unresolved []refs.DocumentBlockAddress
	var unresolvedAnswers []int
	for index, asked := range named {
		answer := &answers[index]
		*answer = displaymodel.ReferenceTarget{Ref: asked.Raw, Kind: asked.Ref.Kind, Gone: true, Ambiguous: asked.Ambiguous}
		document, block := asked.documentBlock()
		if document != "" && asked.Ref.Item == "" && asked.Ref.Pin != 0 {
			if err := s.namePinnedDocumentBlock(ctx, who, asked.Target, asked.Ref, answer, trees); err != nil {
				return nil, err
			}
			if !answer.Gone {
				continue
			}
		}
		if name := asked.Name; asked.Found {
			answer.Name, answer.Status, answer.Gone = name.Name, name.Status, name.Gone
			answer.EditedAt, answer.DeletedAt, answer.DeletedBy = name.EditedAt, name.DeletedAt, name.DeletedBy
			answer.Author, answer.AskPart, answer.DocumentName = name.Author, name.AskPart, name.DocumentName
			continue
		}
		if document != "" {
			unresolved = append(unresolved, refs.DocumentBlockAddress{Document: document, Block: block, Pin: asked.Ref.Pin})
			unresolvedAnswers = append(unresolvedAnswers, index)
		}
	}
	deleted, err := refs.DeletedDocumentBlockNames(ctx, s.Deps.Store.Pool, who, unresolved)
	if err != nil {
		return nil, err
	}
	for index, mark := range deleted {
		answer := &answers[unresolvedAnswers[index]]
		answer.Gone, answer.DeletedAt, answer.DeletedBy = false, mark.DeletedAt, mark.DeletedBy
		answer.Pin = nil
	}
	return answers, nil
}

func (s *Server) namePinnedDocumentBlock(ctx context.Context, who model.Actor, target refs.Target, ref text.Ref, answer *displaymodel.ReferenceTarget, trees *texttrees.Reader) error {
	node, err := s.BlockReferenceNode(ctx, who, refs.Query{ID: target.ID}, ref)
	if err != nil {
		var deleted *core.ArtifactDeletedRefusal
		var refusal *apicode.Refused
		if errors.As(err, &deleted) || (errors.As(err, &refusal) && refusal.Code == apicode.NotFound) {
			return nil
		}
		return err
	}
	answer.Pin = &displaymodel.ReferenceTargetPin{Text: node.Pin.Text}
	if node.Pin.State == model.BlockPinSaved {
		answer.Gone = false
		answer.Name = refs.BlockExcerpt(node.Pin.Text, s.Deps.Origins)
	}
	if trees == nil {
		return nil
	}
	node.Text = ""
	prefixes, err := s.ReadGraphPrefixes(ctx, node, true)
	if err != nil {
		return err
	}
	footnotes, err := s.ReadGraphFootnotes(ctx, node, nil, true, &prefixes)
	if err != nil {
		return err
	}
	RegisterGraphText(trees, node, "", &answer.Pin.TextTree, core.WithoutPrefix(node.Pin.Text, prefixes.Pin), footnotes.Pin)
	return nil
}

var nameTreeKinds = []string{
	graphstore.KindAsk, graphstore.KindComment, graphstore.KindMessage, refs.ResultNodeKind,
	graphstore.KindInteraction, graphstore.KindLens, graphstore.KindRisk, graphstore.KindConstraint, graphstore.KindLensKind,
}

// NamedInMarkdown says whether the name of a node of kind is Markdown, which a reader is shown as a tree.
func NamedInMarkdown(kind string) bool { return slices.Contains(nameTreeKinds, kind) }

func referenceTargetNameTrees(answers []displaymodel.ReferenceTarget, pieces []bool, trees bool) {
	texttrees.ShapeBuilt(trees, func(reader *texttrees.Reader) {
		for index := range answers {
			if answer := &answers[index]; !answer.Gone && NamedInMarkdown(answer.Kind) {
				reader.FirstLineIn(texttrees.ModeOfKind(answer.Kind), &answer.NameTree, answer.Name, pieces[index])
			}
		}
	})
}

func (s *Server) wholeReferences(ctx context.Context, who model.Actor, references []text.Ref) (ambiguous []bool, err error) {
	short := make([]refs.ShortID, len(references))
	var asked []refs.ShortID
	for index, ref := range references {
		block := ref.Kind == "block" && ref.Item == ""
		kind, scope, written, ok := refs.PrefixScope(mentions.Prefix{Ref: ref, Block: block})
		if ok && mentions.IsIDPrefix(written) {
			short[index] = refs.ShortID{Kind: kind, Scope: scope, Prefix: written}
			asked = append(asked, short[index])
		}
	}
	if len(asked) == 0 {
		return nil, nil
	}
	projects, err := s.RequestViewer(ctx)
	if err != nil {
		return nil, err
	}
	whole, many, err := refs.ResolvePrefixes(ctx, s.Deps.Store.Pool, &who, projects, asked)
	if err != nil {
		return nil, err
	}
	for index, id := range short {
		if many[id] {
			if ambiguous == nil {
				ambiguous = make([]bool, len(references))
			}
			ambiguous[index] = true
			continue
		}
		named, found := whole[id]
		if !found {
			continue
		}
		if ref := &references[index]; ref.Kind == "block" && ref.Item == "" {
			ref.Block = named
		} else {
			ref.ID = named
		}
	}
	return ambiguous, nil
}

// BlockText is the place for the whole text of a block, where Text is set, and for the tree of it.
type BlockText struct {
	Target refs.Target
	Text   *string
	Tree   *displaymodel.DisplayTree
}

// ReadBlockTexts reads the text of each of fields into its place, and into trees, which puts its tree
// there.
func (s *Server) ReadBlockTexts(ctx context.Context, who model.Actor, fields []BlockText, trees *texttrees.Reader) error {
	var blocks []refs.Target
	seen := map[refs.Target]struct{}{}
	for _, field := range fields {
		if _, duplicate := seen[field.Target]; !duplicate {
			seen[field.Target] = struct{}{}
			blocks = append(blocks, field.Target)
		}
	}
	if len(blocks) == 0 {
		return nil
	}
	texts, documents, err := refs.BlockTexts(ctx, s.Deps.Store.Pool, who, blocks)
	if err != nil {
		return err
	}
	for _, field := range fields {
		if field.Text != nil {
			*field.Text = texts[field.Target]
		}
	}
	if trees == nil {
		return nil
	}
	var placing []refs.DocumentBlock
	var targets []refs.Target
	var wholes []string
	for _, target := range blocks {
		block, ofDocument := documents[target]
		if !ofDocument {
			continue
		}
		placing, targets, wholes = append(placing, block), append(targets, target), append(wholes, texts[target])
	}
	placements, err := s.DocumentBlockPlacements(ctx, placing, wholes)
	if err != nil {
		return err
	}
	prefixes := make(map[refs.Target]string, len(placements))
	var drawn map[refs.Target]DrawnText
	for at, target := range targets {
		placement, whole := placements[at], wholes[at]
		prefixes[target] = placement.Prefix
		if placement.Ambiguous || placement.Unplaced || strings.Contains(whole, "[^") {
			if drawn == nil {
				drawn = map[refs.Target]DrawnText{}
			}
			drawn[target] = DrawnText{Block: placing[at], Text: whole, Ambiguous: placement.Ambiguous, Unplaced: placement.Unplaced}
		}
	}
	var budget FootnoteDocuments
	called, placed, err := CalledFootnotes(ctx, s.Server, blocks, drawn, 0, &budget)
	if err != nil {
		return err
	}
	budget.WarnUnread("GET /api/v1/reference-targets, /api/v2/reference-targets or /api/v2/nodes")
	maps.Copy(prefixes, placed)
	contents := make(map[refs.Target]string, len(texts))
	for target, whole := range texts {
		if target.Kind == graphstore.KindLensBlock {
			contents[target] = whole
			continue
		}
		contents[target] = core.BlockTextContent(whole, target.Kind == "block", prefixes[target])
	}
	for _, field := range fields {
		source := called[field.Target]
		source.Piece = blockTextIsAPiece(field.Target)
		core.RegisterBlockTree(trees, blockTextMode(field.Target), field.Tree, contents[field.Target], source)
	}
	return nil
}

func blockTextMode(target refs.Target) pmdoc.DisplayMode {
	if item, _, _, ok := refs.ParseItemBlockNode(target.ID); ok {
		return texttrees.ModeOfKind(string(item))
	}
	return pmdoc.DisplayLatest
}

func blockTextIsAPiece(target refs.Target) bool {
	if target.Kind == "block" {
		return true
	}
	item, _, _, ok := refs.ParseItemBlockNode(target.ID)
	return ok && refs.ItemBodyBlock(item)
}
