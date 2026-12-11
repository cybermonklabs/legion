//go:build e2e

package daemon

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testnats"
)

func TestStepClockFromBootThroughHandoffAndFirstTurn(t *testing.T) {
	// Not parallel: the live rig reads the NATS address from t.Setenv.
	_, address := testnats.StartInProcess(t)
	t.Setenv(liveNATSURLEnv, address)
	r := newBehindEntryFenceLive(t)
	r.testerWorksItsEntry()
	status, body := r.d.request(http.MethodGet, "/metrics", nil, false)
	if status != http.StatusOK {
		t.Fatalf("metrics returned %d: %s", status, body)
	}
	for _, sample := range []string{
		`legion_step_next_start_seconds_count{phase="implementing",project="` + r.cfg.Project + `"} 1`,
		`legion_step_first_turn_seconds_count{phase="implementing",project="` + r.cfg.Project + `"} 1`,
	} {
		if !strings.Contains(string(body), "\n"+sample+"\n") {
			t.Errorf("missing %q", sample)
		}
	}
}
