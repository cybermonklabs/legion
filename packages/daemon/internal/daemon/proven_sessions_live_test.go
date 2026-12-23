//go:build e2e

// The live proof's driver of proven sessions end to end: scripts/e2e/proven-sessions.sh builds it
// with `-tags e2e` and starts the nats-server it runs against; LEGION_TEST_PG_DSN names its
// PostgreSQL. Dispatch is the real server this checkout builds (startHandoffDispatch), on a
// database of its own with NATS off, and the daemon is the whole daemon on dispatch_token_broker
// with dispatch_url at it, as the walk's rig boots it (provenSessionsRun, over stepRecordsRig). The
// checks are provenSessionsRun's.
package daemon

import (
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
)

// provenSessionsSettingEnv names the project's proven-sessions setting the run gives Dispatch: on
// for the proof, off for its control, which fails at the forged writes.
const provenSessionsSettingEnv = "LEGION_E2E_PROVEN_SESSIONS"

const provenSessionsControlMatched = "PROVEN_SESSIONS_CONTROL_MATCHED"

// TestProvenSessionsLive runs each check of the proof, printing `== <name>`, what it drove and
// read, and `ok <name> (<s>s)` or `FAIL <name>: <why>`. The control's expected failures are
// still printed as failures, and the control exits 1 even when it behaves as expected.
func TestProvenSessionsLive(t *testing.T) {
	// Not parallel: fixtureenv.Live gives the process back the operator's own environment.
	var controlMatched bool
	// Report the control verdict after fixture cleanup so a cleanup failure cannot count as
	// the control's deliberate exit 1.
	t.Cleanup(func() {
		if controlMatched && !t.Failed() {
			fmt.Println(provenSessionsControlMatched)
			t.Fail()
		}
	})
	fixtureenv.Live(t)
	proof := newLiveProof(t, "scripts/e2e/proven-sessions.sh")
	var on bool
	switch setting := os.Getenv(provenSessionsSettingEnv); setting {
	case "on":
		on = true
	case "off":
	default:
		t.Fatalf("%s is %q, want on or off; scripts/e2e/proven-sessions.sh sets it", provenSessionsSettingEnv, setting)
	}
	p := newProvenSessionsRun(t, proof, startHandoffDispatch(t, liveCheckout(t)).scratchDispatch, on, nil, proof.note)
	p.note("Dispatch %s (database of its own, NATS off), project %s with proven sessions %t, root %s; the daemon on dispatch_token_broker at dispatch_url %s; its architect %s",
		p.dispatch.base, p.cfg.Project, on, p.key, p.cfg.DispatchURL, p.architect.session)
	err := p.judge(func(check provenSessionsCheck) error {
		started := time.Now()
		fmt.Printf("== %s\n", check.name)
		err := check.run()
		if err != nil {
			fmt.Printf("FAIL %s: %v\n", check.name, err)
		} else {
			fmt.Printf("ok %s (%ds)\n", check.name, int(time.Since(started).Seconds()))
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	controlMatched = !on
}
