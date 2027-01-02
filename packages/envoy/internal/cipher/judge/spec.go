package judge

import (
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/record"
)

const specRunes = 12000

const (
	summaryHeading         = "summary"
	statementsHeading      = "statements"
	olderStatementsHeading = "requirements"
)

func specExtract(markdown string) string {
	headings := [...]string{summaryHeading, statementsHeading, olderStatementsHeading}
	sections := make([]string, 0, len(headings))
	for _, heading := range headings {
		if section := specSection(markdown, heading); section != "" {
			sections = append(sections, section)
		}
	}
	if len(sections) == 0 {
		return record.ClampRunes(markdown, specRunes)
	}
	return record.ClampRunes(strings.Join(sections, "\n\n"), specRunes)
}

func specSection(markdown, heading string) string {
	var section []string
	inside, fenced := false, false
	for line := range strings.SplitSeq(markdown, "\n") {
		line = strings.TrimSuffix(line, "\r")
		if fence(line) {
			fenced = !fenced
		}
		switch level := headingLevel(line, fenced); {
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

func joinSection(lines []string) string {
	return strings.TrimRight(strings.Join(lines, "\n"), " \t\n")
}

func fence(line string) bool {
	trimmed := strings.TrimLeft(line, " \t")
	return strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~")
}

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

func headingWords(line string) string {
	return strings.TrimSpace(strings.TrimRight(strings.TrimLeft(line, "#"), "# \t"))
}
