package api

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A numbered agent's late report of a task whose step a plan version removed. Claims go by task, so
// the route reads the completion as its own task's, and the workflow core reads it on that task's own
// run. A completion of a phase its role left for a newer run, where the role runs no step at the
// phase its task stands in, is refused 409 HANDOFF_NOT_CURRENT_PHASE before anything is written, so
// its key is left for the task's own turn. Elsewhere the core's worker check reads the role's newest
// run: where another claim runs it, the completion is refused 409 HANDOFF_NOT_THE_STEPS_WORKER, its
// key unspent; with no newer run of the role, the completion is taken on its task's own run.

// phasesRow is the phases row of role on key at (task, place), and whether the record holds one.
func phasesRow(t *testing.T, h *harness, key string, role claim.Role, task string, place int) (record.PhaseRow, bool) {
	t.Helper()
	var found record.PhaseRow
	ok := false
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		rows, err := record.NewStore().Phases(ctx, tx, key)
		for _, row := range rows {
			if row.Role == role && row.StepTask == task && row.StepPlace == place {
				found, ok = row, true
			}
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return found, ok
}

// agentClaim is the claim token of agent, a numbered agent of key (claim.AgentToken).
func agentClaim(t *testing.T, key string, agent claim.Agent) claim.Token {
	t.Helper()
	token, err := claim.AgentToken(testProject, key, agent)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

// roleClaim is role's own claim token of key (claim.NewToken).
func roleClaim(t *testing.T, key string, role claim.Role) claim.Token {
	t.Helper()
	token, err := claim.NewToken(testProject, key, role)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

// claimInTurn launches token, a claim of role on key, registers it and starts its turn on the task of
// entry at phase at, generation 1 (worksTask): a worker in the middle of that task's turn.
func claimInTurn(t *testing.T, h *harness, key string, role claim.Role, token claim.Token, at phase.Phase, entry int64) liveClaim {
	t.Helper()
	token, boot := h.launchAs(key, key, role, token)
	session := "ses_late_" + string(role) + "_" + key
	c := liveClaim{h: h, token: token, session: session, secret: h.registered(boot, session).Secret, tree: key, issue: key}
	machine, ok := h.supervisor.Machine(token)
	if !ok {
		t.Fatalf("no machine for %s", token)
	}
	if err := machine.Handle(context.Background(), supervise.RequestReady{Claim: token, Generation: machine.Claim().Generation, Session: machine.Claim().Session}); err != nil {
		t.Fatalf("ready %s: %v", token, err)
	}
	c.worksTask(t, supervise.RequestDeliver{ID: "outbox:late:" + string(token), Task: "the task of entry", Generation: 1, Phase: at, Entry: entry, Role: role})
	return c
}

// commitSeed runs put in one committed transaction, failing t where it fails.
func commitSeed(t *testing.T, h *harness, key string, put func(ctx context.Context, tx pgx.Tx) error) {
	t.Helper()
	if err := store.Transact(context.Background(), h.store.Pool(), put); err != nil {
		t.Fatalf("seed %s: %v", key, err)
	}
}

// seedPlan gives key version 1 of a plan the owner gave, of tasks and steps, each row on key's
// generation 1.
func seedPlan(t *testing.T, h *harness, key string, tasks []record.PlanTask, steps []record.PlanStep) {
	t.Helper()
	for i := range tasks {
		tasks[i].Issue, tasks[i].Generation, tasks[i].PlanVersion = key, 1, 1
	}
	for i := range steps {
		steps[i].Issue, steps[i].Generation = key, 1
	}
	v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-" + key, Source: record.PlanSourceOwner,
		GivenBy: "owner", GivenAt: time.Date(2026, 11, 17, 6, 0, 0, 0, time.UTC)}
	commitSeed(t, h, key, func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPlan(ctx, tx, v, tasks, steps)
	})
}

// endSeededRuns ends every open run of key, the runs the issue's seed started, so the runs a case
// starts are the only ones open.
func endSeededRuns(ctx context.Context, tx pgx.Tx, key string) error {
	records := record.NewStore()
	open, err := records.OpenRuns(ctx, tx, []string{key})
	if err != nil {
		return err
	}
	for _, run := range open {
		if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
			return err
		}
	}
	return nil
}

// startStepRun starts a run of task's step at position on key under token, of entry with its task
// given, or, at entry 0, a start that raised no entry (record.RunEntry{}); it ends the run unless
// open.
func startStepRun(ctx context.Context, t *testing.T, tx pgx.Tx, key, task string, position int, token claim.Token, entry int64, at time.Time, open bool) error {
	records := record.NewStore()
	place := record.TaskPlace{Kind: record.PlaceStep, Position: position}
	var given record.RunEntry
	if entry != 0 {
		given = record.RunEntry{Entry: entry, Task: "Work " + task + "."}
	}
	run, err := records.StartRun(ctx, tx, storedTaskID(t, tx, records, key, 1, task), place, record.RunStart{Claim: token, StartedAt: at, Entry: given,
		Record: func(record.StepRef) record.StepRecord {
			return record.StepRecord{Task: task, Step: position, Kind: place.Kind, Agent: string(token), Generation: 1, StartedAt: &at}
		}})
	if err != nil || open {
		return err
	}
	_, _, err = records.EndRun(ctx, tx, run.Ref, "")
	return err
}

// startWorkerRun is startStepRun with role's phases row on that step under token, as the start of a
// role's step writes it.
func startWorkerRun(ctx context.Context, t *testing.T, tx pgx.Tx, key string, role claim.Role, task string, position int, token claim.Token, entry int64, at time.Time, open bool) error {
	if err := startStepRun(ctx, t, tx, key, task, position, token, entry, at, open); err != nil {
		return err
	}
	return record.NewStore().PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: role, StepTask: task, StepPlace: position, Claim: token})
}

// seedRemovedTesterStep seeds key with a tester step a plan version removed: t ran its tester step 2
// under tester-2 at entry 1 and that run ended; the plan version took the step off t's line, and t
// stands at its implementer step 1 in state tState. m's tester step 2 is mAgent's, and z needs t and
// m, so z is the plan's one sink, which merges. Where mTesterRuns, the tester's own claim runs m's
// tester step, open at entry 2: the tester's newer run of another task the plan still holds. It
// answers tester-2's claim token, the tester's own, and tester-2's live claim in its turn of t's
// test, serving entry served.
func seedRemovedTesterStep(t *testing.T, h *harness, key string, mAgent claim.Agent, mTesterRuns bool, tState record.TaskState, served int64) (second, own claim.Token, c liveClaim) {
	t.Helper()
	second, own = agentClaim(t, key, "tester-2"), roleClaim(t, key, claim.RoleTester)
	seedPlan(t, h, key, []record.PlanTask{
		{Task: "t", BlockText: "Task t.", State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}},
		{Task: "m", BlockText: "Task m.", State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}},
		{Task: "z", BlockText: "Task z.", Needs: []string{"t", "m"}, State: record.TaskWaiting},
	}, []record.PlanStep{
		{Task: "t", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"},
		{Task: "t", Position: 2, Role: "tester", Type: "testing", Agent: "tester-2"},
		{Task: "m", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer-2"},
		{Task: "m", Position: 2, Role: "tester", Type: "testing", Agent: mAgent},
		{Task: "z", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer-3"},
	})
	seedIssueAt(t, h, key, phase.Testing)
	at := time.Now().UTC().Truncate(time.Microsecond).Add(-2 * time.Hour)
	commitSeed(t, h, key, func(ctx context.Context, tx pgx.Tx) error {
		if err := endSeededRuns(ctx, tx, key); err != nil {
			return err
		}
		if err := startWorkerRun(ctx, t, tx, key, claim.RoleTester, "t", 2, second, 1, at, false); err != nil {
			return err
		}
		if mTesterRuns {
			if err := startTesterRunOfM(ctx, t, tx, key, own, at.Add(time.Hour)); err != nil {
				return err
			}
		}
		// The plan version: t's tester step leaves its line, and t runs again at its implementer step.
		if _, err := tx.Exec(ctx, `delete from plan_steps where issue = $1 and generation = 1 and task = 't' and position = 2`, key); err != nil {
			return err
		}
		records := record.NewStore()
		return records.MoveTask(ctx, tx, storedTaskID(t, tx, records, key, 1, "t"), record.TaskPlace{Kind: record.PlaceStep, Position: 1}, tState)
	})
	return second, own, claimInTurn(t, h, key, claim.RoleTester, second, phase.Testing, served)
}

// startTesterRunOfM starts m's tester step 2 under token at entry 2, open, with its phases row.
func startTesterRunOfM(ctx context.Context, t *testing.T, tx pgx.Tx, key string, token claim.Token, at time.Time) error {
	return startWorkerRun(ctx, t, tx, key, claim.RoleTester, "m", 2, token, 2, at, true)
}

// latePassOfT is tester-2's late pass of t with its report.
func latePassOfT(t *testing.T, c liveClaim) HandoffCompleteRequest {
	return HandoffCompleteRequest{GrantID: c.grant(t), Summary: "t's tests pass", Verdict: "pass", Commit: "head-t",
		Report: `{"phase":"test","task":"t"}`}
}

// handoffRecordsWritten is the count of handoff records the route wrote to Dispatch.
func handoffRecordsWritten(t *testing.T, h *harness) int {
	t.Helper()
	if h.handoffs == nil {
		t.Fatal("the harness keeps no Dispatch handoff records")
	}
	return len(h.handoffs.written)
}

// lateAnswer is the answer to a late report of task t at commit head-t through the route, and what
// the record holds after it: the status, the refusal's code and distinctive words ("" for a 200),
// whether t's own (t, 0, role) row is completed, the count of completion keys the intake spent, and
// the count of handoff records the route wrote to Dispatch.
type lateAnswer struct {
	status  int
	code    string
	words   string
	taken   bool
	keys    int
	written int
}

// holdsLateAnswer fails t where resp, the answer to role's late report of task t of key, or what the
// record holds after it, differs from want; before is the count of handoff records written before it.
func holdsLateAnswer(t *testing.T, h *harness, key string, role claim.Role, resp *httptest.ResponseRecorder, before int, want lateAnswer) {
	t.Helper()
	body := resp.Body.String()
	row, held := phasesRow(t, h, key, role, "t", 0)
	keys := completionKeys(t, h, key)
	written := handoffRecordsWritten(t, h) - before
	if resp.Code != want.status {
		t.Fatalf("the late report answered %d, want %d; body %s; t's own (t, 0, %s) row %+v (held %t); completion keys %q; handoff records written %d",
			resp.Code, want.status, body, role, row, held, keys, written)
	}
	if want.code != "" && !strings.Contains(body, `"code":"`+want.code+`"`) {
		t.Errorf("the refusal = %s, want the code %s", body, want.code)
	}
	if want.words != "" && !strings.Contains(body, want.words) {
		t.Errorf("the refusal = %s, want the words %q", body, want.words)
	}
	if taken := held && row.Completed(); taken != want.taken || taken && row.HandoffCommit != "head-t" {
		t.Errorf("t's own (t, 0, %s) row = %+v (held %t), completed %t; want completed %t, at head-t", role, row, held, taken, want.taken)
	}
	if len(keys) != want.keys {
		t.Errorf("completion keys = %q, want %d: the core spends the key of what it takes and of a left-phase refusal, not of a worker refusal", keys, want.keys)
	}
	if written != want.written {
		t.Errorf("the late report wrote %d handoff records to Dispatch, want %d", written, want.written)
	}
}

// workerRefusalWords is the core's worker refusal of second's completion as role of key, where worker
// works the step.
func workerRefusalWords(second, worker claim.Token, role claim.Role, key string) string {
	return string(second) + " is a claim of the " + string(role) + " of " + key + ", and " + string(worker) +
		" works its step: only that claim's completion reports the step; this completion changed nothing"
}

// notRunningImplementing is the refusal words of a tester's completion of a phase it no longer works
// while its task stands in implementing.
func notRunningImplementing(key string) string {
	return "the tester does not run phase implementing of " + key
}

// TestANumberedAgentsLateReportOfARemovedStep: t, running again at its implementer step, lost its
// tester step (agent tester-2) to a plan version after that step's run ended at entry 1. tester-2,
// still in its turn of t's test (served entry 1), sends t's late pass with its report through the
// route. Where m runs its own tester step (the tester's own claim), open at a higher entry, that is
// the tester's newer run of another task, and the completion is refused 409
// HANDOFF_NOT_CURRENT_PHASE with nothing recorded and no handoff record written to Dispatch; with no
// such run it is taken on t's own run, its one handoff record written.
func TestANumberedAgentsLateReportOfARemovedStep(t *testing.T) {
	for _, tc := range []struct {
		name        string
		mTesterRuns bool
		want        lateAnswer
	}{
		{name: "the tester runs a newer run of another task", mTesterRuns: true,
			want: lateAnswer{status: http.StatusConflict, code: "HANDOFF_NOT_CURRENT_PHASE", words: notRunningImplementing("LEGION-231")}},
		{name: "the tester runs no newer run", mTesterRuns: false, want: lateAnswer{status: http.StatusOK, taken: true, keys: 1, written: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newWorkflowHandoffHarness(t, newHandoffGitHub(t), io.Discard)
			const key = "LEGION-231"
			_, _, c := seedRemovedTesterStep(t, h, key, "tester", tc.mTesterRuns, record.TaskRunning, 1)
			before := handoffRecordsWritten(t, h)

			resp := h.complete(latePassOfT(t, c))

			holdsLateAnswer(t, h, key, claim.RoleTester, resp, before, tc.want)
		})
	}
}

// TestTheLateRunFenceAnswersAfterTheKeyAndTheFinishedTask: the route's late-run fence reads after
// the completion's key and the finished-task refusal, so neither answer changes.
//   - A retry of tester-2's accepted late pass, sent after the tester's newer run of another task
//     (m's) started, is answered as already received (HANDOFF_ALREADY_RECORDED), as every retry of an
//     accepted completion is: the accepted pass writes its one handoff record, the retry none.
//   - tester-2's late pass of t after t is done, the tester running m's step at a higher entry, is
//     refused in the finished task's words, not as a completion of a phase the tester left.
func TestTheLateRunFenceAnswersAfterTheKeyAndTheFinishedTask(t *testing.T) {
	t.Run("a retry of the accepted late pass after the role's newer run started", func(t *testing.T) {
		h := newWorkflowHandoffHarness(t, newHandoffGitHub(t), io.Discard)
		const key = "LEGION-233"
		_, own, c := seedRemovedTesterStep(t, h, key, "tester", false, record.TaskRunning, 1)
		request := latePassOfT(t, c)
		before := handoffRecordsWritten(t, h)
		if resp := h.complete(request); resp.Code != http.StatusOK {
			t.Fatalf("the late pass answered %d, want 200; body %s", resp.Code, resp.Body.String())
		}
		if got := handoffRecordsWritten(t, h) - before; got != 1 {
			t.Fatalf("the accepted late pass wrote %d handoff records to Dispatch, want its one", got)
		}
		commitSeed(t, h, key, func(ctx context.Context, tx pgx.Tx) error {
			return startTesterRunOfM(ctx, t, tx, key, own, time.Now().UTC().Truncate(time.Microsecond))
		})

		resp := h.complete(request)

		if resp.Code != http.StatusConflict || !strings.Contains(resp.Body.String(), `"code":"HANDOFF_ALREADY_RECORDED"`) {
			t.Fatalf("the retry answered %d, %s; want 409 HANDOFF_ALREADY_RECORDED", resp.Code, resp.Body.String())
		}
		if !strings.Contains(resp.Body.String(), "was already received; this call changed nothing") {
			t.Errorf("the retry's words = %s, want the already-received words", resp.Body.String())
		}
		if got := handoffRecordsWritten(t, h) - before; got != 1 {
			t.Errorf("the late pass and its retry wrote %d handoff records to Dispatch, want the pass's one: the retry writes none of its own", got)
		}
	})
	t.Run("a late pass of a finished task", func(t *testing.T) {
		h := newWorkflowHandoffHarness(t, newHandoffGitHub(t), io.Discard)
		const key = "LEGION-234"
		_, _, c := seedRemovedTesterStep(t, h, key, "tester", true, record.TaskDone, 1)
		before := handoffRecordsWritten(t, h)

		resp := h.complete(latePassOfT(t, c))

		holdsLateAnswer(t, h, key, claim.RoleTester, resp, before, lateAnswer{status: http.StatusConflict, code: "HANDOFF_NOT_CURRENT_PHASE",
			words: "task t of " + key + " is done, so the tester runs no phase of it; this completion changed nothing"})
	})
}

// TestALateReportWhileTheRoleStartsOnAnotherTask: t's tester step 2 (agent tester-2) ran at entry 1
// and ended, a plan version took it off t's line, and t stands at its implementer step 1; m's tester
// step 2 is tester-2's too. tester-2, still in its turn of t's test, sends t's late pass with its
// report. Where m's tester step starts at entry 2 under the same tester-2 claim, its task given and
// no row completed, while the route writes the handoff record to Dispatch, the start lands after the
// route's own reads of the record and before the fact is applied. The fact is judged on the record
// as the apply reads it, where that run is the tester's newest:
//   - Serving entry 1, the claim's entry is behind the tester's, which runs no step at implementing:
//     409 HANDOFF_NOT_CURRENT_PHASE, its key unspent, no row completed.
//   - Serving entry 0, the claim's run is now m's, no run of t: t's report has no run of t to
//     complete and is refused 409 HANDOFF_NOT_CURRENT_PHASE, its key spent; m's row is not t's
//     report's to complete.
//
// The controls: no start during the write, and the report is taken on t's own row at either served
// entry. The route writes its one handoff record in every case.
func TestALateReportWhileTheRoleStartsOnAnotherTask(t *testing.T) {
	for _, tc := range []struct {
		name   string
		starts bool
		served int64
		want   lateAnswer
	}{
		{name: "m's step starts during the write, serving entry 1", starts: true, served: 1,
			want: lateAnswer{status: http.StatusConflict, code: "HANDOFF_NOT_CURRENT_PHASE", words: notRunningImplementing("LEGION-240"), written: 1}},
		{name: "m's step starts during the write, serving entry 0", starts: true, served: 0,
			want: lateAnswer{status: http.StatusConflict, code: "HANDOFF_NOT_CURRENT_PHASE", words: notRunningImplementing("LEGION-240"), keys: 1, written: 1}},
		{name: "control: no start during the write, serving entry 1", served: 1, want: lateAnswer{status: http.StatusOK, taken: true, keys: 1, written: 1}},
		{name: "control: no start during the write, serving entry 0", served: 0, want: lateAnswer{status: http.StatusOK, taken: true, keys: 1, written: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newWorkflowHandoffHarness(t, newHandoffGitHub(t), io.Discard)
			const key = "LEGION-240"
			second, _, c := seedRemovedTesterStep(t, h, key, "tester-2", false, record.TaskRunning, tc.served)
			started := false
			if tc.starts {
				h.handoffs.beforeHandoff = func() {
					started = true
					if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
						return startTesterRunOfM(ctx, t, tx, key, second, time.Now().UTC().Truncate(time.Microsecond))
					}); err != nil {
						t.Errorf("start m's tester step under %s during the handoff write: %v", second, err)
					}
				}
			}
			before := handoffRecordsWritten(t, h)

			resp := h.complete(latePassOfT(t, c))

			if started != tc.starts {
				t.Fatalf("m's tester step started during the handoff write: %t, want %t", started, tc.starts)
			}
			if row, held := phasesRow(t, h, key, claim.RoleTester, "m", 2); held && row.Completed() {
				t.Errorf("m's (m, 2, tester) row = %+v: t's late report completed m's row", row)
			}
			holdsLateAnswer(t, h, key, claim.RoleTester, resp, before, tc.want)
		})
	}
}

// TestANumberedAgentsLateReportBesideAJoinedStep: t stands at its tester step (testing) and lost its
// reviewer step (agent reviewer-2) to a plan version after that step's run ended at entry 1. m stands
// at its tester step with its reviewer joined to it (tester+reviewer, which stand at testing), the
// reviewer's own claim running m's review open at entry 2. reviewer-2, still in its turn of t's review,
// sends t's late review through the route: a completion of reviewing while t stands at testing. The
// reviewer runs a step at testing (m's join), so the route's late-run fence leaves the completion to
// the workflow core, whether the claim serves entry 1 or entry 0, and the route writes its handoff
// record to Dispatch first. The core reads it on t's own run, and its worker check reads the
// reviewer's newest run, m's, under another claim: it refuses the completion 409
// HANDOFF_NOT_THE_STEPS_WORKER, its key unspent and t's own row untouched. The control: m runs no
// reviewer, and the report is taken on t's own row, its one handoff record written, at either served
// entry.
func TestANumberedAgentsLateReportBesideAJoinedStep(t *testing.T) {
	for _, tc := range []struct {
		name     string
		mReviews bool
		served   int64
	}{
		{name: "m runs the reviewer joined to its tester", mReviews: true, served: 1},
		{name: "m runs the reviewer joined to its tester, the claim serving entry 0", mReviews: true, served: 0},
		{name: "control: m runs no reviewer", mReviews: false, served: 1},
		{name: "control: m runs no reviewer, the claim serving entry 0", mReviews: false, served: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newWorkflowHandoffHarness(t, newHandoffGitHub(t), io.Discard)
			const key = "LEGION-232"
			second, testerM, own := agentClaim(t, key, "reviewer-2"), agentClaim(t, key, "tester-2"), roleClaim(t, key, claim.RoleReviewer)
			seedPlan(t, h, key, []record.PlanTask{
				{Task: "t", BlockText: "Task t.", State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}},
				{Task: "m", BlockText: "Task m.", State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}},
				{Task: "z", BlockText: "Task z.", Needs: []string{"t", "m"}, State: record.TaskWaiting},
			}, []record.PlanStep{
				{Task: "t", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"},
				{Task: "t", Position: 2, Role: "tester", Type: "testing", Agent: "tester"},
				{Task: "t", Position: 3, Role: "reviewer", Type: "review", Agent: "reviewer-2"},
				{Task: "m", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer-2"},
				{Task: "m", Position: 2, Role: "tester", Type: "testing", Agent: "tester-2"},
				{Task: "m", Position: 3, Role: "reviewer", Type: "review", Agent: "reviewer", Together: true},
				{Task: "z", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer-3"},
			})
			seedIssueAt(t, h, key, phase.Testing)
			at := time.Now().UTC().Truncate(time.Microsecond).Add(-2 * time.Hour)
			commitSeed(t, h, key, func(ctx context.Context, tx pgx.Tx) error {
				if err := endSeededRuns(ctx, tx, key); err != nil {
					return err
				}
				if err := startWorkerRun(ctx, t, tx, key, claim.RoleReviewer, "t", 3, second, 1, at, false); err != nil {
					return err
				}
				if err := startStepRun(ctx, t, tx, key, "m", 2, testerM, 1, at.Add(time.Hour), true); err != nil {
					return err
				}
				if tc.mReviews {
					if err := startWorkerRun(ctx, t, tx, key, claim.RoleReviewer, "m", 3, own, 2, at.Add(time.Hour), true); err != nil {
						return err
					}
				}
				// The plan version: t's reviewer step leaves its line; t still stands at its tester step.
				_, err := tx.Exec(ctx, `delete from plan_steps where issue = $1 and generation = 1 and task = 't' and position = 3`, key)
				return err
			})
			c := claimInTurn(t, h, key, claim.RoleReviewer, second, phase.Reviewing, tc.served)
			before := handoffRecordsWritten(t, h)
			beforeRow, beforeRowHeld := phasesRow(t, h, key, claim.RoleReviewer, "t", 0)

			resp := h.complete(HandoffCompleteRequest{GrantID: c.grant(t), Summary: "reviewed t", Commit: "head-t", Report: c.report("review", 1)})

			if !tc.mReviews {
				holdsLateAnswer(t, h, key, claim.RoleReviewer, resp, before, lateAnswer{status: http.StatusOK, taken: true, keys: 1, written: 1})
				return
			}
			holdsLateAnswer(t, h, key, claim.RoleReviewer, resp, before, lateAnswer{status: http.StatusConflict, code: "HANDOFF_NOT_THE_STEPS_WORKER",
				words: workerRefusalWords(second, own, claim.RoleReviewer, key), written: 1})
			if row, held := phasesRow(t, h, key, claim.RoleReviewer, "t", 0); held != beforeRowHeld || !reflect.DeepEqual(row, beforeRow) {
				t.Errorf("t's own row changed from %+v (held %t) to %+v (held %t); want it untouched", beforeRow, beforeRowHeld, row, held)
			}
		})
	}
}

// TestAnArchitectsLateReportOfARemovedAcceptanceStep: t's line held the owner's acceptance (step 2,
// the key owner's, which the issue's architect works). The architect's acceptance run, with no
// run entry, ended; a plan version took the step off t's line, t runs again at its implementer
// step, and the architect's own row moved on to entry 2. The architect's claim, still in its turn of
// t's acceptance (served entry 1), sends a completion: of accepting while t stands in implementing,
// at an entry other than the architect's now. The workflow core refuses every completion of the
// architect 409 ACCEPTANCE_IS_SIGN_OFF and spends its key, before it reads a place or an entry; the
// route gives that answer, not the late-run fence's HANDOFF_NOT_CURRENT_PHASE.
func TestAnArchitectsLateReportOfARemovedAcceptanceStep(t *testing.T) {
	h := newWorkflowHandoffHarness(t, newHandoffGitHub(t), io.Discard)
	const key = "LEGION-237"
	own := roleClaim(t, key, claim.RoleArchitect)
	seedPlan(t, h, key, []record.PlanTask{
		{Task: "t", BlockText: "Task t.", State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}},
	}, []record.PlanStep{
		{Task: "t", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"},
		{Task: "t", Position: 2, Role: "acceptance", Type: "review", AgentKey: "owner"},
	})
	seedIssueAt(t, h, key, phase.Accepting)
	at := time.Now().UTC().Truncate(time.Microsecond).Add(-2 * time.Hour)
	commitSeed(t, h, key, func(ctx context.Context, tx pgx.Tx) error {
		if err := endSeededRuns(ctx, tx, key); err != nil {
			return err
		}
		if err := startStepRun(ctx, t, tx, key, "t", 2, own, 0, at, false); err != nil {
			return err
		}
		// The plan version: t's acceptance leaves its line, and t runs again at its implementer step.
		if _, err := tx.Exec(ctx, `delete from plan_steps where issue = $1 and generation = 1 and task = 't' and position = 2`, key); err != nil {
			return err
		}
		records := record.NewStore()
		return records.MoveTask(ctx, tx, storedTaskID(t, tx, records, key, 1, "t"), record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning)
	})
	c := claimInTurn(t, h, key, claim.RoleArchitect, own, phase.Accepting, 1)
	commitSeed(t, h, key, func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleArchitect, Claim: own, Entry: 2,
			EntryTask: "Accept the next task."})
	})
	before := handoffRecordsWritten(t, h)

	resp := h.complete(HandoffCompleteRequest{GrantID: c.grant(t), Summary: "t is accepted"})

	// The architect's completion carries no report, so the route writes no handoff record.
	holdsLateAnswer(t, h, key, claim.RoleArchitect, resp, before, lateAnswer{status: http.StatusConflict, code: "ACCEPTANCE_IS_SIGN_OFF",
		words: "the architect accepts " + key + " with sign_off, not handoff_complete; this completion changed nothing", keys: 1})
}
