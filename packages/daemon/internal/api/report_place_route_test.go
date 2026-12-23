package api

// Rule 9a of the workflow core at the completion route, on the two cases where only its own-run
// check tells a report from the step its task stands at: a role reporting an earlier step of the
// same role, and an earlier run of the place the task stands at while its start there waits for its
// agent. Each drives the daemon's own routes, POST /legion/v1/handoff/complete and
// POST /legion/v1/claims/owed, over a real PostgreSQL, the workflow engine and core. Moves between
// the seeded start and the report under test go through the completion route too, so the engine
// opens, ends and holds the runs. Each refusal is held to a digest of every table of the database,
// before and after (no fact is recorded; the core runner's own clock rows alone may move), and to
// an unspent key, by sending the same completion again.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// routeRunnerTables are the workflow core runner's own rows: a subject's clock and minted effect
// id (core_subjects) and a project's obligation table (core_obligation_tables). Every apply moves
// them, a refusal's included, so refusedUnspent reports their changes field by field rather than as
// a fact recorded.
var routeRunnerTables = []string{`"public"."core_subjects"`, `"public"."core_obligation_tables"`}

type routeStep struct{ role, agent string }

type routeTask struct {
	id    string
	line  []routeStep
	at    int // the step the task stands at, running; 0 for a task that waits for its needs
	needs []string
}

type routeRun struct {
	task  string
	place int
	agent string
	entry int64
	ended bool
	// quiet leaves the run's task undelivered: its claim still serves the task delivered before.
	quiet bool
}

type routeFlow struct {
	t      *testing.T
	h      *harness
	key    string
	claims map[string]liveClaim // by agent
	roles  map[string]string    // agent -> role
}

// routePhaseOf distinguishes the built-in tester's testing phase from a custom step.
func routePhaseOf(role string) phase.Phase {
	if role == string(claim.RoleTester) {
		return phase.Testing
	}
	return phase.Step
}

// routeBuild seeds the plan, its testing roles, issue, pull request, runs and each agent's claim.
func routeBuild(t *testing.T, key string, stands phase.Phase, defined []string, tasks []routeTask, runs []routeRun) *routeFlow {
	t.Helper()
	roleDefs := make([]record.PlanRole, 0, len(defined))
	for _, role := range defined {
		roleDefs = append(roleDefs, record.PlanRole{
			Issue: key, Generation: 1, PlanVersion: 1, Role: role, Type: plan.TypeTesting, Prompt: "# Check",
		})
	}
	h, _, _ := newWorkflowHarness(t, workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps()})
	f := &routeFlow{t: t, h: h, key: key, claims: map[string]liveClaim{}, roles: map[string]string{}}
	ctx := t.Context()
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		version := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
			GivenBy: "owner", GivenAt: time.Date(2026, 12, 20, 7, 0, 0, 0, time.UTC)}
		var planned []record.PlanTask
		var steps []record.PlanStep
		for _, task := range tasks {
			row := record.PlanTask{Issue: key, Generation: 1, Task: task.id, PlanVersion: 1, BlockText: "Task " + task.id + ".",
				Needs: task.needs, State: record.TaskWaiting}
			if task.at > 0 {
				row.State, row.Place = record.TaskRunning, record.TaskPlace{Kind: record.PlaceStep, Position: task.at}
			}
			planned = append(planned, row)
			for i, step := range task.line {
				f.roles[step.agent] = step.role
				steps = append(steps, record.PlanStep{Issue: key, Generation: 1, Task: task.id, Position: i + 1, Role: step.role,
					Type: plan.TypeTesting, Agent: claim.Agent(step.agent)})
			}
		}
		records := record.NewStore()
		if err := records.PutPlan(ctx, tx, version, planned, steps); err != nil {
			return err
		}
		return records.PutPlanRoles(ctx, tx, key, version.Generation, version.Version, roleDefs)
	}); err != nil {
		t.Fatalf("seed the plan of %s: %v", key, err)
	}
	seedIssueAt(t, h, key, stands)
	// A role's own agent first: its launch opens the tree's lifecycle, which a keyed agent's claim
	// (liveClaimOnRole) needs.
	agents := make([]string, 0, len(f.roles))
	for agent := range f.roles {
		agents = append(agents, agent)
	}
	sort.Slice(agents, func(i, j int) bool {
		iOwn, jOwn := agents[i] == f.roles[agents[i]], agents[j] == f.roles[agents[j]]
		if iOwn != jOwn {
			return iOwn
		}
		return agents[i] < agents[j]
	})
	for _, agent := range agents {
		role := f.roles[agent]
		if agent == role {
			f.claims[agent] = newLiveClaim(t, h, key, claim.Role(role))
			continue
		}
		token, err := claim.AgentToken(testProject, key, claim.Agent(agent))
		if err != nil {
			t.Fatal(err)
		}
		f.claims[agent] = liveClaimOnRole(t, h, key, token, claim.Role(role))
	}
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		stored, err := records.Plan(ctx, tx, key, 1)
		if err != nil {
			return err
		}
		a, ok := stored.TaskOf("a")
		if !ok {
			return fmt.Errorf("the plan of %s holds no task a", key)
		}
		branch, err := records.AssignTaskBranch(ctx, tx, a.ID)
		if err != nil {
			return err
		}
		if err := records.PutPullRequest(ctx, tx, record.PullRequest{Issue: key, Repo: "acme/widgets", Number: 42,
			Branch: branch, HeadSHA: headSHA, State: record.PullRequestOpen, Failing: []string{}}); err != nil {
			return err
		}
		started := time.Date(2026, 12, 20, 7, 10, 0, 0, time.UTC)
		for _, r := range runs {
			task, ok := stored.TaskOf(r.task)
			if !ok {
				return fmt.Errorf("the plan of %s holds no task %s", key, r.task)
			}
			started = started.Add(time.Minute)
			when := started
			role, run := f.roles[r.agent], r
			c := f.claims[r.agent]
			opened, err := records.StartRun(ctx, tx, task.ID, record.TaskPlace{Kind: record.PlaceStep, Position: r.place}, record.RunStart{
				Claim: c.token, StartedAt: when, Entry: record.RunEntry{Entry: r.entry, Task: fmt.Sprintf("Run step %d of task %s.", r.place, r.task)},
				Record: func(ref record.StepRef) record.StepRecord {
					return record.StepRecord{ID: workflow.StepID(key, 1, ref.Place(), ref.Starts()), Task: run.task, Step: run.place,
						Kind: record.PlaceStep, Role: role, Type: string(plan.TypeTesting), Agent: string(c.token), Generation: 1, StartedAt: &when}
				},
			})
			if err != nil {
				return err
			}
			if r.ended {
				if _, _, err := records.EndRun(ctx, tx, opened.Ref, ""); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the runs of %s: %v", key, err)
	}
	for _, r := range runs {
		if !r.quiet {
			f.deliver(r.agent, r.task, r.place, r.entry)
		}
	}
	return f
}

// deliver hands agent's claim the task of its run of task's step place at entry, and starts its
// turn on it, as the start row's delivery and the agent's turn do.
func (f *routeFlow) deliver(agent, task string, place int, entry int64) {
	f.t.Helper()
	role := f.roles[agent]
	f.claims[agent].worksTask(f.t, supervise.RequestDeliver{ID: fmt.Sprintf("outbox:%s-%s-%d-%d", agent, task, place, entry),
		Task: fmt.Sprintf("Run step %d of task %s.", place, task), Phase: routePhaseOf(role), Generation: 1, Entry: entry,
		Role: claim.Role(role), PlanTask: task})
}

// standing is task's row: its state, where it stands, its pass and its wait.
func (f *routeFlow) standing(task string) string {
	f.t.Helper()
	var state, kind, wait string
	var position, pass int
	if err := f.h.store.Pool().QueryRow(f.t.Context(), `select state::text, coalesce(running_kind::text, ''), coalesce(position, 0), pass,
		coalesce(step_wait::text, '') from plan_tasks where issue = $1 and generation = 1 and task = $2`, f.key, task).Scan(&state, &kind, &position, &pass, &wait); err != nil {
		f.t.Fatalf("read task %s: %v", task, err)
	}
	return fmt.Sprintf("%s %s/%d pass=%d wait=%q", state, kind, position, pass, wait)
}

// starts is every step start of the issue: task/place entry and whether its run is open.
func (f *routeFlow) starts() string {
	f.t.Helper()
	rows, err := f.h.store.Pool().Query(f.t.Context(), `select task, place, entry, run::text from step_starts
		where issue = $1 and kind = 'step' order by task, place, entry`, f.key)
	if err != nil {
		f.t.Fatalf("read the starts of %s: %v", f.key, err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var task, run string
		var place int
		var entry int64
		if err := rows.Scan(&task, &place, &entry, &run); err != nil {
			f.t.Fatalf("read a start of %s: %v", f.key, err)
		}
		out = append(out, fmt.Sprintf("%s/%d#%d:%s", task, place, entry, run))
	}
	if err := rows.Err(); err != nil {
		f.t.Fatalf("read the starts of %s: %v", f.key, err)
	}
	return strings.Join(out, " ")
}

// openEntry is the entry of the open run at task's step place, false where none is open.
func (f *routeFlow) openEntry(task string, place int) (int64, bool) {
	f.t.Helper()
	var entry int64
	err := f.h.store.Pool().QueryRow(f.t.Context(), `select entry from step_starts
		where issue = $1 and task = $2 and kind = 'step' and place = $3 and run = 'open'`, f.key, task, place).Scan(&entry)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false
	}
	if err != nil {
		f.t.Fatalf("read the open run of %s's step %d: %v", task, place, err)
	}
	return entry, true
}

func (f *routeFlow) processed() int {
	f.t.Helper()
	var n int
	if err := f.h.store.Pool().QueryRow(f.t.Context(),
		`select count(*) from processed_events where source = 'api' and event_id like 'handoff:' || $1 || ':%'`, f.key).Scan(&n); err != nil {
		f.t.Fatalf("count the processed completions of %s: %v", f.key, err)
	}
	return n
}

// digest is a digest of each base table of the database: its row count and an md5 over its rows.
func (f *routeFlow) digest() map[string]string {
	f.t.Helper()
	ctx := f.t.Context()
	pool := f.h.store.Pool()
	rows, err := pool.Query(ctx, `select table_schema, table_name from information_schema.tables
		where table_type = 'BASE TABLE' and table_schema not in ('pg_catalog', 'information_schema') order by 1, 2`)
	if err != nil {
		f.t.Fatalf("list the tables: %v", err)
	}
	var tables [][2]string
	for rows.Next() {
		var schema, name string
		if err := rows.Scan(&schema, &name); err != nil {
			rows.Close()
			f.t.Fatalf("list the tables: %v", err)
		}
		tables = append(tables, [2]string{schema, name})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		f.t.Fatalf("list the tables: %v", err)
	}
	if len(tables) == 0 {
		f.t.Fatal("the digest found no table: it could not see a write")
	}
	out := make(map[string]string, len(tables))
	for _, table := range tables {
		ident := pgx.Identifier{table[0], table[1]}.Sanitize()
		var n int64
		var sum string
		if err := pool.QueryRow(ctx, `select count(*), coalesce(md5(string_agg(md5(x::text), ',' order by md5(x::text))), '') from `+ident+` x`).Scan(&n, &sum); err != nil {
			f.t.Fatalf("digest %s: %v", ident, err)
		}
		out[ident] = fmt.Sprintf("%d:%s", n, sum)
	}
	return out
}

// obligations is the workflow state of every project's obligation table (core_obligation_tables):
// each open obligation of its Table, element by element, each highest episode, and the outage
// state. A refused apply leaves every one of them as it was. The table's own clock and effect
// counter, and a subject's clock and minted id (core_subjects), are not here: those a refused
// apply moves, and `unwritten` logs their digest instead. A field of its zero value is left out,
// so a project whose row the apply first writes, with no obligation in it, adds no key.
func (f *routeFlow) obligations() map[string]string {
	f.t.Helper()
	out := map[string]string{}
	rows, err := f.h.store.Pool().Query(f.t.Context(), `select core, project, state::text from core_obligation_tables`)
	if err != nil {
		f.t.Fatalf("read core_obligation_tables: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var core, project, state string
		if err := rows.Scan(&core, &project, &state); err != nil {
			f.t.Fatalf("read core_obligation_tables: %v", err)
		}
		prefix := "obligations " + core + "/" + project
		var fields struct {
			Table struct {
				Entries    []json.RawMessage
				Highest    []json.RawMessage
				Outage     int64
				LastOutage int64
			}
		}
		if err := json.Unmarshal([]byte(state), &fields); err != nil {
			f.t.Fatalf("decode the obligation table of %s: %v", project, err)
		}
		for name, items := range map[string][]json.RawMessage{"entry": fields.Table.Entries, "highest": fields.Table.Highest} {
			if len(items) == 0 {
				continue
			}
			out[fmt.Sprintf("%s %s count", prefix, name)] = fmt.Sprint(len(items))
			for i, item := range items {
				out[fmt.Sprintf("%s %s[%d]", prefix, name, i)] = string(item)
			}
		}
		for name, value := range map[string]int64{"outage": fields.Table.Outage, "lastOutage": fields.Table.LastOutage} {
			if value != 0 {
				out[prefix+" "+name] = fmt.Sprint(value)
			}
		}
	}
	if err := rows.Err(); err != nil {
		f.t.Fatalf("read core_obligation_tables: %v", err)
	}
	return out
}

// routeChanged names each key whose value differs between before and after, in order.
func routeChanged(before, after map[string]string) []string {
	var out []string
	for key, value := range after {
		if old, ok := before[key]; !ok || old != value {
			out = append(out, key)
		}
	}
	for key := range before {
		if _, ok := after[key]; !ok {
			out = append(out, key)
		}
	}
	sort.Strings(out)
	return out
}

// routeDiff is each key of keys with its value before and after, each clipped, for a message.
func routeDiff(before, after map[string]string, keys []string) string {
	clip := func(s string, held bool) string {
		if !held {
			return "gone"
		}
		if len(s) > 160 {
			return s[:160] + "…"
		}
		return s
	}
	out := make([]string, 0, len(keys))
	for _, key := range keys {
		old, hadOld := before[key]
		value, has := after[key]
		out = append(out, fmt.Sprintf("%s (%s -> %s)", key, clip(old, hadOld), clip(value, has)))
	}
	return strings.Join(out, "; ")
}

// routeRecord splits the digested tables a send wrote into the two rows of the workflow core
// runner, whose clock and effect counter a refused apply legitimately moves (routeRunnerTables),
// and every other table, which a refusal leaves alone. The obligations those two rows hold are
// read field by field beside this, by obligations().
func routeRecord(changed []string) (others []string, clockMoved bool) {
	for _, c := range changed {
		if slices.Contains(routeRunnerTables, c) {
			clockMoved = true
			continue
		}
		others = append(others, c)
	}
	return others, clockMoved
}

type placedRouteAnswer struct {
	code    int
	failure Failure
	body    string
}

// complete sends agent's completion req to the completion route under a grant minted first,
// before take is called, so take sees only the completion's own writes.
func (f *routeFlow) complete(agent string, req HandoffCompleteRequest, take func()) placedRouteAnswer {
	f.t.Helper()
	req.GrantID = f.claims[agent].grant(f.t)
	if req.Summary == "" {
		req.Summary = agent + " reports " + req.Verdict
	}
	if take != nil {
		take()
	}
	recorder := f.h.complete(req)
	answer := placedRouteAnswer{code: recorder.Code, body: recorder.Body.String()}
	if answer.code != http.StatusOK {
		_ = json.Unmarshal(recorder.Body.Bytes(), &answer.failure)
	}
	return answer
}

// owes asks the owed route what agent's claim owes, and logs the answer.
func (f *routeFlow) owes(agent string) OwedResponse {
	f.t.Helper()
	owed := f.claims[agent].owed(f.t)
	f.t.Logf("owed route, %s's claim: owes=%t work=%q", agent, owed.Owes, owed.Work)
	return owed
}

func routeVerdict(verdict, commit string) HandoffCompleteRequest {
	return HandoffCompleteRequest{Verdict: verdict, Commit: commit}
}

// taken sends agent's completion and holds it to 200, one completion processed, and task a moved.
func (f *routeFlow) taken(what, agent string, req HandoffCompleteRequest) {
	f.t.Helper()
	before, processedBefore := f.standing("a"), f.processed()
	answer := f.complete(agent, req, nil)
	after, processedAfter := f.standing("a"), f.processed()
	f.t.Logf("%s: %d %s; a %s -> %s; processed %d -> %d; starts %s", what, answer.code, strings.TrimSpace(answer.body),
		before, after, processedBefore, processedAfter, f.starts())
	if answer.code != http.StatusOK || processedAfter != processedBefore+1 || after == before {
		f.t.Fatalf("%s = %d %s, a %s -> %s, processed %d -> %d; want 200, the completion processed and a moved",
			what, answer.code, answer.body, before, after, processedBefore, processedAfter)
	}
}

// refusedUnspent sends agent's completion twice and holds each answer to 409 code with words, a
// unchanged, no table of the database written but the two rows of the core runner, and, of those
// two rows, every field but the clock and the minted id a refused apply moves (routeRunnerClock):
// each open obligation and its fields, the highest episode of each kind and subject, and the outage
// state stay as they were. The first refusal spent no key, so the same completion sent again
// reaches the core and is refused again rather than answered as received, and the second send is
// held to the same. It reports each miss and goes on, so a run where the core takes the completion
// shows what it wrote.
func (f *routeFlow) refusedUnspent(what, agent string, req HandoffCompleteRequest, code, words string) {
	f.t.Helper()
	standingBefore, processedBefore := f.standing("a"), f.processed()
	var before, owedBefore map[string]string
	first := f.complete(agent, req, func() { before, owedBefore = f.digest(), f.obligations() })
	afterFirst, owedAfter := f.digest(), f.obligations()
	standingAfter, processedAfter := f.standing("a"), f.processed()
	f.t.Logf("%s: %d %s; a %s -> %s; processed %d -> %d; starts %s", what, first.code, strings.TrimSpace(first.body),
		standingBefore, standingAfter, processedBefore, processedAfter, f.starts())
	if first.code != http.StatusConflict || first.failure.Code != code || !strings.Contains(first.failure.Error, words) {
		f.t.Errorf("%s = %d %s; a %s -> %s, processed %d -> %d; want 409 %s saying %q",
			what, first.code, first.body, standingBefore, standingAfter, processedBefore, processedAfter, code, words)
	}
	f.unwritten(what, before, afterFirst, owedBefore, owedAfter)
	var mid, owedMid map[string]string
	second := f.complete(agent, req, func() { mid, owedMid = f.digest(), f.obligations() })
	afterSecond, owedAfterSecond := f.digest(), f.obligations()
	if second.code != http.StatusConflict || second.failure.Code != code {
		f.t.Errorf("%s sent again = %d %s; want the same 409 %s: a spent key is answered as received", what, second.code, second.body, code)
	}
	f.unwritten(what+" sent again", mid, afterSecond, owedMid, owedAfterSecond)
}

// unwritten holds one send to writing no table of the database but the workflow core runner's two,
// whose clock and effect counter a refused apply moves and whose change it logs, and to leaving
// every obligation of those tables as it was (obligations).
func (f *routeFlow) unwritten(what string, before, after, owedBefore, owedAfter map[string]string) {
	f.t.Helper()
	others, clockMoved := routeRecord(routeChanged(before, after))
	if len(others) > 0 {
		f.t.Errorf("%s wrote %d tables: %s", what, len(others), routeDiff(before, after, others))
	}
	if changed := routeChanged(owedBefore, owedAfter); len(changed) > 0 {
		f.t.Errorf("%s changed %d obligation field(s) a refusal leaves alone: %s",
			what, len(changed), routeDiff(owedBefore, owedAfter, changed))
	}
	if clockMoved {
		f.t.Logf("%s: the core runner's own rows moved, their obligations unchanged", what)
	}
}

func routeNotCurrentStep(role string, at int, key string) string {
	return fmt.Sprintf("the %s's completion is not of the run of step %d of task a of %s, where the task stands; this completion changed nothing: "+
		"end this turn without completing; the daemon sends you any next task itself", role, at, key)
}

// Task a of LEGION-304 walks tester, alpha, tester, the tester's two steps on one agent, and stands
// at step 3 with the tester's run of step 1 (entry 1) and alpha's of step 2 ended and the tester's
// run of step 3 (entry 2) open, its task not yet delivered: the tester's claim still serves step
// 1's task. Its report of step 1, at the head a stands on, passes the entry rule (a report behind
// its entry at the head answers for it, rule 8c), so only the place of its own run tells it from
// step 3's: refused 409 HANDOFF_NOT_CURRENT_STEP, unspent. The fault it catches is the core reading
// the report as current by the role's place on the line alone (step 3's): step 1's report closes
// step 3, which no report of step 3 ever did.
func TestATestersReportOfAnEarlierStepOfItsTaskIsRefusedUnspent(t *testing.T) {
	t.Parallel()
	const key = "LEGION-304"
	f := routeBuild(t, key, phase.Testing, []string{"alpha"}, []routeTask{
		{id: "a", line: []routeStep{{"tester", "tester"}, {"alpha", "alpha"}, {"tester", "tester"}}, at: 3},
		{id: "m", line: []routeStep{{"alpha", "alpha-m"}}, needs: []string{"a"}},
	}, []routeRun{
		{task: "a", place: 1, agent: "tester", entry: 1, ended: true},
		{task: "a", place: 2, agent: "alpha", entry: 1, ended: true},
		{task: "a", place: 3, agent: "tester", entry: 2, quiet: true},
	})
	// The claim's newest run is step 3's, whose task it has not taken, so what it owes is the entry
	// rule's to say, not this rule's: it is logged, not held.
	f.owes("tester")
	tester := f.claims["tester"]
	f.refusedUnspent("the tester's pass of its run of a's step 1 while a stands at step 3, the tester's too", "tester",
		HandoffCompleteRequest{Verdict: "pass", Commit: headSHA, Report: tester.report("test", 1)},
		"HANDOFF_NOT_CURRENT_STEP", routeNotCurrentStep("tester", 3, key))
	f.owes("tester")
	f.loggedRefusals(key, "step/3", "entry=1")
	// The rule refuses the earlier step's report and no more: the tester takes the task of its run
	// of step 3, owes that step, and its pass of that run is taken. A rule that refused every
	// step-3 completion of this claim would pass the refusal above.
	f.deliver("tester", "a", 3, 2)
	if owed := f.owes("tester"); !owed.Owes {
		t.Fatalf("the tester's claim owes nothing (%q) while it runs a's step 3, want its step", owed.Work)
	}
	f.taken("the tester's pass of its run of a's step 3", "tester",
		HandoffCompleteRequest{Verdict: "pass", Commit: headSHA, Report: tester.report("test", 2)})
}

// Task a of LEGION-305 walks tester, alpha, tester as LEGION-304's does and stands at step 3, but the
// tester's run of step 1 was started again at entry 2 and ended undelivered, and its run of step 3,
// open and undelivered, is of entry 3: the tester's claim still serves entry 1, step 1's first run.
// The core holds each place's run of its highest entry alone (record.Postgres.EntryRuns), so step 1's
// entry 2 hides entry 1 there and the core holds no run of the claim at entry 1; the route still finds
// it (record.Store.RunOfEntry) and names step 1 as the report's step. The report is refused 409
// HANDOFF_NOT_CURRENT_STEP, unspent. The fault it catches is the core reading the report at the role's
// place on the line, step 3, with the claim's newest run as its own: step 1's report closes step 3.
func TestATestersReportOfAnEarlierStepWhoseRunTheCoreDoesNotHoldIsRefusedUnspent(t *testing.T) {
	const key = "LEGION-305"
	f := routeBuild(t, key, phase.Testing, []string{"alpha"}, []routeTask{
		{id: "a", line: []routeStep{{"tester", "tester"}, {"alpha", "alpha"}, {"tester", "tester"}}, at: 3},
		{id: "m", line: []routeStep{{"alpha", "alpha-m"}}, needs: []string{"a"}},
	}, []routeRun{
		{task: "a", place: 1, agent: "tester", entry: 1, ended: true},
		{task: "a", place: 2, agent: "alpha", entry: 1, ended: true},
		{task: "a", place: 1, agent: "tester", entry: 2, ended: true, quiet: true},
		{task: "a", place: 3, agent: "tester", entry: 3, quiet: true},
	})
	f.owes("tester")
	tester := f.claims["tester"]
	f.refusedUnspent("the tester's pass of its run of a's step 1 at entry 1, which step 1's entry 2 hides from the core, while a stands at step 3",
		"tester", HandoffCompleteRequest{Verdict: "pass", Commit: headSHA, Report: tester.report("test", 1)},
		"HANDOFF_NOT_CURRENT_STEP", routeNotCurrentStep("tester", 3, key))
	f.loggedRefusals(key, "step/3", `run="a step/1#1"`, "entry=1")
	// The control: the tester takes the task of its run of step 3, owes that step, and its pass of
	// that run is taken. A rule that refused every step-3 completion of this claim would pass the
	// refusal above.
	f.deliver("tester", "a", 3, 3)
	if owed := f.owes("tester"); !owed.Owes {
		t.Fatalf("the tester's claim owes nothing (%q) while it runs a's step 3, want its step", owed.Work)
	}
	f.taken("the tester's pass of its run of a's step 3", "tester",
		HandoffCompleteRequest{Verdict: "pass", Commit: headSHA, Report: tester.report("test", 3)})
}

// Task a of LEGION-306 walks tester, alpha, tester as LEGION-304's does and stands at step 3, but a
// second agent of the tester's role, tester-2, works step 3 on its own claim, its run of entry 2
// open and delivered. The tester's claim ran step 1 at entry 1, which ended, and holds step 1's
// task with no entry, so the entry it serves is 0. The route then reads no run of a served entry and
// names the step of the claim's open or latest run, step 1, as the report's step. The report is
// judged at step 1, a step a left in the phase it stands in, and refused 409
// HANDOFF_NOT_CURRENT_STEP, unspent. The fault it catches is a route that names no step for a claim
// serving entry 0: the core then reads the report at the role's place on the line, step 3, whose
// worker is tester-2, and refuses it as another worker's (HANDOFF_NOT_THE_STEPS_WORKER).
func TestATestersReportOfAnEarlierStepWhoseClaimServesEntryZeroIsJudgedAtThatStep(t *testing.T) {
	const key = "LEGION-306"
	f := routeBuild(t, key, phase.Testing, []string{"alpha"}, []routeTask{
		{id: "a", line: []routeStep{{"tester", "tester"}, {"alpha", "alpha"}, {"tester", "tester-2"}}, at: 3},
		{id: "m", line: []routeStep{{"alpha", "alpha-m"}}, needs: []string{"a"}},
	}, []routeRun{
		{task: "a", place: 1, agent: "tester", entry: 1, ended: true, quiet: true},
		{task: "a", place: 2, agent: "alpha", entry: 1, ended: true},
		{task: "a", place: 3, agent: "tester-2", entry: 2},
	})
	f.deliver("tester", "a", 1, 0)
	f.owes("tester")
	tester := f.claims["tester"]
	f.refusedUnspent("the tester's pass of its run of a's step 1, its claim serving entry 0, while a stands at step 3, tester-2's",
		"tester", HandoffCompleteRequest{Verdict: "pass", Commit: headSHA, Report: tester.report("test", 1)},
		"HANDOFF_NOT_CURRENT_STEP", routeNotCurrentStep("tester", 3, key))
	f.loggedRefusals(key, "step/3", `run="a step/1#1"`, "entry=0")
	// The control: tester-2's pass of its run of step 3 is taken. A rule that refused every report of
	// step 3 would pass the refusal above.
	f.taken("tester-2's pass of its run of a's step 3", "tester-2",
		HandoffCompleteRequest{Verdict: "pass", Commit: headSHA, Report: f.claims["tester-2"].report("test", 2)})
}

// routeReturnFlow is LEGION-302: task a walks alpha, beta, gamma and stands at step 3, with
// alpha's run of step 1 and beta's of step 2 ended and gamma's of step 3 open; task z runs beta at
// its own step 1 on agent zAgent and has no run; m needs both. gamma's fail naming step 2, through
// the route, returns a there. Where zAgent is beta, beta's agent is busy with z, so the engine holds
// a's start at step 2 for its agent and opens no run: beta's ended run is an earlier run of the
// place a stands at and not a current one. Elsewhere the engine starts beta again at a raised entry.
func routeReturnFlow(t *testing.T, zAgent string) *routeFlow {
	t.Helper()
	const key = "LEGION-302"
	f := routeBuild(t, key, phase.Step, []string{"alpha", "beta", "gamma"}, []routeTask{
		{id: "a", line: []routeStep{{"alpha", "alpha"}, {"beta", "beta"}, {"gamma", "gamma"}}, at: 3},
		{id: "z", line: []routeStep{{"beta", zAgent}}, at: 1},
		{id: "m", line: []routeStep{{"gamma", "gamma-m"}}, needs: []string{"a", "z"}},
	}, []routeRun{
		{task: "a", place: 1, agent: "alpha", entry: 1, ended: true},
		{task: "a", place: 2, agent: "beta", entry: 1, ended: true},
		{task: "a", place: 3, agent: "gamma", entry: 1},
	})
	returnTo := 2
	req := routeVerdict("fail", headSHA)
	req.ReturnTo = &returnTo
	f.taken("gamma's fail of a's step 3 naming step 2", "gamma", req)
	return f
}

// beta reports again on its earlier run of a's step 2 after a returned there while the engine holds
// a's start there for beta's busy agent: a has no current run at step 2, so the report is refused
// 409 HANDOFF_NOT_CURRENT_STEP, unspent, and the owed route tells beta's claim it owes nothing. The
// fault it catches is the core reading the report as current because task z runs beta: a moves on
// from a step whose new run never started. The control frees beta's agent, so the engine starts beta
// again and that run's pass is taken; the boundary case, an earlier entry while the new run stands,
// is rule 8's to answer.
func TestAnEarlierRunsReportWhileItsTaskWaitsForItsAgentIsRefusedUnspent(t *testing.T) {
	t.Parallel()
	t.Run("a waits for beta's busy agent at step 2", func(t *testing.T) {
		f := routeReturnFlow(t, "beta")
		if got := f.standing("a"); !strings.HasPrefix(got, "running step/2 ") || !strings.Contains(got, `wait="agent"`) {
			t.Fatalf("scenario not built: a %s after the return, want it at step 2 waiting for its agent; starts %s", got, f.starts())
		}
		if _, open := f.openEntry("a", 2); open {
			t.Fatalf("scenario not built: a's step 2 has an open run while a waits for its agent; starts %s", f.starts())
		}
		if _, open := f.openEntry("z", 1); open {
			t.Fatalf("scenario not built: z's step 1 has an open run, so beta's claim reports z; starts %s", f.starts())
		}
		if owed := f.owes("beta"); owed.Owes {
			t.Errorf("beta's claim owes %q while a waits for its agent at step 2, want nothing", owed.Work)
		}
		f.refusedUnspent("beta's pass of its earlier run of a's step 2 while a waits for its agent there", "beta", routeVerdict("pass", headSHA),
			"HANDOFF_NOT_CURRENT_STEP", routeNotCurrentStep("beta", 2, f.key))
		f.loggedRefusals(f.key, "step/2", `run="a step/2#1"`, "entry=1")
		if owed := f.owes("beta"); owed.Owes {
			t.Errorf("beta's claim owes %q after the refusal, want nothing", owed.Work)
		}
	})
	t.Run("control: beta's agent is free, so beta runs a's step 2 again and that run's pass is taken", func(t *testing.T) {
		f := routeReturnFlow(t, "beta-z")
		entry, open := f.openEntry("a", 2)
		if !open || entry <= 1 {
			t.Fatalf("scenario not built: a's step 2 open run %d %t after the return, want a run above entry 1; a %s, starts %s",
				entry, open, f.standing("a"), f.starts())
		}
		f.deliver("beta", "a", 2, entry)
		if owed := f.owes("beta"); !owed.Owes {
			t.Fatalf("beta's claim owes nothing (%q) while it runs a's step 2 again, want its step", owed.Work)
		}
		f.taken("beta's pass of its new run of a's step 2", "beta", routeVerdict("pass", headSHA))
	})
	t.Run("boundary: beta reports its earlier entry while its new run of the same place stands", func(t *testing.T) {
		f := routeReturnFlow(t, "beta-z")
		if _, open := f.openEntry("a", 2); !open {
			t.Fatalf("scenario not built: no open run of a's step 2 after the return; starts %s", f.starts())
		}
		standingBefore := f.standing("a")
		answer := f.complete("beta", routeVerdict("pass", headSHA), nil)
		if answer.code != http.StatusConflict || f.standing("a") != standingBefore {
			t.Fatalf("beta's pass of an earlier entry = %d %s, a %s -> %s; want 409 and a unchanged",
				answer.code, answer.body, standingBefore, f.standing("a"))
		}
	})
}

// The control of the comparison the refusals above rest on: `obligations` reads each open
// obligation of a project's table, so a change of one obligation is a change the comparison names.
// It takes the obligations of a built flow, moves one obligation's deadline in the database, and
// asks the comparison what changed.
func TestTheRefusalsComparisonNamesAChangedObligation(t *testing.T) {
	t.Parallel()
	f := routeReturnFlow(t, "beta")
	before := f.obligations()
	if len(before) == 0 {
		t.Fatal("the flow left no open obligation to change: the comparison would see nothing either way")
	}
	var project, state string
	if err := f.h.store.Pool().QueryRow(t.Context(),
		`select project, state::text from core_obligation_tables order by project limit 1`).Scan(&project, &state); err != nil {
		t.Fatalf("read the obligation table: %v", err)
	}
	var fields map[string]json.RawMessage
	var table map[string]json.RawMessage
	var entries []json.RawMessage
	if err := json.Unmarshal([]byte(state), &fields); err != nil || json.Unmarshal(fields["Table"], &table) != nil ||
		json.Unmarshal(table["Entries"], &entries) != nil || len(entries) == 0 {
		t.Fatalf("the obligation table of %s holds no entry to change: %s", project, state)
	}
	var entry map[string]json.RawMessage
	if err := json.Unmarshal(entries[0], &entry); err != nil {
		t.Fatalf("read the first obligation of %s: %v", project, err)
	}
	if _, held := entry["Deadline"]; !held {
		t.Fatalf("the first obligation of %s holds no Deadline: %s", project, entries[0])
	}
	entry["Deadline"] = json.RawMessage("987654321")
	changedEntry, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	entries[0] = changedEntry
	if table["Entries"], err = json.Marshal(entries); err != nil {
		t.Fatal(err)
	}
	if fields["Table"], err = json.Marshal(table); err != nil {
		t.Fatal(err)
	}
	changed, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.h.store.Pool().Exec(t.Context(),
		`update core_obligation_tables set state = $2 where project = $1`, project, string(changed)); err != nil {
		t.Fatalf("change the first obligation of %s: %v", project, err)
	}

	after := f.obligations()
	named := routeChanged(before, after)
	if len(named) == 0 {
		t.Fatalf("the comparison named no change of the first obligation of %s; it read %d fields", project, len(after))
	}
	t.Logf("the comparison named %d field(s): %s", len(named), routeDiff(before, after, named))
}

// loggedRefusals holds the log to one completion line for each of the two sends refusedUnspent
// made, each naming the code HANDOFF_NOT_CURRENT_STEP, the issue key, task a, the place a stands at
// and each of names: the line a count of the release's refused reports reads.
func (f *routeFlow) loggedRefusals(key, place string, names ...string) {
	f.t.Helper()
	want := append([]string{`msg="api: handoff completion answered"`, "code=HANDOFF_NOT_CURRENT_STEP", "issue=" + key, "task=a",
		"place=" + place}, names...)
	if lines := f.h.serverLog.lines(want...); len(lines) != 2 {
		f.t.Errorf("the log holds %d completion lines naming %q, want 2, one for each send: %q",
			len(lines), want, f.h.serverLog.lines(`msg="api: handoff completion answered"`))
	}
}
