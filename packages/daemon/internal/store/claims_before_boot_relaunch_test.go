package store

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// claimsBootRelaunchOwedVersion is the migration that adds claims.boot_relaunch_owed. LiveClaims reads a database from
// before it through claimColumnsBeforeBootRelaunch, so that projection may name only the columns such a database holds.
const claimsBootRelaunchOwedVersion = 20261230195906

func TestLiveClaimsReadsADatabaseFromBeforeTheBootRelaunchMark(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := emptyStore(t)
	migrateThrough(t, st, claimsBootRelaunchOwedVersion-1)
	const token = "legion-legion-legion-209-implementer"
	execAll(t, st, `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ('`+token+`', 'legion', 'LEGION-208', 'LEGION-209', 'implementer', 1, 'ses_implementer', '', 'idle', 0, 0, 0, 0)`)
	live, err := st.LiveClaims(ctx, "legion")
	if err != nil || len(live) != 1 {
		t.Fatalf("LiveClaims on the schema before %d = %+v, %v; want the one claim", claimsBootRelaunchOwedVersion, live, err)
	}
	c := live[0]
	if c.Token != token || c.State != supervise.StateIdle || c.Generation != 1 || c.Session != "ses_implementer" ||
		c.BootRelaunchOwed || c.GitHubRole.HasStep() || c.EndCause.Kind != "" {
		t.Fatalf("LiveClaims on the schema before %d read %+v; want the idle claim %s at generation 1 with no boot relaunch, "+
			"GitHub role or end cause", claimsBootRelaunchOwedVersion, c, token)
	}
}
