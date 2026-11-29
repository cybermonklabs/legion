package store

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// planStepLeaveSessionDroppedVersion is the version of the migration this file tests, so the test
// can migrate through everything before it whatever lands beside it.
const planStepLeaveSessionDroppedVersion = 20261129060709

// planStepLeaveSessionDroppedRelease names the release whose way back the migration's header
// carries, as a failure to read that block names it.
const planStepLeaveSessionDroppedRelease = "the release that drops the session a step's agent leaves"

// 20261129060709 drops plan_steps.leave_session, which the release before writes on a default step
// whose agent took a name a key's agent held, and keeps every row of the table. It takes the key
// `leaveSession` off each queued supervise row that carries it, a key this release does not know and
// decodes strictly, so the start would fail its decode at every attempt: the start names the agent
// of the step whose row holds that session, here the tester's (`step:2:a`), keeps every other key
// and decodes after it (TestTheDropCarriesTheSessionAStepLeavesIntoItsClaimAndItsStart holds what
// the migration carries). A start without the key, and a row of another kind that carries one, are
// left as they were. A database that ran 20261128145833 in its first form holds no such column, and
// the drop passes over it: the migration runs over that database in
// TestTheStepAgentMigrationsFirstFormLeavesItsRowsUnnamedAfterTheUpgrade.
//
// The way back, the last paragraph of the migration's header (migrations.WayBack), adds the column
// again, at the empty string on every row, which the release before's plan writes name, and deletes
// the version row, so the roll forward runs the migration again and drops the column once more.
func TestTheSessionAStepLeavesIsDroppedAndTheWayBackAddsItsColumnAgain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, planStepLeaveSessionDroppedVersion-1)
	exec := func(statement string) {
		t.Helper()
		if _, err := store.Pool().Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	column := func() []string {
		t.Helper()
		return rowsAsText(t, store, `select column_name::text from information_schema.columns
			where table_name = 'plan_steps' and column_name = 'leave_session'`)
	}
	// The tester's step as an earlier build wrote it, with the session of key k's agent to leave.
	seedPlanSteps(t, store, "LEGION-208", 1, [2]string{"implementer", "k"}, [2]string{"tester", ""})
	exec(`update plan_steps set leave_session = 'ses-key-k' where role = 'tester'`)

	const leaving = `{"op":"start","tree":"LEGION-208","role":"tester","generation":1,"phase":"testing","entry":2,"task":"Test it.","leaveSession":"ses-key-k"}`
	const plain = `{"op":"start","tree":"LEGION-208","role":"implementer","generation":1}`
	const notice = `{"kind":"task-stopped","role":"tester","leaveSession":"ses-key-k"}`
	if _, err := record.DecodeOutboxPayload(record.OutboxRow{Kind: record.OutboxKindSupervise, Payload: []byte(leaving)}); err == nil ||
		!strings.Contains(err.Error(), `unknown field "leaveSession"`) {
		t.Fatalf("this release decoding a start that names leaveSession = %v, want the strict decode's refusal of the key", err)
	}
	ids := map[string]int64{}
	for _, row := range []struct{ kind, payload string }{{"supervise", leaving}, {"supervise", plain}, {"notice", notice}} {
		var id int64
		if err := store.Pool().QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token)
			values ($1, 'LEGION-208', $2, 0, now(), '', '') returning id`, row.kind, row.payload).Scan(&id); err != nil {
			t.Fatalf("queue the %s row %s: %v", row.kind, row.payload, err)
		}
		ids[row.payload] = id
	}
	payloadOf := func(queued string) []byte {
		t.Helper()
		var payload []byte
		if err := store.Pool().QueryRow(ctx, `select payload from outbox where id = $1`, ids[queued]).Scan(&payload); err != nil {
			t.Fatalf("read the row queued as %s: %v", queued, err)
		}
		return payload
	}
	keysOf := func(payload []byte) map[string]any {
		t.Helper()
		var keys map[string]any
		if err := json.Unmarshal(payload, &keys); err != nil {
			t.Fatalf("decode %s: %v", payload, err)
		}
		return keys
	}

	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the drop of the session a step leaves: %v", err)
	}
	if got := column(); len(got) != 0 {
		t.Fatalf("the columns of plan_steps after the migration hold %v, want no leave_session", got)
	}
	if got := rowsAsText(t, store, `select count(*)::text from plan_steps where issue = 'LEGION-208'`); !reflect.DeepEqual(got, []string{"2"}) {
		t.Fatalf("plan_steps after the migration holds %v rows, want both steps kept", got)
	}
	before, stripped := keysOf([]byte(leaving)), payloadOf(leaving)
	delete(before, "leaveSession")
	before["agent"] = "step:2:a"
	if after := keysOf(stripped); !reflect.DeepEqual(before, after) {
		t.Fatalf("the start after the migration = %v, want %v: leaveSession taken off, the agent of its step named and every other key kept", after, before)
	}
	if _, err := record.DecodeOutboxPayload(record.OutboxRow{ID: ids[leaving], Kind: record.OutboxKindSupervise, Payload: stripped}); err != nil {
		t.Fatalf("this release decoding the start after the migration: %v", err)
	}
	if after, queued := keysOf(payloadOf(plain)), keysOf([]byte(plain)); !reflect.DeepEqual(after, queued) {
		t.Fatalf("the start without the key after the migration = %v, want it as it was queued, %v", after, queued)
	}
	if !jsonHas(t, string(payloadOf(notice)), "leaveSession") {
		t.Fatalf("the notice after the migration = %s, want it as it was: the migration takes the key off supervise rows alone", payloadOf(notice))
	}

	exec(wayBackOf(t, planStepLeaveSessionDroppedVersion, planStepLeaveSessionDroppedRelease))
	if got := rowsAsText(t, store, `select leave_session from plan_steps where issue = 'LEGION-208' order by position`); !reflect.DeepEqual(got, []string{"", ""}) {
		t.Fatalf("leave_session after the way back = %q, want the column back at the empty string on both steps", got)
	}
	// The release before's write of a step names the column.
	exec(`insert into plan_steps (issue, generation, task, position, role, type, agent_key, agent, leave_session)
		values ('LEGION-208', 1, 'a', 3, 'reviewer', 'review', '', 'reviewer', '')`)
	if got := rowsAsText(t, store, `select count(*)::text from schema_version where version = 20261129060709`); !reflect.DeepEqual(got, []string{"0"}) {
		t.Fatalf("the version rows of the migration after the way back = %v, want none", got)
	}

	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("roll forward: %v", err)
	}
	if got := column(); len(got) != 0 {
		t.Fatalf("the columns of plan_steps after the roll forward hold %v, want no leave_session", got)
	}
	if got := rowsAsText(t, store, `select count(*)::text from plan_steps where issue = 'LEGION-208'`); !reflect.DeepEqual(got, []string{"3"}) {
		t.Fatalf("plan_steps after the roll forward holds %v rows, want the three steps kept", got)
	}
}

// The release before gives the agent of a default step with no key the name a key's agent held in
// an earlier generation, and gives that step the session the name's claim recorded then, the key's,
// to leave (workflow's leaveKeySessions at 3d609a87d27f): the step's row holds it as leave_session,
// every start of the step's agent carries it as the key leaveSession and names no agent, and the
// claim leaves it at that start where it still records it. This release starts a claim in a new
// session only where the claim records another agent than the start names
// (supervise.Claim.SessionOfAnotherAgent), so before the drop the migration carries the leave into
// what this release reads: a claim that records the session a row holds records the agent of the
// key that held the name (`key:k`), and the start names the agent of its step (`step:1:default`).
// On each issue, generation 1, `implementer:k`, named key k's agent implementer, and generation 2's
// default steps gave implementer to the agent of their step 1, whose start the release before
// queued. LEGION-208's claim records what 20261128190001's fill gives it, that step's agent;
// LEGION-209's records none, as a claim made after the fill does. The fault: the start names no
// agent, the claim records the step's agent or none, and the start resumes the key's session.
//
// The controls: LEGION-210's claim records another session than its step's row holds, the one it
// took when it left the key's, and keeps the agent it records; and a start that carries no
// leaveSession keeps every key it has and names no agent.
func TestTheDropCarriesTheSessionAStepLeavesIntoItsClaimAndItsStart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, planStepLeaveSessionDroppedVersion-1)
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := store.Pool().Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	const keysSession = "ses-key-k"
	const stepsAgent, keysAgent plan.AgentID = "step:1:default", "key:k"
	tokenOf := func(issue string) string { return "legion-legion-" + strings.ToLower(issue) + "-implementer" }
	for _, c := range []struct{ issue, session, agent string }{
		{"LEGION-208", keysSession, string(stepsAgent)}, {"LEGION-209", keysSession, ""}, {"LEGION-210", "ses-own", string(stepsAgent)},
	} {
		seedPlanSteps(t, store, c.issue, 1, [2]string{"implementer", "k"})
		seedDefaultSteps(t, store, c.issue, 2, "implementer", "reviewer")
		exec(`insert into plan_key_names (issue, name, agent_key, generation) values ($1, 'implementer', 'k', 1)`, c.issue)
		exec(`insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak, session_agent)
			values ($1, 'legion', $2, $2, 'implementer', 2, $3, '', 'idle', 0, 0, 0, 0, $4)`, tokenOf(c.issue), c.issue, c.session, c.agent)
	}
	exec(`update plan_steps set agent = role`)
	exec(`update plan_steps set leave_session = $1 where generation = 2 and role = 'implementer'`, keysSession)

	leaving := func(issue string) string {
		return `{"op":"start","tree":"` + issue + `","role":"implementer","generation":2,"phase":"implementing","entry":2,"task":"Build it.","leaveSession":"` +
			keysSession + `"}`
	}
	const plain = `{"op":"start","tree":"LEGION-208","role":"reviewer","generation":2,"phase":"reviewing","entry":3,"task":"Review it."}`
	ids := map[string]int64{}
	for _, row := range []struct{ issue, payload string }{{"LEGION-208", leaving("LEGION-208")}, {"LEGION-209", leaving("LEGION-209")}, {"LEGION-208", plain}} {
		var id int64
		if err := store.Pool().QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token)
			values ('supervise', $1, $2, 0, now(), '', '') returning id`, row.issue, row.payload).Scan(&id); err != nil {
			t.Fatalf("queue the start %s: %v", row.payload, err)
		}
		ids[row.payload] = id
	}
	payloadOf := func(queued string) []byte {
		t.Helper()
		var payload []byte
		if err := store.Pool().QueryRow(ctx, `select payload from outbox where id = $1`, ids[queued]).Scan(&payload); err != nil {
			t.Fatalf("read the start queued as %s: %v", queued, err)
		}
		return payload
	}
	keysOf := func(payload []byte) map[string]any {
		t.Helper()
		var keys map[string]any
		if err := json.Unmarshal(payload, &keys); err != nil {
			t.Fatalf("decode %s: %v", payload, err)
		}
		return keys
	}

	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the drop of the session a step leaves: %v", err)
	}
	for _, issue := range []string{"LEGION-208", "LEGION-209"} {
		queued := leaving(issue)
		payload := payloadOf(queued)
		decoded, err := record.DecodeOutboxPayload(record.OutboxRow{ID: ids[queued], Kind: record.OutboxKindSupervise, Payload: payload})
		if err != nil {
			t.Fatalf("this release decoding %s's start after the migration: %v", issue, err)
		}
		agent := decoded.(record.SuperviseRequest).Agent
		if agent != stepsAgent {
			t.Errorf("%s's start after the migration names the agent %q, want %s, the agent of the step whose row holds the session it leaves", issue, agent, stepsAgent)
		}
		want := keysOf([]byte(queued))
		delete(want, "leaveSession")
		want["agent"] = string(stepsAgent)
		if got := keysOf(payload); !reflect.DeepEqual(got, want) {
			t.Errorf("%s's start after the migration = %v, want %v: leaveSession taken off, the step's agent named and every other key kept", issue, got, want)
		}
		held := supervise.Claim{Session: keysSession, SessionAgent: sessionAgentOfToken(t, store, tokenOf(issue))}
		if held.SessionAgent != keysAgent {
			t.Errorf("%s's claim after the migration records the agent %q of its session, want %s, the key that held its name", issue, held.SessionAgent, keysAgent)
		}
		if !held.SessionOfAnotherAgent(agent) {
			t.Errorf("%s's claim records the agent %q of the session %s, so the start of %q resumes key k's session, want it to start a session of its own",
				issue, held.SessionAgent, keysSession, agent)
		}
	}
	if got := sessionAgentOfToken(t, store, tokenOf("LEGION-210")); got != stepsAgent {
		t.Errorf("LEGION-210's claim, whose session is no step's to leave, records the agent %q after the migration, want %s as it was", got, stepsAgent)
	}
	if got, queued := keysOf(payloadOf(plain)), keysOf([]byte(plain)); !reflect.DeepEqual(got, queued) {
		t.Errorf("the start without leaveSession after the migration = %v, want it as it was queued, %v", got, queued)
	}
}

// seedDefaultSteps writes the plan of issue at generation as the release before writes the
// project's default steps (workflow's defaultRows): version 0, of the source default, with no
// document and no giver, its one task default, which runs the steps by default, and a step of each
// of roles in turn, with no key and no name.
func seedDefaultSteps(t *testing.T, store *Store, issue string, generation int, roles ...string) {
	t.Helper()
	ctx := context.Background()
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := store.Pool().Exec(ctx, statement, args...); err != nil {
			t.Fatalf("seed the default steps of %s at generation %d, %s: %v", issue, generation, statement, err)
		}
	}
	exec(`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		values ($1, $2, 0, 'default', '', '', now())`, issue, generation)
	exec(`insert into plan_tasks (issue, generation, task, plan_version, block_text, steps_by_default, state)
		values ($1, $2, 'default', 0, 'The project''s default steps.', true, 'waiting')`, issue, generation)
	for i, role := range roles {
		exec(`insert into plan_steps (issue, generation, task, position, role, type)
			values ($1, $2, 'default', $3, $4, 'implementation')`, issue, generation, i+1, role)
	}
}
