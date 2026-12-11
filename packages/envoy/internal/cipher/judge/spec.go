package judge

import (
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/record"
)

// specRunes bounds the spec extract the model is shown (D14). It holds the Summary and
// Requirements of a spec written to the house outline, and caps the text an agent-written
// document can put in front of the judge.
const specRunes = 12000

// The two sections of a spec the judge shows the model, in the order it joins them. They are
// matched against a level-2 heading's own words, without case.
const (
	summaryHeading      = "summary"
	requirementsHeading = "requirements"
)

// specExtract is the part of an issue's spec document the model is shown: the first "## Summary"
// section and the first "## Requirements" section, each from its heading to the next heading of
// level 1 or 2, joined in that order; the head of the document when it holds neither heading;
// and at most specRunes runes either way (D14).
//
// A heading inside a fenced code block is text rather than a heading, so a requirements section
// whose example holds a "## " line is not cut short at it. A fence opens and closes where
// CommonMark 0.31.2 opens and closes one (§4.5, fence.read), as Dispatch's markdown engines do.
func specExtract(markdown string) string {
	sections := make([]string, 0, 2)
	for _, heading := range [...]string{summaryHeading, requirementsHeading} {
		if section := specSection(markdown, heading); section != "" {
			sections = append(sections, section)
		}
	}
	if len(sections) == 0 {
		return record.ClampRunes(markdown, specRunes)
	}
	return record.ClampRunes(strings.Join(sections, "\n\n"), specRunes)
}

// specSection is one "## <heading>" section of markdown: the heading line itself and every line
// to the next heading of level 1 or 2, with the blank lines at its end dropped. It answers "" for
// a document with no such heading, and reads the first of them in a document that repeats it.
func specSection(markdown, heading string) string {
	var section []string
	var code fence
	inside := false
	for line := range strings.SplitSeq(markdown, "\n") {
		line = strings.TrimSuffix(line, "\r")
		switch level := headingLevel(line, code.read(line)); {
		case inside && (level == 1 || level == 2):
			return joinSection(section)
		case inside:
			section = append(section, line)
		case level == 2 && strings.EqualFold(headingWords(line), heading):
			inside = true
			section = append(section, line)
		}
	}
	return joinSection(section)
}

// joinSection is a section's lines as one string, without the blank lines at its end: a section
// runs to the line before the next heading, which in a document written with a blank line
// between its sections is a blank one.
func joinSection(lines []string) string {
	return strings.TrimRight(strings.Join(lines, "\n"), " \t\n")
}

// fence is the fenced code block a line-by-line reader of markdown is inside, as CommonMark 0.31.2
// reads one (§4.5): the character its opener repeats, a backtick or a tilde, and how many times;
// char is 0 outside every fence.
type fence struct {
	char byte
	size int
}

// read moves f past line, the next line of the document, and reports whether line belongs to a
// fenced code block: its opener, a line inside it or its closer. An opener is at most three
// spaces of indent, then three or more of one character, backtick or tilde, then an info string,
// which holds no backtick after a backtick fence; a line of four spaces and three backticks opens
// none. A closer is at most three spaces of indent, then the opener's character at least as many
// times as the opener, then only spaces or tabs, so a tilde line closes no backtick fence and a
// shorter run or one with text after it is a line inside the fence. A fence no line closes runs
// to the end of the document.
func (f *fence) read(line string) bool {
	char, size, rest := fenceRun(line)
	if f.char == 0 {
		if size < 3 || (char == '`' && strings.ContainsRune(rest, '`')) {
			return false
		}
		f.char, f.size = char, size
		return true
	}
	if char == f.char && size >= f.size && strings.Trim(rest, " \t") == "" {
		f.char, f.size = 0, 0
	}
	return true
}

// fenceRun is the run of one fence character, a backtick or a tilde, that line starts with after
// at most three spaces of indent: the character, how many times it repeats and what follows the
// run; size is 0 for a line that starts with no such run.
func fenceRun(line string) (char byte, size int, rest string) {
	indent := len(line) - len(strings.TrimLeft(line, " "))
	if indent > 3 || indent == len(line) || (line[indent] != '`' && line[indent] != '~') {
		return 0, 0, ""
	}
	run := line[indent:]
	size = len(run) - len(strings.TrimLeft(run, run[:1]))
	return run[0], size, run[size:]
}

// headingLevel is the ATX heading level of line, and 0 for every line that is no heading,
// every line inside a fenced code block among them. Only levels 1 and 2 end a section, so a
// deeper heading inside one is more of that section.
func headingLevel(line string, fenced bool) int {
	if fenced {
		return 0
	}
	hashes := len(line) - len(strings.TrimLeft(line, "#"))
	if hashes == 0 || hashes > 6 {
		return 0
	}
	rest := line[hashes:]
	if rest != "" && rest[0] != ' ' && rest[0] != '\t' {
		return 0
	}
	return hashes
}

// headingWords is a heading line's own words: what is left once the opening hashes, the hashes
// that close it where it is written closed, and the space around them are taken off.
func headingWords(line string) string {
	return strings.TrimSpace(strings.TrimRight(strings.TrimLeft(line, "#"), "# \t"))
}
