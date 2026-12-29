package chips

import (
	"regexp"
	"strings"

	dispatchtext "github.com/sjawhar/envoy/internal/dispatch/text"
)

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

// DropCodeBlocks takes out of markdown the lines of each fenced code block that drop says to. An open block leaves an empty line,
// since a line right after it stands outside its container and would else read on from the paragraph before it. A list item that
// opens with the block and goes on keeps its marker, and what the item holds next moves up beside it: without the marker, the
// item's indentation would make code of its prose.
func DropCodeBlocks(markdown string, drop func(info, body string) bool) string {
	for {
		rest, joined := dropCodeBlocks(markdown, drop)
		if !joined {
			return rest
		}
		markdown = rest
	}
}

// dropCodeBlocks is one pass of DropCodeBlocks. joined tells that it left a block alone, whose line it moved up beside a marker:
// what that block's own container holds is read from the line it stands on now. An open block that stands ends at the block after
// it, so that one stays too while the first is for the next pass, and leaves an empty line in its place otherwise.
func dropCodeBlocks(markdown string, drop func(info, body string) bool) (rest string, joined bool) {
	var out strings.Builder
	written, standing := 0, -1
	for _, fence := range dispatchtext.Fences(markdown) {
		ended := fence.Start == standing
		if later := fence.Start < written || joined && ended; later || !drop(fence.Info, fence.Body) {
			joined = joined || later
			if fence.Open {
				standing = fence.End
			}
			continue
		}
		if fence.Marker > 0 {
			out.WriteString(markdown[written:fence.Marker])
			written = fence.Next
			continue
		}
		out.WriteString(markdown[written:fence.Start])
		if (fence.Open || ended) && fence.End < len(markdown) {
			out.WriteByte('\n')
		}
		written = fence.End
	}
	if written == 0 {
		return markdown, false
	}
	out.WriteString(markdown[written:])
	return out.String(), joined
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
