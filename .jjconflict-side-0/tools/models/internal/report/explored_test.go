package report

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestResultAndSummaryNameEachExploredCountAndSeconds(t *testing.T) {
	r := fixture()
	r.Models[0].Properties = r.Models[0].Properties[:1]
	row := result("mutex", "exhaustive", "PASS", new(1500*time.Millisecond))
	if err := json.Unmarshal([]byte(`{"Unit":"states","Explored":3081817}`), &row.Verdict); err != nil {
		t.Fatal(err)
	}
	r.Rows = []Row{row}
	for _, text := range []string{row.Line(), r.Summary()} {
		if !strings.Contains(text, "states=3081817") || !strings.Contains(text, "time=1.5s") {
			t.Fatal(text)
		}
	}
	if err := json.Unmarshal([]byte(`{"Unit":"samples","Explored":null}`), &row.Verdict); err != nil {
		t.Fatal(err)
	}
	if line := row.Line(); !strings.Contains(line, "samples=unknown") || strings.Contains(line, "samples=0") {
		t.Fatal(line)
	}
}
