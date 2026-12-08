package doctext

import (
	"bytes"
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/yuin/goldmark/ast"
	extast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
	"golang.org/x/net/html"
)

type cmarkKind struct{ markup, owner string }

// cmarkKinds describes the tokenizer-significant markup and its source owner. Paragraphs and
// synthetic footnote containers have no syntax bytes; raw-node segment holes own no output.
var cmarkKinds = map[ast.NodeKind]cmarkKind{
	ast.KindDocument:                {"none", "none"},
	ast.KindTextBlock:               {"text and inter-block newline", "none"},
	ast.KindParagraph:               {"<p>…</p>\n", "none"},
	ast.KindHeading:                 {"<hN>…</hN>\n", "ATX marker runs or setext underline"},
	ast.KindThematicBreak:           {"<hr />\n", "thematic-break line"},
	ast.KindCodeBlock:               {"<pre><code>…</code></pre>\n", "indentation; literal content owns escaped text"},
	ast.KindFencedCodeBlock:         {"<pre lang=\"…\"><code>…</code></pre>\n", "opening and closing fence lines separately"},
	ast.KindBlockquote:              {"<blockquote>\n…</blockquote>\n", "opening > marker"},
	ast.KindList:                    {"<ul> or <ol start=\"…\">\n…</ul> or </ol>\n", "first item marker"},
	ast.KindListItem:                {"<li>…</li>\n", "item marker"},
	ast.KindHTMLBlock:               {"filtered raw HTML", "each raw byte; segment holes protected"},
	ast.KindLinkReferenceDefinition: {"none", "zero-output position in body flow"},
	ast.KindText:                    {"escaped text; <br />\n for line breaks", "character, entity, escape or line-break syntax"},
	ast.KindCodeSpan:                {"<code>…</code>", "opening and closing backtick runs"},
	ast.KindEmphasis:                {"<em> or <strong>…</em> or </strong>", "opening and closing delimiter runs"},
	ast.KindLink:                    {"<a href=\"…\" title=\"…\">…</a>", "[ and ](…) or reference suffix"},
	ast.KindImage:                   {"<img src=\"…\" alt=\"…\" title=\"…\" />", "![ and ](…) or reference suffix; alt text owns itself"},
	ast.KindAutoLink:                {"<a href=\"…\">…</a>", "angle delimiters when present; URL owns href and label"},
	ast.KindRawHTML:                 {"filtered raw HTML", "each raw byte; segment holes protected"},
	extast.KindStrikethrough:        {"<del>…</del>", "opening and closing tildes"},
	extast.KindTable:                {"<table>\n…</table>\n", "delimiter row"},
	extast.KindTableHeader:          {"<thead>\n<tr>\n…</tr>\n</thead>\n", "header row pipes"},
	extast.KindTableRow:             {"<tbody>\n<tr>\n…</tr>\n</tbody>\n", "row pipes"},
	extast.KindTableCell:            {"<th or td align=\"…\">…</th or td>\n", "adjacent pipes and alignment syntax"},
	extast.KindTaskCheckBox:         {"<input type=\"checkbox\" checked=\"\" disabled=\"\" /> ", "[x] or [ ] marker"},
	extast.KindFootnote:             {"<li id=\"fn-…\">\n…</li>\n", "definition's [^label]: marker"},
	extast.KindFootnoteList:         {"<section class=\"footnotes\" data-footnotes>\n<ol>\n…</ol>\n</section>\n", "none"},
	extast.KindFootnoteLink:         {"<sup class=\"footnote-ref\"><a href=\"#fn-…\" id=\"fnref-…\" data-footnote-ref>…</a></sup>", "reference's [^label]"},
	extast.KindFootnoteBacklink:     {"<a href=\"#fnref-…\" class=\"footnote-backref\" data-footnote-backref data-footnote-backref-idx=\"…\" aria-label=\"Back to reference …\">↩</a>", "none"},
}

type sourceOwner struct {
	first, last     int
	raw             bool
	written, hidden int
}

type sourceSpan struct{ start, stop int }

// renderedSource records one owner index per output byte, plus the rendered position of every
// source byte that writes nothing. Owners can cover disjoint syntax, but never protected holes.
type renderedSource struct {
	source, output          []byte
	provenance              []int
	owners                  []sourceOwner
	sourceRanges            [][2]int
	positions               []int
	protected               []bool
	spans                   map[ast.Node]sourceSpan
	columns                 map[ast.Node]int
	rowPipes                map[int][][2]int
	notes                   map[int]*extast.Footnote
	fences                  map[ast.Node]fenceLines
	inlines                 map[ast.Node][2]int
	flows                   []sourceFlow
	flow, flowRange, cursor int
	searched, tokenRead     int
}

func renderSource(source []byte) *renderedSource {
	pc := parser.NewContext()
	state := sourceState(pc)
	root := markdown.Parser().Parse(text.NewReader(source), parser.WithContext(pc))
	r := &renderedSource{
		source: source, positions: make([]int, len(source)), protected: make([]bool, len(source)),
		spans: map[ast.Node]sourceSpan{},
		flows: renderedFlows(root, state.notes, len(source)), searched: state.searched,
		fences: state.fences, inlines: state.inlines,
		output: make([]byte, 0, len(source)), provenance: make([]int, 0, len(source)),
	}
	for i := range r.positions {
		r.positions[i] = -1
	}
	r.measure(root)
	r.node(root)
	r.finishFlow()
	return r
}

func (r *renderedSource) measure(node ast.Node) sourceSpan {
	span := sourceSpan{len(r.source), -1}
	include := func(start, stop int) {
		if start >= 0 && stop >= start {
			span.start = min(span.start, start)
			span.stop = max(span.stop, stop)
		}
	}
	switch n := node.(type) {
	case *ast.Text:
		include(n.Segment.Start, n.Segment.Stop)
	case *ast.RawHTML:
		for i := range n.Segments.Len() {
			s := n.Segments.At(i)
			include(s.Start, s.Stop)
			if i > 0 {
				r.protect(n.Segments.At(i-1).Stop, s.Start)
			}
		}
	case *ast.AutoLink:
		start := n.Pos()
		if start >= 0 && start < len(r.source) && r.source[start] == '<' {
			start++
		}
		include(start, start+len(n.Label(r.source)))
	default:
		if node.Type() == ast.TypeBlock {
			lines := node.Lines()
			for i := range lines.Len() {
				s := lines.At(i)
				include(s.Start, s.Stop)
				if _, raw := node.(*ast.HTMLBlock); raw && i > 0 {
					r.protect(lines.At(i-1).Stop, s.Start)
				}
			}
			if n, ok := node.(*ast.HTMLBlock); ok && n.HasClosure() {
				if lines.Len() > 0 {
					r.protect(lines.At(lines.Len()-1).Stop, n.ClosureLine.Start)
				}
				include(n.ClosureLine.Start, n.ClosureLine.Stop)
			}
			if n, ok := node.(*ast.FencedCodeBlock); ok && n.Info != nil {
				include(n.Info.Segment.Start, n.Info.Segment.Stop)
			}
		}
	}
	column := 0
	for child := node.FirstChild(); child != nil; child = child.NextSibling() {
		if _, cell := child.(*extast.TableCell); cell {
			if r.columns == nil {
				r.columns = map[ast.Node]int{}
			}
			r.columns[child] = column
		}
		column++
		part := r.measure(child)
		if part.stop >= 0 {
			include(part.start, part.stop)
		}
	}
	if n, ok := node.(*extast.Footnote); ok {
		if r.notes == nil {
			r.notes = map[int]*extast.Footnote{}
		}
		r.notes[n.Index] = n
	}
	r.spans[node] = span
	return span
}

func (r *renderedSource) protect(start, stop int) {
	for i := start; i < stop; i++ {
		r.protected[i] = true
	}
}

func (r *renderedSource) advance(to int) {
	ranges := r.flows[r.flow].ranges
	for r.flowRange < len(ranges) {
		span := ranges[r.flowRange]
		for at, stop := max(r.cursor, span[0]), min(to, span[1]); at < stop; at++ {
			if r.positions[at] < 0 {
				r.positions[at] = len(r.output)
			}
		}
		if span[1] > to {
			break
		}
		r.flowRange++
	}
	r.cursor = max(r.cursor, to)
}

func (r *renderedSource) finishFlow() {
	if ranges := r.flows[r.flow].ranges; len(ranges) != 0 {
		r.advance(ranges[len(ranges)-1][1])
	}
}

func (r *renderedSource) owner(ranges [][2]int, raw bool) int {
	if len(ranges) == 0 {
		return -1
	}
	first := len(r.sourceRanges)
	r.sourceRanges = append(r.sourceRanges, ranges...)
	r.owners = append(r.owners, sourceOwner{first: first, last: len(r.sourceRanges), raw: raw})
	return len(r.owners) - 1
}

func (r *renderedSource) write(value string, owner int) {
	r.output = append(r.output, value...)
	r.record(owner, len(value))
}

func (r *renderedSource) record(owner, count int) {
	for range count {
		r.provenance = append(r.provenance, owner)
	}
	if owner >= 0 {
		r.owners[owner].written += count
	}
}

func (r *renderedSource) syntax(value string, spans ...[2]int) {
	r.write(value, r.owner(spans, false))
}

func (r *renderedSource) cr() {
	if len(r.output) > 0 && r.output[len(r.output)-1] != '\n' {
		r.write("\n", -1)
	}
}

func (r *renderedSource) lineStart(at int) int {
	return bytes.LastIndexByte(r.source[:max(0, at)], '\n') + 1
}

func (r *renderedSource) lineEnd(at int) int {
	if end := bytes.IndexByte(r.source[min(at, len(r.source)):], '\n'); end >= 0 {
		return at + end + 1
	}
	return len(r.source)
}

func (r *renderedSource) nextContent() int {
	at := r.cursor
	for at < len(r.source) && (r.source[at] == '\n' || r.source[at] == ' ' || r.source[at] == '\t') {
		at++
	}
	return at
}

func (r *renderedSource) children(node ast.Node) {
	for child := node.FirstChild(); child != nil; child = child.NextSibling() {
		r.node(child)
	}
}

func (r *renderedSource) marker(node ast.Node, chars string) [2]int {
	span := r.spans[node]
	at := node.Pos()
	if at < 0 {
		at = span.start
	}
	if span.stop < 0 && at < 0 {
		at = r.nextContent()
	}
	start := at
	stop := start
	for stop < len(r.source) && strings.ContainsRune(chars, rune(r.source[stop])) {
		stop++
	}
	return [2]int{start, stop}
}

func (r *renderedSource) raw(segments []text.Segment) {
	for _, segment := range segments {
		r.advance(segment.Start)
		raw := r.source[segment.Start:segment.Stop]
		for i, c := range r.source[segment.Start:segment.Stop] {
			at := segment.Start + i
			owner := r.owner([][2]int{{at, at + 1}}, true)
			switch {
			case c == '<' && filteredTagAt(raw, i):
				r.write("&lt;", owner)
			case c == 0:
				r.write("\ufffd", owner)
			default:
				r.output = append(r.output, c)
				r.record(owner, 1)
			}
		}
		r.advance(segment.Stop)
	}
}

func escapeCmark(value []byte, href bool) string {
	var out strings.Builder
	for _, c := range value {
		switch c {
		case '&':
			out.WriteString("&amp;")
		case '<':
			if href {
				out.WriteString("%3C")
			} else {
				out.WriteString("&lt;")
			}
		case '>':
			if href {
				out.WriteString("%3E")
			} else {
				out.WriteString("&gt;")
			}
		case '"':
			if href {
				out.WriteString("%22")
			} else {
				out.WriteString("&quot;")
			}
		case '\'':
			if href {
				out.WriteString("&#x27;")
			} else {
				out.WriteByte(c)
			}
		case 0:
			if href {
				out.WriteString("%EF%BF%BD")
			} else {
				out.WriteString("\ufffd")
			}
		default:
			if href && !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("-_.+!*(),%#@?=;:/&$~", rune(c))) {
				out.WriteByte('%')
				out.WriteByte("0123456789ABCDEF"[c>>4])
				out.WriteByte("0123456789ABCDEF"[c&15])
			} else {
				out.WriteByte(c)
			}
		}
	}
	return out.String()
}

// literal writes one character, escape or entity at a time so all bytes of its source spelling
// own the escaped output together. Code literals do not resolve entities or backslash escapes.
func (r *renderedSource) literal(start, stop int, code bool) {
	r.advance(start)
	for at := start; at < stop; {
		end := at + 1
		value := r.source[at:end]
		if !code && value[0] == '\\' && end < stop && util.IsPunct(r.source[end]) {
			end++
			value = r.source[at+1 : end]
		} else if !code && value[0] == '&' {
			limit := min(stop, at+34)
			if semicolon := bytes.IndexByte(r.source[at:limit], ';'); semicolon >= 0 {
				candidate := r.source[at : at+semicolon+1]
				decoded := util.ResolveEntityNames(util.ResolveNumericReferences(candidate))
				if !bytes.Equal(decoded, candidate) {
					value = decoded
					end = at + semicolon + 1
				}
			}
		}
		owner := r.owner([][2]int{{at, end}}, false)
		if bytes.IndexAny(value, "&<>\"\x00") < 0 {
			r.output = append(r.output, value...)
			r.record(owner, len(value))
		} else {
			r.write(escapeCmark(value, false), owner)
		}
		at = end
	}
	r.advance(stop)
}

func (r *renderedSource) node(node ast.Node) {
	span := r.spans[node]
	switch n := node.(type) {
	case *ast.Document:
		r.children(n)
	case *ast.TextBlock:
		if span.stop >= 0 {
			r.advance(span.start)
		}
		r.children(n)
		if n.NextSibling() != nil && n.FirstChild() != nil {
			r.write("\n", -1)
		}
	case *ast.Paragraph:
		if span.stop >= 0 {
			r.advance(span.start)
		}
		r.cr()
		r.write("<p>", -1)
		r.children(n)
		r.write("</p>\n", -1)
	case *ast.Heading:
		mark := r.marker(n, "#")
		if mark[0] == mark[1] {
			start := r.lineEnd(span.stop - 1)
			mark = [2]int{start, r.lineEnd(start)}
		}
		r.advance(mark[0])
		r.cr()
		owner := r.owner([][2]int{mark}, false)
		r.write("<h"+strconv.Itoa(n.Level)+">", owner)
		r.children(n)
		r.write("</h"+strconv.Itoa(n.Level)+">\n", owner)
		r.advance(max(span.stop, mark[1]))
	case *ast.ThematicBreak:
		start := n.Pos()
		if start < 0 {
			start = r.nextContent()
		}
		stop := r.lineEnd(start)
		r.advance(start)
		r.cr()
		r.syntax("<hr />", [2]int{start, stop})
		r.write("\n", -1)
		r.advance(stop)
	case *ast.CodeBlock:
		if span.stop < 0 {
			return
		}
		start := r.lineStart(span.start)
		r.advance(start)
		r.cr()
		owner := r.owner([][2]int{{start, span.start}}, false)
		r.write("<pre><code>", owner)
		r.codeLines(n)
		r.write("</code></pre>\n", owner)
	case *ast.FencedCodeBlock:
		lines := r.fences[n]
		start, openingEnd := lines.opening.Start, lines.opening.Stop
		r.advance(start)
		r.cr()
		opening := "<pre"
		if n.Info != nil && len(n.Language(r.source)) > 0 {
			opening += " lang=\"" + escapeCmark(util.ResolveEntityNames(util.ResolveNumericReferences(util.UnescapePunctuations(n.Language(r.source)))), false) + "\""
		}
		r.syntax(opening+"><code>", [2]int{start, openingEnd})
		r.advance(openingEnd)
		r.codeLines(n)
		if lines.closed {
			r.advance(lines.closing.Start)
			r.syntax("</code></pre>\n", [2]int{lines.closing.Start, lines.closing.Stop})
			r.advance(lines.closing.Stop)
		} else {
			r.write("</code></pre>\n", -1)
		}
	case *ast.Blockquote:
		mark := r.marker(n, ">")
		r.advance(mark[0])
		r.cr()
		owner := r.owner([][2]int{mark}, false)
		r.write("<blockquote>\n", owner)
		r.children(n)
		r.cr()
		r.write("</blockquote>\n", owner)
	case *ast.List:
		mark := r.marker(n, "0123456789.-+*)")
		r.advance(mark[0])
		r.cr()
		owner := r.owner([][2]int{mark}, false)
		tag := "ul"
		opening := "<ul>\n"
		if n.IsOrdered() {
			tag = "ol"
			opening = "<ol>\n"
			if n.Start != 1 {
				opening = "<ol start=\"" + strconv.Itoa(n.Start) + "\">\n"
			}
		}
		r.write(opening, owner)
		r.children(n)
		r.write("</"+tag+">\n", owner)
	case *ast.ListItem:
		mark := r.marker(n, "0123456789.-+*)")
		r.advance(mark[0])
		r.cr()
		owner := r.owner([][2]int{mark}, false)
		r.write("<li>", owner)
		if block := n.FirstChild(); block != nil {
			if checkbox, ok := block.FirstChild().(*extast.TaskCheckBox); ok {
				r.checkbox(checkbox)
			}
		}
		r.children(n)
		r.write("</li>\n", owner)
	case *ast.HTMLBlock:
		segments := append([]text.Segment(nil), n.Lines().Sliced(0, n.Lines().Len())...)
		if n.HasClosure() {
			segments = append(segments, n.ClosureLine)
		}
		if len(segments) > 0 {
			r.advance(segments[0].Start)
		}
		r.cr()
		r.raw(segments)
		r.cr()
	case *ast.LinkReferenceDefinition:
		if span.stop >= 0 {
			r.advance(span.stop)
		}
	case *ast.Text:
		r.literal(n.Segment.Start, n.Segment.Stop, n.IsRaw())
		if n.HardLineBreak() || n.SoftLineBreak() {
			start := n.Segment.Stop
			stop := r.lineEnd(start)
			r.syntax("<br />\n", [2]int{start, stop})
			r.advance(stop)
		}
	case *ast.CodeSpan:
		bounds := r.inlines[n]
		start, end := bounds[0], bounds[1]
		r.advance(start)
		owner := r.owner([][2]int{{start, span.start}, {span.stop, end}}, false)
		r.write("<code>", owner)
		for child := n.FirstChild(); child != nil; child = child.NextSibling() {
			s := child.(*ast.Text).Segment
			stop := s.Stop
			if stop > s.Start && r.source[stop-1] == '\n' {
				stop--
			}
			r.literal(s.Start, stop, true)
			if stop < s.Stop {
				r.syntax(" ", [2]int{stop, s.Stop})
				r.advance(s.Stop)
			}
		}
		r.write("</code>", owner)
		r.advance(end)
	case *ast.Emphasis:
		tag := "em"
		if n.Level == 2 {
			tag = "strong"
		}
		r.delimited(n, tag, n.Level)
	case *extast.Strikethrough:
		r.delimited(n, "del", 2)
	case *ast.Link:
		r.link(n, n.Destination, n.Title, false)
	case *ast.Image:
		r.link(n, n.Destination, n.Title, true)
	case *ast.AutoLink:
		start := span.start
		stop := span.stop
		if start < 0 || stop < 0 {
			start = r.cursor
			stop = start + len(n.Label(r.source))
		}
		left, right := start, stop
		if left > 0 && r.source[left-1] == '<' {
			left--
		}
		if right < len(r.source) && r.source[right] == '>' {
			right++
		}
		r.advance(left)
		url := n.URL(r.source)
		if n.AutoLinkType == ast.AutoLinkEmail && !bytes.HasPrefix(url, []byte("mailto:")) {
			url = append([]byte("mailto:"), url...)
		}
		owner := r.owner([][2]int{{left, right}}, false)
		r.write("<a href=\""+escapeCmark(url, true)+"\">", owner)
		r.write(escapeCmark(n.Label(r.source), false), owner)
		r.write("</a>", owner)
		r.advance(right)
	case *ast.RawHTML:
		r.raw(n.Segments.Sliced(0, n.Segments.Len()))
	case *extast.Table:
		start := r.lineEnd(span.start)
		end := r.lineEnd(start)
		r.advance(r.lineStart(span.start))
		r.cr()
		owner := r.owner([][2]int{{start, end}}, false)
		r.write("<table>\n", owner)
		r.children(n)
		r.write("</table>\n", owner)
	case *extast.TableHeader:
		owner := r.owner(r.pipes(span), false)
		r.write("<thead>\n<tr>\n", owner)
		r.children(n)
		r.write("</tr>\n</thead>\n", owner)
		if n.NextSibling() != nil {
			r.write("<tbody>\n", -1)
		}
	case *extast.TableRow:
		r.advance(r.lineStart(span.start))
		owner := r.owner(r.pipes(span), false)
		r.write("<tr>\n", owner)
		r.children(n)
		r.write("</tr>\n", owner)
		if n.NextSibling() == nil {
			r.write("</tbody>\n", -1)
		}
	case *extast.TableCell:
		tag := "td"
		if n.Parent().Kind() == extast.KindTableHeader {
			tag = "th"
		}
		opening := "<" + tag
		if n.Alignment != extast.AlignNone {
			opening += " align=\"" + n.Alignment.String() + "\""
		}
		owner := r.owner(r.cellSyntax(n), false)
		r.write(opening+">", owner)
		r.children(n)
		r.write("</"+tag+">\n", owner)
	case *extast.TaskCheckBox:
		// The task-list extension writes the checkbox immediately after its <li>.
	case *extast.FootnoteList:
		r.finishFlow()
		r.write("<section class=\"footnotes\" data-footnotes>\n<ol>\n", -1)
		r.children(n)
		r.write("</ol>\n</section>\n", -1)
	case *extast.Footnote:
		for i := range r.flows {
			if r.flows[i].node == n {
				r.flow = i
				r.flowRange = 0
				r.cursor = r.flows[i].ranges[0][0]
				break
			}
		}
		start := r.cursor
		end := start
		if colon := bytes.IndexByte(r.source[start:r.lineEnd(start)], ':'); colon >= 0 {
			end += colon + 1
		}
		owner := r.owner([][2]int{{start, end}}, false)
		r.write("<li id=\"fn-"+escapeCmark(n.Ref, true)+"\">\n", owner)
		r.advance(end)
		r.children(n)
		r.write("</li>\n", owner)
		r.finishFlow()
	case *extast.FootnoteLink:
		ref := r.notes[n.Index].Ref
		spelling := append(append([]byte("[^"), ref...), ']')
		start := r.cursor
		if found := bytes.Index(r.source[start:], spelling); found >= 0 {
			start += found
		}
		end := min(len(r.source), start+len(spelling))
		r.advance(start)
		id := escapeCmark(ref, true)
		suffix := ""
		if n.RefIndex > 0 {
			suffix = "-" + strconv.Itoa(n.RefIndex+1)
		}
		r.syntax("<sup class=\"footnote-ref\"><a href=\"#fn-"+id+"\" id=\"fnref-"+id+suffix+"\" data-footnote-ref>"+strconv.Itoa(n.Index)+"</a></sup>", [2]int{start, end})
		r.advance(end)
	case *extast.FootnoteBacklink:
		ref := r.notes[n.Index].Ref
		number := strconv.Itoa(n.Index)
		suffix := ""
		label := number
		if n.RefIndex > 0 {
			suffix = "-" + strconv.Itoa(n.RefIndex+1)
			label += suffix
		}
		r.write(" <a href=\"#fnref-"+escapeCmark(ref, true)+suffix+"\" class=\"footnote-backref\" data-footnote-backref data-footnote-backref-idx=\""+label+"\" aria-label=\"Back to reference "+label+"\">↩", -1)
		if n.RefIndex > 0 {
			r.write("<sup class=\"footnote-ref\">"+strconv.Itoa(n.RefIndex+1)+"</sup>", -1)
		}
		r.write("</a>", -1)
	default:
		panic(fmt.Sprintf("no cmark rendering for %s", node.Kind()))
	}
}

func (r *renderedSource) codeLines(node ast.Node) {
	for i := range node.Lines().Len() {
		s := node.Lines().At(i)
		for range s.Padding {
			r.write(" ", -1)
		}
		r.literal(s.Start, s.Stop, true)
		if s.ForceNewline && (s.Stop == s.Start || r.source[s.Stop-1] != '\n') {
			r.write("\n", -1)
		}
	}
}

func (r *renderedSource) checkbox(n *extast.TaskCheckBox) {
	start := n.Pos()
	r.advance(start)
	markup := "<input type=\"checkbox\""
	if n.IsChecked {
		markup += " checked=\"\""
	}
	r.syntax(markup+" disabled=\"\" /> ", [2]int{start, min(start+3, len(r.source))})
	r.advance(min(start+3, len(r.source)))
}

func (r *renderedSource) delimited(node ast.Node, tag string, width int) {
	span := r.spans[node]
	start, end := max(r.cursor, span.start-width), min(len(r.source), span.stop+width)
	r.advance(start)
	owner := r.owner([][2]int{{start, span.start}, {span.stop, end}}, false)
	r.write("<"+tag+">", owner)
	r.children(node)
	r.write("</"+tag+">", owner)
	r.advance(end)
}

func (r *renderedSource) link(node ast.Node, destination, title []byte, image bool) {
	span := r.spans[node]
	bounds := r.inlines[node]
	start, end := bounds[0], bounds[1]
	if span.stop < 0 {
		span = sourceSpan{start: start, stop: start}
	}
	destination = util.ResolveEntityNames(util.ResolveNumericReferences(util.UnescapePunctuations(destination)))
	title = util.ResolveEntityNames(util.ResolveNumericReferences(util.UnescapePunctuations(title)))
	r.advance(start)
	owner := r.owner([][2]int{{start, span.start}, {span.stop, end}}, false)
	if image {
		r.write("<img src=\""+escapeCmark(destination, true)+"\" alt=\"", owner)
		r.alt(node)
		if len(title) > 0 {
			r.write("\" title=\""+escapeCmark(title, false), owner)
		}
		r.write("\" />", owner)
	} else {
		opening := "<a href=\"" + escapeCmark(destination, true) + "\""
		if len(title) > 0 {
			opening += " title=\"" + escapeCmark(title, false) + "\""
		}
		r.write(opening+">", owner)
		r.children(node)
		r.write("</a>", owner)
	}
	r.advance(end)
}

func (r *renderedSource) alt(node ast.Node) {
	for child := node.FirstChild(); child != nil; child = child.NextSibling() {
		switch n := child.(type) {
		case *ast.Text:
			r.literal(n.Segment.Start, n.Segment.Stop, n.IsRaw())
			if n.SoftLineBreak() || n.HardLineBreak() {
				r.write(" ", -1)
			}
		case *ast.RawHTML:
			for i := range n.Segments.Len() {
				s := n.Segments.At(i)
				r.literal(s.Start, s.Stop, true)
			}
		default:
			r.alt(child)
		}
	}
}

func (r *renderedSource) pipes(span sourceSpan) [][2]int {
	if span.stop < 0 {
		return nil
	}
	start := r.lineStart(span.start)
	if pipes, ok := r.rowPipes[start]; ok {
		return pipes
	}
	var ranges [][2]int
	for at, end := start, r.lineEnd(start); at < end; at++ {
		if r.source[at] == '|' && (at == start || r.source[at-1] != '\\') {
			ranges = append(ranges, [2]int{at, at + 1})
		}
	}
	if r.rowPipes == nil {
		r.rowPipes = map[int][][2]int{}
	}
	r.rowPipes[start] = ranges
	return ranges
}

func (r *renderedSource) cellSyntax(node *extast.TableCell) [][2]int {
	span := r.spans[node]
	var ranges [][2]int
	if span.stop >= 0 {
		pipes := r.pipes(span)
		before, _ := slices.BinarySearchFunc(pipes, span.start, func(pipe [2]int, at int) int { return cmp.Compare(pipe[0], at) })
		after, _ := slices.BinarySearchFunc(pipes, span.stop, func(pipe [2]int, at int) int { return cmp.Compare(pipe[0], at) })
		if before > 0 {
			ranges = append(ranges, pipes[before-1])
		}
		if after < len(pipes) {
			ranges = append(ranges, pipes[after])
		}
	}
	table := node.Parent().Parent()
	start := r.lineEnd(r.spans[table].start)
	stop := r.lineEnd(start)
	pipes := r.pipes(sourceSpan{start, stop})
	column := r.columns[node]
	if len(pipes) > 0 && len(bytes.TrimSpace(r.source[start:pipes[0][0]])) == 0 {
		column++
	}
	left, right := start, stop
	if column > 0 && column-1 < len(pipes) {
		left = pipes[column-1][1]
	}
	if column < len(pipes) {
		right = pipes[column][0]
	}
	if left < right {
		ranges = append(ranges, [2]int{left, right})
	}
	return ranges
}

func (r *renderedSource) removals() [][2]int {
	var hidden [][2]int
	tokens := html.NewTokenizer(bytes.NewReader(r.output))
	for at := 0; ; {
		kind := tokens.Next()
		raw := tokens.Raw()
		stop := at + len(raw)
		r.tokenRead += len(raw)
		if kind == html.CommentToken || kind == html.DoctypeToken {
			hidden = append(hidden, [2]int{at, stop})
			for _, owner := range r.provenance[at:stop] {
				if owner >= 0 {
					r.owners[owner].hidden++
				}
			}
		}
		if kind == html.ErrorToken {
			break
		}
		at = stop
		markupInNoscript(tokens, kind)
	}
	if len(hidden) == 0 {
		return nil
	}
	totalDelta, hiddenDelta := make([]int, len(r.source)+1), make([]int, len(r.source)+1)
	rawHidden := make([]bool, len(r.source))
	for _, owner := range r.owners {
		for _, span := range r.sourceRanges[owner.first:owner.last] {
			if span[0] >= span[1] {
				continue
			}
			totalDelta[span[0]] += owner.written
			totalDelta[span[1]] -= owner.written
			hiddenDelta[span[0]] += owner.hidden
			hiddenDelta[span[1]] -= owner.hidden
			if owner.raw && owner.hidden > 0 {
				for at := span[0]; at < span[1]; at++ {
					rawHidden[at] = true
				}
			}
		}
	}
	var ranges [][2]int
	total, gone, start := 0, 0, -1
	for at := range r.source {
		total += totalDelta[at]
		gone += hiddenDelta[at]
		remove := rawHidden[at] || total > 0 && total == gone
		if total == 0 && r.positions[at] >= 0 {
			position := r.positions[at]
			i, _ := slices.BinarySearchFunc(hidden, position, func(span [2]int, value int) int {
				if span[1] <= value {
					return -1
				}
				return 1
			})
			remove = i < len(hidden) && hidden[i][0] < position && position < hidden[i][1]
		}
		remove = remove && !r.protected[at] && r.source[at] != '\n' && r.source[at] != '\r'
		if remove && start < 0 {
			start = at
		}
		if !remove && start >= 0 {
			ranges = append(ranges, [2]int{start, at})
			start = -1
		}
	}
	if start >= 0 {
		ranges = append(ranges, [2]int{start, len(r.source)})
	}
	// Coalesce across retained line endings only; VisibleMarkdown writes those original bytes.
	merged := ranges[:0]
	for _, span := range ranges {
		join := len(merged) > 0
		if join {
			for at := merged[len(merged)-1][1]; at < span[0]; at++ {
				if r.source[at] != '\n' || r.protected[at] {
					join = false
					break
				}
			}
		}
		if join {
			merged[len(merged)-1][1] = span[1]
		} else {
			merged = append(merged, span)
		}
	}
	return merged
}
