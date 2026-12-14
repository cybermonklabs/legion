package stallrates

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// committedModel is the model's README and the summary of its committed captures.
func committedModel(t *testing.T) (string, Summary) {
	t.Helper()
	model := filepath.Join("..", "..", "..", "..", "..", "tests", "models", "stall-notice")
	readme, err := os.ReadFile(filepath.Join(model, "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	summary, err := Summarize(filepath.Join(model, "rates"))
	if err != nil {
		t.Fatal(err)
	}
	return string(readme), summary
}

func TestStallRatesReadmeCellsMatchTheMeasurements(t *testing.T) {
	t.Parallel()
	text, summary := committedModel(t)
	if count, err := CheckReadme(text, summary); err != nil || count != 8 {
		t.Fatalf("the README's rate cells gave %d, %v; want all 8 to match", count, err)
	}
}

func TestStallRatesReadmeRefusesAChangedNumberInEachCell(t *testing.T) {
	t.Parallel()
	text, summary := committedModel(t)
	var rows []string
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "| ") && slices.ContainsFunc(readmeResults, func(r readmeRow) bool {
			return strings.TrimSpace(strings.Split(line, "|")[1]) == r.quantity
		}) {
			rows = append(rows, line)
		}
	}
	if len(rows) != 8 {
		t.Fatalf("the README has %d rate rows, want 8", len(rows))
	}
	for _, row := range rows {
		cells := strings.Split(row, "|")
		t.Run(strings.TrimSpace(cells[1]), func(t *testing.T) {
			t.Parallel()
			at := readmeNumber.FindStringIndex(cells[3])
			if at == nil {
				t.Fatalf("the Result cell %q prints no number", cells[3])
			}
			changed := slices.Clone(cells)
			changed[3] = cells[3][:at[0]] + "999999" + cells[3][at[1]:]
			mutated := strings.Replace(text, row, strings.Join(changed, "|"), 1)
			if _, err := CheckReadme(mutated, summary); err == nil || !strings.Contains(err.Error(), "README rate cell") {
				t.Fatalf("a changed number in %q gave %v, want a refused README rate cell", cells[1], err)
			}
		})
	}
}

func TestStallRatesNoReadableRatesTableIsUnknown(t *testing.T) {
	t.Parallel()
	if _, err := CheckReadme("no table", Summary{}); err == nil || !strings.Contains(err.Error(), "UNKNOWN") {
		t.Fatalf("a README with no rates table gave %v, want UNKNOWN", err)
	}
}
