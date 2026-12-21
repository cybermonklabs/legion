package store

import (
	"context"
	"reflect"
	"testing"
)

// claimSessionAgentVersion is the version of the migration this file tests, so the test can migrate
// through everything before it whatever lands beside it.
const claimSessionAgentVersion = 20261203110224

// claimSessionAgentRelease names the release whose way back the migration's header carries, as a
// failure to read that block names it.
const claimSessionAgentRelease = "the release that records the agent of a claim's session"

// 20261203110224 adds claims.session_agent, the agent whose session a claim holds
// (supervise.Claim.SessionAgent). Every claim the release before left whose name no plan row of
// its issue holds, as here on an issue with no plan rows, takes the default, the empty string,
// which records no agent: such a claim takes the agent of the next step's start that brings it
// back, and keeps the session it holds for that agent. A claim whose name a plan row holds
// records the agent of such a row, with a key or without one (`key:a`, `step:2:t`:
// migration_20261203110224_keys_test.go). A row the release before inserts names no such column
// and takes the default.
//
// This release also decodes a step's agent on a supervise start (record.SuperviseRequest.Agent),
// a key the release before does not know: it decodes strictly, so a start left queued with it would
// fail at every attempt. The way back, the last paragraph of the migration's header
// (migrations.WayBack), takes that key off each queued supervise row and leaves every other key,
// drops the function claim_agent_from_steps and the column, and deletes the version row, so the
// roll forward runs the migration again.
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
	// The release before's write of a claim names each column it writes, and session_agent is none
	// of them.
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
	exec(releaseBeforesClaim, "legion-legion-legion-209-implementer")
	exec(`update claims set session_agent = 'key:a' where token = 'legion-legion-legion-208-implementer'`)

	const start = `{"op":"start","tree":"LEGION-208","role":"implementer","generation":1,"phase":"implementing","entry":2,"task":"Build it.","agent":"key:a"}`
	// A rollback past this migration runs the way back of each migration above it first, newest
	// first: the linger removal's (20261219224228), which adds back the linger deadline the legacy
	// reviewer runs read, the children holds' (20261219223719), which adds back the columns of a
	// wait on open children the step runs read, the round counts' (20261217084908), which adds back
	// the round columns the step runs copy, the sign-off moment's (20261217084900), which drops its
	// column of step_sign_offs, the generation bounds' (20261215102522), which puts back the step
	// runs' check on step_starts, the legacy reviewer runs' (20261210084214), which deletes its
	// version row alone, then the step runs' (20261207052831), which gives claim_agent_from_steps
	// and step_starts back the shape this migration's own way back and its roll forward read.
	exec(wayBackOf(t, noLingerVersion, noLingerRelease))
	exec(wayBackOf(t, childrenHoldsVersion, childrenHoldsRelease))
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
