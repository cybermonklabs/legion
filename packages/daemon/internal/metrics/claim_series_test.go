package metrics

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestClaimScrapesFollowSourceReplacement(t *testing.T) {
	t.Parallel()
	r := New("TEST", BuildInfo{}, Sets{
		Roles: []string{"implementer", "tester"}, ClaimStates: []string{"ready", "working"},
	})
	handler := r.Handler()
	var reads [2]int
	check := func(stage, want string, wantReads [2]int) {
		t.Helper()
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		if w.Code != http.StatusOK {
			t.Fatalf("%s: scrape returned %d: %s", stage, w.Code, w.Body.String())
		}
		var samples []string
		for line := range strings.Lines(w.Body.String()) {
			if strings.HasPrefix(line, "legion_live_claim") || strings.HasPrefix(line, "legion_supervisor_machines{") || strings.HasPrefix(line, "legion_turns_active{") {
				samples = append(samples, line)
			}
		}
		slices.Sort(samples)
		if got := strings.Join(samples, ""); got != want {
			t.Errorf("%s: claim samples:\n%s\nwant:\n%s", stage, got, want)
		}
		if reads != wantReads {
			t.Errorf("%s: source reads = %v, want %v", stage, reads, wantReads)
		}
	}
	const empty = `legion_live_claims{project="TEST",role="implementer",state="ready"} 0
legion_live_claims{project="TEST",role="implementer",state="working"} 0
legion_live_claims{project="TEST",role="tester",state="ready"} 0
legion_live_claims{project="TEST",role="tester",state="working"} 0
legion_supervisor_machines{project="TEST"} 0
legion_turns_active{project="TEST"} 0
`
	check("before attachment", empty, [2]int{0, 0})
	r.SetClaimSource(func() []ClaimSnapshot {
		reads[0]++
		return []ClaimSnapshot{
			{Role: "implementer", State: "working", OpenTurn: true, RecordsContract: true, PluginContract: 180},
			{Role: "tester", State: "ready", RecordsContract: true, PluginContract: 275},
		}
	})
	check("first source", `legion_live_claim_plugin_contract_max{project="TEST"} 275
legion_live_claim_plugin_contract_min{project="TEST"} 180
legion_live_claims{project="TEST",role="implementer",state="ready"} 0
legion_live_claims{project="TEST",role="implementer",state="working"} 1
legion_live_claims{project="TEST",role="tester",state="ready"} 1
legion_live_claims{project="TEST",role="tester",state="working"} 0
legion_supervisor_machines{project="TEST"} 2
legion_turns_active{project="TEST"} 1
`, [2]int{1, 0})
	r.SetClaimSource(func() []ClaimSnapshot {
		reads[1]++
		return []ClaimSnapshot{
			{Role: "tester", State: "working"},
			{Role: "tester", State: "ready", Retired: true, OpenTurn: true, RecordsContract: true, PluginContract: 150},
		}
	})
	check("replacement source", `legion_live_claims{project="TEST",role="implementer",state="ready"} 0
legion_live_claims{project="TEST",role="implementer",state="working"} 0
legion_live_claims{project="TEST",role="tester",state="ready"} 0
legion_live_claims{project="TEST",role="tester",state="working"} 1
legion_supervisor_machines{project="TEST"} 2
legion_turns_active{project="TEST"} 0
`, [2]int{1, 1})
	r.SetClaimSource(nil)
	check("after detachment", empty, [2]int{1, 1})
}

func TestClaimScrapesRefuseUnknownLabels(t *testing.T) {
	// Not parallel: this test temporarily replaces the process-wide logger.
	previous := slog.Default()
	var logs bytes.Buffer
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	r := New("TEST", BuildInfo{}, Sets{Roles: []string{"tester"}, ClaimStates: []string{"ready"}})
	r.SetClaimSource(func() []ClaimSnapshot {
		return []ClaimSnapshot{
			{Role: "tester", State: "ready"},
			{Role: "INFRA-1", State: "ready"},
			{Role: "tester", State: "unexpected"},
		}
	})
	w := httptest.NewRecorder()
	r.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "\n"+`legion_live_claims{project="TEST",role="tester",state="ready"} 1`+"\n") {
		t.Fatalf("scrape missing the valid claim (HTTP %d): %s", w.Code, w.Body.String())
	}
	for _, refused := range [][2]string{{"role", "INFRA-1"}, {"state", "unexpected"}} {
		name, value := refused[0], refused[1]
		if !strings.Contains(logs.String(), `"metric label value refused" label=`+name+" value="+value) {
			t.Errorf("missing refusal for %s=%s: %s", name, value, logs.String())
		}
		if strings.Contains(w.Body.String(), value) {
			t.Errorf("refused label %s=%s appeared in the scrape", name, value)
		}
	}
}
