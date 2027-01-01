package daemon

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/sandbox"
)

func TestKeptVolumeMetricsFollowTheQuotaFamilies(t *testing.T) {
	t.Parallel()
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/metrics" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte("# TYPE github_api_rate_limit_used gauge\ngithub_api_rate_limit_used 1\n"))
	})
	reading := sandbox.KeptVolumes{Claims: 7, Limit: new(0), Refusals: 3}
	keeps := true
	handler := withKeptVolumeMetrics(inner, "BET", func() (sandbox.KeptVolumes, bool) { return reading, keeps })
	serve := func(method, path string) string {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(method, path, nil))
		return recorder.Body.String()
	}
	body := serve(http.MethodGet, "/metrics")
	for _, want := range []string{
		"github_api_rate_limit_used 1\n",
		"# TYPE legion_kept_volume_claims gauge\nlegion_kept_volume_claims{project=\"BET\"} 7\n",
		"# TYPE legion_kept_volume_limit gauge\nlegion_kept_volume_limit{project=\"BET\"} 0\n",
		"# TYPE legion_kept_volume_limit_refusals_total counter\nlegion_kept_volume_limit_refusals_total{project=\"BET\"} 3\n",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("GET /metrics lacks %q:\n%s", want, body)
		}
	}
	reading.Limit = nil
	if body := serve(http.MethodGet, "/metrics"); strings.Contains(body, "legion_kept_volume_limit{") || !strings.Contains(body, "legion_kept_volume_claims{") {
		t.Errorf("with no limit GET /metrics served\n%s\nwant the claims gauge and no limit gauge", body)
	}
	if body := serve(http.MethodGet, "/other"); strings.Contains(body, "legion_kept_volume") {
		t.Errorf("GET /other served the kept volume families:\n%s", body)
	}
	if body := serve(http.MethodHead, "/metrics"); strings.Contains(body, "legion_kept_volume") {
		t.Errorf("HEAD /metrics served a body:\n%s", body)
	}
	keeps = false
	if body := serve(http.MethodGet, "/metrics"); strings.Contains(body, "legion_kept_volume") {
		t.Errorf("a project whose pods keep no volume served the kept volume families:\n%s", body)
	}
	if got := withKeptVolumeMetrics(inner, "BET", nil); got == nil {
		t.Error("a runtime with no kept volume reading dropped the quota handler")
	}
}
