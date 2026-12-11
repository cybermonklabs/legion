package metrics

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPoolSourceIsReadOnEachScrape(t *testing.T) {
	r := New("TEST", BuildInfo{}, testSets())
	acquired := int32(1)
	r.SetPoolSource(func() (int32, int32, int32) { return acquired, 2, 3 })
	for _, sample := range []string{"1", "4"} {
		if sample == "4" {
			acquired = 4
		}
		w := httptest.NewRecorder()
		r.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
		if !strings.Contains(w.Body.String(), "\n"+`legion_db_pool_connections{project="TEST",state="acquired"} `+sample+"\n") {
			t.Fatalf("missing pool value %s", sample)
		}
	}
}
