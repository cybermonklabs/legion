// Package doctext reads a Markdown document's source without the HTML comments and DOCTYPE
// declarations that GitHub's rendered page does not show, for a check that holds a guide's text to
// something: a test that compares a guide with a constant, a committed copy or a command reads the
// guide through VisibleMarkdown rather than its raw bytes. Every other byte of the source stays,
// raw HTML tags and their attributes among them, and so does every newline, so a line number read
// from the result is the line in the file. The result is source, not the text of the page.
//
// It is public so that packages/daemon, a module outside github.com/sjawhar/envoy, reads its guides
// through this one reader: Go's internal-package rule keeps that module from importing an internal
// package of this one.
package doctext

import (
	"bytes"
	"cmp"
	"regexp"
	"slices"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	extast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
	"golang.org/x/net/html"
)

// markdown uses goldmark's CommonMark parser with GFM and footnotes. githubHTMLBlock and
// githubRawHTML adapt its raw-HTML boundaries to cmark-gfm's, as GitHub's saved pages require.
// The parser holds no state between documents and is safe for concurrent use.
var markdown = goldmark.New(
	goldmark.WithParser(parser.NewParser(
		parser.WithBlockParsers(githubBlockParsers()...),
		parser.WithInlineParsers(githubInlineParsers()...),
		parser.WithParagraphTransformers(parser.DefaultParagraphTransformers()...),
		parser.WithASTTransformers(util.Prioritized(footnoteBoundaries{}, 998)),
	)),
	goldmark.WithExtensions(extension.GFM, extension.Footnote),
)

// githubBlockParsers adapts HTML boundaries and records the fence parser's exact source lines.
func githubBlockParsers() []util.PrioritizedValue {
	parsers := parser.DefaultBlockParsers()
	for index, prioritized := range parsers {
		if block, held := prioritized.Value.(parser.BlockParser); held && block == parser.NewHTMLBlockParser() {
			parsers[index].Value = githubHTMLBlock{}
		}
		if block, held := prioritized.Value.(parser.BlockParser); held && block == parser.NewFencedCodeBlockParser() {
			parsers[index].Value = recordingFence{BlockParser: block}
		}
	}
	return parsers
}

// githubInlineParsers replaces goldmark's raw HTML parser, leaving code spans, escapes, links and
// the other inline grammar to goldmark. Consuming a whole cmark-gfm comment during parsing matters:
// a backtick inside it must not open a code span that hides a later comment from the parser.
func githubInlineParsers() []util.PrioritizedValue {
	parsers := parser.DefaultInlineParsers()
	for index, prioritized := range parsers {
		if inline, held := prioritized.Value.(parser.InlineParser); held && inline == parser.NewRawHTMLParser() {
			parsers[index].Value = githubRawHTML{InlineParser: inline}
		}
		if inline, held := prioritized.Value.(parser.InlineParser); held &&
			(inline == parser.NewCodeSpanParser() || inline == parser.NewLinkParser()) {
			parsers[index].Value = recordingInline{InlineParser: inline}
		}
	}
	return parsers
}

// githubHTMLBlock opens an HTML block where cmark-gfm opens one, in place of goldmark's HTML block
// parser (parser/html_block.go at v1.8.6), which follows CommonMark 0.31.2. goldmark opens blocks
// GitHub does not: at `<search>` and `<meta>`, at a closing tag with a space after its `/` such as
// `</ div>`, and at `<ſcript>`, since its `(?i)` folds by Unicode and reads `ſ` (U+017F) as `s`. A
// comment such a line opens then hides every line after it that GitHub shows. It also opens none
// where GitHub opens one: at `<source>`, at a block tag followed by a tab, vertical tab, form feed or
// carriage return, at a line holding one whole tag and then a tab, and at a line holding a closing
// `</script>`, `</style>` or `</pre>` alone. Each start is read from the line's first byte that is
// no space or tab, as cmark-gfm reads it (src/blocks.c, open_new_blocks); goldmark asks only a line
// indented less than four columns (CanAcceptIndentedLine). A block ends as goldmark's does, at a
// blank line or at the end its kind names on a line, but for the first kind, whose end is
// cmark-gfm's (htmlBlockEnd1).
type githubHTMLBlock struct{}

const (
	// spaceChar is cmark-gfm's `spacechar` (src/scanners.re).
	spaceChar = `[ \t\v\f\r\n]`
	// tagName and attribute are cmark-gfm's `tagname` and `attribute`, attribute as one group, so a
	// repetition after it repeats the whole attribute.
	tagName   = `[A-Za-z][A-Za-z0-9-]*`
	attribute = `(?:` + spaceChar + `+[a-zA-Z_:][a-zA-Z0-9:._-]*(?:` + spaceChar + `*=` + spaceChar +
		"*(?:[^ \\t\\r\\n\\v\\f\"'=<>`]+|'[^']*'|\"[^\"]*\"))?)"
	htmlTag = tagName + attribute + `*` + spaceChar + `*/?>|/` + tagName + spaceChar + `*>`
)

// literalTags are the names that open an HTML block of the first kind, which runs to a line that
// closes one of them, blank lines among it (src/scanners.re, _scan_html_block_start).
var literalTags = []string{"script", "pre", "textarea", "style"}

// blockTags are cmark-gfm's block tag names (src/scanners.re, `blocktagname`), which open an HTML
// block of the sixth kind: `source` and no `search` or `meta`, where goldmark's list has the
// opposite.
var blockTags = []string{"address", "article", "aside", "base", "basefont", "blockquote",
	"body", "caption", "center", "col", "colgroup", "dd", "details", "dialog", "dir", "div", "dl",
	"dt", "fieldset", "figcaption", "figure", "footer", "form", "frame", "frameset", "h1", "h2",
	"h3", "h4", "h5", "h6", "head", "header", "hr", "html", "iframe", "legend", "li", "link", "main",
	"menu", "menuitem", "nav", "noframes", "ol", "optgroup", "option", "p", "param", "section",
	"source", "title", "summary", "table", "tbody", "td", "tfoot", "th", "thead", "tr", "track", "ul"}

// htmlBlockStarts are cmark-gfm's starts of the first six kinds of HTML block, in its order
// (src/scanners.re, _scan_html_block_start), each matched on a line from its first byte that is no
// space or tab. cmark-gfm ends every line it reads with a newline, the last one too, so where a
// start takes a newline it takes the end of the text. A name matches in ASCII letters of either
// case and in nothing else, as cmark-gfm's scanner reads it (asciiCaseless).
var htmlBlockStarts = []struct {
	kind  ast.HTMLBlockType
	start *regexp.Regexp
}{
	{ast.HTMLBlockType1, regexp.MustCompile(`^<(?:` + asciiCaseless(literalTags) + `)(?:` + spaceChar + `|>|$)`)},
	{ast.HTMLBlockType2, regexp.MustCompile(`^<!--`)},
	{ast.HTMLBlockType3, regexp.MustCompile(`^<\?`)},
	{ast.HTMLBlockType4, regexp.MustCompile(`^<![A-Z]`)},
	{ast.HTMLBlockType5, regexp.MustCompile(`^<!\[CDATA\[`)},
	{ast.HTMLBlockType6, regexp.MustCompile(`^</?(?:` + asciiCaseless(blockTags) + `)(?:` + spaceChar + `|/?>|$)`)},
}

// htmlBlockStart7 is cmark-gfm's start of the seventh kind (src/scanners.re,
// _scan_html_block_start_7): a whole open tag or closing tag of any name, then only spaces, tabs
// and form feeds to the line's end. Unlike the other kinds, it opens no block in the middle of a
// paragraph.
var htmlBlockStart7 = regexp.MustCompile(`^<(?:` + htmlTag + `)[\t\n\f ]*(?:[\r\n]|$)`)

// htmlBlockEnd1 is the end of an HTML block of the first kind (src/scanners.re,
// _scan_html_block_end_1): a closing tag of one of literalTags anywhere on a line.
var htmlBlockEnd1 = regexp.MustCompile(`</(?:` + asciiCaseless(literalTags) + `)>`)

// htmlBlockStart is the kind of HTML block that line, read from its first byte that is no space or
// tab, opens, and whether it opens one; inParagraph is whether the line would continue a paragraph.
func htmlBlockStart(line []byte, inParagraph bool) (ast.HTMLBlockType, bool) {
	for _, block := range htmlBlockStarts {
		if block.start.Match(line) {
			return block.kind, true
		}
	}
	if !inParagraph && htmlBlockStart7.Match(line) {
		return ast.HTMLBlockType7, true
	}
	return 0, false
}

// asciiCaseless is names as one regexp alternation that matches each name in ASCII letters of
// either case and in nothing else: each letter is a class of its two ASCII cases. Go's `(?i)` folds
// by Unicode, so `s` would match `ſ` (U+017F) and `k` the Kelvin sign (U+212A), and `<ſection>`
// would open a block GitHub does not.
func asciiCaseless(names []string) string {
	var b strings.Builder
	for i, name := range names {
		if i > 0 {
			b.WriteByte('|')
		}
		for _, c := range []byte(name) {
			if 'a' <= c && c <= 'z' {
				b.WriteString("[" + string(c) + string(c-'a'+'A') + "]")
				continue
			}
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	return b.String()
}

func (githubHTMLBlock) Trigger() []byte { return []byte{'<'} }

func (githubHTMLBlock) Open(_ ast.Node, reader text.Reader, pc parser.Context) (ast.Node, parser.State) {
	line, segment := reader.PeekLine()
	_, first := util.IndentWidth(line, reader.LineOffset())
	kind, opens := htmlBlockStart(line[first:], ast.IsParagraph(pc.LastOpenedBlock().Node))
	if !opens {
		return nil, parser.NoChildren
	}
	node := ast.NewHTMLBlock(kind)
	reader.AdvanceToEOL()
	node.Lines().Append(segment)
	return node, parser.NoChildren
}

// Continue reads a line of a block of the first kind as goldmark's parser does, with
// htmlBlockEnd1 as its end, and every other kind with goldmark's parser itself.
func (githubHTMLBlock) Continue(node ast.Node, reader text.Reader, pc parser.Context) parser.State {
	block := node.(*ast.HTMLBlock)
	if block.HTMLBlockType != ast.HTMLBlockType1 {
		return parser.NewHTMLBlockParser().Continue(node, reader, pc)
	}
	lines := block.Lines()
	if lines.Len() == 1 {
		opening := lines.At(0)
		if htmlBlockEnd1.Match(opening.Value(reader.Source())) {
			return parser.Close
		}
	}
	line, segment := reader.PeekLine()
	if htmlBlockEnd1.Match(line) {
		block.ClosureLine = segment
		reader.AdvanceToEOL()
		return parser.Close
	}
	lines.Append(segment)
	reader.AdvanceToEOL()
	return parser.Continue | parser.NoChildren
}

func (githubHTMLBlock) Close(ast.Node, text.Reader, parser.Context) {}

func (githubHTMLBlock) CanInterruptParagraph() bool { return true }

func (githubHTMLBlock) CanAcceptIndentedLine() bool { return false }

// cmarkGFMCommentEnd is where cmark-gfm's comment scanner can end a comment
// (src/scanners.re, `htmlcomment`), read on the text after its `<!--`: at a run of dashes, 2 more
// than a multiple of 3, before a `>`. Its `"--" [^\x00>]` alternative takes three dashes at a time
// and the closing `-->` takes the last two, so a run of 2, 5, 8 and so on ends a comment and a run
// of any other length does not. The run begins at that text's first byte, where the `<!--` it
// opened stands, or after a byte that is no dash.
var cmarkGFMCommentEnd = regexp.MustCompile(`(?:^|[^-])(?:---)*-->`)

// cmarkGFMDeclaration is the inline declaration prefix in cmark-gfm's scanner: `<!`, upper-case
// ASCII letters, and whitespace. A digit before that whitespace makes the construct text.
var cmarkGFMDeclaration = regexp.MustCompile(`^<![A-Z]+` + spaceChar)

var cmarkInlineTag = regexp.MustCompile(`^<(?:` + htmlTag + `)`)

// githubRawHTML uses goldmark's inline HTML parser except for cmark-gfm's comment scanner and
// declaration prefix. Goldmark still decides whether a '<' is escaped or inside a code span, and
// supplies only the current block's lines, without container prefixes.
type githubRawHTML struct{ parser.InlineParser }

// inlineState belongs to one parse. Once a comment finds no cmark-gfm end in a block, later '<!'
// sequences in that block are text too (cmark-gfm's FLAG_SKIP_HTML_COMMENT). searched counts the
// bytes examined for comment ends, rather than timing the scan.
type inlineState struct {
	noBang   map[ast.Node]bool
	searched int
	notes    []footnoteRange
	fences   map[ast.Node]fenceLines
	inlines  map[ast.Node][2]int
}

var inlineStateKey = parser.NewContextKey()

func (p githubRawHTML) Parse(parent ast.Node, reader text.Reader, pc parser.Context) ast.Node {
	line, _ := reader.PeekLine()
	if !bytes.HasPrefix(line, []byte("<!")) {
		if len(line) > 1 && (line[1] == '/' || 'A' <= line[1] && line[1] <= 'Z' || 'a' <= line[1] && line[1] <= 'z') {
			lineNumber, segment := reader.Position()
			if reader.Match(cmarkInlineTag) {
				endLine, endSegment := reader.Position()
				reader.SetPosition(lineNumber, segment)
				node := ast.NewRawHTML()
				for lineNumber < endLine {
					_, part := reader.PeekLine()
					node.Segments.Append(part)
					reader.AdvanceLine()
					lineNumber++
				}
				_, part := reader.PeekLine()
				if part.Start < endSegment.Start {
					node.Segments.Append(part.WithStop(endSegment.Start))
				}
				reader.SetPosition(endLine, endSegment)
				return node
			}
			reader.SetPosition(lineNumber, segment)
			return nil
		}
		return p.InlineParser.Parse(parent, reader, pc)
	}
	state := sourceState(pc)
	block := parent
	for block != nil && block.Type() != ast.TypeBlock {
		block = block.Parent()
	}
	if state.noBang[block] {
		return nil
	}
	if len(line) > 2 && 'A' <= line[2] && line[2] <= 'Z' && !cmarkGFMDeclaration.Match(line) {
		return nil
	}
	if !bytes.HasPrefix(line, []byte("<!--")) || bytes.HasPrefix(line, []byte("<!-->")) ||
		bytes.HasPrefix(line, []byte("<!--->")) {
		return p.InlineParser.Parse(parent, reader, pc)
	}
	savedLine, savedSegment := reader.Position()
	node := ast.NewRawHTML()
	offset := len("<!--")
	for {
		line, segment := reader.PeekLine()
		if line == nil {
			state.noBang[block] = true
			reader.SetPosition(savedLine, savedSegment)
			return nil
		}
		if end := cmarkGFMCommentEnd.FindIndex(line[offset:]); end != nil {
			state.searched += end[1]
			stop := offset + end[1]
			node.Segments.Append(segment.WithStop(segment.Start + stop))
			reader.Advance(stop)
			return node
		}
		state.searched += len(line) - offset
		node.Segments.Append(segment)
		reader.AdvanceLine()
		offset = 0
	}
}

// footnoteRange records a definition's source before goldmark moves referenced definitions after
// the body and drops unused ones. An open comment follows that rendered order, not source order.
type footnoteRange struct {
	node        ast.Node
	start, stop int
}

type footnoteBoundaries struct{}

func (footnoteBoundaries) Transform(root *ast.Document, reader text.Reader, pc parser.Context) {
	state := sourceState(pc)
	if !bytes.Contains(reader.Source(), []byte("[^")) {
		return
	}
	_ = ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if _, note := node.(*extast.Footnote); !entering || !note {
			return ast.WalkContinue, nil
		}
		r := footnoteRange{node: node, start: node.Pos(), stop: node.Pos()}
		if end := bytes.IndexByte(reader.Source()[r.start:], '\n'); end >= 0 {
			r.stop += end + 1
		} else {
			r.stop = len(reader.Source())
		}
		_ = ast.Walk(node, func(child ast.Node, entering bool) (ast.WalkStatus, error) {
			if entering && child.Type() == ast.TypeBlock {
				for i := range child.Lines().Len() {
					r.stop = max(r.stop, child.Lines().At(i).Stop)
				}
				if block, ok := child.(*ast.HTMLBlock); ok && block.HasClosure() {
					r.stop = max(r.stop, block.ClosureLine.Stop)
				}
			}
			return ast.WalkContinue, nil
		})
		state.notes = append(state.notes, r)
		return ast.WalkSkipChildren, nil
	})
	slices.SortFunc(state.notes, func(a, b footnoteRange) int { return cmp.Compare(a.start, b.start) })
}

// sourceFlow is one part of rendered order: the body, excluding definitions, or one referenced
// definition. Its source ranges stay in file order even though the flows themselves need not.
type sourceFlow struct {
	node   ast.Node
	ranges [][2]int
}

func renderedFlows(root ast.Node, notes []footnoteRange, length int) []sourceFlow {
	if len(notes) == 0 {
		return []sourceFlow{{ranges: [][2]int{{0, length}}}}
	}
	flows := []sourceFlow{{}}
	byNode := make(map[ast.Node][2]int, len(notes))
	at := 0
	for _, note := range notes {
		if at < note.start {
			flows[0].ranges = append(flows[0].ranges, [2]int{at, note.start})
		}
		at = max(at, note.stop)
		byNode[note.node] = [2]int{note.start, note.stop}
	}
	if at < length {
		flows[0].ranges = append(flows[0].ranges, [2]int{at, length})
	}
	_ = ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if entering {
			if r, note := byNode[node]; note {
				flows = append(flows, sourceFlow{node: node, ranges: [][2]int{r}})
				return ast.WalkSkipChildren, nil
			}
		}
		return ast.WalkContinue, nil
	})
	return flows
}

// VisibleMarkdown returns doc, source Markdown, without each HTML comment and DOCTYPE declaration
// that GitHub's rendered page does not show. The result is source, never HTML or plain text. It
// keeps every other byte as written: fences, code spans, raw HTML tags with their attributes, and
// other source syntax. Every newline stays, a removed comment's too, so a line number reported from
// the result is the line in the file. A closed comment's container prefixes stay too.
//
// Goldmark decides block and inline boundaries; githubHTMLBlock and githubRawHTML adapt its HTML
// rules to GitHub's cmark-gfm parser. A recording renderer writes one HTML stream, with source
// provenance for each output byte. The tokenizer reads that stream once to locate hidden tokens;
// VisibleMarkdown removes only their source owners, bogus comments such as processing
// instructions and CDATA sections among them. GitHub's tag filter makes comments inside script,
// style and textarea blocks ordinary HTML comments; noscript contents are read as markup too.
//
// A comment an HTML block leaves open also takes out the source that follows it on the page, until
// later raw HTML closes it, even if a list item or block quote ended the block. Escaped Markdown
// text, including a standalone '-->', cannot close it. Footnotes follow the body in reference
// order, as on the page, while the returned bytes remain in source order.
//
// This is not a DOM-text extractor: a check reads source Markdown, so the result keeps text that
// the page hides with no comment or DOCTYPE declaration. A quoted attribute value that nothing on
// the page ends takes the rest of the page into its tag; the tag, its attribute and that text all
// stay in the result. A renderer other than GitHub's can also make different HTML-boundary
// decisions.
func VisibleMarkdown(doc string) string {
	if !mayHoldComment(doc) {
		return doc
	}
	hidden := commentRanges([]byte(doc))
	if len(hidden) == 0 {
		return doc
	}
	var out strings.Builder
	out.Grow(len(doc))
	at := 0
	for _, r := range hidden {
		if r[0] < at {
			r[0] = at
		}
		if r[1] <= r[0] {
			continue
		}
		out.WriteString(doc[at:r[0]])
		for i := r[0]; i < r[1]; i++ {
			if doc[i] == '\r' || doc[i] == '\n' {
				out.WriteByte(doc[i])
			}
		}
		at = r[1]
	}
	out.WriteString(doc[at:])
	return out.String()
}

// mayHoldComment recognizes every source opener that can become a comment or DOCTYPE token.
// Generated markup introduces none of these starts, and escaping and tag filtering introduce
// none either, so a document without one needs no parse or allocation.
func mayHoldComment(doc string) bool {
	for {
		at := strings.IndexByte(doc, '<')
		if at < 0 || at+1 == len(doc) {
			return false
		}
		switch doc[at+1] {
		case '!', '?':
			return true
		case '/':
			if at+2 == len(doc) {
				return true
			}
			if c := doc[at+2]; (c < 'a' || 'z' < c) && (c < 'A' || 'Z' < c) {
				return true
			}
		}
		doc = doc[at+1:]
	}
}

// commentRanges maps the one rendered HTML stream's comment and DOCTYPE tokens back to source.
// The parse view normalizes line endings; every returned range uses the original coordinates.
func commentRanges(source []byte) [][2]int {
	view := newParseView(source)
	stream := renderSource(view.source)
	return view.originalRanges(stream.removals())
}

// markupInNoscript has tokens read what a `<noscript>` start tag, kind, opens as markup rather than
// as the raw text its tokenizer reads there by default: GitHub's page reads it as markup, so a
// comment it holds is hidden, and one it leaves open hides what follows. It reads the token's name,
// so it runs after the caller is done with the token's raw bytes.
func markupInNoscript(tokens *html.Tokenizer, kind html.TokenType) {
	if kind != html.StartTagToken && kind != html.SelfClosingTagToken {
		return
	}
	if name, _ := tokens.TagName(); string(name) == "noscript" {
		tokens.NextIsNotRawText()
	}
}

// filteredTags are the tags GitHub Flavored Markdown's tag filter disallows (the GFM spec, section
// 6.11): GitHub writes the `<` of each as `&lt;`, so the tag is text on the page.
var filteredTags = []string{"title", "textarea", "style", "xmp", "iframe", "noembed", "noframes", "script", "plaintext"}

// tagFilter turns the `<` of each start or end tag in raw that the tag filter disallows into a
// byte that opens no tag, as the GFM spec matches one: `<`, an optional `/`, the tag's name in
// ASCII letters of either case, then whitespace, `>` or `/>`.
func tagFilter(raw []byte) {
	for i := range raw {
		if filteredTagAt(raw, i) {
			raw[i] = '&'
		}
	}
}

func filteredTagAt(raw []byte, at int) bool {
	if raw[at] != '<' {
		return false
	}
	name := at + 1
	if name < len(raw) && raw[name] == '/' {
		name++
	}
	for _, tag := range filteredTags {
		after := name + len(tag)
		if after >= len(raw) || !asciiFoldEqual(raw[name:after], tag) {
			continue
		}
		c := raw[after]
		return c == ' ' || c == '\t' || c == '\n' || c == '\v' || c == '\f' || c == '\r' ||
			c == '>' || c == '/' && after+1 < len(raw) && raw[after+1] == '>'
	}
	return false
}

// asciiFoldEqual is whether b is name, a lower-case ASCII word, in ASCII letters of either case,
// as cmark-gfm's tag filter compares a tag's name: byte by byte through C's tolower in the "C"
// locale, which folds ASCII alone (extensions/tagfilter.c). strings.EqualFold folds by Unicode,
// though over a window of the name's length in bytes it can match ASCII alone, since every other
// letter takes two bytes or more.
func asciiFoldEqual(b []byte, name string) bool {
	if len(b) != len(name) {
		return false
	}
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != name[i] {
			return false
		}
	}
	return true
}
