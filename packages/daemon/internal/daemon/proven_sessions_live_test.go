//go:build e2e

package daemon

import (
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
)

const provenSessionsSettingEnv = "LEGION_E2E_PROVEN_SESSIONS"

const provenSessionsControlMatched = "PROVEN_SESSIONS_CONTROL_MATCHED"

//nolint:paralleltest // fixtureenv.Live gives the process back the operator's own environment.
func TestProvenSessionsLive(t *testing.T) {
	var controlMatched bool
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
	p := newProvenSessionsRun(t, proof, startHandoffDispatch(t, liveCheckout(t)).scratchDispatch, on, proof.note)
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
