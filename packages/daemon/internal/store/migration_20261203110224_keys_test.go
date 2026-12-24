package store

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestTheSessionAgentMigrationRecordsTheAgentTheRowsGiveAClaimsNameLast(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := emptyStore(t)
	migrateThrough(t, st, claimSessionAgentVersion-1)
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	seedPlanSteps(t, st, "LEGION-208", 1, [2]string{"implementer", "a"}, [2]string{"reviewer", ""}, [2]string{"acceptance", "owner"})
	seedPlanSteps(t, st, "LEGION-208", 2, [2]string{"implementer", "b"})
	seedPlanSteps(t, st, "LEGION-209", 1, [2]string{"implementer", "c"})
	seedPlanSteps(t, st, "LEGION-209", 2, [2]string{"implementer", ""})
	seedPlanSteps(t, st, "LEGION-212", 1, [2]string{"implementer", ""})
	seedPlanSteps(t, st, "LEGION-212", 2, [2]string{"implementer", "e"})
	seedPlanSteps(t, st, "LEGION-210", 1, [2]string{"tester", "d"})
	seedPlanSteps(t, st, "LEGION-213", 1, [2]string{"implementer", "f"})
	exec(`update plan_steps set agent = role where agent_key <> 'owner' and issue <> 'LEGION-210'`)
	const releaseBeforesClaim = `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, 'legion', $2, $2, $3, 1, 'ses', '', 'idle', 0, 0, 0, 0)`
	for _, c := range [][3]string{
		{"legion-legion-legion-208-architect", "LEGION-208", "architect"},
		{"legion-legion-legion-208-implementer", "LEGION-208", "implementer"},
		{"legion-legion-legion-208-reviewer", "LEGION-208", "reviewer"},
		{"legion-legion-legion-209-implementer", "LEGION-209", "implementer"},
		{"legion-legion-legion-210-tester", "LEGION-210", "tester"},
		{"legion-legion-legion-211-implementer", "LEGION-211", "implementer"},
		{"legion-legion-legion-212-implementer", "LEGION-212", "implementer"},
	} {
		exec(releaseBeforesClaim, c[0], c[1], c[2])
	}
	const keyStart = `{"op":"start","tree":"LEGION-213","role":"implementer","claim":"legion-legion-legion-213-implementer","generation":1,"phase":"implementing","entry":1,"task":"Build it."}`
	for _, row := range [][2]string{
		{"LEGION-213", keyStart},
		{"LEGION-208", `{"op":"start","tree":"LEGION-208","role":"implementer","claim":"legion-legion-legion-208-implementer","generation":1,"phase":"implementing","entry":1,"task":"Build it."}`},
		{"LEGION-209", `{"op":"start","tree":"LEGION-209","role":"implementer","claim":"legion-legion-legion-209-implementer","generation":1,"phase":"implementing","entry":1,"task":"Build it."}`},
		{"LEGION-209", `{"op":"suspend","tree":"LEGION-209","role":"implementer","claim":"legion-legion-legion-209-implementer","generation":1}`},
		{"LEGION-208", `{"op":"start","tree":"LEGION-208","role":"reviewer","claim":"legion-legion-legion-208-reviewer","generation":1,"phase":"reviewing","entry":1,"task":"Review it."}`},
	} {
		exec(`insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token)
			values ('supervise', $1, $2, 0, now(), '', '')`, row[0], row[1])
	}
	wantClaims := []string{
		"legion-legion-legion-208-architect=",
		"legion-legion-legion-208-implementer=" + string(plan.Agent{Key: "b"}.ID()),
		"legion-legion-legion-208-reviewer=" + string(plan.Agent{Task: "a", Place: 2}.ID()),
		"legion-legion-legion-209-implementer=" + string(plan.Agent{Task: "a", Place: 1}.ID()),
		"legion-legion-legion-210-tester=", "legion-legion-legion-211-implementer=",
		"legion-legion-legion-212-implementer=" + string(plan.Agent{Key: "e"}.ID()),
	}
	payloads := rowsAsText(t, st, `select payload::text from outbox order by id`)
	recorded := func(when string) {
		t.Helper()
		if got := rowsAsText(t, st, `select concat(token, '=', session_agent) from claims order by token`); !slices.Equal(got, wantClaims) {
			t.Fatalf("the claims %s = %q, want %q", when, got, wantClaims)
		}
		if got := rowsAsText(t, st, `select payload::text from outbox order by id`); !slices.Equal(got, payloads) {
			t.Fatalf("the queued supervise rows %s = %q, want each as the release before wrote it, %q", when, got, payloads)
		}
		wantF := plan.Agent{Key: "f"}.ID()
		if got := rowsAsText(t, st, `select coalesce(claim_agent_from_steps('LEGION-213', 'legion-legion-legion-213-implementer'), '')`); !slices.Equal(got, []string{string(wantF)}) {
			t.Fatalf("the agent the steps give LEGION-213's start %s = %q, want %q", when, got, wantF)
		}
		agent, err := ClaimAgentFromSteps(ctx, st.Pool(), "LEGION-213", "legion-legion-legion-213-implementer")
		if err != nil || agent != wantF {
			t.Fatalf("the store's read of the agent the steps give LEGION-213's start %s = %q, %v; want %q", when, agent, err, wantF)
		}
	}

	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the agent of a claim's session: %v", err)
	}
	recorded("after the migration")

	rollBackRunEpoch(t, st)
	exec(wayBackOf(t, noRoundCountVersion, noRoundCountRelease))
	exec(wayBackOf(t, signOffTimeVersion, signOffTimeRelease))
	exec(wayBackOf(t, generationBoundsVersion, generationBoundsRelease))
	exec(wayBackOf(t, legacyReviewerRunsVersion, legacyReviewerRunsRelease))
	exec(wayBackOf(t, stepRunsVersion, stepRunsRelease))
	exec(wayBackOf(t, claimSessionAgentVersion, claimSessionAgentRelease))
	if applied, err := st.Migrate(ctx); err != nil || applied != 8 {
		t.Fatalf("roll forward: applied %d migrations, %v; want eight", applied, err)
	}
	recorded("after the roll forward")
}

func TestANewAgentGivenTheNameOfAClaimFromBeforeTheUpgradeStartsASessionOfItsOwn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := emptyStore(t)
	migrateThrough(t, st, claimSessionAgentVersion-1)
	seedPlanSteps(t, st, "LEGION-208", 1, [2]string{"implementer", "a"}, [2]string{"reviewer", ""})
	seedPlanSteps(t, st, "LEGION-208", 2, [2]string{"implementer", ""}, [2]string{"reviewer", ""})
	execAll(t, st,
		`update plan_steps set agent = role`,
		`insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak)
			values ('legion-legion-legion-208-implementer', 'legion', 'LEGION-208', 'LEGION-208', 'implementer', 2,
			'ses_implementer', '', 'idle', 0, 0, 0, 0)`)
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the agent of a claim's session: %v", err)
	}

	records := record.NewStore()
	var named []record.PlanStep
	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		for _, generation := range []uint64{1, 2} {
			if err := records.DeletePlan(ctx, tx, "LEGION-208", generation); err != nil {
				return err
			}
		}
		earlier, err := records.PlanStepsOf(ctx, tx, "LEGION-208")
		if err != nil {
			return err
		}
		named = record.NameAgents(earlier, nil, nil, []record.PlanStep{
			{Issue: "LEGION-208", Generation: 3, Task: "a", Position: 1, Role: "planner"},
			{Issue: "LEGION-208", Generation: 3, Task: "a", Position: 2, Role: "implementer"},
			{Issue: "LEGION-208", Generation: 3, Task: "a", Position: 3, Role: "reviewer"},
		})
		return nil
	}); err != nil {
		t.Fatalf("delete the earlier owner's plans and name the new one: %v", err)
	}
	if named[1].Agent != "implementer" {
		t.Fatalf("the new plan's step 2 is named %q, want implementer, the name no row holds now", named[1].Agent)
	}
	held := onlyClaim(t, st)
	if newcomer := named[1].PlanAgent().ID(); !held.SessionOfAnotherAgent(newcomer) {
		t.Errorf("the claim implementer records the agent %q of its session, so the start of %s, a new agent with no key, "+
			"takes that session, want it to start a session of its own", held.SessionAgent, newcomer)
	}
	if lastNamed := plan.AgentOf("a", 1, plan.Step{Role: "implementer"}).ID(); held.SessionOfAnotherAgent(lastNamed) {
		t.Errorf("the claim implementer records the agent %q of its session, so the start of %s, the agent the rows gave the "+
			"name last, leaves its own session, want it to keep it", held.SessionAgent, lastNamed)
	}
}

func TestTheSessionAgentMigrationRecordsTheAgentThatRanLastOnAClaim(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := emptyStore(t)
	migrateThrough(t, st, claimSessionAgentVersion-1)
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	started := func(issue string, place int, generation int, at string) {
		t.Helper()
		token := "legion-legion-" + strings.ToLower(issue) + "-implementer"
		exec(`insert into step_starts (issue, task, kind, place, starts, agent, started_at, run, record)
			values ($1, 'a', 'step', $2::int, 1, $3::text, $4::text::timestamptz, 'ended', jsonb_build_object('task', 'a', 'step', $2::int, 'kind', 'step', 'agent', $3::text, 'generation', $5::int))`,
			issue, place, token, at, generation)
	}
	for _, issue := range []string{"LEGION-301", "LEGION-302", "LEGION-303", "LEGION-304"} {
		first := [][2]string{{"implementer", "c"}}
		if issue == "LEGION-304" {
			first = append(first, [2]string{"reviewer", ""})
		}
		seedPlanSteps(t, st, issue, 1, first...)
		seedPlanSteps(t, st, issue, 2, [2]string{"implementer", ""})
		exec(`insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak)
			values ($1, 'legion', $2, $2, 'implementer', 2, 'ses', '', 'idle', 0, 0, 0, 0)`,
			"legion-legion-"+strings.ToLower(issue)+"-implementer", issue)
	}
	exec(`update plan_steps set agent = role`)
	started("LEGION-301", 1, 1, "2026-11-20T10:00:00Z")
	started("LEGION-302", 1, 2, "2026-11-20T10:00:00Z")
	started("LEGION-304", 1, 1, "2026-11-20T10:00:00Z")
	started("LEGION-304", 2, 1, "2026-11-20T11:00:00Z")

	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the agent of a claim's session: %v", err)
	}
	want := []string{
		"legion-legion-legion-301-implementer=" + string(plan.Agent{Key: "c"}.ID()),
		"legion-legion-legion-302-implementer=" + string(plan.Agent{Task: "a", Place: 1}.ID()),
		"legion-legion-legion-303-implementer=" + string(plan.Agent{Task: "a", Place: 1}.ID()),
		"legion-legion-legion-304-implementer=" + string(plan.Agent{Task: "a", Place: 1}.ID()),
	}
	if got := rowsAsText(t, st, `select concat(token, '=', session_agent) from claims order by token`); !slices.Equal(got, want) {
		t.Fatalf("the claims after the migration = %q, want %q", got, want)
	}
}
