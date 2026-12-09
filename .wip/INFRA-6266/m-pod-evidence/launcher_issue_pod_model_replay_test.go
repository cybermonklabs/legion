package launcher

//ci:reads tests/models/issue-pod/** TestIssuePodModelAgreesWithTheCode starts real child generations through launcher.Run

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/modelreplay"
	evidence "github.com/sjawhar/legion/daemon/internal/podmodelevidence"
)

func TestIssuePodModelAgreesWithTheCode(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"service_environment", "disabled_environment"} {
		t.Run(name, func(t *testing.T) {
			var g *rig
			serving := name == "service_environment"
			evidence.Replay(t, name, 2, func(state modelreplay.State, event string, want modelreplay.Record) error {
				if state.Index == 0 {
					g = newSessionRig(t, Config{TestPostgres: serving})
				}
				switch event {
				case "init", "stutter":
					return nil
				case "services-on", "services-off", "role-replace", "new-generation":
					generation := uint64(1)
					if event == "role-replace" || event == "new-generation" {
						generation = 2
					}
					env := []string{TestPGVariable + "=postgres://not-this-launcher.invalid/unused", TestPGLogVariable + "=/wrong/log", "LEGION_TEST_NATS_URL=nats://not-this-launcher.invalid:4222", "LEGION_TEST_NATS_MONITOR_URL=http://not-this-launcher.invalid:8222", "LEGION_TEST_NATS_LOCK=/wrong/lock"}
					actual := g.told(generation, "${"+TestPGVariable+"-unset}|${"+TestPGLogVariable+"-unset}|${LEGION_TEST_NATS_URL-unset}|${LEGION_TEST_NATS_MONITOR_URL-unset}|${LEGION_TEST_NATS_LOCK-unset}", env, "")
					fields := strings.Split(actual, "|")
					if len(fields) != 5 {
						return fmt.Errorf("launcher child reported an invalid environment projection %q", actual)
					}
					services := evidence.Record(t, want, "services")
					wantPG, wantLog := "unset", "unset"
					if services["envPG"] == true {
						wantPG = TestPGDSN
						wantLog = filepath.Join(roleFixedRoot, RoleTestPGLog)
					}
					if fields[0] != wantPG || fields[1] != wantLog {
						return evidence.Difference("launcher's PostgreSQL environment", fields[:2], []string{wantPG, wantLog})
					}
					if services["envNATS"] == false && (fields[2] != "unset" || fields[3] != "unset" || fields[4] != "unset") {
						return evidence.Difference("disabled NATS environment", fields[2:], []string{"unset", "unset", "unset"})
					}
					t.Logf("real generation %d PostgreSQL address/log: %q", generation, fields[:2])
				default:
					return fmt.Errorf("interface gap: launcher input %q", event)
				}
				return nil
			})
			if serving {
				t.Error("INTERFACE GAP, not a behavior result: baseline launcher.Config has no TestNATS setting or launcher-owned NATS supervisor; PostgreSQL generation environment was exercised, but no same-address live-service lifetime or restart result is claimed")
			}
		})
	}
}
