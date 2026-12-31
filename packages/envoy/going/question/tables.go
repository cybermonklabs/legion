package question

import (
	"cmp"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var columnWords = map[string]*regexp.Regexp{
	"key":               regexp.MustCompile(`(?i)\bkeys?\b`),
	"title":             regexp.MustCompile(`(?i)\btitles?\b`),
	"status":            regexp.MustCompile(`(?i)\bstatus(?:es)?\b`),
	"assignee":          regexp.MustCompile(`(?i)\b(?:assignees?|assigned to|owners?)\b`),
	"priority":          regexp.MustCompile(`(?i)\bpriorit(?:y|ies)\b`),
	"issue_key":         regexp.MustCompile(`(?i)\bissues?\b`),
	"question":          regexp.MustCompile(`(?i)\bquestions?\b`),
	"state":             regexp.MustCompile(`(?i)\bstates?\b`),
	"waiting_on_person": regexp.MustCompile(`(?i)\b(?:waits?|waiting) (?:on|for)\b`),
}

var groupWord = regexp.MustCompile(`(?i)\b(?:by|per|each|every) (?:the |its |their )?$`)

func inNamedOrder(words string, columns []string) []string {
	type named struct {
		column string
		at     int
	}
	var found []named
	for _, column := range columns {
		if pattern, held := columnWords[column]; held {
			if at := pattern.FindStringIndex(words); at != nil && !groupWord.MatchString(words[:at[0]]) {
				found = append(found, named{column, at[0]})
			}
		}
	}
	if len(found) < 2 {
		return columns
	}
	slices.SortStableFunc(found, func(x, y named) int { return x.at - y.at })
	var ordered []string
	if !slices.ContainsFunc(found, func(n named) bool { return n.column == columns[0] }) {
		ordered = append(ordered, columns[0])
	}
	for _, n := range found {
		ordered = append(ordered, n.column)
	}
	for _, column := range columns {
		if !slices.Contains(ordered, column) {
			ordered = append(ordered, column)
		}
	}
	return ordered
}

type spread struct {
	column string
	counts map[string]int
}

var spreadColumns = map[string]string{"priority": "no priority", "status": "no status", "assignee": "no assignee", "state": "no state", "waiting_on_person": "nobody to wait on"}

func spreadOf(rows []map[string]any, columns []string) []spread {
	var spreads []spread
	for _, column := range columns {
		if _, counted := spreadColumns[column]; !counted {
			continue
		}
		counts := map[string]int{}
		for _, row := range rows {
			counts[cellWords(column, row[column])]++
		}
		spreads = append(spreads, spread{column: column, counts: counts})
	}
	return spreads
}

func cellWords(column string, value any) string {
	switch held := value.(type) {
	case nil:
		return ""
	case float64:
		if column == "priority" {
			return "P" + strconv.Itoa(int(held))
		}
		return strconv.FormatFloat(held, 'f', -1, 64)
	case string:
		if column == "status" {
			return statusWords(held)
		}
		return held
	}
	return fmt.Sprint(value)
}

func spreadFact(spreads []spread, rows int, noun string) string {
	if len(spreads) == 0 || rows == 0 {
		return ""
	}
	parts := make([]string, 0, len(spreads))
	for _, s := range spreads {
		values := slices.SortedFunc(maps.Keys(s.counts), func(x, y string) int {
			return cmp.Or(s.counts[y]-s.counts[x], strings.Compare(x, y))
		})
		said := make([]string, len(values))
		for at, value := range values {
			if value == "" {
				value = spreadColumns[s.column]
			}
			said[at] = fmt.Sprintf("%d %s", s.counts[values[at]], value)
		}
		parts = append(parts, "by "+strings.ReplaceAll(s.column, "_", " ")+", "+joinWords(said))
	}
	return fmt.Sprintf("Dispatch counted the %d %s it read for the table %s.", rows, noun, strings.Join(parts, "; "))
}

func joinWords(words []string) string {
	if len(words) < 2 {
		return strings.Join(words, "")
	}
	return strings.Join(words[:len(words)-1], ", ") + " and " + words[len(words)-1]
}
