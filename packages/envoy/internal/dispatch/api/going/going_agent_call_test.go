package going

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
)

func TestTheLimitsReadKeepsTheBoundOfACallsAnswer(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("w", agentwire.CallBodyLimit)
	for _, row := range []struct {
		name   string
		status int
		body   string
		want   string
		cut    bool
	}{
		{"short limits of a long schema", http.StatusOK, `{"limits":{"block_units":5},"words":"` + long + `"}`, `{"block_units":5}`, false},
		{"limits past the bound", http.StatusOK, `{"limits":"` + long + `"}`, `"` + long[:agentwire.CallBodyLimit-1], true},
		{"a refusal past the bound", http.StatusForbidden, long + "w", long, true},
	} {
		answer, err := limitsOfSchema(agentwire.CallAnswer{Status: row.status, Body: []byte(row.body)})
		if err != nil || answer.Status != row.status || string(answer.Body) != row.want || answer.Cut != row.cut {
			t.Errorf("%s: answered %d with %d bytes, cut %t, %v; want %d with %d bytes, cut %t",
				row.name, answer.Status, len(answer.Body), answer.Cut, err, row.status, len(row.want), row.cut)
		}
	}
}

func TestTrialOfTheSavedCorpus(t *testing.T) {
	for name, line := range map[string]string{"new form": `{"kind":"fact","project":"ACME","words":"which build is live","where":"dispatch://ACME-1","reads":[{"read_at":"2026-12-10T09:00:00.000000Z","answer":{"total":1,"reachable":1,"limit":20,"offset":0,"took_ms":4,"query":{},"results":[{"kind":"issue","id":"ACME-1","href":"/issues/ACME-1","title":"The live build"}],"filters":{"project":"ACME"}}}]}`, "answer of v2 as it is": `{"kind":"fact","project":"ACME","words":"which build is live","where":"dispatch://ACME-1","reads":[{"read_at":"2026-12-10T09:00:00.000000Z","answer":{"total":1,"reachable":1,"limit":20,"offset":0,"took_ms":4,"query":{},"items":[{"kind":"issue","id":"ACME-1","href":"/issues/ACME-1","title":"The live build"}],"filters":{"project":["ACME"]}}}]}`} {
		path := filepath.Join(t.TempDir(), "frozen-search.jsonl")
		if err := os.WriteFile(path, []byte(line+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		loaded, err := requestkit.LoadGoingFrozenSearch(path)
		t.Errorf("TRIAL %s: error %v", name, err)
		if err != nil {
			continue
		}
		for key, question := range loaded.Questions {
			t.Errorf("TRIAL %s: %+v: %d hits, filters %+v", name, key, len(question.Reads[0].Results), question.Reads[0].Filters)
		}
	}
}
