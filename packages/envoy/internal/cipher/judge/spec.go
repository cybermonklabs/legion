package judge

import (
	"fmt"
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

// Heading is one top-level heading of a spec document as Dispatch's server reads it with the
// editor's parser, an entry of the text route's outline: Level is its depth, 1 to 6, Words its
// text with no Markdown of its own, and From and To the UTF-8 byte range of the heading in the
// markdown of the same answer. The judge cuts the spec at these ranges and reads no Markdown
// grammar itself, so a "## " line in a fenced block or a heading inside a list is no heading to
// it, as it is none to Dispatch.
type Heading struct {
	Level int    `json:"level"`
	Words string `json:"words"`
	From  int    `json:"from"`
	To    int    `json:"to"`
}

// checkOutline refuses an outline that cannot index markdown: a range outside it, or a heading
// that does not start past the end of the one before it. Dispatch answers neither; a reader that
// sliced markdown at such ranges would cut the wrong text or fail, so the read is refused instead.
func checkOutline(markdown string, outline []Heading) error {
	end := 0
	for index, heading := range outline {
		if heading.From < end || heading.To < heading.From || heading.To > len(markdown) {
			return fmt.Errorf("heading %d of the outline, %d to %d, does not index the %d bytes of markdown after the heading before it", index, heading.From, heading.To, len(markdown))
		}
		end = heading.To
	}
	return nil
}

// specExtract is the part of an issue's spec document the model is shown: the first "## Summary"
// section and the first "## Requirements" section, each from its heading to the next heading of
// level 1 or 2, joined in that order; the head of the document when it holds neither heading; and
// at most specRunes runes either way (D14). outline is the document's top-level headings as
// Dispatch read them (Heading), already checked against markdown (checkOutline); an empty outline
// is a document with no heading, whose head is the extract.
func specExtract(markdown string, outline []Heading) string {
	sections := make([]string, 0, 2)
	for _, heading := range [...]string{summaryHeading, requirementsHeading} {
		if section := specSection(markdown, outline, heading); section != "" {
			sections = append(sections, section)
		}
	}
	if len(sections) == 0 {
		return record.ClampRunes(markdown, specRunes)
	}
	return record.ClampRunes(strings.Join(sections, "\n\n"), specRunes)
}

// specSection is the section of markdown under the first level-2 heading whose words are heading,
// without case: from the heading's first byte to the first byte of the next heading of level 1 or
// 2, or to the end of markdown, with the blank lines and spaces at its end dropped. A deeper
// heading inside it is more of that section. It answers "" for a document with no such heading.
func specSection(markdown string, outline []Heading, heading string) string {
	for index, opening := range outline {
		if opening.Level != 2 || !strings.EqualFold(strings.TrimSpace(opening.Words), heading) {
			continue
		}
		end := len(markdown)
		for _, next := range outline[index+1:] {
			if next.Level <= 2 {
				end = next.From
				break
			}
		}
		return strings.TrimRight(markdown[opening.From:end], " \t\r\n")
	}
	return ""
}
