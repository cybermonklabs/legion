package metrics

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestRecordersApplyOnlyKnownLabels(t *testing.T) {
	r := New("TEST", BuildInfo{}, testSets())
	r.FactApplied(2 * time.Second)
	r.IntakeMessage("dispatch", "applied", "own")
	r.IntakeMessage("dispatch", "applied", "INFRA-1")
	r.StreamBytes("hello", "in", 123)
	r.StreamBytes("INFRA-1", "in", 321)
	w := httptest.NewRecorder()
	r.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	body := w.Body.String()
	for _, sample := range []string{
		`legion_facts_applied_total{project="TEST"} 1`,
		`legion_fact_apply_seconds_sum{project="TEST"} 2`,
		`legion_intake_messages_total{consumer="dispatch",outcome="applied",project="TEST",scope="own"} 1`,
		`legion_worker_stream_bytes_total{class="hello",direction="in",project="TEST"} 123`,
	} {
		if !strings.Contains(body, "\n"+sample+"\n") {
			t.Errorf("missing %q", sample)
		}
	}
	if strings.Contains(body, "INFRA-1") {
		t.Fatal("unsafe label value appeared")
	}
}
