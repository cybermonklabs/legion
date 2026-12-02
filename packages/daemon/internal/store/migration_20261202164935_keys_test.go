package store

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// 20261202164935 records on a claim from before it, where no start the release before kept
// (step_starts) names the agent that ran on it last, the agent the issue's plan rows give its name
// last: the agent of the latest row of the name in record.Postgres.PlanStepsOf's order, leaving
// out the owner's rows and rows that hold no name, `key:<key>` where that row names a key and
// `step:<place>:<task>` where it names none. The rows here name keys as a release whose plans take
// them writes them, which a roll forward finds: on LEGION-208, key a's generation 1 row and key
// b's later generation 2 row both hold implementer, and the claim records key b. On LEGION-212, a
// row with no key holds implementer and key e's later row holds it too: the claim records key e.
// On LEGION-209, key c's row holds implementer and a later row with no key holds it too: with no
// start kept to say which ran, the claim records that agent with no key, step 1's of generation
// 2. The claim reviewer, a name only step 2's agent with no key held, records that agent.
//
// The migration writes no queued row: a daemon of the release before reads each one as that
// release wrote it, whatever project it serves. A start that makes its claim, LEGION-213's, takes
// its agent where the daemon reads it, from the same rule the migration fills the claims by
// (claim_agent_from_steps), so key f; a start of a claim that stands takes the session that claim
// records.
//
// The controls, each left as it was: the tree's architect, whose owner's rows hold no name;
// LEGION-210's tester, whose key's row holds no name, as the first form of 20261128145833 left
// every row; LEGION-211's implementer, of an issue with no rows, since an agent is its issue's own;
// and the suspend of LEGION-209's implementer, which is no start. The way back then drops the
// column and takes the agent off each start, and the roll forward records each agent again.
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
	// The queued rows of the release before: a start whose claim the start itself makes,
	// LEGION-213's, and starts and a suspend of claims that stand.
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
		"legion-legion-legion-208-architect=", "legion-legion-legion-208-implementer=key:b", "legion-legion-legion-208-reviewer=step:2:a",
		"legion-legion-legion-209-implementer=step:1:a", "legion-legion-legion-210-tester=", "legion-legion-legion-211-implementer=",
		"legion-legion-legion-212-implementer=key:e",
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
		if got := rowsAsText(t, st, `select coalesce(claim_agent_from_steps('LEGION-213', 'legion-legion-legion-213-implementer'), '')`); !slices.Equal(got, []string{"key:f"}) {
			t.Fatalf("the agent the steps give LEGION-213's start %s = %q, want key:f", when, got)
		}
		agent, err := ClaimAgentFromSteps(ctx, st.Pool(), "LEGION-213", "legion-legion-legion-213-implementer")
		if err != nil || agent != "key:f" {
			t.Fatalf("the store's read of the agent the steps give LEGION-213's start %s = %q, %v; want key:f", when, agent, err)
		}
	}

	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the agent of a claim's session: %v", err)
	}
	recorded("after the migration")

	// A start that names its step's agent carries a key the release before does not decode: the
	// way back takes that key off it and leaves every other key as it was.
	const agentStart = `{"op":"start","tree":"LEGION-208","role":"implementer","claim":"legion-legion-legion-208-implementer","generation":1,"phase":"implementing","entry":2,"task":"Build it.","agent":"key:b"}`
	var agentRow int64
	if err := st.Pool().QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token)
		values ('supervise', 'LEGION-208', $1, 0, now(), '', '') returning id`, agentStart).Scan(&agentRow); err != nil {
		t.Fatalf("queue a start that names its agent: %v", err)
	}
	exec(wayBackOf(t, claimSessionAgentVersion, claimSessionAgentRelease))
	var stripped bool
	if err := st.Pool().QueryRow(ctx, `select payload = $1::jsonb - 'agent' from outbox where id = $2`, agentStart, agentRow).Scan(&stripped); err != nil {
		t.Fatalf("read the start that named its agent after the way back: %v", err)
	}
	if !stripped {
		t.Fatalf("the start that named its agent after the way back = %s, want it without the key agent and with every other key", agentStart)
	}
	exec(`delete from outbox where id = $1`, agentRow)
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("roll forward: %v", err)
	}
	recorded("after the roll forward")
}

// A new agent with no key that a later version gives the name of a claim from before the upgrade
// starts in a session of its own, even where every row that named the claim's agent is gone. The
// issue's generation 1, `implementer:a reviewer`, ran key a's agent on the claim implementer, and
// its generation 2, `implementer reviewer`, gave the name implementer to the agent with no key of
// step 1, which ran on that claim after key a's agent. After the upgrade a new owner's run deletes
// both plans (workflow's passOverEarlierOwners), and a later version of its plan, `planner
// implementer reviewer`, given after that deletion, is named from the rows that stand then
// (workflow's versionRefusal reads PlanStepsOf), which hold no row of the name: it gives
// implementer to a new agent with no key, the agent of step 2. (The run's first step,
// planFirstStep, reads the rows before it deletes them, so its own steps would still find
// generation 2's row; the test drives the later version.) That agent's start must find the
// claim's session another agent's (supervise.Claim.SessionOfAnotherAgent), so it starts a
// session of its own rather than the conversation the claim holds. The control: the agent of
// generation 2's step 1, which the rows gave the name last, finds the session its own.
func TestANewAgentGivenTheNameOfAClaimFromBeforeTheUpgradeStartsASessionOfItsOwn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := emptyStore(t)
	migrateThrough(t, st, claimSessionAgentVersion-1)
	seedPlanSteps(t, st, "LEGION-208", 1, [2]string{"implementer", "a"}, [2]string{"reviewer", ""})
	seedPlanSteps(t, st, "LEGION-208", 2, [2]string{"implementer", ""}, [2]string{"reviewer", ""})
	for _, statement := range []string{
		`update plan_steps set agent = role`,
		`insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak)
			values ('legion-legion-legion-208-implementer', 'legion', 'LEGION-208', 'LEGION-208', 'implementer', 2,
			'ses_implementer', '', 'idle', 0, 0, 0, 0)`,
	} {
		if _, err := st.Pool().Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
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
		named = record.NameAgents(earlier, []record.PlanStep{
			{Issue: "LEGION-208", Generation: 3, Task: "a", Position: 1, Role: "planner"},
			{Issue: "LEGION-208", Generation: 3, Task: "a", Position: 2, Role: "implementer"},
			{Issue: "LEGION-208", Generation: 3, Task: "a", Position: 3, Role: "reviewer"},
		}, nil)
		return nil
	}); err != nil {
		t.Fatalf("delete the earlier owner's plans and name the new one: %v", err)
	}
	if named[1].Agent != "implementer" {
		t.Fatalf("the new plan's step 2 is named %q, want implementer, the name no row holds now", named[1].Agent)
	}
	held := supervise.Claim{SessionAgent: sessionAgentOfToken(t, st, "legion-legion-legion-208-implementer")}
	if newcomer := named[1].PlanAgent().ID(); !held.SessionOfAnotherAgent(newcomer) {
		t.Errorf("the claim implementer records the agent %q of its session, so the start of %s, a new agent with no key, "+
			"takes that session, want it to start a session of its own", held.SessionAgent, newcomer)
	}
	if lastNamed := plan.AgentOf("a", 1, plan.Step{Role: "implementer"}).ID(); held.SessionOfAnotherAgent(lastNamed) {
		t.Errorf("the claim implementer records the agent %q of its session, so the start of %s, the agent the rows gave the "+
			"name last, leaves its own session, want it to keep it", held.SessionAgent, lastNamed)
	}
}

// sessionAgentOfToken is the agent whose session the stored claim token holds (claims.session_agent).
func sessionAgentOfToken(t *testing.T, st *Store, token string) plan.AgentID {
	t.Helper()
	got := rowsAsText(t, st, `select session_agent from claims where token = '`+token+`'`)
	if len(got) != 1 {
		t.Fatalf("the claims %s = %q, want one", token, got)
	}
	return plan.AgentID(got[0])
}

// A claim from before the upgrade records the agent that ran on it last, where the start the release
// before kept for it (step_starts: the claim's token, the place, the moment and the start's record,
// which names its generation) shows which, rather than the agent the plan's rows name last, which
// may not have started. On each issue generation 1, `implementer:c`, ran key c's agent on the
// claim implementer, and generation 2, `implementer`, gave the name implementer to the agent with
// no key of step 1.
//
// On LEGION-301 that agent had not started at the upgrade: the claim's latest start is
// generation 1's, so the claim records key c. Key c, named again by a later version, resumes its
// own session, and the agent with no key starts a session of its own. The fault: the claim
// recorded the agent with no key (`step:1:a`), so key c's return started a fresh session and the
// agent with no key would have taken key c's conversation.
//
// The controls: on LEGION-302 the latest start is generation 2's, so the claim records the agent
// with no key; on LEGION-303 no start was kept, so the claim records the agent the rows name last,
// the agent with no key too; on LEGION-304 the claim's latest start is at a place whose row now
// holds another name, so that start names no agent the rows still show, and the claim records the
// agent the rows name last rather than an older start's.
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
		"legion-legion-legion-301-implementer=key:c", "legion-legion-legion-302-implementer=step:1:a",
		"legion-legion-legion-303-implementer=step:1:a", "legion-legion-legion-304-implementer=step:1:a",
	}
	if got := rowsAsText(t, st, `select concat(token, '=', session_agent) from claims order by token`); !slices.Equal(got, want) {
		t.Fatalf("the claims after the migration = %q, want %q", got, want)
	}
}
