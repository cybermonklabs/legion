package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

const referenceTargetsMax = contracts.ReferenceTargetsMax

// none. A target the request's credential does not read by project or file is answered gone too,
// as a target no row holds is. The batch checks document and item file access before loading
// names (refs.HiddenReferenceFiles); it checks the nodes' own projects once loaded
// (unreadProjectTargets).
func (s *server) getReferenceTargets(w http.ResponseWriter, r *http.Request) {
	actor, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	trees := s.readDisplayTrees(r.Context(), wantsDisplayTrees(r))
	targets, err := s.referenceTargets(r.Context(), actor, actor.Recorded(), r.URL.Query()["ref"], trees)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	trees.resolve()
	etag := referenceTargetsETag(targets)
	if answerNotModified(w, r, etag) {
		return
	}
	WriteJSON(w, http.StatusOK, displaymodel.ReferenceTargets{Targets: targets})
}

// projects are read once for every request (withRequestViewer, requestViewer). Those projects
// decide which items short ids can name (wholeReferences), which files the targets may name, and
// which targets' own projects the read answers (unreadProjectTargets). An unreadable target is
// answered gone, with no name, status, author, document name or mark. trees is the request's own
// reader, nil for a caller that asked for no tree, which then reads no block's text at all.
func (s *server) referenceTargets(ctx context.Context, caller, who model.Actor, raw []string, trees *displayTreeReader) ([]displaymodel.ReferenceTarget, error) {
	ctx = refs.WithResultNodes(ctx)
	if len(raw) == 0 {
		return nil, errorf(apicode.InvalidReference, "ref is required, once per reference to resolve")
	}
	if len(raw) > referenceTargetsMax {
		return nil, countExceededError(apicode.CapExceeded, "ref", len(raw), referenceTargetsMax)
	}
	parsed := make([]text.Ref, len(raw))
	for index, value := range raw {
		ref, err := parseRequestRef(strings.TrimSpace(value), s.deps.Origins)
		if err != nil {
			return nil, err
		}
		parsed[index] = ref
	}
	ctx = withRequestViewer(ctx, caller)
	// Resolve the viewer once even if none of the references resolves to a row.
	viewer, err := s.requestViewer(ctx)
	if err != nil {
		return nil, err
	}
	ambiguous, err := s.wholeReferences(ctx, who, parsed)
	if err != nil {
		return nil, err
	}
	answers := make([]displaymodel.ReferenceTarget, len(raw))
	named := make([]refs.Target, len(raw))
	for index, ref := range parsed {
		answers[index] = displaymodel.ReferenceTarget{Ref: raw[index], Kind: ref.Kind, Gone: true}
		if ambiguous != nil && ambiguous[index] {
			answers[index].Ambiguous = true
			continue
		}
		target, _ := refs.TargetOf(ref)
		named[index] = target
	}
	if !viewerSeesEveryRow(viewer) {
		var files map[refs.ReferenceFileSource]struct{}
		for _, target := range named {
			if source := referenceTargetFileSource(target); source.Kind != "" {
				if files == nil {
					files = make(map[refs.ReferenceFileSource]struct{})
				}
				files[source] = struct{}{}
			}
		}
		hidden, err := refs.HiddenReferenceFiles(asof.WithoutCut(ctx), s.deps.Store.Pool, viewer, files, "")
		if err != nil {
			return nil, err
		}
		if len(hidden) != 0 {
			for index, target := range named {
				if hidden[referenceTargetFileSource(target)] {
					named[index] = refs.Target{}
				}
			}
		}
	}
	names, err := refs.TargetNames(ctx, s.deps.Store.Pool, who, named, s.deps.Origins)
	if err != nil {
		return nil, err
	}
	unread := unreadProjectTargets(viewer, names)
	var unresolved []refs.DocumentBlockAddress
	var unresolvedAnswers []int
	for index, target := range named {
		if unread[target] {
			continue
		}
		if name, found := names[target]; found {
			answer := &answers[index]
			answer.Name, answer.Status, answer.Gone = name.Name, name.Status, name.Gone
			answer.EditedAt, answer.DeletedAt, answer.DeletedBy = name.EditedAt, name.DeletedAt, name.DeletedBy
			answer.Author, answer.AskPart, answer.DocumentName = name.Author, name.AskPart, name.DocumentName
		} else if target.Kind == "block" {
			document, block, _ := strings.Cut(target.ID, "#")
			unresolved = append(unresolved, refs.DocumentBlockAddress{Document: document, Block: block, Pin: parsed[index].Pin})
			unresolvedAnswers = append(unresolvedAnswers, index)
		}
	}
	deleted, err := refs.DeletedDocumentBlockNames(ctx, s.deps.Store.Pool, who, unresolved)
	if err != nil {
		return nil, err
	}
	for index, mark := range deleted {
		answer := &answers[unresolvedAnswers[index]]
		answer.Gone, answer.DeletedAt, answer.DeletedBy = false, mark.DeletedAt, mark.DeletedBy
	}
	if err := s.blockTrees(ctx, who, answers, named, trees); err != nil {
		return nil, err
	}
	referenceTargetNameTrees(answers, trees != nil)
	return answers, nil
}

// referenceTargetFileSource names the owner to check before resolving the node. A document block
// uses the document's key even if that block is pinned, removed or deleted; an item's block uses
// the item id, which lets the access query follow the actual owner or anchor.
func referenceTargetFileSource(target refs.Target) refs.ReferenceFileSource {
	switch target.Kind {
	case graphstore.KindArtifact, "ask", "comment":
		return refs.ReferenceFileSource{Kind: target.Kind, ID: target.ID}
	case refs.BlockNodeKind:
		document, _, _ := strings.Cut(target.ID, "#")
		return refs.ReferenceFileSource{Kind: graphstore.KindArtifact, ID: document}
	case "ask_block", "comment_block":
		if kind, id, _, ok := refs.ParseItemBlockNode(target.ID); ok {
			return refs.ReferenceFileSource{Kind: string(kind), ID: id}
		}
	}
	return refs.ReferenceFileSource{}
}

// document's block nor a block's text for it. The separate file check also applies to targets
// that have no node project.
func unreadProjectTargets(viewer model.Viewer, names map[refs.Target]refs.TargetName) map[refs.Target]bool {
	var unread map[refs.Target]bool
	for target, name := range names {
		if name.Project == "" || viewerReads(viewer, name.Project) {
			continue
		}
		if unread == nil {
			unread = map[refs.Target]bool{}
		}
		unread[target] = true
	}
	return unread
}

var nameTreeKinds = []string{
	graphstore.KindInteraction, graphstore.KindLens, graphstore.KindRisk, graphstore.KindConstraint, graphstore.KindLensKind,
}

func referenceTargetNameTrees(answers []displaymodel.ReferenceTarget, trees bool) {
	shapeBuilt(trees, func(reader *displayTreeReader) {
		for index := range answers {
			if answer := &answers[index]; !answer.Gone && slices.Contains(nameTreeKinds, answer.Kind) {
				reader.textIn(texttrees.ModeOfKind(answer.Kind), &answer.NameTree, answer.Name)
			}
		}
	})
}

func (s *server) wholeReferences(ctx context.Context, who model.Actor, references []text.Ref) (ambiguous []bool, err error) {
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
	projects, err := s.requestViewer(ctx)
	if err != nil {
		return nil, err
	}
	whole, many, err := refs.ResolvePrefixes(ctx, s.deps.Store.Pool, &who, refs.Viewer{Origins: s.deps.Origins, Projects: projects}, asked)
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

func (s *server) blockTrees(ctx context.Context, who model.Actor, answers []displaymodel.ReferenceTarget, named []refs.Target, trees *displayTreeReader) error {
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
	texts, documents, err := refs.BlockTexts(ctx, s.deps.Store.Pool, who, blocks)
	if err != nil {
		return err
	}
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
	outermost, err := refs.OutermostContainers(ctx, s.deps.Store.Pool, held)
	if err != nil {
		return err
	}
	left := placementWorkMax
	placements := containerPlacements(outermost, placing, wholes, &left)
	prefixes := make(map[refs.Target]string, len(placements))
	var drawn map[refs.Target]drawnText
	for at, target := range targets {
		placement, whole := placements[at], wholes[at]
		prefixes[target] = placement.prefix
		if placement.ambiguous || placement.unplaced || strings.Contains(whole, "[^") {
			if drawn == nil {
				drawn = map[refs.Target]drawnText{}
			}
			drawn[target] = drawnText{block: placing[at], text: whole, ambiguous: placement.ambiguous, unplaced: placement.unplaced}
		}
	}
	var budget footnoteDocuments
	called, placed := calledFootnotes(ctx, s, blocks, drawn, 0, &budget)
	budget.warnUnread("GET /api/v1/reference-targets or /api/v2/reference-targets")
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
			registerBlockTree(trees, blockTextMode(target), &answers[index].TextTree, contents[target], source)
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
	return ok && itemBodyBlock(item)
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

func referenceTargetsETag(targets []displaymodel.ReferenceTarget) string {
	hash := sha256.New()
	hashReferenceTargets(hash, targets)
	return `"` + hex.EncodeToString(hash.Sum(nil)) + `"`
}

func hashReferenceTargets(hash io.Writer, targets []displaymodel.ReferenceTarget) {
	for _, target := range targets {
		_, _ = fmt.Fprintf(hash, "%s %s %t %t %s %s %s %s %d %s %d %s %d %s %d %s %d %s %d %s\n", target.Ref, target.Kind, target.Gone,
			target.Ambiguous, etagTime(target.EditedAt), etagTime(target.DeletedAt), etagActor(target.DeletedBy),
			etagActor(target.Author), len(target.AskPart), target.AskPart, len(target.DocumentName), target.DocumentName,
			len(target.Name), target.Name, len(target.Status), target.Status, len(target.TextTree), target.TextTree,
			len(target.NameTree), target.NameTree)
	}
}

func etagTime(at *time.Time) string {
	if at == nil {
		return "-"
	}
	return at.UTC().Format(time.RFC3339Nano)
}

func etagActor(actor *model.Actor) string {
	if actor == nil {
		return "-"
	}
	return actor.Kind + "/" + actor.ID
}
