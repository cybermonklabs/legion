package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A launch the previous daemon recorded (its claim_launches row) and stopped before its
// process-start fact applied is replayed at the next boot for a live claim (replayLaunches, a step
// of the workflow's settle): the fact applies under the supervise source as
// launch-started:<claim>:<generation>. The claim is queued with its session kept, on an issue in
// the workflow, so it is live. The boot may start it again, but every launch writes the claim at
// the next generation (supervise's writeTry), and that launch's own fact names that generation, so
// nothing but the replay applies the recorded generation's fact.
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
