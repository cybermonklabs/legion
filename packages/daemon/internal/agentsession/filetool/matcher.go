package filetool

import (
	"fmt"
	"strings"
)

// A line owns its terminator. In particular, the last line can own no terminator.
type patchLine struct{ body, ending string }

type hunkLine struct {
	mark byte
	body string
}

func patchLines(text string) []patchLine {
	var lines []patchLine
	for text != "" {
		before, rest, lf := strings.Cut(text, "\n")
		ending := ""
		if lf {
			ending = "\n"
			if strings.HasSuffix(before, "\r") {
				before = before[:len(before)-1]
				ending = "\r\n"
			}
		}
		lines = append(lines, patchLine{before, ending})
		text = rest
	}
	return lines
}

type ambiguousMatch struct{ first, second int }

func (e ambiguousMatch) Error() string {
	return fmt.Sprintf("ambiguous match at lines %d and %d: add more unique surrounding context or an @@ anchor", e.first, e.second)
}

type lineSpan struct{ start, end int }

// Seek in file order, but refuse if the pattern also fits any earlier hunk's
// span. A copy in a skipped region is not an overlap.
func uniqueLineRange(lines []patchLine, want []string, from int, used []lineSpan, eof bool) (int, error) {
	last := len(lines) - len(want)
	if eof {
		from = max(from, last)
	} else {
		for _, span := range used {
			for i := max(0, span.start-len(want)+1); i < span.end && i <= last; i++ {
				if matchesLines(lines[i:], want) {
					return -1, fmt.Errorf("ambiguous match at line %d, which overlaps an earlier hunk: merge overlapping hunks or add unique context", i+1)
				}
			}
		}
	}
	at := -1
	for i := from; i <= last; i++ {
		if !matchesLines(lines[i:], want) {
			continue
		}
		if at >= 0 {
			return -1, ambiguousMatch{at + 1, i + 1}
		}
		at = i
	}
	if at < 0 {
		return -1, fmt.Errorf("these lines are not in the file at the requested location:\n%s", strings.Join(want, "\n"))
	}
	return at, nil
}

func matchesLines(lines []patchLine, want []string) bool {
	for i, line := range want {
		if !samePatchLine(lines[i].body, line) {
			return false
		}
	}
	return true
}

func samePatchLine(a, b string) bool {
	return a == b || strings.TrimSpace(a) == strings.TrimSpace(b)
}

// applyHunks matches ordered, non-overlapping ranges in the input, never in
// earlier replacement text. Context lines are copied from the input, not the patch.
func applyHunks(text string, hunks []hunk) (string, error) {
	if len(hunks) == 0 {
		return text, nil
	}
	lines := patchLines(text)
	patched := make([]patchLine, 0, len(lines))
	cursor := 0
	var used []lineSpan
	for n, h := range hunks {
		from, at := cursor, len(lines)
		start := -1
		bodyUsed := used
		// If the anchor is already the first old line, match it as part of
		// the whole hunk, so its context can disambiguate repeated anchors.
		if h.anchor != "" && (len(h.old) == 0 || !samePatchLine(h.anchor, h.old[0])) {
			anchor, err := uniqueLineRange(lines, []string{h.anchor}, cursor, used, false)
			if err != nil {
				if repeated, ok := err.(ambiguousMatch); ok {
					return "", fmt.Errorf("hunk %d has an ambiguous @@ line at lines %d and %d: use an @@ line that occurs once, or omit it and give more context", n+1, repeated.first, repeated.second)
				}
				return "", fmt.Errorf("hunk %d anchor: %w", n+1, err)
			}
			from, at, start = anchor+1, anchor+1, anchor
			bodyUsed = nil // A separately matched anchor already places the body after it.
		}
		if len(h.old) > 0 {
			var err error
			at, err = uniqueLineRange(lines, h.old, from, bodyUsed, h.atEOF)
			if err != nil {
				return "", fmt.Errorf("hunk %d: %w", n+1, err)
			}
		} else if h.atEOF && at != len(lines) {
			return "", fmt.Errorf("hunk %d: anchor is not at the end of the file", n+1)
		}
		patched = append(patched, lines[cursor:at]...)
		patched = appendHunk(patched, lines, at, h.rows)
		cursor = at + len(h.old)
		if start < 0 {
			start = at
		}
		if n+1 < len(hunks) && start < cursor {
			used = append(used, lineSpan{start, cursor})
		}
	}
	patched = append(patched, lines[cursor:]...)
	var result strings.Builder
	result.Grow(len(text))
	for i, l := range patched {
		result.WriteString(l.body)
		if l.ending == "" && i+1 < len(patched) {
			// An insertion after an unterminated last line adds the separator;
			// it does not rewrite any of the old line's bytes.
			result.WriteString(localEnding(patched, i))
		} else {
			result.WriteString(l.ending)
		}
	}
	return result.String(), nil
}

func appendHunk(dst, source []patchLine, at int, rows []hunkLine) []patchLine {
	for len(rows) > 0 {
		if rows[0].mark == ' ' {
			dst = append(dst, source[at])
			at++
			rows = rows[1:]
			continue
		}
		// Adjacent additions and removals form a replacement. Added lines
		// inherit corresponding removed lines' endings where possible.
		end, removed := 0, 0
		for end < len(rows) && rows[end].mark != ' ' {
			if rows[end].mark == '-' {
				removed++
			}
			end++
		}
		finish := at + removed
		ending := localEnding(source, at)
		base := len(dst)
		for _, row := range rows[:end] {
			if row.mark != '+' {
				continue
			}
			if index := at + len(dst) - base; index < finish && source[index].ending != "" {
				ending = source[index].ending
			}
			dst = append(dst, patchLine{row.body, ending})
		}
		if len(dst) > base && finish == len(source) && finish > 0 && source[finish-1].ending == "" {
			dst[len(dst)-1].ending = ""
		}
		at, rows = finish, rows[end:]
	}
	return dst
}

func localEnding(lines []patchLine, at int) string {
	if at < len(lines) && lines[at].ending != "" {
		return lines[at].ending
	}
	for i := at - 1; i >= 0; i-- {
		if lines[i].ending != "" {
			return lines[i].ending
		}
	}
	return "\n"
}
