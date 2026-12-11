package textcheck

import (
	"slices"
	"strings"
	"testing"
)

// wayBackBlockOfPage reads the SQL fence with the exact marker line in the canonical procedure.
// That fence must be unique across the page and lie under heading. Both written and visible
// readings must select the same block, so hidden or duplicate procedures cannot stand in for it.
func wayBackBlockOfPage(t *testing.T, page, heading, mark string) string {
	t.Helper()
	if heading == "" || mark == "" {
		t.Fatalf("select the rollback block of %s: heading and marker must not be empty", page)
	}
	text := shippedText(t, page)
	written := wayBackSQLBlockIn(t, text, page, heading, mark)
	shown := wayBackSQLBlockIn(t, visibleMarkdown(text), page+" (visible Markdown)", heading, mark)
	if written != shown {
		t.Fatalf("%s's rollback SQL differs from what its visible Markdown shows", page)
	}
	return shown
}

func wayBackSQLBlockIn(t *testing.T, text, page, heading, mark string) string {
	t.Helper()
	lines := strings.Split(text, "\n")
	level, headings, blocks := 0, 0, 0
	inside, sql := false, false
	start := -1
	var selected string
	for i, line := range lines {
		if start >= 0 {
			if strings.TrimRight(line, " \t") != "```" {
				continue
			}
			if sql && slices.Contains(lines[start:i], mark) {
				blocks++
				if !inside {
					t.Fatalf("%s's SQL fence with marker line %q is outside heading %q", page, mark, heading)
				}
				if blocks > 1 {
					t.Fatalf("%s has multiple SQL fences with marker line %q; want exactly one across the page", page, mark)
				}
				selected = strings.Trim(strings.Join(lines[start:i], "\n"), "\n")
			}
			start = -1
			continue
		}
		if strings.HasPrefix(line, "```") {
			start, sql = i+1, strings.TrimRight(line, " \t") == "```sql"
			continue
		}
		depth := len(line) - len(strings.TrimLeft(line, "#"))
		if depth < 1 || depth > 6 || !strings.HasPrefix(line[depth:], " ") {
			continue
		}
		if strings.TrimSpace(line[depth:]) == heading {
			headings++
			level, inside = depth, true
		} else if depth <= level {
			inside = false
		}
	}
	if start >= 0 {
		t.Fatalf("%s has an unclosed fenced block", page)
	}
	if headings != 1 || blocks != 1 || strings.TrimSpace(selected) == "" {
		t.Fatalf("%s has %d headings %q and %d nonempty SQL blocks with marker line %q; want exactly one of each",
			page, headings, heading, blocks, mark)
	}
	return selected
}
