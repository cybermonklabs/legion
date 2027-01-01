package question

import (
	"cmp"
	"regexp"
	"slices"
	"strings"

	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/parser"
	gmtext "github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const cleanPasses = 16

var (
	spansKey     = parser.NewContextKey()
	answerReader = parser.NewParser(
		parser.WithBlockParsers(append(parser.DefaultBlockParsers(),
			util.Prioritized(extension.NewFootnoteBlockParser(), 999))...),
		parser.WithInlineParsers(spanned(append(parser.DefaultInlineParsers(),
			util.Prioritized(extension.NewFootnoteParser(), 101),
			util.Prioritized(extension.NewStrikethroughParser(), 500),
			util.Prioritized(extension.NewLinkifyParser(), 999),
			util.Prioritized(extension.NewTaskCheckBoxParser(), 0)))...),
		parser.WithParagraphTransformers(append(parser.DefaultParagraphTransformers(),
			util.Prioritized(extension.NewTableParagraphTransformer(), 200))...),
	)
	drawnNodes = map[string]bool{
		"doc": true, "paragraph": true, "text": true, "heading": true, "blockquote": true, "bullet_list": true,
		"ordered_list": true, "list_item": true, "code_block": true, "hardbreak": true,
		"table": true, "table_header_row": true, "table_row": true, "table_cell": true, "table_header": true, "hr": true,
		"footnote_reference": true, "footnote_definition": true,
	}
	drawnMarks = map[string]bool{"strong": true, "emphasis": true, "strike_through": true, "inlineCode": true}
)

type sourceSpan struct{ at, end int }

type spans map[ast.Node]sourceSpan

type spannedParser struct{ parser.InlineParser }

func (s spannedParser) Parse(parent ast.Node, block gmtext.Reader, pc parser.Context) ast.Node {
	_, before := block.Position()
	node := s.InlineParser.Parse(parent, block, pc)
	if found, held := pc.Get(spansKey).(spans); held && node != nil {
		_, after := block.Position()
		found[node] = sourceSpan{at: before.Start, end: after.Start}
	}
	return node
}

type spannedCloser struct{ spannedParser }

func (s spannedCloser) CloseBlock(parent ast.Node, block gmtext.Reader, pc parser.Context) {
	s.InlineParser.(parser.CloseBlocker).CloseBlock(parent, block, pc)
}

func spanned(parsers []util.PrioritizedValue) []util.PrioritizedValue {
	wrapped := make([]util.PrioritizedValue, len(parsers))
	for at, prioritized := range parsers {
		inline := prioritized.Value.(parser.InlineParser)
		var value any = spannedParser{inline}
		if _, closes := inline.(parser.CloseBlocker); closes {
			value = spannedCloser{spannedParser{inline}}
		}
		wrapped[at] = util.Prioritized(value, prioritized.Priority)
	}
	return wrapped
}

func readAnswer(markdown string) (ast.Node, []byte, spans) {
	source := []byte(markdown)
	found := spans{}
	context := parser.NewContext()
	context.Set(spansKey, found)
	return answerReader.Parse(gmtext.NewReader(source), parser.WithContext(context)), source, found
}

type addresses struct {
	written map[string]bool
	drawn   map[string]bool
}

func seenAddresses(sources []string) addresses {
	seen := addresses{written: map[string]bool{}, drawn: map[string]bool{}}
	for _, source := range sources {
		if !strings.ContainsAny(source, ":@.") {
			continue
		}
		source = pictureless(source)
		for _, address := range addressInText.FindAllString(source, -1) {
			seen.add(address)
			seen.add(strings.TrimRight(address, addressTail))
		}
		doc, read, _ := readAnswer(source)
		_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
			switch node := n.(type) {
			case *ast.Link:
				seen.add(string(node.Destination))
			case *ast.AutoLink:
				seen.add(string(node.Label(read)))
				seen.add(string(node.URL(read)))
			case *ast.LinkReferenceDefinition:
				seen.add(string(node.Destination))
			}
			return ast.WalkContinue, nil
		})
		walkDrawn(pmdoc.ReadForDisplay(source, pmdoc.DisplayLatest), func(node *pmdoc.Node) {
			for _, mark := range node.Marks {
				if href, held := linkHref(mark); held && webAddress(href) {
					seen.drawn[href] = true
				}
			}
		})
	}
	return seen
}

func (a addresses) add(address string) {
	if webAddress(address) {
		a.written[address] = true
	}
}

func pictureless(text string) string {
	return markdownLink.ReplaceAllStringFunc(text, func(found string) string {
		if parts := markdownLink.FindStringSubmatch(found); parts[1] == "!" {
			return parts[2]
		}
		return found
	})
}

func webAddress(address string) bool {
	lower := strings.ToLower(address)
	return strings.HasPrefix(lower, "https://") || strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "mailto:") ||
		strings.HasPrefix(lower, "www.") || strings.Contains(address, "@") && !strings.ContainsAny(address, ":/")
}

func walkDrawn(node *pmdoc.Node, visit func(*pmdoc.Node)) {
	if node == nil {
		return
	}
	visit(node)
	for _, child := range node.Children {
		walkDrawn(child, visit)
	}
}

func linkHref(mark pmdoc.Mark) (string, bool) {
	if mark.Type != "link" {
		return "", false
	}
	switch core := mark.Attrs.Core.(type) {
	case pmdoc.LinkAttrs:
		return core.Href.Value(), true
	case *pmdoc.LinkAttrs:
		return core.Href.Value(), true
	}
	return "", true
}

type edit struct {
	from, to int
	with     string
	drops    string
}

// clean answers text as the page may draw it: no image and no HTML, and a link or an address
// only where it is an item of the answer or an address of the items or of the person's words.
// It answers false when the text cannot be made so, and when a sentence would lose an address
// that it names, which leaves a hole in it: whole takes such a sentence out.
func (l *linker) clean(text string) (string, bool) {
	text = l.marked(text)
	for range cleanPasses {
		l.readBytes += len(text)
		doc, source, found := readAnswer(text)
		edits, whole := l.edits(source, doc, found)
		if !whole || slices.ContainsFunc(edits, func(e edit) bool { return e.drops != "" }) {
			return "", false
		}
		if len(edits) == 0 {
			return text, l.drawsSafely(text)
		}
		text = applyEdits(text, edits)
	}
	return "", false
}

var (
	bareMarks  = regexp.MustCompile(`(?:\[\d+\])+`)
	markNumber = regexp.MustCompile(`\d+`)
)

// marked is text with each source mark that stands alone, such as [2], written as the link [2](2),
// so that the reader gets the item and not its number. A number that no item has stays as it is,
// and so does a mark in a quote, in code or in a link, or right after a word, such as rows[2].
func (l *linker) marked(text string) string {
	found := bareMarks.FindAllStringIndex(text, -1)
	if len(found) == 0 {
		return text
	}
	marks := shielded(bareMarks.ReplaceAllStringFunc(text, func(mark string) string { return strings.Repeat("x", len(mark)) }))
	var edits []edit
	for _, at := range found {
		from, to := at[0], at[1]
		if to < len(text) && text[to] == '(' {
			to = from + strings.LastIndexByte(text[from:to], '[')
		}
		if from == to || marks[from] || from > 0 && (isWordByte(text[from-1]) || text[from-1] == ']' || text[from-1] == '\\') {
			continue
		}
		var links []string
		for _, number := range markNumber.FindAllString(text[from:to], -1) {
			if l.refs[number] != "" {
				links = append(links, "["+number+"]("+number+")")
			}
		}
		if len(links) == strings.Count(text[from:to], "[") {
			edits = append(edits, edit{from: from, to: to, with: strings.Join(links, ", ")})
		}
	}
	return applyEdits(text, edits)
}

// whole is text as clean answers it, with each sentence left out whole that names an address
// that no item and none of the person's words hold, and the first such address. It answers no
// text when no such address is in it, or when what is left cannot be drawn.
func (l *linker) whole(text string) (string, string) {
	first := ""
	for range cleanPasses {
		l.readBytes += len(text)
		doc, source, found := readAnswer(text)
		edits, whole := l.edits(source, doc, found)
		if !whole {
			return "", first
		}
		at := slices.IndexFunc(edits, func(e edit) bool { return e.drops != "" })
		if at < 0 {
			break
		}
		first = cmp.Or(first, edits[at].drops)
		text = withoutSentence(text, edits[at].from, edits[at].to)
	}
	if first == "" {
		return "", ""
	}
	kept, safe := l.clean(strings.TrimSpace(text))
	if !safe {
		return "", first
	}
	return kept, first
}

// withoutSentence is text without the sentence, or the line, that holds text[from:to].
func withoutSentence(text string, from, to int) string {
	start, end := 0, len(text)
	for _, found := range sentenceEnd.FindAllStringIndex(text, -1) {
		if found[1] <= from {
			start = found[1]
			continue
		}
		if found[1] > to {
			end = found[1]
			break
		}
	}
	return text[:start] + text[end:]
}

func (l *linker) edits(source []byte, doc ast.Node, found spans) ([]edit, bool) {
	var edits []edit
	whole := true
	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch node := n.(type) {
		case *ast.Image:
			from, closed, to, held := labelSpan(source, node, found, true)
			if !held {
				whole = false
				return ast.WalkStop, nil
			}
			edits = append(edits, edit{from, to, string(source[from+2 : closed]), ""})
			return ast.WalkSkipChildren, nil
		case *ast.Link:
			from, closed, to, held := labelSpan(source, node, found, false)
			if !held {
				whole = false
				return ast.WalkStop, nil
			}
			words := string(source[from+1 : closed])
			with := words
			if href, known := l.target(string(node.Destination)); known {
				if number := strings.TrimSpace(words); l.words[href] != "" && number != "" && strings.Trim(number, "0123456789") == "" {
					words = l.words[href]
				}
				with = "[" + words + "](" + href + ")"
			}
			if with == string(source[from:to]) {
				return ast.WalkContinue, nil
			}
			edits = append(edits, edit{from, to, with, ""})
			return ast.WalkSkipChildren, nil
		case *ast.AutoLink:
			from, to, held := autolinkSpan(source, node, found)
			if !held {
				whole = false
				return ast.WalkStop, nil
			}
			if !l.seen.written[string(node.Label(source))] && !l.hrefs[string(node.URL(source))] {
				edits = append(edits, edit{from, to, "", string(node.Label(source))})
			}
			return ast.WalkSkipChildren, nil
		case *ast.RawHTML:
			if node.Segments.Len() > 0 {
				from, to := node.Segments.At(0).Start, node.Segments.At(node.Segments.Len()-1).Stop
				with, drops := l.htmlAsText(string(source[from:to]))
				edits = append(edits, edit{from, to, with, drops})
			}
			return ast.WalkSkipChildren, nil
		case *ast.HTMLBlock:
			if from, to, held := linesSpan(node, node.HasClosure(), node.ClosureLine); held {
				with, drops := l.htmlAsText(string(source[from:to]))
				edits = append(edits, edit{from, to, with, drops})
			}
			return ast.WalkSkipChildren, nil
		case *ast.LinkReferenceDefinition:
			if from, to, held := linesSpan(node, false, gmtext.Segment{}); held {
				edits = append(edits, edit{from, to, "", ""})
			}
			return ast.WalkSkipChildren, nil
		}
		return ast.WalkContinue, nil
	})
	return edits, whole
}

func (l *linker) target(destination string) (string, bool) {
	href, known := l.refs[destination]
	switch {
	case known:
	case l.hrefs[destination], l.seen.written[destination]:
		href = destination
	default:
		return "", false
	}
	return href, href != "" && !strings.ContainsAny(href, " \t\n()<>")
}

func labelSpan(source []byte, node ast.Node, found spans, image bool) (from, closed, to int, held bool) {
	at, recorded := found[node]
	from = node.Pos()
	if image && from > 0 && from < len(source) && source[from] == '[' {
		from--
	}
	opens := from >= 0 && from+1 < len(source) && (!image && source[from] == '[' || image && source[from] == '!' && source[from+1] == '[')
	if !recorded || !opens || at.at <= from || at.at >= len(source) || at.end > len(source) || source[at.at] != ']' {
		return 0, 0, 0, false
	}
	return from, at.at, at.end, true
}

func autolinkSpan(source []byte, node *ast.AutoLink, found spans) (from, to int, held bool) {
	at, recorded := found[node]
	label := node.Label(source)
	if !recorded || at.end > len(source) {
		return 0, 0, false
	}
	if source[at.at] == '<' {
		from, to = at.at, at.end
		return from, to, string(source[from:to]) == "<"+string(label)+">"
	}
	from, to = at.end-len(label), at.end
	return from, to, from >= 0 && string(source[from:to]) == string(label)
}

func linesSpan(node ast.Node, closure bool, closing gmtext.Segment) (from, to int, held bool) {
	lines := node.Lines()
	if lines.Len() == 0 {
		return 0, 0, false
	}
	from, to = lines.At(0).Start, lines.At(lines.Len()-1).Stop
	if closure {
		to = max(to, closing.Stop)
	}
	return from, to, true
}

func applyEdits(text string, edits []edit) string {
	slices.SortStableFunc(edits, func(a, b edit) int { return a.from - b.from })
	var b strings.Builder
	at := 0
	for _, change := range edits {
		if change.from < at {
			continue
		}
		b.WriteString(text[at:change.from])
		b.WriteString(change.with)
		at = change.to
	}
	b.WriteString(text[at:])
	return b.String()
}

const addressTail = ".,;:!?)]}*_~"

var (
	markAngles    = strings.NewReplacer("<", `\<`, ">", `\>`)
	webInText     = regexp.MustCompile(`(?i)\b(?:https?://|www\.)[^\s"'<>\\]+`)
	addressInText = regexp.MustCompile(`(?i)\b(?:https?://|www\.)[^\s"'<>\\]+|[\p{L}\p{N}._%+-]+@[\p{L}\p{N}-]+(?:\.[\p{L}\p{N}-]+)+`)
)

// htmlAsText keeps text that a reader wrote as angle brackets, such as --project <key>, and takes
// away both its meaning as HTML and any address in it that no item and none of the words give,
// the first of which it names.
func (l *linker) htmlAsText(text string) (string, string) {
	drops := ""
	kept := webInText.ReplaceAllStringFunc(text, func(address string) string {
		if l.seen.written[address] || l.hrefs[address] {
			return address
		}
		drops = cmp.Or(drops, address)
		return ""
	})
	return markAngles.Replace(kept), drops
}

func (l *linker) drawsSafely(text string) bool {
	l.readBytes += len(text)
	safe := true
	walkDrawn(pmdoc.ReadForDisplay(text, pmdoc.DisplayLatest), func(node *pmdoc.Node) {
		if !drawnNodes[node.Type] {
			safe = false
		}
		for _, mark := range node.Marks {
			href, link := linkHref(mark)
			switch {
			case link && (l.hrefs[href] || l.seen.drawn[href]):
			case link || !drawnMarks[mark.Type]:
				safe = false
			}
		}
	})
	return safe
}
