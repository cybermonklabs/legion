package store

import (
	"context"
	"reflect"
	"testing"
)

const claimSessionAgentVersion = 20261203110224

const claimSessionAgentRelease = "the release that records the agent of a claim's session"

func TestTheClaimRecordsTheAgentOfItsSessionAndTheWayBackForgetsIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, claimSessionAgentVersion-1)
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := store.Pool().Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	const releaseBeforesClaim = `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, 'legion', 'LEGION-208', 'LEGION-208', 'implementer', 1, 'ses_i', '', 'idle', 0, 0, 0, 0)`
	exec(releaseBeforesClaim, "legion-legion-legion-208-implementer")
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the agent of a claim's session: %v", err)
	}
	if got := rowsAsText(t, store, `select concat(token, '=', session_agent) from claims`); !reflect.DeepEqual(got, []string{"legion-legion-legion-208-implementer="}) {
		t.Fatalf("the claims after the migration = %v, want the release before's claim recording no agent", got)
	}
	exec(`insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
		launch_failures, uncertain_streak)
		values ($1, 'legion', 'LEGION-208', 'LEGION-208', 'implementer', 1, 'ses_i', '', 'idle', 0, 0)`, "legion-legion-legion-209-implementer")
	exec(`update claims set session_agent = 'key:a' where token = 'legion-legion-legion-208-implementer'`)

	const start = `{"op":"start","tree":"LEGION-208","role":"implementer","generation":1,"phase":"implementing","entry":2,"task":"Build it.","agent":"key:a"}`
	exec(wayBackOf(t, noRoundCountVersion, noRoundCountRelease))
	exec(wayBackOf(t, signOffTimeVersion, signOffTimeRelease))
	exec(wayBackOf(t, generationBoundsVersion, generationBoundsRelease))
	exec(wayBackOf(t, legacyReviewerRunsVersion, legacyReviewerRunsRelease))
	exec(wayBackOf(t, stepRunsVersion, stepRunsRelease))
	checkWayBackTakesKeyOff(t, store, claimSessionAgentVersion, claimSessionAgentRelease, "agent", start,
		[]droppedColumn{{"claims", "session_agent"}})

	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("roll forward: %v", err)
	}
	if got := rowsAsText(t, store, `select concat(token, '=', session_agent) from claims order by token`); !reflect.DeepEqual(got,
		[]string{"legion-legion-legion-208-implementer=", "legion-legion-legion-209-implementer="}) {
		t.Fatalf("the claims after the roll forward = %v, want each recording no agent", got)
	}
}
