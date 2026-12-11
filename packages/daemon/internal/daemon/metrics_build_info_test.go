package daemon

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/config"
)

func TestBuildInfoUsesReleaseOrDev(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ release, want string }{{"", "dev"}, {"v1.2.3", "v1.2.3"}} {
		r := newDaemonMetrics(config.Config{Project: "TEST", Revision: "abc123", Release: tc.release})
		w := httptest.NewRecorder()
		r.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
		want := `legion_build_info{commit="abc123",project="TEST",version="` + tc.want + `"} 1`
		if !strings.Contains(w.Body.String(), "\n"+want+"\n") {
			t.Errorf("missing exact sample %q", want)
		}
	}
}
