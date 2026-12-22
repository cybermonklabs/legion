package going

import (
	"regexp"
	"slices"
	"strings"
)

// The seven kinds of block (R3), a closed list, and BlockNone, the kind a structured reply
// that draws no block names. The card draws none: its call makes no read to fill one, and the
// words that name a kind decide what the check holds the answer to (answerRun.check).
const (
	BlockChart       = "chart"
	BlockProgress    = "progress"
	BlockTable       = "table"
	BlockIssueList   = "issue_list"
	BlockAgentStatus = "agent_status"
	BlockMetric      = "metric"
	BlockTimeline    = "timeline"
	BlockNone        = "none"
)

// BlockKinds is every kind, in the order a call is told them.
var BlockKinds = []string{BlockChart, BlockProgress, BlockTable, BlockIssueList, BlockAgentStatus, BlockMetric, BlockTimeline}

// blockLexicon is the words that name each kind, matched as whole words in the
// typed words lowercased. "bar" and "line" name a chart only beside chart, graph or plot, since
// alone they are words of every other kind of question ("the command bar", "in line with").
var blockLexicon = []struct {
	kind  string
	words *regexp.Regexp
}{
	{BlockChart, regexp.MustCompile(`\b(charts?|charted|graphs?|graphed|plots?|plotted|(bar|line) (charts?|graphs?|plots?))\b`)},
	{BlockTable, regexp.MustCompile(`\b(tables?|tabulated?|tabular)\b`)},
	{BlockProgress, regexp.MustCompile(`\b(progress|how far along)\b`)},
	{BlockIssueList, regexp.MustCompile(`\b(issue list|list of (the |all )?(open |closed )?issues|list (the |all )?(open |closed )?issues)\b`)},
	{BlockAgentStatus, regexp.MustCompile(`\b(agent status|agents status|agents' status|status of (the |all )?agents|who is working|who's working|whos working|who are working)\b`)},
	{BlockMetric, regexp.MustCompile(`\b(metrics?|numbers?|count|how many)\b`)},
	{BlockTimeline, regexp.MustCompile(`\b(timelines?)\b`)},
}

// KindsNamed is every kind the typed words name, in BlockKinds' order.
func KindsNamed(words string) []string {
	text := strings.ToLower(strings.ReplaceAll(words, "\u2019", "'"))
	var named []string
	for _, entry := range blockLexicon {
		if entry.words.MatchString(text) {
			named = append(named, entry.kind)
		}
	}
	return named
}

// lexiconOf is the words that name a kind of block among kinds (blockLexicon) as one pattern,
// matched in any case.
func lexiconOf(kinds []string) *regexp.Regexp {
	var words []string
	for _, entry := range blockLexicon {
		if slices.Contains(kinds, entry.kind) {
			words = append(words, entry.words.String())
		}
	}
	return regexp.MustCompile(`(?i)` + strings.Join(words, "|"))
}

// blockNoneGuide is what the structured call is told of the block field beside the question: it
// writes none.
const blockNoneGuide = "\n\nWrite block kind none: these words ask for no block.\n"
