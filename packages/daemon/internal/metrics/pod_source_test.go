package metrics

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPodSourceIsReadOnEachScrape(t *testing.T) {
	t.Parallel()
	r := New("TEST", BuildInfo{}, Sets{})
	count := 1
	r.SetPodSource(func() map[string]int { return map[string]int{"running": count} })
	scrape := func() string {
		w := httptest.NewRecorder()
		r.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		return w.Body.String()
	}
	if got := scrape(); !strings.Contains(got, "\n"+`legion_pods{phase="running",project="TEST"} 1`+"\n") {
		t.Fatal("first scrape did not read source")
	}
	count = 2
	if got := scrape(); !strings.Contains(got, "\n"+`legion_pods{phase="running",project="TEST"} 2`+"\n") {
		t.Fatal("second scrape did not read source")
	}
}
