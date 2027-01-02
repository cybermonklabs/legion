package daemon

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// actorsRuntime is the runtime block of a daemon that runs its agents as Agent Substrate actors,
// for a test whose subject does not depend on the runtime but whose daemon must run a cluster
// runtime. Its files name paths no test reads; a test that boots the actor runtime itself overrides
// what it reads.
func actorsRuntime() config.Runtime {
	return config.Runtime{Name: config.RuntimeActors, Actors: testActorsBlock()}
}

// actorsConfig is testConfig with the actors runtime block.
func actorsConfig(t *testing.T) config.Config {
	t.Helper()
	cfg := testConfig(t)
	cfg.Runtime = actorsRuntime()
	return cfg
}

// bootField is the string field of the daemon's "legion daemon started" log line.
func bootField(t *testing.T, logged, field string) string {
	t.Helper()
	for _, line := range strings.Split(logged, "\n") {
		var entry map[string]any
		if json.Unmarshal([]byte(line), &entry) != nil || entry["msg"] != "legion daemon started" {
			continue
		}
		value, ok := entry[field].(string)
		if !ok {
			t.Fatalf("the boot line has no string %s: %s", field, line)
		}
		return value
	}
	t.Fatalf("no \"legion daemon started\" line in:\n%s", logged)
	return ""
}

// awaitHealthz waits until the daemon of cfg answers /healthz, and fails the test if the daemon
// exits first (done carries its exit, which awaitHealthz puts back).
func awaitHealthz(t *testing.T, cfg config.Config, done chan error) {
	t.Helper()
	var err error
	if !testwait.Holds(testwait.Remaining(t), 20*time.Millisecond, func() bool {
		var response *http.Response
		response, err = pollClient.Get("http://127.0.0.1:" + strconv.Itoa(cfg.Port) + "/healthz")
		if err == nil {
			response.Body.Close()
			if response.StatusCode == http.StatusOK {
				return true
			}
		}
		select {
		case exited := <-done:
			done <- exited
			t.Fatalf("the daemon exited before it answered /healthz: %v", exited)
		default:
		}
		return false
	}) {
		t.Fatalf("the daemon never answered /healthz: %v", err)
	}
}
