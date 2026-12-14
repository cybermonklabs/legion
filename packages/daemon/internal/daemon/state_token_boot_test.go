package daemon

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

// The whole daemon reads `state_token_file` at boot and serves its state, the observed view
// Dispatch reads among it, to that bearer, and to no caller that presents none (contract entry
// 20261130025255). The operator's bearer is the control that the daemon serves the state at all.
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
	// The read-only bearer opens no operator route.
	if status, body := d.requestAs(http.MethodGet, "/legion/v1/operator/claims", nil, reader); status != http.StatusForbidden {
		t.Errorf("GET /legion/v1/operator/claims with the read-only bearer = %d, want 403; body %s", status, body)
	}
}
