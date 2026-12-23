package chips

import (
	"iter"
	"regexp"
	"strings"

	dispatchtext "github.com/sjawhar/envoy/internal/dispatch/text"
)

// RewriteLinks is markdown with each of its links outside code written by link, which is given
// the link as written, its words and its href and writes what stands in its place to out. The
// links are markdown's inline links, [words](href), and its autolinks, <dispatch://...>, whose
// words are their href. Code spans and code blocks, escaped characters, pictures and all other
// text stay as written.
func RewriteLinks(markdown string, link func(out *strings.Builder, written, words, href string)) string {
	return rewriteMarkdown(markdown, link, writeText)
}

func rewriteMarkdown(markdown string, link func(out *strings.Builder, written, words, href string), text func(out *strings.Builder, markdown string, start, end int)) string {
	ranges, links := readCode(markdown)
	var out strings.Builder
	out.Grow(len(markdown))
	var spans []dispatchtext.CodeRange
	from := 0
	for _, code := range ranges {
		if !code.Block {
			spans = append(spans, code)
			continue
		}
		rewriteInline(&out, markdown[:code.Start], from, spans, links, link, text)
		out.WriteString(markdown[code.Start:code.End])
		from, spans = code.End, spans[:0]
	}
	rewriteInline(&out, markdown, from, spans, links, link, text)
	return out.String()
}

type inlineLink struct {
	closer, end int
	href        string
}

func readCode(markdown string) ([]dispatchtext.CodeRange, map[int]inlineLink) {
	links := map[int]inlineLink{}
	ranges := dispatchtext.CodeRangesBesideLinks(markdown, func(opener, closer, end int) int {
		tailEnd, href, ok := linkTail(markdown[:end], closer)
		if !ok {
			return closer + 1
		}
		links[opener] = inlineLink{closer: closer, end: tailEnd, href: href}
		return tailEnd
	})
	return ranges, links
}

func writeText(out *strings.Builder, markdown string, start, end int) {
	out.WriteString(markdown[start:end])
}

var fenceLine = regexp.MustCompile("^ {0,3}(`{3,}|~{3,})")

func codeFence(line string) (string, string) {
	match := fenceLine.FindStringSubmatch(line)
	if match == nil || (match[1][0] == '`' && strings.Contains(line[len(match[0]):], "`")) {
		return "", ""
	}
	return match[1], strings.TrimSpace(line[len(match[0]):])
}

func closesFence(line, fence string) bool {
	match := fenceLine.FindStringSubmatch(line)
	return match != nil && match[1][0] == fence[0] && len(match[1]) >= len(fence) && strings.TrimSpace(line[len(match[0]):]) == ""
}

type fencedBlock struct {
	start, body, bodyEnd, end int
	info                      string
}

func fencedBlocks(markdown string) iter.Seq[fencedBlock] {
	return func(yield func(fencedBlock) bool) {
		var block fencedBlock
		fence := ""
		for at := 0; at < len(markdown); {
			end := strings.IndexByte(markdown[at:], '\n') + 1
			if end == 0 {
				end = len(markdown) - at
			}
			line := markdown[at : at+end]
			switch {
			case fence == "":
				if fence, block.info = codeFence(line); fence != "" {
					block.start, block.body = at, at+end
				}
			case closesFence(line, fence):
				block.bodyEnd, block.end = at, at+end
				if !yield(block) {
					return
				}
				fence = ""
			}
			at += end
		}
		if fence != "" {
			block.bodyEnd, block.end = len(markdown), len(markdown)
			yield(block)
		}
	}
}

// DropCodeBlocks is markdown with each fenced code block that drop reports true for taken out,
// its fence lines with it. drop is given the block's info string, the words after its opening
// fence, and its body, the lines between its fences. Every other block, and all other text, stays
// byte for byte. A block whose fence closes nowhere runs to the end of markdown, as CommonMark
// reads one.
func DropCodeBlocks(markdown string, drop func(info, body string) bool) string {
	var out strings.Builder
	written := 0
	for block := range fencedBlocks(markdown) {
		if drop(block.info, markdown[block.body:block.bodyEnd]) {
			out.WriteString(markdown[written:block.start])
			written = block.end
		}
	}
	if written == 0 {
		return markdown
	}
	out.WriteString(markdown[written:])
	return out.String()
}

func rewriteInline(out *strings.Builder, markdown string, from int, spans []dispatchtext.CodeRange, links map[int]inlineLink, link func(out *strings.Builder, written, words, href string), text func(out *strings.Builder, markdown string, start, end int)) {
	plain := from
	endText := func(at, end int) {
		if plain < at {
			text(out, markdown[from:], plain-from, at-from)
		}
		plain = end
	}
	for at := from; at < len(markdown); {
		switch c := markdown[at]; {
		case c == '\\' && at+1 < len(markdown) && asciiPunct(markdown[at+1]):
			endText(at, at+2)
			out.WriteString(markdown[at : at+2])
			at += 2
		case c == '`':
			for len(spans) > 0 && spans[0].Start < at {
				spans = spans[1:]
			}
			end := dispatchtext.BacktickRunEnd(markdown, at, len(markdown))
			if len(spans) > 0 && spans[0].Start == at {
				end = spans[0].End
			}
			endText(at, end)
			out.WriteString(markdown[at:end])
			at = end
		case c == '!' && strings.HasPrefix(markdown[at+1:], "["):
			end := at + 2
			if picture, ok := links[at+1]; ok {
				end = picture.end
			}
			endText(at, end)
			out.WriteString(markdown[at:end])
			at = end
		case c == '[':
			found, ok := links[at]
			if !ok {
				at++
				continue
			}
			endText(at, found.end)
			link(out, markdown[at:found.end], markdown[at+1:found.closer], found.href)
			at = found.end
		case c == '<':
			end := strings.IndexByte(markdown[at:], '>')
			if end < 0 || !autolink.MatchString(markdown[at+1:at+end]) {
				at++
				continue
			}
			endText(at, at+end+1)
			autolinked := markdown[at+1 : at+end]
			link(out, markdown[at:at+end+1], autolinked, autolinked)
			at += end + 1
		default:
			at++
		}
	}
	endText(len(markdown), len(markdown))
}

var autolink = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]{1,31}:[^\x00-\x20<>]*$`)

func linkTail(markdown string, at int) (int, string, bool) {
	if at+1 >= len(markdown) || markdown[at+1] != '(' {
		return 0, "", false
	}
	at = skipSpace(markdown, at+2)
	var href string
	if at < len(markdown) && markdown[at] == '<' {
		end := strings.IndexAny(markdown[at+1:], ">\n")
		if end < 0 || markdown[at+1+end] != '>' {
			return 0, "", false
		}
		href, at = markdown[at+1:at+1+end], at+end+2
	} else {
		start, parens := at, 0
		for ; at < len(markdown); at++ {
			c := markdown[at]
			if c == '\\' && at+1 < len(markdown) && asciiPunct(markdown[at+1]) {
				at++
				continue
			}
			if c <= ' ' || (c == ')' && parens == 0) {
				break
			}
			switch c {
			case '(':
				parens++
			case ')':
				parens--
			}
		}
		href = markdown[start:at]
	}
	at = skipSpace(markdown, at)
	if at < len(markdown) && strings.IndexByte(`"'(`, markdown[at]) >= 0 {
		closing := markdown[at]
		if closing == '(' {
			closing = ')'
		}
		end := strings.IndexByte(markdown[at+1:], closing)
		if end < 0 {
			return 0, "", false
		}
		at = skipSpace(markdown, at+end+2)
	}
	if at >= len(markdown) || markdown[at] != ')' {
		return 0, "", false
	}
	return at + 1, href, true
}

func skipSpace(markdown string, at int) int {
	for at < len(markdown) && (markdown[at] == ' ' || markdown[at] == '\t' || markdown[at] == '\n') {
		at++
	}
	return at
}

func asciiPunct(b byte) bool {
	return '!' <= b && b <= '/' || ':' <= b && b <= '@' || '[' <= b && b <= '`' || '{' <= b && b <= '~'
}
