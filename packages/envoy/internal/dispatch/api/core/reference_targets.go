package core

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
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
	ctx = refs.WithResultNodes(ctx)
	if len(raw) == 0 {
		return nil, Errorf(apicode.InvalidReference, "ref is required, once per reference to resolve")
	}
	if len(raw) > ReferenceTargetsMax {
		return nil, apiform.CountExceeded(apicode.CapExceeded, "ref", len(raw), ReferenceTargetsMax)
	}
	parsed := make([]text.Ref, len(raw))
	for index, value := range raw {
		ref, err := ParseRequestRef(strings.TrimSpace(value), s.Deps.Origins)
		if err != nil {
			return nil, err
		}
		parsed[index] = ref
	}
	ctx = WithRequestViewer(ctx, caller)
	var names map[refs.Target]refs.TargetName
	var named []refs.Target
	var ambiguous []bool
	var capturedTexts map[refs.Target]string
	var short []refs.ShortID
	for index, ref := range parsed {
		if id, ok := refs.MessageReferencePrefix(ref); ok {
			if short == nil {
				short = make([]refs.ShortID, len(parsed))
			}
			short[index] = id
		}
	}
	if short != nil {
		var err error
		ctx, who, named, names, ambiguous, capturedTexts, err = s.shortMessageTargetNames(ctx, who, parsed, short)
		if err != nil {
			return nil, err
		}
	} else {
		viewer, err := s.RequestViewer(ctx)
		if err != nil {
			return nil, err
		}
		who.Viewer = &viewer
		pool := s.Deps.Store.Pool
		ambiguous, err = s.wholeReferences(ctx, pool, who, parsed, nil)
		if err != nil {
			return nil, err
		}
		named = referenceTargetAddresses(parsed, ambiguous)
		read, err := refs.PrepareTargetNames(ctx, pool, who, named, s.Deps.Origins)
		if err != nil {
			return nil, err
		}
		names = read.Resolve(ctx, refs.ConversationsOf(ctx))
	}
	answers := make([]displaymodel.ReferenceTarget, len(raw))
	for index, ref := range parsed {
		answers[index] = displaymodel.ReferenceTarget{Ref: raw[index], Kind: ref.Kind, Gone: true}
		answers[index].Ambiguous = ambiguous[index]
	}
	var unresolved []refs.DocumentBlockAddress
	var unresolvedAnswers []int
	for index, target := range named {
		ref := parsed[index]
		if target.Kind == "block" && ref.Item == "" && ref.Pin != 0 {
			if err := s.namePinnedDocumentBlock(ctx, who, target, ref, &answers[index], trees); err != nil {
				return nil, err
			}
		}
		if name, found := names[target]; found {
			answer := &answers[index]
			answer.Name, answer.Status, answer.Gone = name.Name, name.Status, name.Gone
			answer.EditedAt, answer.DeletedAt, answer.DeletedBy = name.EditedAt, name.DeletedAt, name.DeletedBy
			answer.Author, answer.AskPart, answer.DocumentName = name.Author, name.AskPart, name.DocumentName
			continue
		}
		if target.Kind == "block" {
			document, block, _ := strings.Cut(target.ID, "#")
			unresolved = append(unresolved, refs.DocumentBlockAddress{Document: document, Block: block, Pin: parsed[index].Pin})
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
	if err := s.blockTrees(ctx, who, answers, named, trees, capturedTexts); err != nil {
		return nil, err
	}
	referenceTargetNameTrees(answers, trees != nil)
	return answers, nil
}

func referenceTargetAddresses(references []text.Ref, ambiguous []bool) []refs.Target {
	named := make([]refs.Target, len(references))
	for index, ref := range references {
		if !ambiguous[index] {
			named[index], _ = refs.TargetOf(ref)
		}
	}
	return named
}

func (s *Server) shortMessageTargetNames(ctx context.Context, who model.Actor, references []text.Ref, short []refs.ShortID) (
	context.Context, model.Actor, []refs.Target, map[refs.Target]refs.TargetName, []bool, map[refs.Target]string, error,
) {
	conversations := refs.ConversationsOf(ctx)
	var prefixes refs.PreparedMessagePrefixes
	var names refs.Prepared[map[refs.Target]refs.TargetName]
	var ambiguous []bool
	var texts map[refs.Target]string
	held, err := s.ReadMessageSnapshot(ctx, func(ctx context.Context, tx OneTripTx, viewer model.Viewer) error {
		who.Viewer = &viewer
		var err error
		ambiguous, err = s.wholeReferences(ctx, tx, who, references, short)
		if err != nil {
			return err
		}
		prefixes, err = refs.PrepareMessagePrefixes(ctx, tx, &who, refs.Viewer{
			Conversations: conversations, Origins: s.Deps.Origins, Projects: viewer,
		}, short)
		if err != nil {
			return err
		}
		var targets, blocks []refs.Target
		seen := make(map[refs.Target]bool)
		add := func(ref text.Ref) {
			target, ok := refs.TargetOf(ref)
			if ok && !seen[target] {
				seen[target] = true
				targets = append(targets, target)
				if target.Kind == refs.ItemMessage.BlockKind() {
					blocks = append(blocks, target)
				}
			}
		}
		for index, ref := range references {
			switch id := short[index]; {
			case id.Kind == "message":
				for _, whole := range prefixes.PossibleIDs(id) {
					ref.ID = whole
					add(ref)
				}
			case !ambiguous[index]:
				add(ref)
			}
		}
		names, err = refs.PrepareTargetNames(ctx, tx, who, targets, s.Deps.Origins)
		if err != nil {
			return err
		}
		texts, _, err = refs.BlockTexts(ctx, tx, who, blocks)
		return err
	})
	if err != nil {
		return ctx, who, nil, nil, nil, nil, err
	}
	matches, err := prefixes.Resolve(held, conversations)
	if err != nil {
		return ctx, who, nil, nil, nil, nil, err
	}
	for index, id := range short {
		switch found := matches[id]; len(found) {
		case 0:
		case 1:
			references[index].ID = found[0].ID
		default:
			ambiguous[index] = true
		}
	}
	named := referenceTargetAddresses(references, ambiguous)
	for index, id := range short {
		if id.Kind == "message" && len(matches[id]) == 0 {
			named[index] = refs.Target{}
		}
	}
	return held, who, named, names.ResolveWithOwnership(held, conversations, !prefixes.SessionDenied), ambiguous, texts, nil
}

func (s *Server) namePinnedDocumentBlock(ctx context.Context, who model.Actor, target refs.Target, ref text.Ref, answer *displaymodel.ReferenceTarget, trees *texttrees.Reader) error {
	node, err := s.BlockReferenceNode(ctx, who, refs.Query{ID: target.ID}, ref)
	if err != nil {
		var deleted *ArtifactDeletedRefusal
		var refusal *apicode.Refused
		if errors.As(err, &deleted) || (errors.As(err, &refusal) && refusal.Code == apicode.NotFound) {
			return nil
		}
		return err
	}
	answer.Pin = &displaymodel.ReferenceTargetPin{Text: node.Pin.Text}
	if trees == nil {
		return nil
	}
	node.Text = ""
	prefixes, err := s.ReadGraphPrefixes(ctx, node, true)
	if err != nil {
		return err
	}
	footnotes := s.ReadGraphFootnotes(ctx, node, nil, true, &prefixes)
	RegisterGraphText(trees, node, "", &answer.Pin.TextTree, withoutPrefix(node.Pin.Text, prefixes.pin), footnotes.pin)
	return nil
}

var nameTreeKinds = []string{
	graphstore.KindInteraction, graphstore.KindLens, graphstore.KindRisk, graphstore.KindConstraint, graphstore.KindLensKind,
}

func referenceTargetNameTrees(answers []displaymodel.ReferenceTarget, trees bool) {
	texttrees.ShapeBuilt(trees, func(reader *texttrees.Reader) {
		for index := range answers {
			if answer := &answers[index]; !answer.Gone && slices.Contains(nameTreeKinds, answer.Kind) {
				reader.TextIn(texttrees.ModeOfKind(answer.Kind), &answer.NameTree, answer.Name)
			}
		}
	})
}

func (s *Server) wholeReferences(ctx context.Context, q Queryer, who model.Actor, references []text.Ref, skip []refs.ShortID) ([]bool, error) {
	ambiguous := make([]bool, len(references))
	short := make([]refs.ShortID, len(references))
	var asked []refs.ShortID
	for index, ref := range references {
		if skip != nil && skip[index].Kind == "message" {
			continue
		}
		block := ref.Kind == "block" && ref.Item == ""
		kind, scope, written, ok := refs.PrefixScope(mentions.Prefix{Ref: ref, Block: block})
		if ok && mentions.IsIDPrefix(written) {
			short[index] = refs.ShortID{Kind: kind, Scope: scope, Prefix: written}
			asked = append(asked, short[index])
		}
	}
	if len(asked) == 0 {
		return ambiguous, nil
	}
	whole, many, err := refs.ResolvePrefixes(ctx, q, &who, refs.Viewer{
		Conversations: refs.ConversationsOf(ctx), Origins: s.Deps.Origins, Projects: *who.Viewer,
	}, asked)
	if err != nil {
		return nil, err
	}
	for index, id := range short {
		if many[id] {
			ambiguous[index] = true
			continue
		}
		candidate, found := whole[id]
		if !found {
			continue
		}
		if ref := &references[index]; ref.Kind == "block" && ref.Item == "" {
			ref.Block = candidate.ID
		} else {
			ref.ID = candidate.ID
		}
	}
	return ambiguous, nil
}

func (s *Server) blockTrees(ctx context.Context, who model.Actor, answers []displaymodel.ReferenceTarget, named []refs.Target, trees *texttrees.Reader, captured map[refs.Target]string) error {
	if trees == nil {
		return nil
	}
	var blocks []refs.Target
	seen := map[refs.Target]struct{}{}
	for index, target := range named {
		if answers[index].Kind != "block" || answers[index].Gone || answers[index].DeletedAt != nil {
			continue
		}
		if _, duplicate := seen[target]; !duplicate {
			seen[target] = struct{}{}
			blocks = append(blocks, target)
		}
	}
	if len(blocks) == 0 {
		return nil
	}
	live := blocks
	if captured != nil {
		live = slices.DeleteFunc(slices.Clone(blocks), func(target refs.Target) bool {
			return target.Kind == refs.ItemMessage.BlockKind()
		})
	}
	texts, documents, err := refs.BlockTexts(ctx, s.Deps.Store.Pool, who, live)
	if err != nil {
		return err
	}
	maps.Copy(texts, captured)
	var placing, held []refs.DocumentBlock
	var targets []refs.Target
	var wholes []string
	for _, target := range blocks {
		block, ofDocument := documents[target]
		if !ofDocument {
			continue
		}
		placing, targets, wholes = append(placing, block), append(targets, target), append(wholes, texts[target])
		if strings.Contains(texts[target], "\n") {
			held = append(held, block)
		}
	}
	outermost, err := refs.OutermostContainers(ctx, s.Deps.Store.Pool, held)
	if err != nil {
		return err
	}
	left := placementWorkMax
	placements := containerPlacements(outermost, placing, wholes, &left)
	prefixes := make(map[refs.Target]string, len(placements))
	var drawn map[refs.Target]DrawnText
	for at, target := range targets {
		placement, whole := placements[at], wholes[at]
		prefixes[target] = placement.prefix
		if placement.ambiguous || placement.unplaced || strings.Contains(whole, "[^") {
			if drawn == nil {
				drawn = map[refs.Target]DrawnText{}
			}
			drawn[target] = DrawnText{Block: placing[at], Text: whole, ambiguous: placement.ambiguous, unplaced: placement.unplaced}
		}
	}
	var budget FootnoteDocuments
	called, placed := CalledFootnotes(ctx, s, blocks, drawn, 0, &budget)
	budget.WarnUnread("GET /api/v1/reference-targets or /api/v2/reference-targets")
	maps.Copy(prefixes, placed)
	contents := make(map[refs.Target]string, len(texts))
	for target, whole := range texts {
		if target.Kind == graphstore.KindLensBlock {
			contents[target] = whole
			continue
		}
		contents[target] = blockTextContent(whole, target.Kind == "block", prefixes[target])
	}
	for index, target := range named {
		if answers[index].Kind == "block" && !answers[index].Gone && answers[index].DeletedAt == nil {
			source := called[target]
			source.piece = blockTextIsAPiece(target)
			RegisterBlockTree(trees, blockTextMode(target), &answers[index].TextTree, contents[target], source)
		}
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

func blockTextContent(whole string, document bool, prefix string) string {
	whole = withoutPrefix(whole, prefix)
	opening, rest, _ := strings.Cut(whole, "\n")
	columns := 0
	if !document {
		columns = len(opening) - len(strings.TrimLeft(opening, " "))
	}
	if columns > 3 {
		return whole
	}
	if _, _, typed := pmdoc.ParseTypedDirectiveOpen(strings.TrimRight(opening[columns:], "\r")); !typed {
		return whole
	}
	inner, closing := "", rest
	if end := strings.LastIndexByte(rest, '\n'); end >= 0 {
		inner, closing = rest[:end+1], rest[end+1:]
	}
	fence := strings.TrimLeft(closing, " \t")
	if colons := strings.TrimRight(fence, " \t\r"); colons == "" || strings.Trim(colons, ":") != "" {
		return whole
	}
	tree, err := pmdoc.ParseRendering(whole)
	if err != nil || len(tree.Children) != 1 || !pmdoc.IsTypedBlock(tree.Children[0].Type) {
		return whole
	}
	content := withoutBlankEnds(columnsOff(inner, columns))
	if first, _, _ := strings.Cut(content, "\n"); strings.TrimRight(first, " \t") == "---" {
		content = "***" + content[len("---"):]
	}
	return pmdoc.PieceMarkdown(content)
}

func columnsOff(lines string, columns int) string {
	if columns == 0 {
		return lines
	}
	var written strings.Builder
	written.Grow(len(lines))
	for line := range strings.Lines(lines) {
		at, column := blankRun(line, 0, 0)
		writeSpaces(&written, column-columns)
		quote := column-columns <= 3
		for {
			marker := containerMarker(line[at:])
			if marker == 0 {
				break
			}
			quote = quote && line[at] == '>'
			written.WriteString(line[at : at+marker])
			at, column = at+marker, column+marker
			end, reached := blankRun(line, at, column)
			if !quote && (end == len(line) || line[end] == '\n' || line[end] == '\r') {
				break
			}
			quote = quote && reached-column <= 4
			writeSpaces(&written, reached-column)
			at, column = end, reached
		}
		written.WriteString(line[at:])
	}
	return written.String()
}

func blankRun(line string, at, column int) (end, reached int) {
	for ; at < len(line) && (line[at] == ' ' || line[at] == '\t'); at++ {
		if line[at] == '\t' {
			column += 4 - column%4
		} else {
			column++
		}
	}
	return at, column
}

func writeSpaces(written *strings.Builder, count int) {
	for ; count > 0; count-- {
		written.WriteByte(' ')
	}
}

func containerMarker(rest string) int {
	if rest == "" {
		return 0
	}
	length := 1
	switch rest[0] {
	case '>':
		return 1
	case '-', '*', '+':
	default:
		digits := 0
		for digits < len(rest) && digits < 9 && '0' <= rest[digits] && rest[digits] <= '9' {
			digits++
		}
		if digits == 0 || digits == len(rest) || (rest[digits] != '.' && rest[digits] != ')') {
			return 0
		}
		length = digits + 1
	}
	if length < len(rest) && rest[length] != ' ' && rest[length] != '\t' && rest[length] != '\r' && rest[length] != '\n' {
		return 0
	}
	return length
}

func withoutBlankEnds(lines string) string {
	from, to, at := -1, 0, 0
	for line := range strings.Lines(lines) {
		if strings.Trim(line, " \t\r\n") != "" {
			if from < 0 {
				from = at
			}
			to = at + len(line)
		}
		at += len(line)
	}
	if from < 0 {
		return ""
	}
	return lines[from:to]
}
