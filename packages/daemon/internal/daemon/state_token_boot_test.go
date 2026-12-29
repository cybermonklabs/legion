package daemon

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
)

func TestTheDaemonServesItsStateToTheReadOnlyBearerItBootedWith(t *testing.T) {
	t.Parallel()
	const reader = "read-only-bearer-for-daemon-tests"
	cfg := testConfig(t)
	cfg.StateTokenFile = filepath.Join(t.TempDir(), "state-token")
	if err := os.WriteFile(cfg.StateTokenFile, []byte(reader+"\n"), 0o600); err != nil {
		t.Fatalf("write the state token: %v", err)
	}
	d := startDaemon(t, cfg, fakeRuntime(fake.NewRuntime(), &built{}))

	for _, path := range []string{"/legion/v1/state", "/legion/v1/state?view=observed"} {
		for _, tc := range []struct {
			name, bearer string
			want         int
		}{
			{"no credential", "", http.StatusForbidden},
			{"the operator's bearer", testOperatorToken, http.StatusOK},
			{"the read-only bearer", reader, http.StatusOK},
		} {
			status, body := d.requestAs(http.MethodGet, path, nil, tc.bearer)
			if status != tc.want {
				t.Errorf("%s: GET %s = %d, want %d; body %s", tc.name, path, status, tc.want, body)
			}
		}
	}
	if status, body := d.requestAs(http.MethodGet, "/legion/v1/operator/claims", nil, reader); status != http.StatusForbidden {
		t.Errorf("GET /legion/v1/operator/claims with the read-only bearer = %d, want 403; body %s", status, body)
	}
}
