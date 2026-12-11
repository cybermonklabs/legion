package api

import (
	"context"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func completeStep(h *harness, body map[string]any) *httptest.ResponseRecorder {
	h.t.Helper()
	return h.request(http.MethodPost, "/legion/v1/steps/complete", body, nil)
}

// Seed only waiting plans. recordtest places their actual tasks and runs.
func seedOwnerPlan(t *testing.T, h *harness, key, words string, place record.TaskPlace) {
	t.Helper()
	named, err := plan.ParseSteps(words)
	if err != nil {
		t.Fatal(err)
	}
	at := phase.Retro
	err = store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		issue, err := records.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		if issue == nil {
			return fmt.Errorf("issue %s is absent", key)
		}
		owner, err := record.OwnerClaim(*issue)
		if err != nil {
			return err
		}
		roles := plan.BuiltinRoles()
		steps := make([]record.PlanStep, len(named))
		for i, step := range named {
			steps[i] = record.PlanStep{Issue: key, Generation: issue.Generation, Task: "a", Position: i + 1, Role: step.Role, Type: roles[step.Role].Type, AgentKey: step.Key}
		}
		version := record.PlanVersion{Issue: key, Generation: issue.Generation, Version: 1, ArtifactID: "owner-plan", Source: record.PlanSourceOwner, GivenBy: owner}
		task := record.PlanTask{Issue: key, Generation: issue.Generation, Task: "a", PlanVersion: 1, BlockText: "Build and check the widget.", State: record.TaskWaiting}
		// This fixture replaces the seeded default with one owner-given task. PutPlan is a
		// version writer, not a deletion of tasks that an earlier version already held.
		if err := records.DeletePlan(ctx, tx, key, issue.Generation); err != nil {
			return err
		}
		if err := records.PutPlan(ctx, tx, version, []record.PlanTask{task}, record.NameAgents(nil, nil, nil, steps)); err != nil {
			return err
		}
		if place.Kind == record.PlaceStep {
			at = plan.RunsAs(steps[place.Position-1].Role)
		}
		_, err = recordtest.SeedAt(ctx, tx, records, *issue, at)
		return err
	})
	if err != nil {
		t.Fatalf("seed the owner's plan of %s: %v", key, err)
	}
	if at == phase.Accepting {
		if h.handoffs.issues == nil {
			h.handoffs.issues = map[string]dispatch.Issue{}
		}
		h.handoffs.issues[key] = dispatch.Issue{Key: key, Status: "needs_review", LastSeq: 7}
		recordSaw(t, h, key, "needs_review", "needs_review", 7)
	}
}

func ownerRunAt(t *testing.T, h *harness, key, task string, position int) record.Run {
	t.Helper()
	var run record.Run
	err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var found bool
		var err error
		run, found, err = record.NewStore().LatestRun(ctx, tx, key, record.ReportedPlace(position).StepPlace(task))
		if err == nil && !found {
			return fmt.Errorf("no actual run of %s/%s/%d", key, task, position)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return run
}

func restartOwnerRun(t *testing.T, h *harness, old record.Run, entry int64) record.Run {
	t.Helper()
	var run record.Run
	err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		if _, _, err := records.EndRun(ctx, tx, old.Ref, ""); err != nil {
			return err
		}
		var err error
		run, err = records.StartRun(ctx, tx, old.Ref.Task(), old.Ref.Place().TaskPlace(), record.RunStart{Claim: old.Claim, StartedAt: stillClock{}.Now(),
			Entry: record.RunEntry{Entry: entry, Task: "the new attempt"}, Record: func(ref record.StepRef) record.StepRecord {
				kept := old.Kept
				kept.ID = workflow.StepID(ref.Issue(), ref.Generation(), ref.Place(), ref.Starts())
				kept.StartedAt, kept.EndedAt, kept.Result = new(stillClock{}.Now()), nil, nil
				return kept
			}})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return run
}

func ownerReportBody(t *testing.T, owner liveClaim, run record.Run, fields map[string]any) map[string]any {
	t.Helper()
	body := map[string]any{"grantId": owner.grant(t), "issue": run.Ref.Issue(), "task": run.Ref.Task().String(), "step": run.Ref.Position(), "run": run.Ref.Starts(), "summary": "the step's report"}
	maps.Copy(body, fields)
	return body
}

func noOwnerFact(t *testing.T, facts *factRecorder) {
	t.Helper()
	if got := facts.recorded(); len(got) != 0 {
		t.Fatalf("refused report recorded %#v", got)
	}
}
func oneOwnerFact(t *testing.T, facts *factRecorder) intake.Fact {
	t.Helper()
	got := facts.recorded()
	if len(got) != 1 {
		t.Fatalf("recorded %#v, want one fact", got)
	}
	return got[0]
}

// parallelOwnerReportRow is for a row whose requests never read GitHub. It keeps a separate
// fake for the row, but registers its close on the serial parent: httptest.Server.Close
// closes the process-wide default transport's idle connections, so it must wait for every
// parallel row to finish.
func parallelOwnerReportRow(t *testing.T, name string, run func(*testing.T, *handoffGitHub)) {
	t.Helper()
	github := newHandoffGitHub(t)
	t.Run(name, func(t *testing.T) {
		t.Parallel()
		run(t, github)
	})
}

func TestCompleteStepIsTheOwnersReportOfItsOwnStep(t *testing.T) {
	// Each row owns its database, grants, supervisor and hooks. Only rows that never read
	// GitHub run in parallel, with their fake's cleanup owned by this serial parent.
	// Rows whose harness creates its own fake, and successful implementer reports, stay serial.
	const key = "LEGION-208"
	testOwnerRunIdentities(t)
	testOriginalOwnerRouteRows(t)
	t.Run("the implementer report carries its real run and entry", func(t *testing.T) {
		h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
		seedIssueAt(t, h, key, phase.Admitted)
		seedOwnerPlan(t, h, key, "implementer:owner reviewer", record.ReportedPlace(1))
		run := restartOwnerRun(t, h, ownerRunAt(t, h, key, "a", 1), 3)
		seedPullRequest(t, h, key, headSHA)
		owner := newLiveClaim(t, h, key, claim.RoleArchitect)
		handoff := owner.writeHandoff("implement", 1)
		taken(t, "complete_step", completeStep(h, ownerReportBody(t, owner, run, map[string]any{"commit": headSHA, "handoffId": handoff, "handoffVersion": 1})))
		fact, ok := oneOwnerFact(t, facts).(intake.HandoffComplete)
		if !ok || fact.OwnerRun != run.Ref || fact.Task != "a" || fact.Role != claim.RoleImplementer || fact.Claim != owner.token || fact.Entry != 3 || fact.Commit != headSHA || fact.HandoffRecord != handoff || fact.Opened != nil {
			t.Fatalf("report = %#v, want the owner's stored run, entry, commit and handoff", fact)
		}
	})
	for _, tc := range []struct {
		name, words string
		reported    int
		wrong       bool
		code        string
		status      int
	}{
		{"another place", "implementer:owner reviewer", 2, false, "OWNER_STEP_NOT_RUNNING", 409},
		{"a fresh worker's step", "implementer reviewer", 1, false, "OWNER_STEP_NOT_RUNNING", 409},
		{"another architect", "implementer:owner reviewer", 1, true, "NOT_THE_OWNER", 403},
	} {
		parallelOwnerReportRow(t, tc.name, func(t *testing.T, github *handoffGitHub) {
			h, facts := newHandoffHarness(t, github, nil, nil)
			seedIssueAt(t, h, key, phase.Admitted)
			seedOwnerPlan(t, h, key, tc.words, record.ReportedPlace(1))
			run := ownerRunAt(t, h, key, "a", 1)
			owner := newLiveClaim(t, h, key, claim.RoleArchitect)
			if tc.wrong {
				seedIssueAt(t, h, "LEGION-900", phase.Admitted)
				owner = newLiveClaim(t, h, "LEGION-900", claim.RoleArchitect)
			}
			refused(t, completeStep(h, ownerReportBody(t, owner, run, map[string]any{"step": tc.reported, "commit": headSHA, "verdict": "pass"})), tc.status, tc.code)
			noOwnerFact(t, facts)
		})
	}
	for _, tc := range []struct {
		words, word, code string
		position          int
	}{
		{"tester:owner", "test", "TESTER_VERDICT_REQUIRED", 1},
		{"implementer reviewer:owner", "review", "STEP_VERDICT_REQUIRED", 2},
	} {
		parallelOwnerReportRow(t, "verdict of "+tc.words, func(t *testing.T, github *handoffGitHub) {
			h, facts := newHandoffHarness(t, github, nil, nil)
			seedIssueAt(t, h, key, phase.Admitted)
			seedOwnerPlan(t, h, key, tc.words, record.ReportedPlace(tc.position))
			owner := newLiveClaim(t, h, key, claim.RoleArchitect)
			run := ownerRunAt(t, h, key, "a", tc.position)
			fields := map[string]any{"commit": headSHA, "handoffId": owner.writeHandoff(tc.word, 1), "handoffVersion": 1}
			refused(t, completeStep(h, ownerReportBody(t, owner, run, fields)), 400, tc.code)
			noOwnerFact(t, facts)
			fields["verdict"] = "fail"
			if tc.position > 1 {
				fields["returnTo"] = 1
			}
			taken(t, "complete_step", completeStep(h, ownerReportBody(t, owner, run, fields)))
			fact, ok := oneOwnerFact(t, facts).(intake.HandoffComplete)
			if !ok || fact.OwnerRun != run.Ref || fact.Claim != owner.token || fact.Commit != headSHA || fact.Verdict != "fail" {
				t.Fatalf("verdict report = %#v", fact)
			}
		})
	}
	for _, verdict := range []string{"pass", "fail"} {
		parallelOwnerReportRow(t, "acceptance "+verdict, func(t *testing.T, github *handoffGitHub) {
			h, facts := newHandoffHarness(t, github, nil, nil)
			seedIssueAt(t, h, key, phase.Admitted)
			seedOwnerPlan(t, h, key, "implementer acceptance:owner", record.ReportedPlace(2))
			owner := newLiveClaim(t, h, key, claim.RoleArchitect)
			run := ownerRunAt(t, h, key, "a", 2)
			taken(t, "complete_step", completeStep(h, ownerReportBody(t, owner, run, map[string]any{"commit": headSHA, "verdict": verdict})))
			entry := record.StepEntry{Place: run.Ref.Place(), Starts: run.Ref.Starts()}
			switch fact := oneOwnerFact(t, facts).(type) {
			case intake.SignOff:
				if verdict != "pass" || fact.By != owner.token || fact.Task != "a" || fact.Entry != entry || fact.Commit != headSHA {
					t.Fatalf("sign-off = %#v", fact)
				}
			case intake.BackwardMove:
				if verdict != "fail" || fact.By != owner.token || fact.Task != "a" || fact.Entry != entry || fact.Commit != headSHA || fact.ReturnTo != 1 || fact.To != phase.Implementing {
					t.Fatalf("backward = %#v", fact)
				}
			default:
				t.Fatalf("acceptance applied %T", fact)
			}
		})
		parallelOwnerReportRow(t, "delayed acceptance "+verdict, func(t *testing.T, github *handoffGitHub) {
			h, facts := newHandoffHarness(t, github, nil, nil)
			seedIssueAt(t, h, key, phase.Admitted)
			seedOwnerPlan(t, h, key, "implementer acceptance:owner", record.ReportedPlace(2))
			owner := newLiveClaim(t, h, key, claim.RoleArchitect)
			old := ownerRunAt(t, h, key, "a", 2)
			current := restartOwnerRun(t, h, old, 0)
			message := refused(t, completeStep(h, ownerReportBody(t, owner, old, map[string]any{"commit": headSHA, "verdict": verdict})), 409, "OWNER_STEP_NOT_RUNNING")
			if !strings.Contains(message, fmt.Sprintf("Your open run is step 2 of task a at run %d", current.Ref.Starts())) {
				t.Fatalf("stale report refusal omits its actual replacement run: %q", message)
			}
			noOwnerFact(t, facts)
			if got := ownerRunAt(t, h, key, "a", 2); got.Ref != current.Ref || got.Mark != record.RunOpen {
				t.Fatalf("delayed report changed run: %+v", got)
			}
		})
		parallelOwnerReportRow(t, "held acceptance "+verdict, func(t *testing.T, github *handoffGitHub) {
			h, facts := newHandoffHarness(t, github, nil, nil)
			seedIssueAt(t, h, key, phase.Admitted)
			seedOwnerPlan(t, h, key, "implementer acceptance:owner", record.ReportedPlace(2))
			owner := newLiveClaim(t, h, key, claim.RoleArchitect)
			run := ownerRunAt(t, h, key, "a", 2)
			if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				return record.NewStore().HoldTask(ctx, tx, run.Ref.Task(), record.HoldEscalated)
			}); err != nil {
				t.Fatal(err)
			}
			message := refused(t, completeStep(h, ownerReportBody(t, owner, run, map[string]any{"commit": headSHA, "verdict": verdict})), 409, "OWNER_STEP_NOT_RUNNING")
			if strings.Contains(message, "Your open run is") {
				t.Fatalf("held report refusal suggests the same run that was refused: %q", message)
			}
			if !strings.Contains(message, fmt.Sprintf("step 2 of task a of %s at run %d", key, run.Ref.Starts())) {
				t.Fatalf("held report refusal omits the rejected run: %q", message)
			}
			noOwnerFact(t, facts)
			if got := ownerRunAt(t, h, key, "a", 2); got.Ref != run.Ref || got.Mark != record.RunOpen {
				t.Fatalf("held report changed run: %+v", got)
			}
		})
		t.Run("acceptance overtaken after its read "+verdict, func(t *testing.T) {
			h, _, _ := newEntryHarness(t)
			seedIssueAt(t, h, key, phase.Admitted)
			seedOwnerPlan(t, h, key, "implementer acceptance:owner", record.ReportedPlace(2))
			owner := newLiveClaim(t, h, key, claim.RoleArchitect)
			old := ownerRunAt(t, h, key, "a", 2)
			body := ownerReportBody(t, owner, old, map[string]any{"commit": headSHA, "verdict": verdict})
			h.supervisor.mu.Lock()
			h.supervisor.beforeMachine = func() {
				h.supervisor.mu.Lock()
				h.supervisor.beforeMachine = func() { restartOwnerRun(t, h, old, 0) }
				h.supervisor.mu.Unlock()
			}
			h.supervisor.mu.Unlock()
			// The report read run 1, and run 2 started before the act's fence (the sign-off's or the
			// move's) read the entry, which refuses the stale entry by its own code.
			stale := map[string]string{"pass": "SIGNOFF_STALE_ENTRY", "fail": "BACKWARD_STALE_ENTRY"}[verdict]
			refused(t, completeStep(h, body), 409, stale)
			if got := ownerRunAt(t, h, key, "a", 2); got.Mark != record.RunOpen || got.Ref.Starts() != old.Ref.Starts()+1 {
				t.Fatalf("new acceptance changed: %+v", got)
			}
		})
	}
	for _, missing := range []string{"task", "run", "step"} {
		parallelOwnerReportRow(t, "missing "+missing, func(t *testing.T, github *handoffGitHub) {
			h, facts := newHandoffHarness(t, github, nil, nil)
			seedIssueAt(t, h, key, phase.Admitted)
			seedOwnerPlan(t, h, key, "implementer acceptance:owner", record.ReportedPlace(2))
			owner := newLiveClaim(t, h, key, claim.RoleArchitect)
			run := ownerRunAt(t, h, key, "a", 2)
			body := ownerReportBody(t, owner, run, map[string]any{"commit": headSHA, "verdict": "pass"})
			delete(body, missing)
			refused(t, completeStep(h, body), 400, "MISSING_FIELD")
			noOwnerFact(t, facts)
			if got := ownerRunAt(t, h, key, "a", 2); got.Ref != run.Ref || got.Mark != record.RunOpen {
				t.Fatalf("missing field changed run: %+v", got)
			}
		})
	}
	for _, commit := range []string{headSHA[:12], strings.ToUpper(headSHA)} {
		parallelOwnerReportRow(t, "invalid commit "+commit, func(t *testing.T, github *handoffGitHub) {
			h, facts := newHandoffHarness(t, github, nil, nil)
			seedIssueAt(t, h, key, phase.Admitted)
			seedOwnerPlan(t, h, key, "acceptance:owner", record.ReportedPlace(1))
			owner := newLiveClaim(t, h, key, claim.RoleArchitect)
			refused(t, completeStep(h, ownerReportBody(t, owner, ownerRunAt(t, h, key, "a", 1), map[string]any{"commit": commit, "verdict": "pass"})), 400, "INVALID_COMMIT")
			noOwnerFact(t, facts)
		})
	}
	t.Run("the owner's retro is rated", func(t *testing.T) {
		h, _, _ := newEntryHarness(t)
		seedIssueAt(t, h, key, phase.Admitted)
		seedOwnerPlan(t, h, key, "tester", record.ReportedPlace(0))
		owner := newLiveClaim(t, h, key, claim.RoleArchitect)
		run := ownerRunAt(t, h, key, "a", 0)
		refused(t, completeStep(h, ownerReportBody(t, owner, run, nil)), 400, "PLAN_RATING_REQUIRED")
		taken(t, "complete_step", completeStep(h, ownerReportBody(t, owner, run, map[string]any{"planRating": 4, "planReason": "The steps fit the work."})))
		assertIssuePhase(t, h, phase.Done)
	})
}

func TestCompleteStepRouteGolden(t *testing.T) {
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	seedIssueAt(t, h, "LEGION-208", phase.Admitted)
	seedOwnerPlan(t, h, "LEGION-208", "implementer acceptance:owner", record.ReportedPlace(2))
	owner := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	run := ownerRunAt(t, h, "LEGION-208", "a", 2)
	for _, missing := range []string{"task", "run"} {
		body := ownerReportBody(t, owner, run, map[string]any{"commit": headSHA, "verdict": "pass"})
		delete(body, missing)
		response := completeStep(h, body)
		var failure Failure
		decodeInto(t, response, &failure)
		if response.Code != http.StatusBadRequest || failure.Code != "MISSING_FIELD" {
			t.Fatalf("missing %s = %d %+v", missing, response.Code, failure)
		}
		golden(t, "step-complete-missing-"+missing+".json", failure)
	}
	noOwnerFact(t, facts)
	response := completeStep(h, ownerReportBody(t, owner, run, map[string]any{"commit": headSHA, "verdict": "pass"}))
	taken(t, "complete_step", response)
	var answer CompleteStepResponse
	decodeInto(t, response, &answer)
	golden(t, "step-complete.json", answer)
}

type stopsOwnerReport struct {
	engine  *workflow.Engine
	stopped bool
}

func (s *stopsOwnerReport) Apply(ctx context.Context, tx pgx.Tx, fact intake.Fact) (intake.Result, error) {
	report, ok := fact.(intake.HandoffComplete)
	if !ok || report.OwnerRun.Task().String() == "" || s.stopped {
		return intake.Result{}, nil
	}
	s.stopped = true
	return s.engine.Apply(ctx, tx, intake.TaskStopped{Issue: report.Issue, Task: report.Task, By: report.Claim, Generation: report.Generation})
}

func TestAStaleOwnersImplementationReportRecordsNoPullRequest(t *testing.T) {
	for _, duringRead := range []bool{true, false} {
		t.Run(fmt.Sprint("during GitHub read: ", duringRead), func(t *testing.T) {
			github := newHandoffGitHub(t)
			stop := &stopsOwnerReport{engine: handoffEngine()}
			var h *harness
			if duringRead {
				h = newWorkflowHandoffHarness(t, github, io.Discard)
			} else {
				h = newWorkflowHandoffHarness(t, github, io.Discard, stop)
			}
			seedIssueAt(t, h, "LEGION-208", phase.Admitted)
			seedOwnerPlan(t, h, "LEGION-208", "implementer:owner reviewer", record.ReportedPlace(1))
			owner := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
			run := ownerRunAt(t, h, "LEGION-208", "a", 1)
			var stoppedFacts, stoppedOutbox int
			if duringRead {
				github.set(func(g *handoffGitHub) {
					g.whileListing = func() {
						inEngineFact(t, h, stop.engine, func(ctx context.Context, tx pgx.Tx) error {
							result, err := stop.engine.Apply(ctx, tx, intake.TaskStopped{Issue: "LEGION-208", Task: "a", By: owner.token, Generation: 1})
							if err == nil && result.Refusal != nil {
								t.Fatalf("stop the task during the read: %+v", result.Refusal)
							}
							return err
						})
						stoppedFacts, stoppedOutbox = ownerReportCounts(t, h)
					}
				})
			}
			body := ownerReportBody(t, owner, run, map[string]any{"commit": headSHA, "handoffId": owner.writeHandoff("implement", 1), "handoffVersion": 1})
			refused(t, completeStep(h, body), 409, "OWNER_STEP_NOT_RUNNING")
			if !duringRead && !stop.stopped {
				t.Fatal("report never reached transactional stop")
			}
			var count int
			if err := h.store.Pool().QueryRow(t.Context(), "select count(*) from pull_requests where issue=$1", "LEGION-208").Scan(&count); err != nil {
				t.Fatal(err)
			}
			if count != 0 {
				t.Fatalf("refused owner report committed %d pull requests", count)
			}
			if duringRead {
				if facts, outbox := ownerReportCounts(t, h); facts != stoppedFacts || outbox != stoppedOutbox {
					t.Fatalf("refused report changed the stop's %d GitHub facts/%d outbox rows to %d/%d", stoppedFacts, stoppedOutbox, facts, outbox)
				}
			}
		})
	}
}
