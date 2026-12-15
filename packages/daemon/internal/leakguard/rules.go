package leakguard

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/zricethezav/gitleaks/v8/detect"
	"github.com/zricethezav/gitleaks/v8/report"
)

// maxLinesShown is the most lines a report of findings shows, and one more counts the findings it
// leaves out (shownReport), so that a report stays a page whatever the text is: a text can be
// mebibytes, and the report is read in a terminal and in a log.
const maxLinesShown = 40

// RuleSet is a compiled gitleaks rule set (CredentialRules): one detector every text is scanned
// with. One set can serve any number of texts: the detector keeps nothing of a scan, since Detect
// of a fragment answers its findings and holds none of them.
type RuleSet struct {
	detector *detect.Detector
}

// shownReport is a report being written: the lines it shows and the count of the findings past
// maxLinesShown. A line already among the shown lines is not written or counted again, which
// needs only those lines. A line past the bound is counted each time it comes and nothing of it
// is kept, so the report holds at most maxLinesShown lines and one count however many findings a
// text has.
type shownReport struct {
	shown []string
	left  int
}

func (s *shownReport) add(line string) {
	if slices.Contains(s.shown, line) {
		return
	}
	if len(s.shown) < maxLinesShown {
		s.shown = append(s.shown, line)
		return
	}
	s.left++
}

// lines is the report: the lines shown, and where any were left out, one more that counts them.
func (s *shownReport) lines() []string {
	if s.left == 0 {
		return s.shown
	}
	return append(s.shown, fmt.Sprintf("… and %d more matches not shown", s.left))
}

// textLines is a text and the offset of each of its newlines, read once for a text with a finding
// to place, so that placing each of many findings costs a search and not a read of the text.
// Lines count from 0 here, as the engine counts them.
type textLines struct {
	text     string
	newlines []int
}

func newTextLines(text string) *textLines {
	t := &textLines{text: text}
	for at := 0; ; {
		i := strings.IndexByte(text[at:], '\n')
		if i < 0 {
			return t
		}
		t.newlines = append(t.newlines, at+i)
		at += i + 1
	}
}

// start is the offset line k starts at, for k from 0 to the number of newlines.
func (t *textLines) start(k int) int {
	if k == 0 {
		return 0
	}
	return t.newlines[k-1] + 1
}

// lineOf is the line the byte at offset at stands on.
func (t *textLines) lineOf(at int) int {
	k, _ := slices.BinarySearch(t.newlines, at)
	return k
}

// line is the line of text, counted from 0, that finding's match starts on.
//
// The engine says where a match starts as a line counted from 0 (StartLine) and a column counted
// from the newline before that line, so that a line's first byte is column 1 on the first line and
// column 2 on every later one (StartColumn); and it trims the newlines a match begins with off the
// match's text and not off its place. Where the match stands at the place that reading gives,
// that is its place. Where it does not, it is placed at the first place it stands on or after the
// start of the line the engine names, and where it stands nowhere, on that line. The engine
// decodes nothing for this package (its MaxDecodeDepth is 0), so each match is text of the text's,
// and that last place is one no finding of this engine is put in.
func (t *textLines) line(finding *report.Finding) int {
	k := min(max(finding.StartLine, 0), len(t.newlines))
	start := t.start(k)
	at := start + finding.StartColumn - 1
	if k > 0 {
		at--
	}
	for at >= 0 && at < len(t.text) && t.text[at] == '\n' {
		at++
	}
	if at < 0 || at > len(t.text) || !strings.HasPrefix(t.text[at:], finding.Match) {
		i := strings.Index(t.text[start:], finding.Match)
		if i < 0 {
			return k
		}
		at = start + i
	}
	return t.lineOf(at)
}

// The bounds of a text of the caller's as a setup failure shows it (shownText): a text whose shown
// form is longer than maxTextShown bytes is shown as its first textShownBefore bytes and its last
// textShownAfter, with "…" between.
const (
	maxTextShown    = 200
	textShownBefore = 60
	textShownAfter  = 140
)

// shownText is text the caller wrote — a path, a repository slug, an option — as a setup failure
// prints it: on one line, and bounded. Every rune strconv.IsPrint rejects, every byte that is no
// UTF-8, and `\`, are written as strconv.Quote writes them, without the quotes around them
// (shownRune), so that a newline in a path cannot break the line it stands on, and a `\` of the
// text reads apart from an escape written here. Every other rune, `"` among them, stands as it was
// written, so that a text of printable runes within the bound prints exactly as it was written. A
// text whose shown form is longer than maxTextShown bytes is cut to its first textShownBefore and
// its last textShownAfter bytes of that form, each cut between two runes, with "…" between: a path
// can be of any length the caller wrote, and the line it stands on is read in a terminal and in a
// log. The text is read no further than the bound needs.
func shownText(text string) string {
	width, head := 0, 0
	for i := 0; i < len(text); {
		_, size := utf8.DecodeRuneInString(text[i:])
		width += len(shownRune(text[i : i+size]))
		if width > maxTextShown {
			tail, kept := len(text), 0
			for tail > head {
				_, size := utf8.DecodeLastRuneInString(text[head:tail])
				if kept += len(shownRune(text[tail-size : tail])); kept > textShownAfter {
					break
				}
				tail -= size
			}
			return shownRunes(text[:head]) + "…" + shownRunes(text[tail:])
		}
		i += size
		if width <= textShownBefore {
			head = i
		}
	}
	return shownRunes(text)
}

// shownRunes is text with each of its runes written as shownRune writes it.
func shownRunes(text string) string {
	var shown strings.Builder
	for i := 0; i < len(text); {
		_, size := utf8.DecodeRuneInString(text[i:])
		shown.WriteString(shownRune(text[i : i+size]))
		i += size
	}
	return shown.String()
}

// shownRune is one rune of a text, or one byte of it that is no UTF-8, as shownText writes it:
// as strconv.Quote writes it, without the quotes, where it is `\`, a byte that is no UTF-8 or a
// rune strconv.IsPrint rejects, and as it stands otherwise.
func shownRune(unit string) string {
	r, size := utf8.DecodeRuneInString(unit)
	if r != '\\' && (r != utf8.RuneError || size > 1) && strconv.IsPrint(r) {
		return unit
	}
	quoted := strconv.Quote(unit)
	return quoted[1 : len(quoted)-1]
}
