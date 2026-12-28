package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestABootReplaysALiveClaimsLaunchWhoseFactNeverApplied(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg := workflowConfig(t, workflowNATS(t))
	key := cfg.Project + "-1"
	c := previousClaim(t, cfg, key, key, claim.RoleTester, supervise.StateQueued)
	putPreviousRun(t, cfg, previousRun{issues: []record.Issue{runningRoot(key, phase.Testing)}, claims: []supervise.Claim{c}})
	st, err := store.Open(ctx, cfg.PostgresDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if stored, found, err := st.ClaimOfProject(ctx, c.Project, c.Token); err != nil || !found || supervise.ClaimOver(&stored) {
		t.Fatalf("UNKNOWN: %s reads state %s, over %t (found %t, %v), want it live, so the boot's replay of its launch is the case under test",
			c.Token, stored.State, stored.Over, found, err)
	}
	if _, err := st.Pool().Exec(ctx, `insert into claim_launches (claim, generation, role_profile) values ($1, $2, 'default')`,
		string(c.Token), int64(c.Generation)); err != nil {
		t.Fatalf("record the launch the previous daemon stopped after: %v", err)
	}
	event := launchEventID(c.Token, c.Generation)
	applied := func() bool {
		var applied bool
		err := st.Pool().QueryRow(ctx, `select exists (select 1 from processed_events where source = $1 and event_id = $2)`,
			terminalSource, event).Scan(&applied)
		return err == nil && applied
	}
	if applied() {
		t.Fatalf("UNKNOWN: %s is applied before the boot, so the test cannot see the replay apply it", event)
	}
	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	startDaemon(t, cfg, o)
	testwait.WithinPolling(t, 3*time.Minute, 100*time.Millisecond, "the boot's replay of "+event, applied)
}
