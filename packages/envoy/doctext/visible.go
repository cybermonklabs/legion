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

// githubBlockParsers are goldmark's block parsers with its HTML block parser, one value shared by
// every parser that holds it, replaced by githubHTMLBlock.
func githubBlockParsers() []util.PrioritizedValue {
	parsers := parser.DefaultBlockParsers()
	for index, prioritized := range parsers {
		if block, held := prioritized.Value.(parser.BlockParser); held && block == parser.NewHTMLBlockParser() {
			parsers[index].Value = githubHTMLBlock{}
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
		"*(?:[^ \\t\\r\\n\\v\\f\"'=<>`\\x00]+|'[^'\\x00]*'|\"[^\"\\x00]*\"))?)"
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
var htmlBlockStart7 = regexp.MustCompile(`^<(?:` + tagName + attribute + `*` + spaceChar + `*/?>|/` + tagName +
	spaceChar + `*>)[\t\n\f ]*(?:[\r\n]|$)`)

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

// cmarkGFMDeclaration is how a declaration that cmark-gfm reads as inline raw HTML begins
// (src/scanners.re, `declaration`): `<!`, a name of upper-case ASCII letters, and a space
// character. goldmark takes `<!` and one upper-case letter (parser/raw_html.go at v1.8.6), so it
// read `<!ZD1>` as raw HTML, a bogus comment the page does not show, where GitHub writes it as text.
var cmarkGFMDeclaration = regexp.MustCompile(`^<![A-Z]+` + spaceChar)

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
}

var inlineStateKey = parser.NewContextKey()

func (p githubRawHTML) Parse(parent ast.Node, reader text.Reader, pc parser.Context) ast.Node {
	line, _ := reader.PeekLine()
	if !bytes.HasPrefix(line, []byte("<!")) {
		return p.InlineParser.Parse(parent, reader, pc)
	}
	state, _ := pc.Get(inlineStateKey).(*inlineState)
	if state == nil {
		state = &inlineState{noBang: map[ast.Node]bool{}}
		pc.Set(inlineStateKey, state)
	}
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
	state, _ := pc.Get(inlineStateKey).(*inlineState)
	if state == nil {
		state = &inlineState{noBang: map[ast.Node]bool{}}
		pc.Set(inlineStateKey, state)
	}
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
	html   []piece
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
// that GitHub's rendered page does not show. It converts nothing to HTML or to plain text, and it
// keeps every other byte as written: fences, code spans, raw HTML tags with their attributes, and
// other source syntax. Every newline stays, a removed comment's too, so a line number reported from
// the result is the line in the file. A closed comment's container prefixes stay too.
//
// Goldmark decides block and inline boundaries; githubHTMLBlock and githubRawHTML adapt its HTML
// rules to GitHub's cmark-gfm parser. The HTML tokenizer then reads that raw HTML, and
// VisibleMarkdown removes its comment and DOCTYPE tokens, bogus comments such as processing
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
			if doc[i] == '\n' {
				out.WriteByte('\n')
			}
		}
		at = r[1]
	}
	out.WriteString(doc[at:])
	return out.String()
}

// mayHoldComment is whether doc holds a start at which golang.org/x/net/html's tokenizer can read
// a comment or DOCTYPE token (html/token.go, Tokenizer.Next): `<!`, `<?`, or `</` and then a byte
// that is no ASCII letter, `</>` among them. Raw text, such as a script element's, reads as text
// tokens alone. Each piece htmlComments reads is source bytes in their order, joined only after a
// line's newline, and tagFilter only turns a `<` into `&`, so a piece holds such a start only where
// doc does; a comment left open needs a comment token first. So where this is false, commentRanges
// finds nothing and doc is the result as it stands. A `</` at doc's end, which the tokenizer reads
// as text, answers true all the same, and the parse decides.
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

// piece is either raw HTML, with each byte mapped to its source offset, or an opaque source gap.
// Markdown renders a gap as escaped text/markup: it cannot close an HTML comment, but an already
// open comment hides it. Keeping gaps separate also keeps footnotes in their rendered order.
type piece struct {
	bytes   []byte
	offsets []int
	block   bool
	gap     [2]int
}

// commentRanges are the source ranges VisibleMarkdown takes out, in order of their start. A range
// of a closed comment lies in its raw HTML node's own bytes, so no container's byte is in one; a
// comment an HTML block leaves open runs on from the block's end to where a later node ends it.
func commentRanges(source []byte) [][2]int {
	pieces, _ := rawHTML(source)
	var hidden [][2]int
	open := false
	for _, p := range pieces {
		if len(p.bytes) == 0 {
			if open {
				hidden = append(hidden, p.gap)
			}
			continue
		}
		from := 0
		if open {
			end, closed := openCommentEnd(p.bytes)
			hidden = append(hidden, sourceRanges(p.offsets[:end])...)
			if !closed {
				continue
			}
			open, from = false, end
		}
		ranges, leftOpen := htmlComments(p.bytes[from:], p.offsets[from:])
		hidden = append(hidden, ranges...)
		open = leftOpen && p.block
	}
	slices.SortFunc(hidden, func(a, b [2]int) int { return cmp.Compare(a[0], b[0]) })
	return hidden
}

// rawHTML returns raw HTML and opaque gaps in rendered order, together with the number of bytes
// searched for inline comment ends. The source is parsed once.
func rawHTML(source []byte) (pieces []piece, searched int) {
	pc := parser.NewContext()
	state := &inlineState{noBang: map[ast.Node]bool{}}
	pc.Set(inlineStateKey, state)
	root := markdown.Parser().Parse(text.NewReader(source), parser.WithContext(pc))
	flows := renderedFlows(root, state.notes, len(source))
	byNode := make(map[ast.Node]int, len(flows)-1)
	for i := 1; i < len(flows); i++ {
		byNode[flows[i].node] = i
	}
	current := 0
	read := func(segments []text.Segment, block bool) {
		size := 0
		for _, s := range segments {
			size += s.Stop - s.Start
		}
		if size == 0 {
			return
		}
		p := piece{block: block, bytes: make([]byte, 0, size), offsets: make([]int, 0, size)}
		for _, s := range segments {
			p.bytes = append(p.bytes, source[s.Start:s.Stop]...)
			for at := s.Start; at < s.Stop; at++ {
				p.offsets = append(p.offsets, at)
			}
		}
		flows[current].html = append(flows[current].html, p)
	}
	_ = ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if _, note := node.(*extast.Footnote); note {
			if entering {
				current = byNode[node]
			} else {
				current = 0
			}
		}
		if !entering {
			return ast.WalkContinue, nil
		}
		switch n := node.(type) {
		case *ast.HTMLBlock:
			lines := n.Lines()
			segments := make([]text.Segment, 0, lines.Len()+1)
			for i := range lines.Len() {
				segments = append(segments, lines.At(i))
			}
			if n.HasClosure() {
				segments = append(segments, n.ClosureLine)
			}
			read(segments, true)
			return ast.WalkSkipChildren, nil
		case *ast.RawHTML:
			read(n.Segments.Sliced(0, n.Segments.Len()), false)
		}
		return ast.WalkContinue, nil
	})
	for _, flow := range flows {
		next := 0
		for _, r := range flow.ranges {
			at := r[0]
			for next < len(flow.html) && flow.html[next].offsets[0] < r[1] {
				p := flow.html[next]
				if at < p.offsets[0] {
					pieces = append(pieces, piece{gap: [2]int{at, p.offsets[0]}})
				}
				pieces = append(pieces, p)
				at = p.offsets[len(p.offsets)-1] + 1
				next++
			}
			if at < r[1] {
				pieces = append(pieces, piece{gap: [2]int{at, r[1]}})
			}
		}
	}
	return pieces, state.searched
}

// htmlComments are the source ranges of the comment and DOCTYPE tokens golang.org/x/net/html's
// tokenizer reads in one piece of raw HTML, after GitHub's tag filter, and whether the piece ends
// inside a `<!--` comment that does not close. The tokenizer's raw bytes partition what it reads,
// so a token's offset is the sum of the lengths before it.
func htmlComments(raw []byte, offsets []int) (ranges [][2]int, open bool) {
	tagFilter(raw)
	tokens := html.NewTokenizer(bytes.NewReader(raw))
	for read := 0; ; {
		kind := tokens.Next()
		if kind == html.ErrorToken {
			return ranges, open
		}
		token := tokens.Raw()
		if (kind == html.CommentToken || kind == html.DoctypeToken) && len(token) > 0 {
			ranges = append(ranges, sourceRanges(offsets[read:read+len(token)])...)
			open = kind == html.CommentToken && bytes.HasPrefix(token, []byte("<!--")) &&
				!bytes.HasSuffix(token, []byte("-->")) && !bytes.HasSuffix(token, []byte("--!>"))
		} else {
			open = false
		}
		read += len(token)
		markupInNoscript(tokens, kind)
	}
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

// openCommentEnd is how many bytes of raw an already open comment takes, read by the tokenizer as
// the rest of that comment, and whether it ends in raw.
func openCommentEnd(raw []byte) (int, bool) {
	opened := "<!-- " // the tokenizer's comment state, with no byte of raw read yet
	tokens := html.NewTokenizer(bytes.NewReader(append([]byte(opened), raw...)))
	if tokens.Next() != html.CommentToken {
		return len(raw), false
	}
	token := tokens.Raw()
	end := len(token) - len(opened)
	if end >= len(raw) && !bytes.HasSuffix(token, []byte("-->")) && !bytes.HasSuffix(token, []byte("--!>")) {
		return len(raw), false
	}
	return end, true
}

// sourceRanges are the source offsets as ranges, one for each run of consecutive offsets: two
// lines of a piece are apart where a container's prefix stands between them.
func sourceRanges(offsets []int) [][2]int {
	if len(offsets) == 0 {
		return nil
	}
	var ranges [][2]int
	start := offsets[0]
	for i := 1; i < len(offsets); i++ {
		if offsets[i] != offsets[i-1]+1 {
			ranges = append(ranges, [2]int{start, offsets[i-1] + 1})
			start = offsets[i]
		}
	}
	return append(ranges, [2]int{start, offsets[len(offsets)-1] + 1})
}

// filteredTags are the tags GitHub Flavored Markdown's tag filter disallows (the GFM spec, section
// 6.11): GitHub writes the `<` of each as `&lt;`, so the tag is text on the page.
var filteredTags = []string{"title", "textarea", "style", "xmp", "iframe", "noembed", "noframes", "script", "plaintext"}

// tagFilter turns the `<` of each start or end tag in raw that the tag filter disallows into a
// byte that opens no tag, as the GFM spec matches one: `<`, an optional `/`, the tag's name in
// ASCII letters of either case, then whitespace, `>` or `/>`.
func tagFilter(raw []byte) {
	for i := range raw {
		if raw[i] != '<' {
			continue
		}
		name := i + 1
		if name < len(raw) && raw[name] == '/' {
			name++
		}
		for _, tag := range filteredTags {
			after := name + len(tag)
			if after >= len(raw) || !asciiFoldEqual(raw[name:after], tag) {
				continue
			}
			switch c := raw[after]; {
			case c == ' ' || c == '\t' || c == '\n' || c == '\v' || c == '\f' || c == '\r' || c == '>',
				c == '/' && after+1 < len(raw) && raw[after+1] == '>':
				raw[i] = '&'
			}
			break
		}
	}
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
