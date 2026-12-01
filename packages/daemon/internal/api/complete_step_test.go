package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// completeStep posts body to the owner's report route.
func completeStep(h *harness, body map[string]any) *httptest.ResponseRecorder {
	h.t.Helper()
	return h.request(http.MethodPost, "/legion/v1/steps/complete", body, nil)
}

// taskStep is the place of step n of task, as the count of starts keys it.
func taskStep(task string, n int) record.StepPlace {
	return record.StepPlace{Task: task, Kind: record.PlaceStep, Place: n}
}

// startRuns counts times starts of place on key, as the daemon's start of each run writes it
// (workflow's startStep), keeping the record each start writes (keptStart), so the run open at
// place is run times, the run an owner-step of it names.
func startRuns(t *testing.T, h *harness, key string, place record.StepPlace, times int) {
	t.Helper()
	generation := issueGeneration(t, h, key)
	for range times {
		if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			_, err := record.NewStore().RaiseStepStarts(ctx, tx, key, place, keptStart(key, generation, place))
			return err
		}); err != nil {
			t.Fatalf("start a run of %s at %+v: %v", key, place, err)
		}
	}
}

// keptStart is the record the start of a run of place on key at generation keeps, by the count of
// starts its run is, as the daemon's start writes it (workflow's stepWrite, StepID), started an hour
// before the moment the harness's claims launch at (stillClock), so a claim the test launches is a
// launch newer than the step's start.
func keptStart(key string, generation uint64, place record.StepPlace) func(starts int64) record.StepRecord {
	started := stillClock{}.Now().Add(-time.Hour)
	return func(starts int64) record.StepRecord {
		return record.StepRecord{ID: workflow.StepID(key, generation, place, starts), Task: place.Task, Step: place.Place, Kind: place.Kind,
			Generation: generation, StartedAt: &started}
	}
}

// runAt is the count of starts of place on key and where its latest run stands.
func runAt(t *testing.T, h *harness, key string, place record.StepPlace) record.StepStart {
	t.Helper()
	var run record.StepStart
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		run, err = record.NewStore().StepStarts(ctx, tx, key, place)
		return err
	}); err != nil {
		t.Fatalf("read the run of %s at %+v: %v", key, place, err)
	}
	return run
}

// assertRunOpen fails the test unless the run of place on key that is open is run starts.
func assertRunOpen(t *testing.T, h *harness, key string, place record.StepPlace, starts int64) {
	t.Helper()
	if run := runAt(t, h, key, place); run.Run != record.RunOpen || run.Starts != starts {
		t.Fatalf("the run of %s at %+v = %+v, want run %d open", key, place, run, starts)
	}
}

// replaceTask stops key's task a, standing at step 2 with its run there open, and writes version 3
// of key's plan, whose one task b of the steps words runs at step 2 with its run 1 open: the owner
// stopped a task and gave another at the same place.
func replaceTask(t *testing.T, h *harness, key, words string) {
	t.Helper()
	named, err := plan.ParseSteps(words)
	if err != nil {
		t.Fatalf("parse the steps %q: %v", words, err)
	}
	generation := issueGeneration(t, h, key)
	roles := plan.BuiltinRoles()
	steps := make([]record.PlanStep, len(named))
	for i, step := range named {
		steps[i] = record.PlanStep{Issue: key, Generation: generation, Task: "b", Position: i + 1, Role: step.Role, Type: roles[step.Role].Type, AgentKey: step.Key}
	}
	ctx := context.Background()
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		if _, _, err := records.EndStepStart(ctx, tx, key, taskStep("a", 2)); err != nil {
			return err
		}
		if err := records.StopTask(ctx, tx, key, generation, "a", "replaced by task b"); err != nil {
			return err
		}
		if err := records.DeleteTasks(ctx, tx, key, generation, []string{"a"}); err != nil {
			return err
		}
		v := record.PlanVersion{Issue: key, Generation: generation, Version: 3, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
			GivenBy: "legion-legion-" + claim.Token(key) + "-architect"}
		task := record.PlanTask{Issue: key, Generation: generation, Task: "b", PlanVersion: 3, BlockText: "Build the widget again.", State: record.TaskWaiting}
		if err := records.PutPlan(ctx, tx, v, []record.PlanTask{task}, record.NameAgents(nil, nil, nil, steps)); err != nil {
			return err
		}
		return records.MoveTask(ctx, tx, key, generation, "b", stepAt(2), record.TaskRunning)
	}); err != nil {
		t.Fatalf("replace task a of %s with task b: %v", key, err)
	}
	startRuns(t, h, key, taskStep("b", 2), 1)
}

// workflowHarness is newWorkflowHarness for the project the route tests run, with the workflow
// deciding every fact the routes apply.
func workflowHarness(t *testing.T) (*harness, *workflow.Engine, *factRecorder) {
	t.Helper()
	return newWorkflowHarness(t, workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), ReviewRoundCap: 3})
}

// applyThrough applies fact under id through engine, failing the test on an error or a refusal.
func applyThrough(t *testing.T, h *harness, engine *workflow.Engine, id string, fact intake.Fact) {
	t.Helper()
	result, err := intake.ApplyFact(context.Background(), h.store.Pool(), "api", id, fact, engine)
	if err != nil {
		t.Fatalf("apply %s: %v", id, err)
	}
	if result.Refusal != nil {
		t.Fatalf("apply %s was refused: %+v", id, result.Refusal)
	}
}

// implementerRow is the claim and the entry of key's implementer's phases row as it stands.
func implementerRow(t *testing.T, h *harness, key string) (claim.Token, int64) {
	t.Helper()
	var token claim.Token
	var entry int64
	if err := h.store.Pool().QueryRow(context.Background(), `select claim, entry from phases where issue = $1 and role = 'implementer'
		order by entry desc limit 1`, key).Scan(&token, &entry); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("read the implementer's row of %s: %v", key, err)
	}
	return token, entry
}

// implementerPasses applies the implementer's completion of step 1 of key's task, at the entry and
// under the claim its row names, with a new handoff record named for n: the work moves on to the
// owner's acceptance at step 2, whose start opens one more run of it.
func implementerPasses(t *testing.T, h *harness, engine *workflow.Engine, key string, n int) {
	t.Helper()
	token, entry := implementerRow(t, h, key)
	if token == "" {
		token = claim.Token("legion-legion-" + strings.ToLower(key) + "-implementer")
	}
	applyThrough(t, h, engine, fmt.Sprintf("implementer-passes-%d", n), intake.HandoffComplete{Issue: key, Role: claim.RoleImplementer, Claim: token,
		Generation: issueGeneration(t, h, key), Summary: "implemented", Commit: headSHA, HandoffRecord: fmt.Sprintf("implement-%d", n),
		HandoffVersion: 1, Entry: entry})
}

// atOwnersAcceptance is LEGION-208 on the plan `implementer acceptance:owner` with its pull
// request #42 open at headSHA: the implementer's step passed and the owner's acceptance at step 2
// runs, at its run 1.
func atOwnersAcceptance(t *testing.T, h *harness, engine *workflow.Engine) {
	t.Helper()
	const key = "LEGION-208"
	seedIssueAt(t, h, key, phase.Implementing)
	seedOwnerPlan(t, h, key, "implementer acceptance:owner", stepAt(1))
	seedPullRequest(t, h, key, headSHA)
	implementerPasses(t, h, engine, key, 1)
	assertIssuePhase(t, h, phase.Accepting)
	assertRunOpen(t, h, key, taskStep("a", 2), 1)
}

// afterTheRead runs then once, between the route's read of where the report finds the issue and
// the fact it applies: at the route's second lookup of a claim's machine, the one after its read of
// the record (the first is the grant's redeem).
func afterTheRead(h *harness, then func()) {
	h.supervisor.mu.Lock()
	defer h.supervisor.mu.Unlock()
	h.supervisor.beforeMachine = func() {
		h.supervisor.mu.Lock()
		defer h.supervisor.mu.Unlock()
		h.supervisor.beforeMachine = then
	}
}

// The owner reports a step of its own with complete_step, and only that: the route takes a report
// from the issue's own architect alone, of the step where its task stands now and whose agent is
// the owner, of the run of that step open now, which the report names by its task and its count of
// starts as the step's owner-step names them, held to the rules of a worker's completion of that
// place, and applies it as the completion of the place's role under the owner's claim, or as
// sign_off and the move back for the owner's acceptance, naming the run the report named.
//
//  1. implementer:owner reviewer at step 1: the owner's report of step 1 with its commit, its
//     implement handoff and an open pull request is one HandoffComplete of the implementer, under
//     the owner's claim, of step 1, at the entry of the implementer's row.
//  2. The same issue, a report of step 2: 409 OWNER_STEP_NOT_RUNNING, and no fact.
//  3. implementer reviewer at step 1, whose agent is no owner: 409 OWNER_STEP_NOT_RUNNING.
//  4. tester:owner with no verdict: 400 TESTER_VERDICT_REQUIRED.
//  5. implementer reviewer:owner at step 2: no verdict is 400 STEP_VERDICT_REQUIRED, since no
//     review on GitHub ends the owner's review step; fail with returnTo 1 is one fact.
//  6. tester at its retro, which the owner does: with no rating it is refused PLAN_RATING_REQUIRED;
//     with a rating the issue, which has no pull request, is done.
//  7. implementer acceptance:owner at accepting: pass is one SignOff, fail one BackwardMove, each
//     naming the run the report named and the commit it read. A fail naming no step with no step
//     of the type implementation before it is the acceptance's own fail; a first-step acceptance
//     takes no returnTo.
//  8. The architect of another tree: 403 NOT_THE_OWNER.
//  9. LEGION-2's sub-architect reporting LEGION-3's step 1 of implementer:owner: 403 NOT_THE_OWNER,
//     no fact.
//  10. A run with no plan rows at its default acceptance:owner (step 5): the owner's pass moves it
//     past accepting and its fail moves it back; another claim's report is 403 NOT_THE_OWNER and a
//     report of another step 409 OWNER_STEP_NOT_RUNNING, and neither changes the issue.
//  11. Stale: run 2 of the acceptance opens after the route read run 1 (the owner's fail returned the
//     work to step 1 and the implementer's step passed again): the report read at run 1 is refused,
//     and run 2 stays open.
//  12. Delayed: with run 2 open, a report naming run 1 is 409 OWNER_STEP_NOT_RUNNING, no fact.
//  13. Replaced: task a at step 2, run 1, stopped and replaced by task b at step 2, run 1: a report
//     naming task a and run 1 is 409 OWNER_STEP_NOT_RUNNING, no fact, and task b's run stays open.
//  14. A report that lacks task, run or both, or step: 400 MISSING_FIELD, no fact, run 2 open.
//  15. Uncounted: a run the upgrade opened with no count of starts (run 0): the report naming run 0
//     is taken and ends it; the same report with no run is 400 MISSING_FIELD.
//  16. A child at its implementer:owner step: the root's architect's report is 403 NOT_THE_OWNER
//     and moves nothing; the child's own architect, launched after the step began as an owner
//     started again is, reports the step, which ends it and moves the task to step 2.
//  17. At the owner's acceptance, a commit that is not 40 lower-case hexadecimal characters, as
//     GitHub spells a head (an abbreviated SHA, one in upper case): 400 INVALID_COMMIT, no fact, and
//     run 1 stays open.
func TestCompleteStepIsTheOwnersReportOfItsOwnStep(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	type harnessed struct {
		h     *harness
		facts *factRecorder
	}
	recorded := func(t *testing.T) harnessed {
		h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
		return harnessed{h, facts}
	}
	noFact := func(t *testing.T, facts *factRecorder) {
		t.Helper()
		if got := facts.recorded(); len(got) != 0 {
			t.Fatalf("the refused report recorded %#v, want nothing", got)
		}
	}
	oneFact := func(t *testing.T, at harnessed) intake.Fact {
		t.Helper()
		got := at.facts.recorded()
		if len(got) != 1 {
			t.Fatalf("the report recorded %#v, want one fact", got)
		}
		return got[0]
	}
	answered := func(t *testing.T, recorder *httptest.ResponseRecorder) {
		t.Helper()
		if recorder.Code != http.StatusOK {
			t.Fatalf("the report = %d: %s", recorder.Code, recorder.Body)
		}
	}
	// report is the owner's report of step of task a, run 1, with fields.
	report := func(t *testing.T, owner liveClaim, step int, fields map[string]any) map[string]any {
		body := map[string]any{"grantId": owner.grant(t), "issue": owner.issue, "step": step, "task": "a", "run": 1}
		for name, value := range fields {
			body[name] = value
		}
		return body
	}

	t.Run("1 the owner's report of its implementer step", func(t *testing.T) {
		t.Parallel()
		at := recorded(t)
		seedIssueAt(t, at.h, key, phase.Implementing)
		seedOwnerPlan(t, at.h, key, "implementer:owner reviewer", stepAt(1))
		startRuns(t, at.h, key, taskStep("a", 1), 1)
		seedPullRequest(t, at.h, key, headSHA)
		seedEntry(t, at.h, key, claim.RoleImplementer, 3)
		owner := newLiveClaim(t, at.h, key, claim.RoleArchitect)
		written := owner.writeHandoff("implement", 1)
		answered(t, completeStep(at.h, report(t, owner, 1, map[string]any{"summary": "built it", "commit": headSHA, "handoffId": written, "handoffVersion": 1})))
		completed, ok := oneFact(t, at).(intake.HandoffComplete)
		if !ok || completed.Role != claim.RoleImplementer || completed.Claim != owner.token || completed.Step != 1 || completed.Entry != 3 ||
			completed.Commit != headSHA || completed.HandoffRecord != written || completed.Issue != key || completed.Opened != nil {
			t.Fatalf("the report = %#v, want the implementer's completion of step 1 under %s, at entry 3, naming its commit and record", completed, owner.token)
		}
	})

	t.Run("2 a report of a step where the task does not stand", func(t *testing.T) {
		t.Parallel()
		at := recorded(t)
		seedIssueAt(t, at.h, key, phase.Implementing)
		seedOwnerPlan(t, at.h, key, "implementer:owner reviewer", stepAt(1))
		startRuns(t, at.h, key, taskStep("a", 1), 1)
		seedPullRequest(t, at.h, key, headSHA)
		owner := newLiveClaim(t, at.h, key, claim.RoleArchitect)
		refused(t, completeStep(at.h, report(t, owner, 2, map[string]any{"summary": "reviewed", "verdict": "pass", "commit": headSHA})),
			http.StatusConflict, "OWNER_STEP_NOT_RUNNING")
		noFact(t, at.facts)
	})

	t.Run("3 a step whose agent is no owner", func(t *testing.T) {
		t.Parallel()
		at := recorded(t)
		seedIssueAt(t, at.h, key, phase.Implementing)
		seedOwnerPlan(t, at.h, key, "implementer reviewer", stepAt(1))
		startRuns(t, at.h, key, taskStep("a", 1), 1)
		owner := newLiveClaim(t, at.h, key, claim.RoleArchitect)
		refused(t, completeStep(at.h, report(t, owner, 1, map[string]any{"summary": "built it", "commit": headSHA})), http.StatusConflict, "OWNER_STEP_NOT_RUNNING")
		noFact(t, at.facts)
	})

	t.Run("4 the owner's tester step with no verdict", func(t *testing.T) {
		t.Parallel()
		at := recorded(t)
		seedIssueAt(t, at.h, key, phase.Testing)
		seedOwnerPlan(t, at.h, key, "tester:owner", stepAt(1))
		startRuns(t, at.h, key, taskStep("a", 1), 1)
		owner := newLiveClaim(t, at.h, key, claim.RoleArchitect)
		// `tester:owner` holds no step of the type implementation, so the tester's report carries
		// the commit it tested (stepReportRefusal's MISSING_FIELD, a row of its own), and this row
		// is the verdict's refusal alone.
		refused(t, completeStep(at.h, report(t, owner, 1, map[string]any{"summary": "tested", "handoffId": owner.writeHandoff("test", 1), "handoffVersion": 1,
			"commit": headSHA})),
			http.StatusBadRequest, "TESTER_VERDICT_REQUIRED")
		noFact(t, at.facts)
	})

	t.Run("5 the owner's review step reports its verdict", func(t *testing.T) {
		t.Parallel()
		at := recorded(t)
		seedIssueAt(t, at.h, key, phase.Reviewing)
		seedOwnerPlan(t, at.h, key, "implementer reviewer:owner", stepAt(2))
		startRuns(t, at.h, key, taskStep("a", 2), 1)
		seedPullRequest(t, at.h, key, headSHA)
		owner := newLiveClaim(t, at.h, key, claim.RoleArchitect)
		written := owner.writeHandoff("review", 1)
		refused(t, completeStep(at.h, report(t, owner, 2, map[string]any{"summary": "reviewed", "commit": headSHA, "handoffId": written, "handoffVersion": 1})),
			http.StatusBadRequest, "STEP_VERDICT_REQUIRED")
		noFact(t, at.facts)
		answered(t, completeStep(at.h, report(t, owner, 2, map[string]any{"summary": "the parser drops a field", "verdict": "fail", "returnTo": 1, "commit": headSHA,
			"handoffId": written, "handoffVersion": 1})))
		completed, ok := oneFact(t, at).(intake.HandoffComplete)
		if !ok || completed.Role != claim.RoleReviewer || completed.Claim != owner.token || completed.Step != 2 || completed.Verdict != "fail" ||
			completed.ReturnTo != 1 || completed.Commit != headSHA {
			t.Fatalf("the report = %#v, want the reviewer's fail of step 2 under %s returning to step 1 at %s", completed, owner.token, headSHA)
		}
	})

	t.Run("6 the owner's retro is rated", func(t *testing.T) {
		t.Parallel()
		h, _, facts := workflowHarness(t)
		seedIssueAt(t, h, key, phase.Retro)
		seedOwnerPlan(t, h, key, "tester", record.TaskPlace{Kind: record.PlaceRetro})
		startRuns(t, h, key, record.StepPlace{Task: "a", Kind: record.PlaceRetro}, 1)
		owner := newLiveClaim(t, h, key, claim.RoleArchitect)
		if got := pluginContractOf(t, h, owner.token); got < PlanRatingContract {
			t.Fatalf("the owner's plugin declared contract %d, below PlanRatingContract %d: this case proves nothing", got, PlanRatingContract)
		}
		refused(t, completeStep(h, report(t, owner, 0, map[string]any{"summary": "retro done", "commit": headSHA})), http.StatusBadRequest, "PLAN_RATING_REQUIRED")
		assertIssuePhase(t, h, phase.Retro)
		answered(t, completeStep(h, report(t, owner, 0, map[string]any{"summary": "retro done", "commit": headSHA, "planRating": 4, "planReason": "The steps fit the work."})))
		got := facts.recorded()
		completed, ok := got[len(got)-1].(intake.HandoffComplete)
		if !ok || completed.Role != claim.RoleImplementer || completed.Claim != owner.token || completed.Step != 0 ||
			completed.PlanRating == nil || completed.PlanRating.Rating != 4 {
			t.Fatalf("the rated report = %#v, want the implementer's completion of the retro under %s with the rating 4", got[len(got)-1], owner.token)
		}
		assertIssuePhase(t, h, phase.Done)
	})

	t.Run("7 the owner's acceptance passes as sign_off", func(t *testing.T) {
		t.Parallel()
		at := recorded(t)
		seedIssueAt(t, at.h, key, phase.Accepting)
		seedOwnerPlan(t, at.h, key, "implementer acceptance:owner", stepAt(2))
		startRuns(t, at.h, key, taskStep("a", 2), 1)
		owner := newLiveClaim(t, at.h, key, claim.RoleArchitect)
		answered(t, completeStep(at.h, report(t, owner, 2, map[string]any{"summary": "it does what the issue asks", "verdict": "pass", "commit": headSHA})))
		signed, ok := oneFact(t, at).(intake.SignOff)
		if !ok || signed.Issue != key || signed.By != owner.token || signed.Entry != (record.StepEntry{Place: taskStep("a", 2), Starts: 1}) || signed.Commit != headSHA {
			t.Fatalf("the pass = %#v, want one sign-off of %s by %s of run 1 of step 2 of task a, naming %s", signed, key, owner.token, headSHA)
		}
	})

	t.Run("7 the owner's acceptance fails as a move back", func(t *testing.T) {
		t.Parallel()
		at := recorded(t)
		seedIssueAt(t, at.h, key, phase.Accepting)
		seedOwnerPlan(t, at.h, key, "implementer acceptance:owner", stepAt(2))
		startRuns(t, at.h, key, taskStep("a", 2), 1)
		owner := newLiveClaim(t, at.h, key, claim.RoleArchitect)
		answered(t, completeStep(at.h, report(t, owner, 2, map[string]any{"summary": "the widget does not render", "verdict": "fail", "returnTo": 1, "commit": headSHA})))
		moved, ok := oneFact(t, at).(intake.BackwardMove)
		if !ok || moved.Issue != key || moved.ReturnTo != 1 || moved.To != phase.Implementing || moved.By != owner.token ||
			moved.Requester != claim.RoleArchitect || moved.Reason != "the widget does not render" || moved.Commit != headSHA ||
			moved.Entry != (record.StepEntry{Place: taskStep("a", 2), Starts: 1}) {
			t.Fatalf("the fail = %#v, want one move back of %s to step 1 (implementing) by %s of run 1, with the report's summary and commit", moved, key, owner.token)
		}
	})

	for _, tc := range []struct {
		name, words string
		step        int
	}{
		{"7 the owner's first-step acceptance fails as the step's fail", "acceptance:owner implementer", 1},
		{"7 the owner's acceptance with no implementation before it fails as the step's fail", "tester acceptance:owner", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			at := recorded(t)
			seedIssueAt(t, at.h, key, phase.Accepting)
			seedOwnerPlan(t, at.h, key, tc.words, stepAt(tc.step))
			startRuns(t, at.h, key, taskStep("a", tc.step), 1)
			seedEntry(t, at.h, key, claim.RoleAcceptance, 4)
			owner := newLiveClaim(t, at.h, key, claim.RoleArchitect)
			answered(t, completeStep(at.h, report(t, owner, tc.step, map[string]any{"summary": "the widget does not render", "verdict": "fail", "commit": headSHA})))
			failed, ok := oneFact(t, at).(intake.HandoffComplete)
			if !ok || failed.Issue != key || failed.Role != claim.RoleAcceptance || failed.Claim != owner.token || failed.Step != tc.step || failed.Verdict != "fail" ||
				failed.ReturnTo != 0 || failed.Entry != 4 || failed.Commit != headSHA || failed.Summary != "the widget does not render" {
				t.Fatalf("the fail = %#v, want the acceptance's fail of step %d under %s at entry 4, naming no step", failed, tc.step, owner.token)
			}
		})
	}

	t.Run("7 the owner's first-step acceptance names no earlier step", func(t *testing.T) {
		t.Parallel()
		at := recorded(t)
		seedIssueAt(t, at.h, key, phase.Accepting)
		seedOwnerPlan(t, at.h, key, "acceptance:owner implementer", stepAt(1))
		startRuns(t, at.h, key, taskStep("a", 1), 1)
		owner := newLiveClaim(t, at.h, key, claim.RoleArchitect)
		refused(t, completeStep(at.h, report(t, owner, 1, map[string]any{"summary": "the widget does not render", "verdict": "fail", "returnTo": 1, "commit": headSHA})),
			http.StatusBadRequest, "INVALID_RETURN_TO")
		noFact(t, at.facts)
	})

	for _, commit := range []string{headSHA[:12], strings.ToUpper(headSHA)} {
		t.Run("17 a commit that is no head: "+commit, func(t *testing.T) {
			t.Parallel()
			at := recorded(t)
			seedIssueAt(t, at.h, key, phase.Accepting)
			seedOwnerPlan(t, at.h, key, "implementer acceptance:owner", stepAt(2))
			startRuns(t, at.h, key, taskStep("a", 2), 1)
			owner := newLiveClaim(t, at.h, key, claim.RoleArchitect)
			message := refused(t, completeStep(at.h, report(t, owner, 2, map[string]any{"summary": "it does what the issue asks", "verdict": "pass", "commit": commit})),
				http.StatusBadRequest, "INVALID_COMMIT")
			if !strings.Contains(message, commit) {
				t.Fatalf("the refusal says %q, want it to name the commit %s", message, commit)
			}
			noFact(t, at.facts)
			assertRunOpen(t, at.h, key, taskStep("a", 2), 1)
		})
	}

	t.Run("8 the architect of another tree", func(t *testing.T) {
		t.Parallel()
		at := recorded(t)
		seedIssueAt(t, at.h, key, phase.Retro)
		seedOwnerPlan(t, at.h, key, "tester", record.TaskPlace{Kind: record.PlaceRetro})
		seedIssueAt(t, at.h, "LEGION-900", phase.Implementing)
		other := newLiveClaim(t, at.h, "LEGION-900", claim.RoleArchitect)
		message := refused(t, completeStep(at.h, map[string]any{"grantId": other.grant(t), "issue": key, "step": 0, "task": "a", "run": 1, "summary": "retro done",
			"commit": headSHA, "planRating": 4, "planReason": "The steps fit the work."}), http.StatusForbidden, "NOT_THE_OWNER")
		if !strings.Contains(message, "legion-legion-legion-208-architect") || !strings.Contains(message, string(other.token)) {
			t.Fatalf("the refusal says %q, want it to name the owner and the grant's claim", message)
		}
		noFact(t, at.facts)
	})

	t.Run("9 a sub-architect above the issue", func(t *testing.T) {
		t.Parallel()
		at := recorded(t)
		seedTree(t, at.h, "LEGION-1", "LEGION-2")
		parent := "LEGION-2"
		if err := store.Transact(context.Background(), at.h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			return record.NewStore().PutIssue(context.Background(), tx, record.Issue{Key: "LEGION-3", Repo: "acme/widgets", DefaultBranch: "main",
				GitHubRepo: "acme/widgets", Tree: "LEGION-1", Project: testProject, Title: "LEGION-3", Parent: &parent, Phase: phase.Implementing,
				Generation: 1, Status: "in_progress"})
		}); err != nil {
			t.Fatalf("seed LEGION-3 under LEGION-2: %v", err)
		}
		seedOwnerPlan(t, at.h, "LEGION-3", "implementer:owner reviewer", stepAt(1))
		startRuns(t, at.h, "LEGION-3", taskStep("a", 1), 1)
		above := newLiveClaimIn(t, at.h, "LEGION-1", "LEGION-2", claim.RoleArchitect)
		refused(t, completeStep(at.h, map[string]any{"grantId": above.grant(t), "issue": "LEGION-3", "step": 1, "task": "a", "run": 1, "summary": "built it",
			"commit": headSHA}), http.StatusForbidden, "NOT_THE_OWNER")
		noFact(t, at.facts)
	})

	t.Run("16 a child's own architect that started again reports its step, and the root's architect's report is refused", func(t *testing.T) {
		t.Parallel()
		h, _, facts := workflowHarness(t)
		// The child is LEGION-208, whose branch the GitHub stand-in lists, under the root LEGION-207.
		const root, child = "LEGION-207", key
		seedTree(t, h, root, child)
		for _, issue := range []string{root, child} {
			setIssue(t, h, issue, func(issue *record.Issue) { issue.Phase, issue.Generation = phase.Implementing, 1 })
		}
		seedOwnerPlan(t, h, child, "implementer:owner reviewer", stepAt(1))
		seedPullRequest(t, h, child, headSHA)
		startRuns(t, h, child, taskStep("a", 1), 1)
		// The root's architect: NOT_THE_OWNER, no fact, and the step does not move.
		above := newLiveClaim(t, h, root, claim.RoleArchitect)
		refused(t, completeStep(h, map[string]any{"grantId": above.grant(t), "issue": child, "step": 1, "task": "a", "run": 1, "summary": "built it",
			"commit": headSHA, "handoffId": above.writeHandoff("implement", 1), "handoffVersion": 1}), http.StatusForbidden, "NOT_THE_OWNER")
		noFact(t, facts)
		// The child's own architect launches after the step began, as an owner started again does,
		// and its report of the step is taken: the step ends and the task moves to step 2.
		own := newLiveClaimIn(t, h, root, child, claim.RoleArchitect)
		answered(t, completeStep(h, map[string]any{"grantId": own.grant(t), "issue": child, "step": 1, "task": "a", "run": 1, "summary": "built it",
			"commit": headSHA, "handoffId": own.writeHandoff("implement", 1), "handoffVersion": 1}))
		if at := issuePhaseOf(t, h, child); at != phase.Reviewing {
			t.Fatalf("%s stands at %s after its own architect's report, want reviewing, its step 2", child, at)
		}
		if run := runAt(t, h, child, taskStep("a", 1)); run.Run != record.RunEnded {
			t.Fatalf("the run of step 1 after the report = %+v, want it ended", run)
		}
	})

	// A run with no plan rows stands at accepting, its default steps' acceptance:owner, step 5,
	// whose run 1 is open on the default steps.
	unstored := func(t *testing.T) (*harness, *factRecorder) {
		t.Helper()
		h, _, facts := workflowHarness(t)
		seedIssueAt(t, h, key, phase.Accepting)
		startRuns(t, h, key, taskStep(plan.DefaultTask, 5), 1)
		return h, facts
	}
	defaultAcceptance := func(t *testing.T, owner liveClaim, step int, fields map[string]any) map[string]any {
		body := map[string]any{"grantId": owner.grant(t), "issue": key, "step": step, "task": plan.DefaultTask, "run": 1, "commit": headSHA}
		for name, value := range fields {
			body[name] = value
		}
		return body
	}
	t.Run("10 no plan rows: the owner's pass moves past accepting", func(t *testing.T) {
		t.Parallel()
		h, _ := unstored(t)
		owner := newLiveClaim(t, h, key, claim.RoleArchitect)
		answered(t, completeStep(h, defaultAcceptance(t, owner, 5, map[string]any{"summary": "it does what the issue asks", "verdict": "pass"})))
		assertIssuePhase(t, h, phase.Retro)
	})
	t.Run("10 no plan rows: the owner's fail moves back", func(t *testing.T) {
		t.Parallel()
		h, _ := unstored(t)
		owner := newLiveClaim(t, h, key, claim.RoleArchitect)
		answered(t, completeStep(h, defaultAcceptance(t, owner, 5, map[string]any{"summary": "the widget does not render", "verdict": "fail"})))
		assertIssuePhase(t, h, phase.Implementing)
	})
	t.Run("10 no plan rows: another claim's report", func(t *testing.T) {
		t.Parallel()
		h, facts := unstored(t)
		seedIssueAt(t, h, "LEGION-900", phase.Implementing)
		other := newLiveClaim(t, h, "LEGION-900", claim.RoleArchitect)
		refused(t, completeStep(h, defaultAcceptance(t, other, 5, map[string]any{"summary": "accepted", "verdict": "pass"})), http.StatusForbidden, "NOT_THE_OWNER")
		noFact(t, facts)
		assertIssuePhase(t, h, phase.Accepting)
		assertRunOpen(t, h, key, taskStep(plan.DefaultTask, 5), 1)
	})
	t.Run("10 no plan rows: a report of another step", func(t *testing.T) {
		t.Parallel()
		h, facts := unstored(t)
		owner := newLiveClaim(t, h, key, claim.RoleArchitect)
		refused(t, completeStep(h, defaultAcceptance(t, owner, 4, map[string]any{"summary": "accepted", "verdict": "pass"})), http.StatusConflict, "OWNER_STEP_NOT_RUNNING")
		noFact(t, facts)
		assertIssuePhase(t, h, phase.Accepting)
		assertRunOpen(t, h, key, taskStep(plan.DefaultTask, 5), 1)
	})

	for _, verdict := range []string{"pass", "fail"} {
		t.Run("11 a stale report of the acceptance: "+verdict, func(t *testing.T) {
			t.Parallel()
			h, engine, _ := workflowHarness(t)
			atOwnersAcceptance(t, h, engine)
			owner := newLiveClaim(t, h, key, claim.RoleArchitect)
			body := report(t, owner, 2, map[string]any{"summary": "read at run 1", "verdict": verdict, "commit": headSHA})
			afterTheRead(h, func() {
				applyThrough(t, h, engine, "owner-fails-run-1", intake.BackwardMove{Issue: key, Requester: claim.RoleArchitect, To: phase.Implementing,
					Reason: "the widget does not render", ReturnTo: 1, By: owner.token, Generation: issueGeneration(t, h, key),
					Entry: record.StepEntry{Place: taskStep("a", 2), Starts: 1}})
				implementerPasses(t, h, engine, key, 2)
			})
			if recorder := completeStep(h, body); recorder.Code == http.StatusOK {
				t.Fatalf("the report read at run 1 = %d: %s, want it refused: run 2 runs", recorder.Code, recorder.Body)
			}
			assertIssuePhase(t, h, phase.Accepting)
			assertRunOpen(t, h, key, taskStep("a", 2), 2)
		})

		t.Run("12 a delayed report of the acceptance: "+verdict, func(t *testing.T) {
			t.Parallel()
			at := recorded(t)
			seedIssueAt(t, at.h, key, phase.Accepting)
			seedOwnerPlan(t, at.h, key, "implementer acceptance:owner", stepAt(2))
			startRuns(t, at.h, key, taskStep("a", 2), 2)
			owner := newLiveClaim(t, at.h, key, claim.RoleArchitect)
			fields := map[string]any{"summary": "read at run 1", "verdict": verdict, "commit": headSHA}
			if verdict == "fail" {
				fields["returnTo"] = 1
			}
			refused(t, completeStep(at.h, report(t, owner, 2, fields)), http.StatusConflict, "OWNER_STEP_NOT_RUNNING")
			noFact(t, at.facts)
			assertRunOpen(t, at.h, key, taskStep("a", 2), 2)
		})

		t.Run("13 a report of a replaced task: "+verdict, func(t *testing.T) {
			t.Parallel()
			at := recorded(t)
			seedIssueAt(t, at.h, key, phase.Accepting)
			seedOwnerPlan(t, at.h, key, "implementer acceptance:owner", stepAt(2))
			startRuns(t, at.h, key, taskStep("a", 2), 1)
			replaceTask(t, at.h, key, "implementer acceptance:owner")
			owner := newLiveClaim(t, at.h, key, claim.RoleArchitect)
			refused(t, completeStep(at.h, report(t, owner, 2, map[string]any{"summary": "of task a", "verdict": verdict, "commit": headSHA})),
				http.StatusConflict, "OWNER_STEP_NOT_RUNNING")
			noFact(t, at.facts)
			assertRunOpen(t, at.h, key, taskStep("b", 2), 1)
		})
	}

	for _, tc := range []struct {
		name    string
		drop    []string
		missing string
	}{
		{"14 a report with no task", []string{"task"}, "task"},
		{"14 a report with no run", []string{"run"}, "run"},
		{"14 a report with neither task nor run", []string{"task", "run"}, "task"},
		{"14 a report with no step", []string{"step"}, "step"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			at := recorded(t)
			seedIssueAt(t, at.h, key, phase.Accepting)
			seedOwnerPlan(t, at.h, key, "implementer acceptance:owner", stepAt(2))
			startRuns(t, at.h, key, taskStep("a", 2), 2)
			owner := newLiveClaim(t, at.h, key, claim.RoleArchitect)
			body := report(t, owner, 2, map[string]any{"run": 2, "summary": "accepted", "verdict": "pass", "commit": headSHA})
			for _, field := range tc.drop {
				delete(body, field)
			}
			message := refused(t, completeStep(at.h, body), http.StatusBadRequest, "MISSING_FIELD")
			if message != tc.missing+" is required" {
				t.Fatalf("the refusal says %q, want %q", message, tc.missing+" is required")
			}
			noFact(t, at.facts)
			assertRunOpen(t, at.h, key, taskStep("a", 2), 2)
		})
	}

	// The upgrade opened the acceptance's run with no count of starts (record.Store.OpenUncountedStep):
	// its run is 0.
	uncounted := func(t *testing.T) *harness {
		t.Helper()
		h, _, _ := workflowHarness(t)
		seedIssueAt(t, h, key, phase.Accepting)
		seedOwnerPlan(t, h, key, "implementer acceptance:owner", stepAt(2))
		if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			_, err := record.NewStore().OpenUncountedStep(ctx, tx, key, taskStep("a", 2), keptStart(key, 1, taskStep("a", 2)))
			return err
		}); err != nil {
			t.Fatalf("open the uncounted run of %s: %v", key, err)
		}
		assertRunOpen(t, h, key, taskStep("a", 2), 0)
		return h
	}
	t.Run("15 the uncounted run's report naming run 0 is taken", func(t *testing.T) {
		t.Parallel()
		h := uncounted(t)
		owner := newLiveClaim(t, h, key, claim.RoleArchitect)
		answered(t, completeStep(h, report(t, owner, 2, map[string]any{"run": 0, "summary": "accepted", "verdict": "pass", "commit": headSHA})))
		assertIssuePhase(t, h, phase.Retro)
		if run := runAt(t, h, key, taskStep("a", 2)); run.Run != record.RunEnded || run.Starts != 0 {
			t.Fatalf("the uncounted run after the report = %+v, want run 0 ended", run)
		}
	})
	t.Run("15 the uncounted run's report naming no run", func(t *testing.T) {
		t.Parallel()
		h := uncounted(t)
		owner := newLiveClaim(t, h, key, claim.RoleArchitect)
		body := report(t, owner, 2, map[string]any{"summary": "accepted", "verdict": "pass", "commit": headSHA})
		delete(body, "run")
		refused(t, completeStep(h, body), http.StatusBadRequest, "MISSING_FIELD")
		assertIssuePhase(t, h, phase.Accepting)
		assertRunOpen(t, h, key, taskStep("a", 2), 0)
	})
}

// The owner's report of a step of its own is one fact by where it stands and what it reports: the
// owner's implementer step on `implementer:owner reviewer`, with GitHub's list of the branch's
// open pull requests failing, is taken with no pull request recorded, so the issue stays in
// implementing and run 1 of step 1 stays open. The same report sent again is answered 409
// HANDOFF_ALREADY_RECORDED, naming the step and the run, and changes nothing. The control: the
// report naming a record written again (version 2) is a report of its own, which the workflow
// takes.
func TestARepeatOfTheOwnersTakenReportIsAlreadyRecorded(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	github := newHandoffGitHub(t)
	github.set(func(g *handoffGitHub) { g.fail["pulls"] = http.StatusInternalServerError })
	h := newWorkflowHandoffHarness(t, github, io.Discard)
	seedIssueAt(t, h, key, phase.Implementing)
	seedOwnerPlan(t, h, key, "implementer:owner reviewer", stepAt(1))
	startRuns(t, h, key, taskStep("a", 1), 1)
	owner := newLiveClaim(t, h, key, claim.RoleArchitect)
	report := func(version int) map[string]any {
		return map[string]any{"grantId": owner.grant(t), "issue": key, "step": 1, "task": "a", "run": 1, "summary": "built it",
			"commit": headSHA, "handoffId": owner.writeHandoff("implement", version), "handoffVersion": version}
	}
	if recorder := completeStep(h, report(1)); recorder.Code != http.StatusOK {
		t.Fatalf("the report = %d: %s, want 200", recorder.Code, recorder.Body)
	}
	assertIssuePhase(t, h, phase.Implementing)
	assertRunOpen(t, h, key, taskStep("a", 1), 1)
	message := refused(t, completeStep(h, report(1)), http.StatusConflict, "HANDOFF_ALREADY_RECORDED")
	if !strings.Contains(message, "step 1") || !strings.Contains(message, "run 1") {
		t.Fatalf("the refusal says %q, want it to name step 1 and run 1", message)
	}
	assertIssuePhase(t, h, phase.Implementing)
	assertRunOpen(t, h, key, taskStep("a", 1), 1)
	if recorder := completeStep(h, report(2)); recorder.Code != http.StatusOK {
		t.Fatalf("the report naming the record written again = %d: %s, want 200", recorder.Code, recorder.Body)
	}
}

// A report the owner corrects in its commit, or sends again after its tree's generation moved, is a
// report of its own, which the workflow judges, never one answered HANDOFF_ALREADY_RECORDED by the
// key of the report before it: on `implementer:owner reviewer`, with GitHub's list of the branch's
// open pull requests failing, the owner's report of step 1 is taken with no pull request recorded,
// so run 1 of step 1 stays open, and its record is spent.
//
//  1. The same record at the same version with another commit reaches the workflow, which refuses
//     the spent record HANDOFF_NOT_NEW.
//  2. On a child, the same report sent again after its root's generation rose, as a re-admission
//     raises it while the child keeps its own, reaches the workflow the same way.
//
// The controls: the key without the commit answers row 1 HANDOFF_ALREADY_RECORDED, and the key
// without the tree's generation answers row 2 so.
func TestACorrectedOwnersReportIsAReportOfItsOwn(t *testing.T) {
	t.Parallel()
	const other = "c0de0000000000000000000000000000000000aa"
	answered := func(t *testing.T, recorder *httptest.ResponseRecorder) {
		t.Helper()
		if recorder.Code != http.StatusOK {
			t.Fatalf("the report = %d: %s, want 200", recorder.Code, recorder.Body)
		}
	}
	t.Run("1 another commit", func(t *testing.T) {
		t.Parallel()
		const key = "LEGION-208"
		github := newHandoffGitHub(t)
		github.set(func(g *handoffGitHub) { g.fail["pulls"] = http.StatusInternalServerError })
		h := newWorkflowHandoffHarness(t, github, io.Discard)
		seedIssueAt(t, h, key, phase.Implementing)
		seedOwnerPlan(t, h, key, "implementer:owner reviewer", stepAt(1))
		startRuns(t, h, key, taskStep("a", 1), 1)
		owner := newLiveClaim(t, h, key, claim.RoleArchitect)
		handoff := owner.writeHandoff("implement", 1)
		report := func(commit string) map[string]any {
			return map[string]any{"grantId": owner.grant(t), "issue": key, "step": 1, "task": "a", "run": 1, "summary": "built it",
				"commit": commit, "handoffId": handoff, "handoffVersion": 1}
		}
		answered(t, completeStep(h, report(headSHA)))
		assertRunOpen(t, h, key, taskStep("a", 1), 1)
		refused(t, completeStep(h, report(other)), http.StatusConflict, "HANDOFF_NOT_NEW")
		assertRunOpen(t, h, key, taskStep("a", 1), 1)
	})
	t.Run("2 the tree's generation rose", func(t *testing.T) {
		t.Parallel()
		const root, child = "LEGION-207", "LEGION-208"
		github := newHandoffGitHub(t)
		github.set(func(g *handoffGitHub) { g.fail["pulls"] = http.StatusInternalServerError })
		h := newWorkflowHandoffHarness(t, github, io.Discard)
		seedTree(t, h, root, child)
		for _, issue := range []string{root, child} {
			setIssue(t, h, issue, func(issue *record.Issue) { issue.Phase, issue.Generation = phase.Implementing, 1 })
		}
		seedOwnerPlan(t, h, child, "implementer:owner reviewer", stepAt(1))
		startRuns(t, h, child, taskStep("a", 1), 1)
		owner := newLiveClaimIn(t, h, root, child, claim.RoleArchitect)
		handoff := owner.writeHandoff("implement", 1)
		report := func() map[string]any {
			return map[string]any{"grantId": owner.grant(t), "issue": child, "step": 1, "task": "a", "run": 1, "summary": "built it",
				"commit": headSHA, "handoffId": handoff, "handoffVersion": 1}
		}
		answered(t, completeStep(h, report()))
		assertRunOpen(t, h, child, taskStep("a", 1), 1)
		setIssue(t, h, root, func(issue *record.Issue) { issue.Generation = 2 })
		refused(t, completeStep(h, report()), http.StatusConflict, "HANDOFF_NOT_NEW")
		assertRunOpen(t, h, child, taskStep("a", 1), 1)
	})
}

// stopsOnce is a handler that runs ahead of the workflow in a fact's own transaction and, at the
// first owner's report it sees, stops task a of its issue there through engine, as the owner's
// stop_task would: the run of the report's step ends after the route read GitHub and before the
// report is applied.
type stopsOnce struct {
	engine  *workflow.Engine
	by      claim.Token
	stopped bool
}

func (s *stopsOnce) Apply(ctx context.Context, tx pgx.Tx, fact intake.Fact) (intake.Result, error) {
	completed, ok := fact.(intake.HandoffComplete)
	if !ok || completed.Step == 0 || s.stopped {
		return intake.Result{}, nil
	}
	s.stopped = true
	return s.engine.Apply(ctx, tx, intake.TaskStopped{Issue: completed.Issue, Task: "a", By: s.by, Generation: completed.Generation})
}

// The owner's report of its implementer step reads its open pull request from GitHub, and records
// it only with the report, in the report's own transaction: on `implementer:owner reviewer`, with
// GitHub showing #42 open and the record holding none, the owner reports step 1.
//
//  1. The run of step 1 ends while the route reads GitHub (the owner stops the task there): the
//     route answers 409 OWNER_STEP_NOT_RUNNING, and the issue's pull request record, the facts
//     applied and the outbox rows are as the stop left them: no pull request, no fact of it.
//  2. The run ends after the read and before the report is applied: the report is refused, and no
//     pull request is recorded.
//
// The controls: the pull request applied from the route's read in a transaction of its own, as
// the implementer's completion applies it, fails both rows; applied in its own transaction only
// where the run still runs, the second row.
func TestAStaleOwnersImplementationReportRecordsNoPullRequest(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	cfg := workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), ReviewRoundCap: 3}
	owner := claim.Token("legion-legion-legion-208-architect")
	seed := func(t *testing.T, h *harness) liveClaim {
		t.Helper()
		seedIssueAt(t, h, key, phase.Implementing)
		seedOwnerPlan(t, h, key, "implementer:owner reviewer", stepAt(1))
		startRuns(t, h, key, taskStep("a", 1), 1)
		return newLiveClaim(t, h, key, claim.RoleArchitect)
	}
	noPullRequest := func(t *testing.T, h *harness) {
		t.Helper()
		var pr *record.PullRequest
		if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			var err error
			pr, err = record.NewStore().PullRequest(ctx, tx, key)
			return err
		}); err != nil {
			t.Fatalf("read the pull request of %s: %v", key, err)
		}
		if pr != nil {
			t.Fatalf("the refused report left the pull request %+v recorded, want none", pr)
		}
	}
	counts := func(t *testing.T, h *harness) (facts, outbox int) {
		t.Helper()
		if err := h.store.Pool().QueryRow(context.Background(), "select count(*) from processed_events where source = 'github'").Scan(&facts); err != nil {
			t.Fatalf("count the facts: %v", err)
		}
		return facts, outboxRowsOf(t, h, key)
	}
	reportBody := func(t *testing.T, claimed liveClaim) map[string]any {
		return map[string]any{"grantId": claimed.grant(t), "issue": key, "step": 1, "task": "a", "run": 1, "summary": "built it",
			"commit": headSHA, "handoffId": claimed.writeHandoff("implement", 1), "handoffVersion": 1}
	}

	t.Run("the run ends while the route reads GitHub", func(t *testing.T) {
		t.Parallel()
		github := newHandoffGitHub(t)
		h := newWorkflowHandoffHarness(t, github, io.Discard)
		engine := workflow.New(record.NewStore(), cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
		claimed := seed(t, h)
		body := reportBody(t, claimed)
		var facts, outbox int
		github.set(func(g *handoffGitHub) {
			g.whileListing = func() {
				applyThrough(t, h, engine, "owner-stops-a", intake.TaskStopped{Issue: key, Task: "a", By: owner, Generation: issueGeneration(t, h, key)})
				facts, outbox = counts(t, h)
			}
		})
		refused(t, completeStep(h, body), http.StatusConflict, "OWNER_STEP_NOT_RUNNING")
		noPullRequest(t, h)
		if gotFacts, gotOutbox := counts(t, h); gotFacts != facts || gotOutbox != outbox {
			t.Fatalf("after the refused report %d facts of GitHub and %d outbox rows stand, want the %d and %d the stop left", gotFacts, gotOutbox, facts, outbox)
		}
	})

	t.Run("the run ends after the read, before the report is applied", func(t *testing.T) {
		t.Parallel()
		github := newHandoffGitHub(t)
		stops := &stopsOnce{by: owner}
		h := newWorkflowHandoffHarness(t, github, io.Discard, stops)
		stops.engine = workflow.New(record.NewStore(), cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
		claimed := seed(t, h)
		refused(t, completeStep(h, reportBody(t, claimed)), http.StatusConflict, "OWNER_STEP_NOT_RUNNING")
		if !stops.stopped {
			t.Fatal("the report reached no stop of its run: this case proves nothing")
		}
		noPullRequest(t, h)
	})
}
