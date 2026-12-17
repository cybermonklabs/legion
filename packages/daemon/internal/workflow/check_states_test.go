package workflow

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/checkstatetest"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// applyStates applies one check.state_changed event of issue at head of repo for each of states,
// the first at serial and each next one at the serial after, through intake.ApplyFact and engine,
// as the live consumer applies a fact (checkstatetest.Apply), never a write to the store.
func applyStates(t *testing.T, pool *pgxpool.Pool, engine *Engine, issue, repo, head string, serial int64, states ...intake.DispatchCheckState) {
	t.Helper()
	checkstatetest.Apply(t, pool, issue, repo, head, serial, states, engine, admissionStub{})
}

// testedAs applies, ahead of a tester's completion of issue's testing that names no serial, the
// state event that decides that completion's move (testedFact), through intake.ApplyFact and
// engine.
func testedAs(t *testing.T, pool *pgxpool.Pool, engine *Engine, issue, head string, passes bool) {
	t.Helper()
	checkstatetest.ApplyTested(t, pool, issue, statesRepo, head, passes, engine, admissionStub{})
}

// testedFact is the state event that decides a tester's completion of issue's testing, decoded,
// and its event id (checkstatetest.Tested): k1, the head's one check, yes from the tester where
// passes, and no for a fail where not, at head, on statesRepo where issue has no pull request. A
// test that applies its facts through a function of its own applies this one there too.
func testedFact(t *testing.T, pool *pgxpool.Pool, issue, head string, passes bool) (intake.DispatchCheckState, string) {
	t.Helper()
	return checkstatetest.Tested(t, pool, issue, statesRepo, head, passes)
}

// stateOf is check's state with reason, from roles.
func stateOf(check, state, reason string, roles ...string) intake.DispatchCheckState {
	return intake.DispatchCheckState{Check: check, State: state, Reason: reason, Roles: roles}
}

// passOf is check's state yes, from roles.
func passOf(check string, roles ...string) intake.DispatchCheckState {
	return stateOf(check, "yes", "", roles...)
}

// ofSet is state carrying checks as its head's set.
func ofSet(state intake.DispatchCheckState, checks ...string) intake.DispatchCheckState {
	state.Checks = checks
	return state
}

// inCI is state of a check CI proves, with its run's case.
func inCI(state intake.DispatchCheckState, ciCase string) intake.DispatchCheckState {
	state.CICase = ciCase
	return state
}

// statesRig is the rig's issue at a phase (seedAt), with its pull request #42 open at headOne
// and the tester's claim on its row, the claim of the tester's step (wakeTokenOf), and the engine
// every fact of the test applies through, which logs as JSON into logged (lines).
type statesRig struct {
	t      *testing.T
	pool   *pgxpool.Pool
	engine *Engine
	logged *bytes.Buffer
	tester claim.Token
}

// newStatesRig is the rig on today's default plan (seedAt), which walks today's line and takes no
// fix, since only the mark the run's first step writes makes a run take one (takeFirstPlan,
// record.Store.RunFixesCI): its testing move reads every check of the tested head's set, the ones
// a CI job runs among them (judgeStates).
func newStatesRig(t *testing.T, at phase.Phase) *statesRig {
	t.Helper()
	return statesRigAt(t, at, false)
}

// newMarkedStatesRig is the rig on a run that takes a fix: the plan rows of today's own steps,
// so the walk is today's line step for step, with its one task running where the issue stands
// (seedAt), and the plan its first step walks settled as that step settles it (firstPlan), which
// marks the run as one that takes a fix. Its testing move leaves out each check a CI job runs
// (decideTesting), which the end of its task waits for instead (retroHold).
func newMarkedStatesRig(t *testing.T, at phase.Phase) *statesRig {
	t.Helper()
	return statesRigAt(t, at, true)
}

// statesRigAt is the rig with LEGION-208 standing at at, on a run that takes a fix where marked.
func statesRigAt(t *testing.T, at phase.Phase, marked bool) *statesRig {
	t.Helper()
	pool := migratedPool(t)
	logged := &bytes.Buffer{}
	engine := testEngine(config.DesignGateRootIssues, slog.New(slog.NewJSONHandler(logged, nil)))
	engine.cfg.FixesCI = new(marked)
	issue := record.Issue{Key: "LEGION-208", Repo: statesRepo, DefaultBranch: "main", GitHubRepo: statesRepo, Tree: "LEGION-208", Project: "LEGION",
		Title: "root", Phase: at, Generation: 1, Status: PhaseStatus(at), Rank: "U"}
	if marked {
		// The plan is written once the issue is recorded, its one task waiting at no act as the first
		// step finds it, and settled there (firstPlan); seedAt then stands the task where the issue
		// stands, with its runs.
		seedIssue(t, pool, issue)
		seedPlanTask(t, pool, record.PlanTask{Issue: "LEGION-208", Generation: 1, Task: "a", PlanVersion: 2,
			BlockText: "Build the widget.", State: record.TaskWaiting}, todaysPlanSteps("LEGION-208", 1))
		firstPlan(t, pool, engine, "LEGION-208")
	}
	seedAt(t, pool, issue, at)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: statesRepo, Number: 42, Branch: "legion/LEGION-208",
		HeadSHA: headOne, CheckedHead: headOne, Failing: []string{}})
	tester := wakeTokenOf(t, "LEGION-208", claim.RoleTester)
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleTester, Claim: tester})
	return &statesRig{t: t, pool: pool, engine: engine, logged: logged, tester: tester}
}

// todaysPlanSteps is today's own steps (record.TodaysSteps) as the plan rows of task a of key's
// run generation, so a plan written from them walks today's line, phase.Order, step for step.
func todaysPlanSteps(key string, generation uint64) []record.PlanStep {
	steps := make([]record.PlanStep, len(record.TodaysSteps))
	for i, step := range record.TodaysSteps {
		step.Issue, step.Generation, step.Task = key, generation, "a"
		steps[i] = step
	}
	return steps
}

// seedPlanTask writes the plan its issue's owner gave for the run of task, as seedStepsPlan does
// for a task that waits: version 2 of the generation task names, whose one task is task and
// whose steps are steps. The task stands as the caller gives it; a caller that stands it where
// the issue stands seeds the issue over the plan after it (seedAt, newMarkedStatesRig).
func seedPlanTask(t *testing.T, pool *pgxpool.Pool, task record.PlanTask, steps []record.PlanStep) {
	t.Helper()
	v := record.PlanVersion{Issue: task.Issue, Generation: task.Generation, Version: 2, ArtifactID: "plan-artifact",
		Source: record.PlanSourceOwner, GivenBy: claim.Token(treeRoleToken(t, task.Issue, claim.RoleArchitect)), GivenAt: stepClock}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().PutPlan(t.Context(), tx, v, []record.PlanTask{task}, steps)
	})
}

// lines is each line of the engine's log whose message is msg, in the order written, with its
// attributes as the JSON handler wrote them.
func (r *statesRig) lines(msg string) []map[string]any {
	r.t.Helper()
	var lines []map[string]any
	for line := range strings.SplitSeq(strings.TrimSpace(r.logged.String()), "\n") {
		if line == "" {
			continue
		}
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			r.t.Fatalf("decode the log line %q: %v", line, err)
		}
		if entry["msg"] == msg {
			lines = append(lines, entry)
		}
	}
	return lines
}

// lineStrings is the attribute key of line as a list of strings, nil where the line has none.
func lineStrings(line map[string]any, key string) []string {
	values, _ := line[key].([]any)
	var out []string
	for _, value := range values {
		text, _ := value.(string)
		out = append(out, text)
	}
	return out
}

// testingMoveDecided is the line the testing move writes where it writes the tester's notice of a
// wait or of a move back, and the move to reviewing (workflow's logTestingMove).
const testingMoveDecided = "workflow: the testing move decided"

// checkIDs is the id of each check of failing, in order.
func checkIDs(failing []record.FailingCheck) []string {
	var ids []string
	for _, check := range failing {
		ids = append(ids, check.Check)
	}
	return ids
}

// states applies states of the issue at head from serial on (applyStates).
func (r *statesRig) states(head string, serial int64, states ...intake.DispatchCheckState) {
	r.t.Helper()
	applyStates(r.t, r.pool, r.engine, "LEGION-208", statesRepo, head, serial, states...)
}

// complete is the tester's completion of testing at head, its test record carrying serial as the
// serial of the check states it was written after, and no verdict.
func (r *statesRig) complete(head string, serial int64) {
	r.t.Helper()
	result, err := intake.ApplyFact(context.Background(), r.pool, "api", fmt.Sprintf("test-%s-%d", head, serial), intake.HandoffComplete{
		Generation: 1, Issue: "LEGION-208", Role: claim.RoleTester, Claim: r.tester, Summary: "Every check passes.",
		Commit: head, HandoffRecord: "test-1", HandoffVersion: 1, StatesSerial: new(serial),
	}, r.engine, admissionStub{})
	if err != nil || result.Refusal != nil {
		r.t.Fatalf("apply the tester's completion: %+v, %v", result.Refusal, err)
	}
}

// serialText is serial as a failure names it: its value, or none.
func serialText(serial *int64) string {
	if serial == nil {
		return "none"
	}
	return fmt.Sprint(*serial)
}

// held is what the store holds of the issue's checks at head.
func (r *statesRig) held(head string) record.HeadStates {
	r.t.Helper()
	var held record.HeadStates
	seedRecord(r.t, r.pool, func(tx pgx.Tx) error {
		var err error
		held, err = record.NewStore().HeadStates(context.Background(), tx, "LEGION-208", statesRepo, head)
		return err
	})
	return held
}

// failingOf is check not passing at the tested head, in state for reason, as the move judges it.
func failingOf(check, state, reason string) record.FailingCheck {
	return record.FailingCheck{Check: check, State: state, Reason: reason}
}

// waitsFor fails unless the issue is still in testing, with no worker started and one
// phase-finished notice of the tester, as the architect receives it: the tester's summary, the
// tested head head, what the move waits for (waitsFor) and the checks it waits for (checks), and
// no failing check. It reads no reason: the notice carries the wait as fields. The engine's log
// holds exactly one line of the testing move with move waits, the same head, waits_for and
// waiting, and no failing check, written where the notice is.
func (r *statesRig) waitsFor(head, waitsFor string, checks ...string) {
	r.t.Helper()
	assertPhase(r.t, r.pool, phase.Testing)
	if starts := len(superviseRowsOf(r.t, r.pool, "LEGION-208", "start")); starts != 0 {
		r.t.Fatalf("the waiting move started %d workers, want none", starts)
	}
	notices := noticesOf(r.t, r.pool, "LEGION-208", "phase-finished")
	if len(notices) != 1 || notices[0].Role != claim.RoleTester || notices[0].Phase != phase.Testing || notices[0].Summary != "Every check passes." ||
		notices[0].Head != head || notices[0].WaitsFor != waitsFor || !slices.Equal(notices[0].Waiting, checks) || len(notices[0].Failing) != 0 {
		r.t.Fatalf("phase-finished notices = %+v, want one of the tester's testing, with its summary, the head %q, waits_for %q and waiting %v", notices, head, waitsFor, checks)
	}
	var waits []map[string]any
	for _, line := range r.lines(testingMoveDecided) {
		if line["move"] == "waits" {
			waits = append(waits, line)
		}
	}
	if len(waits) != 1 || waits[0]["issue"] != "LEGION-208" || waits[0]["head"] != head || waits[0]["waits_for"] != waitsFor ||
		!slices.Equal(lineStrings(waits[0], "waiting"), checks) || len(lineStrings(waits[0], "failing")) != 0 {
		r.t.Fatalf("the lines %q with move waits = %v, want one with the head %q, waits_for %q and waiting %v", testingMoveDecided, waits, head, waitsFor, checks)
	}
}

// movedBackFailing fails unless the issue went back to implementing with one start of the
// implementer, and the tester's one phase-finished notice of the move back, the last notice
// written, carries the tested head head and failing, compared whole: each check that does not
// pass there, with its state and reason. The implementer's task must carry the reason that notice
// gives, read from the notice and not written here, since the move writes the two from one value;
// no word of either is compared with a literal. The newest line of the testing move in the
// engine's log has move implementing, the same head, and failing the ids of failing.
func (r *statesRig) movedBackFailing(head string, failing ...record.FailingCheck) {
	r.t.Helper()
	assertPhase(r.t, r.pool, phase.Implementing)
	if starts := len(roleStartsOf(r.t, r.pool, "LEGION-208", claim.RoleImplementer)); starts != 1 {
		r.t.Fatalf("the move back started the implementer %d times, want once", starts)
	}
	notices := noticesOf(r.t, r.pool, "LEGION-208", "phase-finished")
	var back []record.Notice
	for _, notice := range notices {
		if notice.WaitsFor == "" {
			back = append(back, notice)
		}
	}
	if len(back) != 1 || notices[len(notices)-1].WaitsFor != "" {
		r.t.Fatalf("phase-finished notices = %+v, want the move back's one notice, written last", notices)
	}
	last := back[0]
	if last.Role != claim.RoleTester || last.Phase != phase.Testing || last.Head != head || !slices.Equal(last.Failing, failing) || len(last.Waiting) != 0 {
		r.t.Fatalf("the tester's phase-finished notice of the move back = %+v, want the head %q and failing %+v", last, head, failing)
	}
	if task := startTask(r.t, r.pool, claim.RoleImplementer); last.Reason == "" || !strings.Contains(task, last.Reason) {
		r.t.Fatalf("the implementer's task %q does not carry the reason %q the notice of the move back gives", task, last.Reason)
	}
	lines := r.lines(testingMoveDecided)
	if len(lines) == 0 {
		r.t.Fatalf("the engine's log holds no line %q of the move back", testingMoveDecided)
	}
	if newest := lines[len(lines)-1]; newest["issue"] != "LEGION-208" || newest["move"] != string(phase.Implementing) || newest["head"] != head ||
		!slices.Equal(lineStrings(newest, "failing"), checkIDs(failing)) || len(lineStrings(newest, "waiting")) != 0 {
		r.t.Fatalf("the newest line %q = %v, want move implementing, the head %q and failing %v", testingMoveDecided, newest, head, checkIDs(failing))
	}
}

// taskNames fails unless the implementer's task (startTask), read once movedBackFailing found its
// one start, names each check of named and no check of unnamed, each read in the task itself as a
// word of its own: the check's id with no letter or digit beside it, so k3 is not read in k30.
// movedBackFailing reads the checks of a move back through its notice; this reads the task.
func (r *statesRig) taskNames(named []string, unnamed ...string) {
	r.t.Helper()
	task := startTask(r.t, r.pool, claim.RoleImplementer)
	for _, check := range named {
		if !carriesWord(task, check) {
			r.t.Fatalf("the implementer's task %q does not name %s", task, check)
		}
	}
	for _, check := range unnamed {
		if carriesWord(task, check) {
			r.t.Fatalf("the implementer's task %q names %s, want it not named", task, check)
		}
	}
}

// waitsForItsFix fails unless LEGION-208 stands held from testing for the one fix that the
// failure of check at headOne opened (fixRule), with no implementer started and no
// phase-finished notice of the tester: a move of a task beside its fix waits for the fix's way
// (besideFix), so the move the tester's completion decided is not made here.
func (r *statesRig) waitsForItsFix(check string) {
	r.t.Helper()
	issue := issueOf(r.t, r.pool, r.engine, "LEGION-208")
	want := record.Hold{From: phase.Testing, Reason: record.HoldForFix}
	if issue.Phase != phase.Held || !holdIs(issue.Hold, want.From, want.Reason, r.engine.now()) {
		r.t.Fatalf("LEGION-208 stands in %s with hold %+v, want held from testing for its fix", issue.Phase, issue.Hold)
	}
	var fixes []string
	rows, err := r.pool.Query(r.t.Context(), `select fix || ' ' || state || ' ' || check_id || '@' || head
		from task_fixes where issue = 'LEGION-208' order by fix`)
	if err != nil {
		r.t.Fatalf("read the task's fixes: %v", err)
	}
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			r.t.Fatalf("read a fix of the task: %v", err)
		}
		fixes = append(fixes, line)
	}
	if rows.Err() != nil {
		r.t.Fatalf("read the task's fixes: %v", rows.Err())
	}
	if want := []string{"1 reading " + check + "@" + headOne}; !slices.Equal(fixes, want) {
		r.t.Fatalf("the task's fixes = %q, want %q", fixes, want)
	}
	if starts := len(roleStartsOf(r.t, r.pool, "LEGION-208", claim.RoleImplementer)); starts != 0 {
		r.t.Fatalf("the move the fix took started the implementer %d times, want none", starts)
	}
	if notices := noticesOf(r.t, r.pool, "LEGION-208", "phase-finished"); len(notices) != 0 {
		r.t.Fatalf("the move the fix took wrote the phase-finished notices %+v, want none", notices)
	}
}
