package api

import (
	"context"
	"io"
	"net/http"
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

// INFRA-6532 t-g1-p0, item 1 (LEGION 2026-12-20 14:00Z): a numbered agent's late report of a task
// whose step a plan version removed. Claims go by task, so the route reads the completion as its
// own task's (RunOfClaim), and the workflow core reads it on that task's own run (ownRunOn). Where
// the role meanwhile works a newer run of another task (record.RoleEntryRun, above the entry the
// claim serves) and runs no step at the phase the task stands in, the completion is of a phase the
// role no longer works. The released daemon (legion-v30.25.4) refuses it 409 HANDOFF_NOT_CURRENT_PHASE
// at the route (its EntryFence), before the fact, so nothing is recorded and the completion's key is
// left for the task's own turn. The head matches it. With no newer run of the role, the completion
// is taken on the task's own run, as the core fix decides.

// lrRow is the phases row of role on key at (task, place), and whether the record holds one.
func lrRow(t *testing.T, h *harness, key string, role claim.Role, task string, place int) (record.PhaseRow, bool) {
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

// lrClaim launches token, a claim of role on key, registers it and hands it the task of entry at
// phase at, generation 1, with its turn started: a worker in the middle of that task's turn.
func lrClaim(t *testing.T, h *harness, key string, role claim.Role, token claim.Token, at phase.Phase, entry int64) liveClaim {
	t.Helper()
	token, boot := h.launchAs(key, key, role, token)
	session := "ses_lr_" + string(role) + "_" + key
	registration := h.registered(boot, session)
	c := liveClaim{h: h, token: token, session: session, secret: registration.Secret, tree: key, issue: key}
	machine, ok := h.supervisor.Machine(token)
	if !ok {
		t.Fatalf("no machine for %s", token)
	}
	ctx := context.Background()
	if err := machine.Handle(ctx, supervise.RequestReady{Claim: token, Generation: machine.Claim().Generation, Session: machine.Claim().Session}); err != nil {
		t.Fatalf("ready %s: %v", token, err)
	}
	id := "outbox:lr:" + string(token)
	if err := machine.Handle(ctx, supervise.RequestDeliver{Claim: token, Task: "the task of entry", ID: id, Generation: 1, Phase: at, Entry: entry, Role: role}); err != nil {
		t.Fatalf("deliver to %s: %v", token, err)
	}
	if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: token, DeliveryID: id}); err != nil {
		t.Fatalf("start the turn on %s: %v", token, err)
	}
	return c
}

// lrStart starts role's run of entry at place of task on key under token, ending it unless open.
func lrStart(ctx context.Context, t *testing.T, tx pgx.Tx, key, task string, place record.TaskPlace, token claim.Token, entry int64, at time.Time, open bool) error {
	records := record.NewStore()
	run, err := records.StartRun(ctx, tx, storedTaskID(t, tx, records, key, 1, task), place, record.RunStart{Claim: token, StartedAt: at,
		Entry: record.RunEntry{Entry: entry, Task: "Work " + task + "."},
		Record: func(record.StepRef) record.StepRecord {
			return record.StepRecord{Task: task, Step: place.Position, Kind: place.Kind, Agent: string(token), Generation: 1, StartedAt: &at}
		}})
	if err != nil || open {
		return err
	}
	_, _, err = records.EndRun(ctx, tx, run.Ref, "")
	return err
}

func lrSeed(t *testing.T, h *harness, key string, put func(ctx context.Context, tx pgx.Tx) error) {
	t.Helper()
	if err := store.Transact(context.Background(), h.store.Pool(), put); err != nil {
		t.Fatalf("seed %s: %v", key, err)
	}
}

// TestANumberedAgentsLateReportOfARemovedStep: t, running again at its implementer step, lost its
// tester step (agent tester-2) to a plan version after that step's run ended at entry 1. tester-2,
// still in its turn of t's test (served entry 1), sends t's late pass with its report through the
// route. Where m runs its own tester step (the tester's own claim), open at a higher entry, that is
// the tester's newer run of another task, and the completion is refused 409
// HANDOFF_NOT_CURRENT_PHASE with nothing recorded; with no such run it is taken on t's own run.
func TestANumberedAgentsLateReportOfARemovedStep(t *testing.T) {
	for _, tc := range []struct {
		name        string
		mTesterRuns bool
		wantCode    int
		wantRefusal string
		wantTaken   bool
	}{
		{name: "the tester runs a newer run of another task", mTesterRuns: true,
			wantCode: http.StatusConflict, wantRefusal: "HANDOFF_NOT_CURRENT_PHASE"},
		{name: "the tester runs no newer run", mTesterRuns: false, wantCode: http.StatusOK, wantTaken: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newWorkflowHandoffHarness(t, newHandoffGitHub(t), io.Discard)
			const key = "LEGION-231"
			project, err := claim.ProjectToken(testProject)
			if err != nil {
				t.Fatal(err)
			}
			second, err := claim.AgentToken(project, key, "tester-2")
			if err != nil {
				t.Fatal(err)
			}
			own, err := claim.NewToken(testProject, key, claim.RoleTester)
			if err != nil {
				t.Fatal(err)
			}
			v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-" + key, Source: record.PlanSourceOwner,
				GivenBy: "owner", GivenAt: time.Date(2026, 11, 17, 6, 0, 0, 0, time.UTC)}
			lrSeed(t, h, key, func(ctx context.Context, tx pgx.Tx) error {
				return record.NewStore().PutPlan(ctx, tx, v, []record.PlanTask{
					{Issue: key, Generation: 1, Task: "t", PlanVersion: 1, BlockText: "Task t.", State: record.TaskRunning,
						Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}},
					{Issue: key, Generation: 1, Task: "m", PlanVersion: 1, BlockText: "Task m.", State: record.TaskRunning,
						Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}},
				}, []record.PlanStep{
					{Issue: key, Generation: 1, Task: "t", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"},
					{Issue: key, Generation: 1, Task: "t", Position: 2, Role: "tester", Type: "testing", Agent: "tester-2"},
					{Issue: key, Generation: 1, Task: "m", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer-2"},
					{Issue: key, Generation: 1, Task: "m", Position: 2, Role: "tester", Type: "testing", Agent: "tester"},
				})
			})
			seedIssueAt(t, h, key, phase.Testing)
			at := time.Now().UTC().Truncate(time.Microsecond).Add(-2 * time.Hour)
			lrSeed(t, h, key, func(ctx context.Context, tx pgx.Tx) error {
				records := record.NewStore()
				openRuns, err := records.OpenRuns(ctx, tx, []string{key})
				if err != nil {
					return err
				}
				for _, run := range openRuns {
					if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
						return err
					}
				}
				if err := lrStart(ctx, t, tx, key, "t", record.TaskPlace{Kind: record.PlaceStep, Position: 2}, second, 1, at, false); err != nil {
					return err
				}
				if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleTester, StepTask: "t", StepPlace: 2, Claim: second}); err != nil {
					return err
				}
				if tc.mTesterRuns {
					if err := lrStart(ctx, t, tx, key, "m", record.TaskPlace{Kind: record.PlaceStep, Position: 2}, own, 2, at.Add(time.Hour), true); err != nil {
						return err
					}
					if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleTester, StepTask: "m", StepPlace: 2, Claim: own}); err != nil {
						return err
					}
				}
				// The plan version: t's tester step leaves its line, and t runs again at its implementer step.
				if _, err := tx.Exec(ctx, `delete from plan_steps where issue = $1 and generation = 1 and task = 't' and position = 2`, key); err != nil {
					return err
				}
				return records.MoveTask(ctx, tx, storedTaskID(t, tx, records, key, 1, "t"), record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning)
			})
			c := lrClaim(t, h, key, claim.RoleTester, second, phase.Testing, 1)

			resp := h.complete(HandoffCompleteRequest{GrantID: c.grant(t), Summary: "t's tests pass", Verdict: "pass", Commit: "head-t",
				Report: `{"phase":"test","task":"t"}`})

			if resp.Code != tc.wantCode {
				t.Fatalf("the late report answered %d, want %d; body %s", resp.Code, tc.wantCode, resp.Body.String())
			}
			t0, heldT0 := lrRow(t, h, key, claim.RoleTester, "t", 0)
			keys := completionKeys(t, h, key)
			if tc.wantTaken {
				if !heldT0 || !t0.Completed() || t0.HandoffCommit != "head-t" {
					t.Errorf("t's own (t, 0, tester) row = %+v (held %t); want it completed at head-t", t0, heldT0)
				}
				return
			}
			if got := resp.Body.String(); !strings.Contains(got, tc.wantRefusal) {
				t.Errorf("the refusal body = %s, want %q", got, tc.wantRefusal)
			}
			if !strings.Contains(resp.Body.String(), "the tester does not run phase implementing of "+key) {
				t.Errorf("the refusal words = %s, want the release's NotCurrentPhase words", resp.Body.String())
			}
			if heldT0 && t0.Completed() {
				t.Errorf("t's own row = %+v, want nothing recorded: the refusal records nothing", t0)
			}
			if len(keys) != 0 {
				t.Errorf("completion keys = %q, want none: the refusal leaves the key unspent", keys)
			}
		})
	}
}

// TestANumberedAgentsLateReportBesideAJoinedStep: t stands at its tester step (testing) and lost its
// reviewer step (agent reviewer-2) to a plan version after that step's run ended at entry 1. m stands
// at its tester step with its reviewer joined to it (tester+reviewer, which stand at testing), the
// reviewer's own claim running m's review open at entry 2. reviewer-2, still in its turn of t's review
// (served entry 1), sends t's late review through the route: a completion of reviewing while t
// stands at testing. The reviewer runs a step at testing (m's join), so it did not leave the phase
// for the route's late-run fence, while the core, whose workingRoles read each task's lead step,
// would take it on t's own place-0 row, spending its key. #11248 alone refuses it 409
// HANDOFF_NOT_THE_STEPS_WORKER, reading m's run, and records nothing; the route keeps that refusal.
// The control: m runs no reviewer, and the report is taken on t's own row, as the core fix decides.
func TestANumberedAgentsLateReportBesideAJoinedStep(t *testing.T) {
	for _, tc := range []struct {
		name      string
		mReviews  bool
		wantCode  int
		wantTaken bool
	}{
		{name: "m runs the reviewer joined to its tester", mReviews: true, wantCode: http.StatusConflict},
		{name: "control: m runs no reviewer", mReviews: false, wantCode: http.StatusOK, wantTaken: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newWorkflowHandoffHarness(t, newHandoffGitHub(t), io.Discard)
			const key = "LEGION-232"
			project, err := claim.ProjectToken(testProject)
			if err != nil {
				t.Fatal(err)
			}
			second, err := claim.AgentToken(project, key, "reviewer-2")
			if err != nil {
				t.Fatal(err)
			}
			testerM, err := claim.AgentToken(project, key, "tester-2")
			if err != nil {
				t.Fatal(err)
			}
			own, err := claim.NewToken(testProject, key, claim.RoleReviewer)
			if err != nil {
				t.Fatal(err)
			}
			v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-" + key, Source: record.PlanSourceOwner,
				GivenBy: "owner", GivenAt: time.Date(2026, 11, 17, 6, 0, 0, 0, time.UTC)}
			lrSeed(t, h, key, func(ctx context.Context, tx pgx.Tx) error {
				return record.NewStore().PutPlan(ctx, tx, v, []record.PlanTask{
					{Issue: key, Generation: 1, Task: "t", PlanVersion: 1, BlockText: "Task t.", State: record.TaskRunning,
						Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}},
					{Issue: key, Generation: 1, Task: "m", PlanVersion: 1, BlockText: "Task m.", State: record.TaskRunning,
						Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}},
				}, []record.PlanStep{
					{Issue: key, Generation: 1, Task: "t", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"},
					{Issue: key, Generation: 1, Task: "t", Position: 2, Role: "tester", Type: "testing", Agent: "tester"},
					{Issue: key, Generation: 1, Task: "t", Position: 3, Role: "reviewer", Type: "review", Agent: "reviewer-2"},
					{Issue: key, Generation: 1, Task: "m", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer-2"},
					{Issue: key, Generation: 1, Task: "m", Position: 2, Role: "tester", Type: "testing", Agent: "tester-2"},
					{Issue: key, Generation: 1, Task: "m", Position: 3, Role: "reviewer", Type: "review", Agent: "reviewer", Together: true},
				})
			})
			seedIssueAt(t, h, key, phase.Testing)
			at := time.Now().UTC().Truncate(time.Microsecond).Add(-2 * time.Hour)
			lrSeed(t, h, key, func(ctx context.Context, tx pgx.Tx) error {
				records := record.NewStore()
				openRuns, err := records.OpenRuns(ctx, tx, []string{key})
				if err != nil {
					return err
				}
				for _, run := range openRuns {
					if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
						return err
					}
				}
				if err := lrStart(ctx, t, tx, key, "t", record.TaskPlace{Kind: record.PlaceStep, Position: 3}, second, 1, at, false); err != nil {
					return err
				}
				if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleReviewer, StepTask: "t", StepPlace: 3, Claim: second}); err != nil {
					return err
				}
				if err := lrStart(ctx, t, tx, key, "m", record.TaskPlace{Kind: record.PlaceStep, Position: 2}, testerM, 1, at.Add(time.Hour), true); err != nil {
					return err
				}
				if tc.mReviews {
					if err := lrStart(ctx, t, tx, key, "m", record.TaskPlace{Kind: record.PlaceStep, Position: 3}, own, 2, at.Add(time.Hour), true); err != nil {
						return err
					}
					if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleReviewer, StepTask: "m", StepPlace: 3, Claim: own}); err != nil {
						return err
					}
				}
				// The plan version: t's reviewer step leaves its line; t still stands at its tester step.
				_, err = tx.Exec(ctx, `delete from plan_steps where issue = $1 and generation = 1 and task = 't' and position = 3`, key)
				return err
			})
			c := lrClaim(t, h, key, claim.RoleReviewer, second, phase.Reviewing, 1)

			resp := h.complete(HandoffCompleteRequest{GrantID: c.grant(t), Summary: "reviewed t", Commit: "head-t", Report: c.report("review", 1)})

			t0, heldT0 := lrRow(t, h, key, claim.RoleReviewer, "t", 0)
			keys := completionKeys(t, h, key)
			if resp.Code != tc.wantCode {
				t.Fatalf("the late review answered %d, want %d; body %s; t's own (t, 0, reviewer) row %+v (held %t); completion keys %q",
					resp.Code, tc.wantCode, resp.Body.String(), t0, heldT0, keys)
			}
			if tc.wantTaken {
				if !heldT0 || !t0.Completed() {
					t.Errorf("t's own (t, 0, reviewer) row = %+v (held %t); want it completed", t0, heldT0)
				}
				return
			}
			body := resp.Body.String()
			for _, want := range []string{`"code":"HANDOFF_NOT_THE_STEPS_WORKER"`,
				string(second) + " is a claim of the reviewer of " + key + ", and " + string(own) +
					" works its step: only that claim's completion reports the step; this completion changed nothing"} {
				if !strings.Contains(body, want) {
					t.Errorf("the refusal = %s, want it to say %q (#11248's worker refusal)", body, want)
				}
			}
			if heldT0 && t0.Completed() {
				t.Errorf("t's own row = %+v, want nothing recorded: the refusal records nothing", t0)
			}
			if len(keys) != 0 {
				t.Errorf("completion keys = %q, want none: the refusal leaves the key unspent", keys)
			}
		})
	}
}
