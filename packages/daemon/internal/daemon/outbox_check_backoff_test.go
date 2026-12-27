package daemon

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func failedImplementer(t *testing.T, sup *supervisor, issue record.Issue, cause supervise.FailureCause, budgets supervise.Budgets) *supervise.Machine {
	t.Helper()
	token, err := claim.NewToken("legion", issue.Key, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	machine, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: claim.RoleImplementer, Generation: 1,
		State: supervise.StateFailed, Failure: "the claim failed for the test", FailureCause: cause, FailedAt: time.Now().Add(-time.Hour), Budgets: budgets,
		Session: "ses_implementer", SessionFile: "/sessions/implementer.jsonl"})
	if err != nil {
		t.Fatal(err)
	}
	return machine
}

func checkLookRetry(t *testing.T, cause supervise.FailureCause, budgets supervise.Budgets) (supervise.Claim, int) {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	root := checkRoot()
	putOutboxIssue(t, pool, records, root)
	putProductionCheck(t, pool, records, openCheck(root, "a1b2c3d4"))
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	machine := failedImplementer(t, sup, root, cause, budgets)
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), log: quietLogger(), now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	if err := runner.execute(context.Background(), checkStart(t, root, 1)); err != nil {
		t.Fatalf("the look's start against the failed implementer = %v, want it retried", err)
	}
	return machine.Claim(), len(rt.CallsOf("Resume"))
}

func TestCheckLookStartRetriesAFailedClaimWithOneAttemptLeft(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		cause  supervise.FailureCause
		failed supervise.Budgets
		want   supervise.Budgets
	}{
		{name: "launch failures at the limit", cause: supervise.CauseDied,
			failed: supervise.Budgets{LaunchFailures: 2}, want: supervise.Budgets{LaunchFailures: 1}},
		{name: "launch failures at the limit, a prompt failure beside them", cause: supervise.CauseNeverRegistered,
			failed: supervise.Budgets{LaunchFailures: 2, PromptFailures: 1}, want: supervise.Budgets{LaunchFailures: 1, PromptFailures: 1}},
		{name: "deaths at the launch failure limit", cause: supervise.CauseDied,
			failed: supervise.Budgets{LaunchFailures: 1, Deaths: 2}, want: supervise.Budgets{LaunchFailures: 1, Deaths: 1}},
		{name: "prompt retirements at their limit", cause: supervise.CausePromptRetiresExhausted,
			failed: supervise.Budgets{PromptFailures: 2, PromptRetires: 2}, want: supervise.Budgets{PromptFailures: 1, PromptRetires: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, resumes := checkLookRetry(t, tc.cause, tc.failed)
			if got.State == supervise.StateFailed || resumes != 1 {
				t.Fatalf("the implementer after the look's start = %s with %d resumes, want it retried on its session once", got.State, resumes)
			}
			if got.Budgets != tc.want {
				t.Fatalf("the implementer's budgets after the look's retry = %+v, want %+v: one attempt left of each budget the failure spent, the rest as it left them", got.Budgets, tc.want)
			}
			if got.Failure != "" || got.FailureCause != "" {
				t.Fatalf("the implementer after the look's retry still records its failure %q (%s)", got.Failure, got.FailureCause)
			}
		})
	}
}

func TestACheckRoleProviderErrorIsRetriedWithAFreshRunAtTheNextLook(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		cause  supervise.FailureCause
		failed supervise.Budgets
	}{
		{name: "a provider error", cause: supervise.CauseProviderError, failed: supervise.Budgets{LaunchFailures: 1, PromptFailures: 1}},
		{name: "a prompt refused at launch", cause: supervise.CauseLaunchRefused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, resumes := checkLookRetry(t, tc.cause, tc.failed)
			if got.State == supervise.StateFailed || resumes != 1 {
				t.Fatalf("the implementer after the look's start = %s with %d resumes, want it retried on its session once", got.State, resumes)
			}
			if got.Budgets != (supervise.Budgets{}) {
				t.Fatalf("the implementer's budgets after the look's retry of %s = %+v, want a fresh run", tc.cause, got.Budgets)
			}
		})
	}
}

func checkLookStart(t *testing.T, r *builderRig, issue string, look int) record.OutboxRow {
	t.Helper()
	rows, err := r.pool.Query(r.ctx, `select id, kind, issue, payload from outbox
		where kind = 'supervise' and issue = $1 and payload->>'op' = 'start' and (payload->>'checkLook')::int = $2 order by id`, issue, look)
	if err != nil {
		t.Fatalf("read the start rows of %s: %v", issue, err)
	}
	starts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (record.OutboxRow, error) {
		var out record.OutboxRow
		return out, row.Scan(&out.ID, &out.Kind, &out.Issue, &out.Payload)
	})
	if err != nil || len(starts) != 1 {
		t.Fatalf("the start rows of %s's look %d = %+v (%v), want one", issue, look, starts, err)
	}
	return starts[0]
}

func TestACheckRolesOneAttemptThatFailsEndsTheLookAndItsStartRunAgainLaunchesNothing(t *testing.T) {
	t.Parallel()
	r := newBuilderRig(t)
	root := checkRoot()
	check := openCheck(root, "a1b2c3d4")
	check.LookOpen, check.FailedLooks = false, 1
	r.put(root)
	putProductionCheck(t, r.pool, r.records, check)
	r.openTree(root.Key)
	failed := r.suspended(root.Key, root.Key, claim.RoleImplementer)
	failed.State = supervise.StateFailed
	failed.Failure, failed.FailureCause, failed.FailedAt = "the claim failed for the test", supervise.CauseNeverRegistered, time.Now().Add(-time.Hour)
	failed.Budgets = supervise.Budgets{LaunchFailures: 2}
	r.admitClaims(failed)
	r.restoreClaims()
	refused := fake.SpawnResult{Err: errors.New("the pod died in workspace-init")}
	r.rt.ScriptResume(refused, refused, refused)
	launches := func() int { return len(r.rt.CallsOf("Resume")) + len(r.rt.CallsOf("Spawn")) }

	r.apply("check-wake", intake.CheckWakeDue{Issue: root.Key, Look: 1, OpenedAt: check.OpenedAt, Reason: "the retry of a look nobody reported: claim failed"})
	start := checkLookStart(t, r, root.Key, 2)
	started := time.Now()
	if err := r.runner.execute(r.ctx, start); err != nil {
		t.Logf("look 2's start against the failed implementer = %v", err)
	}
	r.settle()
	if got := launches(); got != 1 {
		t.Fatalf("the runtime was asked for %d launches by look 2's start, want the one attempt", got)
	}
	if c := r.claimOf(root.Key, claim.RoleImplementer); c.State != supervise.StateFailed || c.Budgets.LaunchFailures != 2 {
		t.Fatalf("the implementer after its one attempt failed = %s with budgets %+v, want it failed again at its launch limit of 2", c.State, c.Budgets)
	}
	ended := readProductionCheck(t, r.pool, r.records, root.Key)
	if !ended.Open() || ended.LookOpen || ended.Looks != 2 || ended.FailedLooks != 2 || ended.WakeAt == nil ||
		ended.WakeAt.Before(started.Add(2*workflow.CheckLookBound)) || ended.WakeAt.After(time.Now().Add(2*workflow.CheckLookBound)) {
		t.Fatalf("the check after its implementer failed in look 2 = %+v, want look 2 ended, 2 failed looks in a row and the next look %s out", ended, 2*workflow.CheckLookBound)
	}

	if err := r.runner.execute(r.ctx, start); err != nil {
		t.Fatalf("look 2's start run again = %v, want it to finish without acting", err)
	}
	r.settle()
	if got := launches(); got != 1 {
		t.Fatalf("the runtime was asked for %d launches after look 2's start ran again, want still the one attempt", got)
	}
	if c := r.claimOf(root.Key, claim.RoleImplementer); c.State != supervise.StateFailed {
		t.Fatalf("the implementer after look 2's start ran again = %s, want it still failed", c.State)
	}
}

func TestProductionLookRetryRestartsItsRetiredTester(t *testing.T) {
	t.Parallel()
	productionLookRetryReports(t, true)
}

func TestProductionLookRetryReachesItsLiveTester(t *testing.T) {
	t.Parallel()
	productionLookRetryReports(t, false)
}

func productionLookRetryReports(t *testing.T, retired bool) {
	t.Helper()
	r := newBuilderRig(t)
	issue := checkRoot()
	r.put(issue)
	r.openTree(issue.Key)
	tester := r.live(issue.Key, issue.Key, claim.RoleTester)
	reviewer := r.live(issue.Key, issue.Key, claim.RoleReviewer)
	tester.CapabilityHash = []byte("tester capability")
	reviewer.CapabilityHash = []byte("reviewer capability")
	if retired {
		tester.State, tester.Locator = supervise.StateQueued, nil
	}
	r.admitClaims(tester, reviewer)
	r.restoreClaims()

	check := openCheck(issue, "a1b2c3d4")
	wake := check.OpenedAt.Add(time.Minute)
	check.LookOpen, check.FailedLooks, check.WakeAt = false, 1, &wake
	check.Role, check.Generation = claim.RoleTester, issue.Generation
	worked := tester.Token
	if retired {
		worked = reviewer.Token
	}
	const task = "a"
	check.Task = task
	at := check.OpenedAt.Add(-time.Minute)
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		plan := record.PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1,
			ArtifactID: "production-check-plan", Source: record.PlanSourceOwner, GivenAt: at}
		if err := r.records.PutPlan(ctx, tx, plan,
			[]record.PlanTask{{Issue: issue.Key, Generation: issue.Generation, Task: task, PlanVersion: 1, State: record.TaskRunning}},
			[]record.PlanStep{{Issue: issue.Key, Generation: issue.Generation, Task: task, Position: 1, Role: "tester", Type: "testing"}}); err != nil {
			return err
		}
		place := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
		run, err := r.records.StartRun(ctx, tx, storedTaskID(t, tx, r.records, issue.Key, issue.Generation, task), place,
			record.RunStart{Claim: worked, StartedAt: at, Record: func(ref record.StepRef) record.StepRecord {
				return record.StepRecord{ID: workflow.StepID(ref.Issue(), ref.Generation(), ref.Place(), ref.Starts()),
					Task: task, Kind: place.Kind, Step: 1, Role: "tester", Agent: string(worked), Generation: issue.Generation, StartedAt: &at}
			}})
		if err != nil {
			return err
		}
		_, _, err = r.records.EndRun(ctx, tx, run.Ref, "")
		return err
	}); err != nil {
		t.Fatalf("record the ended tester step: %v", err)
	}
	putProductionCheck(t, r.pool, r.records, check)

	runProductionLookWake(t, r, check)
	r.run()

	recipient := r.machine(issue.Key, claim.RoleReviewer)
	if recipient.Claim().Pending == nil {
		recipient = r.machine(issue.Key, claim.RoleTester)
		if retired {
			generation := recipient.Claim().Generation
			r.handle(issue.Key, claim.RoleTester, supervise.StreamHello{Claim: tester.Token, Generation: generation})
			r.handle(issue.Key, claim.RoleTester, supervise.RequestRegister{Claim: tester.Token, Generation: generation,
				Session: tester.Session, SessionFile: tester.SessionFile, CapabilityHash: tester.CapabilityHash,
				PluginContract: tester.PluginContract})
			r.handle(issue.Key, claim.RoleTester, supervise.RequestReady{Claim: tester.Token, Generation: generation, Session: tester.Session})
		}
	}
	held := recipient.Claim()
	if held.Pending == nil || len(r.delivered(issue.Key, held.Role)) != 1 ||
		held.Pending.CheckLook.Look != 2 || !held.Pending.CheckLook.OpenedAt.Equal(check.OpenedAt) {
		t.Fatalf("%s did not receive look 2 of the check", held.Role)
	}

	response := reportHeldProductionLook(t, r, held)
	if response.Code != http.StatusOK || held.Role != claim.RoleTester {
		t.Fatalf("look 2 reached %s; its handoff_complete returned %d %s; want tester reporting successfully",
			held.Role, response.Code, response.Body)
	}
	r.wantNothingSent(issue.Key, claim.RoleReviewer)
	if got := readCheckOpenedAt(t, r.pool, r.records, check); got.Open() || got.Outcome != record.CheckRecorded {
		t.Fatalf("the reported check is open=%t with outcome %q; want recorded", got.Open(), got.Outcome)
	}
}

func reportHeldProductionLook(t *testing.T, r *builderRig, held supervise.Claim) *httptest.ResponseRecorder {
	t.Helper()

	grants := credential.New(nil)
	handler := api.NewServer("127.0.0.1", 0, api.Options{
		Supervisor: r.sup, Project: "legion", DispatchProject: builderProject, Pool: r.pool,
		Handlers: r.runner.handlers, Record: r.records, Grants: grants, Log: quietLogger(),
	}).Handler
	grant, err := grants.Mint(held)
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(api.HandoffCompleteRequest{GrantID: grant.ID, Summary: "production carries the merge", Verdict: "pass",
		CheckOpenedAt: &held.Pending.CheckLook.OpenedAt, LookID: held.Pending.LookID})
	if err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/legion/v1/handoff/complete", bytes.NewReader(body)))
	return response
}

func runProductionLookWake(t *testing.T, r *builderRig, check record.ProductionCheck) {
	t.Helper()
	row := mustOutboxRow(t, check.Issue, record.CheckWakeDue{Look: 1, OpenedAt: check.OpenedAt, WakeAt: *check.WakeAt,
		Reason: "the retry of a look nobody reported: look bound"}, *check.WakeAt)
	row.ID = 101
	if err := r.runner.execute(r.ctx, row); err != nil {
		t.Fatalf("execute the due look retry: %v", err)
	}
}

func TestProductionLookRetryHoldsAfterTreeCleanup(t *testing.T) {
	t.Parallel()
	t.Run("missing claim", func(t *testing.T) { productionLookHoldsAfterTreeCleanup(t, false) })
	t.Run("retired claim", func(t *testing.T) { productionLookHoldsAfterTreeCleanup(t, true) })
}

func productionLookHoldsAfterTreeCleanup(t *testing.T, retired bool) {
	t.Helper()
	r := newBuilderRig(t)
	issue := checkRoot()
	issue.LingerUntil = nil
	r.put(issue)
	r.openTree(issue.Key)
	if retired {
		tester := r.live(issue.Key, issue.Key, claim.RoleTester)
		tester.State, tester.Locator = supervise.StateQueued, nil
		r.admitClaims(tester)
		r.restoreClaims()
	}
	closeProductionLookTree(t, r, issue.Key)
	check := openCheck(issue, "a1b2c3d4")
	wake := check.OpenedAt.Add(time.Minute)
	check.Role, check.LookOpen, check.WakeAt = claim.RoleTester, false, &wake
	check.BoundAt = wake.Add(time.Minute)
	putProductionCheck(t, r.pool, r.records, check)
	runProductionLookWake(t, r, check)
	r.run()

	if got := readCheckOpenedAt(t, r.pool, r.records, check); !got.Open() || got.LookOpen || got.WakeAt != nil {
		t.Fatalf("the unavailable tester left check open=%t, look open=%t, wake=%v; want the check held at its bound",
			got.Open(), got.LookOpen, got.WakeAt)
	}
	wantOneHeldNotice(t, r, check)
	bound := mustOutboxRow(t, issue.Key, record.CheckBound{OpenedAt: check.OpenedAt}, check.BoundAt)
	bound.ID = 102
	if err := r.runner.execute(r.ctx, bound); err != nil {
		t.Fatalf("execute the check's bound: %v", err)
	}
	r.run()
	if got := readCheckOpenedAt(t, r.pool, r.records, check); got.Open() || got.Outcome != record.CheckNotRun {
		t.Fatalf("at its bound the check is open=%t with outcome %q; want not run", got.Open(), got.Outcome)
	}
	if got := len(r.rt.CallsOf("Spawn")) + len(r.rt.CallsOf("Resume")); got != 0 {
		t.Fatalf("the closed tree got %d launches; want none", got)
	}
	wantOneHeldNotice(t, r, check)
}

func closeProductionLookTree(t *testing.T, r *builderRig, key string) {
	t.Helper()
	if err := store.TransactScoped(r.ctx, r.pool, "close a production check's tree", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		life, err := treelifecycle.ReserveCleanup(ctx, tx, "legion", key, treelifecycle.AuthorityWorkflow)
		if err != nil {
			return err
		}
		return treelifecycle.ConfirmCleanup(ctx, tx, "legion", key, life.Epoch)
	}); err != nil {
		t.Fatalf("confirm tree cleanup: %v", err)
	}
}

func wantOneHeldNotice(t *testing.T, r *builderRig, check record.ProductionCheck) {
	t.Helper()
	var notices int
	if err := r.pool.QueryRow(r.ctx, `select count(*) from outbox where issue = $1 and kind = 'controller_notice'
		and payload->>'kind' = 'production-check-held' and payload->>'role' = $2`,
		check.Issue, string(check.Role)).Scan(&notices); err != nil || notices != 1 {
		t.Fatalf("the held check queued %d held notices for %s (%v); want one", notices, check.Role, err)
	}
}

func TestASavedProductionLookResumesOnlyOnItsReportingRole(t *testing.T) {
	t.Parallel()
	for _, role := range []claim.Role{claim.RoleTester, claim.RoleReviewer} {
		t.Run(string(role), func(t *testing.T) {
			r := newBuilderRig(t)
			issue := checkRoot()
			r.put(issue)
			r.openTree(issue.Key)
			check := openCheck(issue, "a1b2c3d4")
			check.Role = claim.RoleTester
			putProductionCheck(t, r.pool, r.records, check)
			answers := &workflowRuntime{pool: r.pool, records: r.records}
			r.sup.deps.LookHolds = answers.lookHolds

			worker := r.suspended(issue.Key, issue.Key, role)
			r.admitClaims(worker)
			saved := supervise.Delivery{ID: "outbox:57", Task: "Production check of " + issue.Key,
				Role: claim.RoleTester, Generation: issue.Generation, QueuedAt: check.OpenedAt,
				CheckLook: supervise.CheckLook{Look: 1, OpenedAt: check.OpenedAt}, LookID: check.CurrentLookID()}
			if err := r.st.PutDelivery(r.ctx, worker.Token, saved); err != nil {
				t.Fatal(err)
			}
			r.restoreClaims()
			r.handle(issue.Key, role, supervise.RequestSpawn{Claim: worker.Token})
			r.boot(issue.Key, role)

			received := false
			for _, id := range r.delivered(issue.Key, role) {
				received = received || id == saved.ID
			}
			if want := role == claim.RoleTester; received != want {
				t.Fatalf("%s received the saved tester look = %t; want %t", role, received, want)
			}
		})
	}
}

func TestAPersistedReassessmentStartChecksTheEligibleClaimForPhaseWork(t *testing.T) {
	t.Parallel()
	r := newBuilderRig(t)
	issue := checkRoot()
	check := openCheck(issue, "a1b2c3d4")
	issue.Generation, issue.NextChange, issue.NextChangeFollows, issue.NextChangeFollowsRepo = 2, 2, check.Number, check.Repo
	issue.Phase, issue.Status, issue.LingerUntil = phase.Reviewing, "needs_review", nil
	issue.Merge = record.Merge{Repo: check.Repo, Number: check.Number, SHA: check.MergeSHA,
		Head: stepRecordsHead, Base: issue.DefaultBranch, MergedAt: check.OpenedAt.Add(-time.Hour)}
	wait, err := json.Marshal(record.StoredWait{NextChange: &record.WaitChange{Generation: issue.Generation,
		Reasons: []record.WaitReason{{ID: 1, Kind: record.DefectKindProduction, Head: check.MergeSHA}}}})
	if err != nil {
		t.Fatal(err)
	}
	issue.CloseWait = wait
	r.put(issue)
	r.openTree(issue.Key)
	tester := r.live(issue.Key, issue.Key, claim.RoleTester)
	tester.Token = mustClaimToken(t, issue.Key, "tester-2")
	tester.Locator, tester.CapabilityHash = workingPane(tester.Token), []byte("tester capability")
	reviewer := r.live(issue.Key, issue.Key, claim.RoleReviewer)
	r.admitClaims(tester, reviewer)
	r.restoreClaims()

	const checkTask, reviewTask = "a", "b"
	check.Role, check.Generation, check.Task = claim.RoleTester, issue.Generation, checkTask
	putProductionCheck(t, r.pool, r.records, check)
	place := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := r.records.PutMergeSnapshot(ctx, tx, issue.Key, issue.Merge); err != nil {
			return err
		}
		plan := record.PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1,
			ArtifactID: "reassessment-plan", Source: record.PlanSourceOwner, GivenAt: check.OpenedAt}
		tasks := []record.PlanTask{
			{Issue: issue.Key, Generation: issue.Generation, Task: checkTask, PlanVersion: 1, State: record.TaskRunning, Place: place},
			{Issue: issue.Key, Generation: issue.Generation, Task: reviewTask, PlanVersion: 1, State: record.TaskRunning, Place: place},
		}
		steps := []record.PlanStep{
			{Issue: issue.Key, Generation: issue.Generation, Task: checkTask, Position: 1, Role: "tester", Type: "testing"},
			{Issue: issue.Key, Generation: issue.Generation, Task: reviewTask, Position: 1, Role: "reviewer", Type: "review"},
		}
		if err := seedRunningPlan(ctx, tx, r.records, plan, tasks, steps, nil,
			map[string]claim.Token{checkTask: tester.Token, reviewTask: reviewer.Token}); err != nil {
			return err
		}
		run, found, err := r.records.RunOfClaim(ctx, tx, issue.Key, issue.Generation, tester.Token)
		if err != nil {
			return err
		}
		if !found || run.Mark != record.RunOpen {
			t.Fatal("the numbered tester did not run the check's task")
		}
		_, _, err = r.records.EndRun(ctx, tx, run.Ref, "")
		return err
	}); err != nil {
		t.Fatalf("record an eligible tester and a busy reviewer: %v", err)
	}
	current, err := r.runner.issue(r.ctx, issue.Key)
	if err != nil || !check.Reassesses(current) {
		t.Fatalf("the saved look does not reassess the recorded next change: %+v (%v)", current.Merge, err)
	}
	saved := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: check.Role,
		Claim: reviewer.Token, Generation: issue.Generation, CheckLook: check.Looks, CheckOpenedAt: check.OpenedAt,
		LookID: check.CurrentLookID(), Task: "Production check of " + issue.Key}, check.OpenedAt)
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.Enqueue(ctx, tx, saved)
	}); err != nil {
		t.Fatalf("persist the look start: %v", err)
	}
	r.run()

	numbered, found := r.sup.Machine(tester.Token)
	if !found || numbered.Claim().Pending == nil || len(r.worker(tester.Token).Prompts()) != 1 {
		t.Fatal("the numbered tester did not receive the saved reassessment")
	}
	r.wantNothingSent(issue.Key, claim.RoleReviewer)
	if response := reportHeldProductionLook(t, r, numbered.Claim()); response.Code != http.StatusOK {
		t.Fatalf("the tester's reassessment report returned %d %s; want 200", response.Code, response.Body)
	}
}

func TestTaskMergeCheckStartsReachSeparateClaims(t *testing.T) {
	t.Parallel()
	r := newBuilderRig(t)
	issue := checkRoot()
	r.put(issue)
	r.openTree(issue.Key)
	answers := &workflowRuntime{pool: r.pool, records: r.records}
	r.sup.deps.LookHolds = answers.lookHolds

	first, second := openCheck(issue, "a1b2c3d4"), openCheck(issue, "b2c3d4e5")
	second.Number = first.Number + 1
	second.OpenedAt = first.OpenedAt.Add(time.Second)
	second.LookIDOpenedAt = second.OpenedAt
	first.Task, second.Task = "left", "right"
	want := map[supervise.CheckLook]bool{}
	for _, check := range []record.ProductionCheck{first, second} {
		check.Role, check.Generation, check.OpenedGeneration = claim.RoleTester, issue.Generation, issue.Generation
		putProductionCheck(t, r.pool, r.records, check)
		want[supervise.CheckLook{Look: check.Looks, OpenedAt: check.OpenedAt}] = true
		row := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: check.Role,
			Generation: issue.Generation, CheckLook: check.Looks, CheckOpenedAt: check.OpenedAt, LookID: check.CurrentLookID(),
			Task: "Production check at " + check.MergeSHA}, check.OpenedAt)
		if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
			return r.records.Enqueue(ctx, tx, row)
		}); err != nil {
			t.Fatalf("queue the production check of %s: %v", check.Task, err)
		}
	}
	slots, err := (sandboxAgentStore{r.st}).PlanAgents(r.ctx, "legion", issue.Key)
	if err != nil || len(slots) != 2 {
		t.Fatalf("launcher slots before either check starts = %v, %v, want two", slots, err)
	}
	r.run()
	claims, err := r.st.IssueClaims(r.ctx, "legion", issue.Key)
	if err != nil || len(claims) != 2 {
		t.Fatalf("claims after the two check starts = %d, %v, want two", len(claims), err)
	}
	for _, held := range claims {
		slot, _ := held.Token.Slot()
		if held.Role != claim.RoleTester || slots[slot] != claim.RoleTester || held.Pending == nil {
			t.Fatalf("claim %s has role %s and pending delivery %+v in slot %q (%s), want a tester holding one check",
				held.Token, held.Role, held.Pending, slot, slots[slot])
		}
		look := held.Pending.CheckLook
		look.OpenedAt = look.OpenedAt.UTC()
		if !want[look] {
			t.Fatalf("claim %s serves look %+v, want one of %v", held.Token, look, want)
		}
		delete(want, look)
	}
}

type checkPodSpecs struct {
	prompt string
}

func (s checkPodSpecs) SpawnSpec(context.Context, supervise.Claim) (runtime.SpawnSpec, error) {
	return runtime.SpawnSpec{Repository: ghrepo.MustParse("legion/legion"), DefaultBranch: "main",
		Prompt: runtime.PromptParts{RolePromptPaths: []string{s.prompt}}, PhaseCommits: runtime.PhaseCommits{Known: true}}, nil
}

func serveCheckPodLauncher(ctx context.Context, rt *sandbox.Runtime, hello shimwire.LauncherHello,
	workspace shimwire.WorkspaceWorkResult, reads chan<- string, started chan<- shimwire.LauncherHello, ready chan<- struct{},
) error {
	until := time.NewTicker(10 * time.Millisecond)
	defer until.Stop()
	resolve := rt.LauncherResolver()
	for {
		handler, _, reason := resolve(hello)
		if handler == nil {
			select {
			case <-ctx.Done():
				return errors.New(reason)
			case <-until.C:
				continue
			}
		}
		server, client := net.Pipe()
		stop := context.AfterFunc(ctx, func() { _ = client.Close() })
		defer stop()
		defer client.Close()
		go handler.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
		writer := shimwire.NewWriter(client)
		for range 2 {
			if err := writer.WriteFrame(shimwire.LauncherState{}); err != nil {
				return err
			}
		}
		close(ready)
		reader := shimwire.NewReader(bufio.NewReader(client))
		for {
			line, err := reader.ReadLine()
			if err != nil {
				return err
			}
			frame, err := shimwire.Decode(line)
			if err != nil {
				return err
			}
			switch command := frame.(type) {
			case shimwire.WorkspaceWork:
				reads <- hello.PodUID
				workspace.ID, workspace.AllHeads = command.ID, command.AllHeads
				err = writer.WriteFrame(workspace)
			case shimwire.LauncherStart:
				err = writer.WriteFrame(shimwire.LauncherStartResult{ID: command.ID, OK: true, RunningGeneration: command.Generation})
				if err == nil {
					started <- hello
				}
			case shimwire.LauncherStop:
				err = writer.WriteFrame(shimwire.LauncherStopResult{ID: command.ID, OK: true})
			default:
				return errors.New("unexpected frame for the check launcher: " + frame.FrameType())
			}
			if err != nil {
				return err
			}
		}
	}
}

type checkPodChange uint8

const (
	checkPodUnchanged checkPodChange = iota
	checkPodNewLookID
	checkPodCorrectiveMerge
	checkPodOtherGeneration
	checkPodOtherTreeRun
	checkPodOtherPod
	checkPodSiblingClaim
	checkPodStartApplied
	checkPodOtherSession
	checkPodReceiptAbort
	checkPodReceiptAbortThenNewLook
	checkPodForeignMark
	checkPodForeignOperation
)

func TestATaskMergeCheckStartsBesideAKeptPodWithOnlyTheOrdinaryTesterSlot(t *testing.T) {
	t.Parallel()
	checkPodReplacement(t, "", checkPodUnchanged)
}

func TestATaskMergeCheckRecoversOnlyItsOwnCheckedPodMark(t *testing.T) {
	t.Parallel()
	t.Run("retry the same operation after its database receipt rolls back", func(t *testing.T) {
		checkPodReplacement(t, "", checkPodReceiptAbort)
	})
	t.Run("do not recover a mark for a look that moved during rollback", func(t *testing.T) {
		checkPodReplacement(t, "", checkPodReceiptAbortThenNewLook)
	})
	t.Run("refuse a pre-existing mark without our operation", func(t *testing.T) {
		checkPodReplacement(t, "", checkPodForeignMark)
	})
	t.Run("refuse a pre-existing mark owned by a different operation", func(t *testing.T) {
		checkPodReplacement(t, "", checkPodForeignOperation)
	})
}

func TestATaskMergeCheckReplacesAnUnownedPodWithoutReadingItsWorkspace(t *testing.T) {
	t.Parallel()
	for _, reason := range []string{pods.DeclineUnpushedWork, pods.DeclineWorkspaceUnread} {
		t.Run(reason, func(t *testing.T) {
			checkPodReplacement(t, reason, checkPodUnchanged)
		})
	}
}

func TestATaskMergeCheckCancelsPodReplacementWhenItsLookChanges(t *testing.T) {
	t.Parallel()
	checkPodReplacement(t, "", checkPodNewLookID)
}

func TestATaskMergeCheckCancelsPodReplacementWhenACorrectiveMergeSupersedesItsAssessment(t *testing.T) {
	t.Parallel()
	checkPodReplacement(t, "", checkPodCorrectiveMerge)
}

func TestATaskMergeCheckRejectsPodReplacementAfterItsStartOrClaimMoves(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change checkPodChange
	}{
		{"another issue generation", checkPodOtherGeneration},
		{"another tree run", checkPodOtherTreeRun},
		{"another pod", checkPodOtherPod},
		{"a sibling claim", checkPodSiblingClaim},
		{"the start was applied", checkPodStartApplied},
		{"the checker took another session", checkPodOtherSession},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkPodReplacement(t, "", tc.change)
		})
	}
}

func TestBootCarriesOnlyTheOriginalProductionCheckRound(t *testing.T) {
	t.Parallel()
	for _, current := range []bool{true, false} {
		t.Run(fmt.Sprintf("current look=%t", current), func(t *testing.T) {
			r := newBuilderRig(t)
			issue := checkRoot()
			r.put(issue)
			r.openTree(issue.Key)
			check := openCheck(issue, "a1b2c3d4")
			check.Task, check.Role = "deliver", claim.RoleTester
			check.Generation, check.OpenedGeneration = issue.Generation, issue.Generation
			putProductionCheck(t, r.pool, r.records, check)
			checker, err := claim.AgentToken("legion", issue.Key, check.FreshWorkerSlot())
			if err != nil {
				t.Fatal(err)
			}
			const uid, operation = "first-pod", "original-production-start"
			row := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: check.Role,
				Claim: checker, Generation: issue.Generation, CheckLook: check.Looks, CheckOpenedAt: check.OpenedAt,
				LookID: check.CurrentLookID(), Task: "Production check at a1b2c3d4",
				RoundFence: &record.CheckStartRound{TreeGeneration: issue.TreeRun(), PodUID: uid, Operation: operation}}, time.Now().Add(time.Hour))
			var id int64
			if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				id, err = r.records.EnqueueID(ctx, tx, row)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if !current {
				check.LookID = "superseding-look"
				putProductionCheck(t, r.pool, r.records, check)
			}
			if _, err := r.st.PutClaim(r.ctx, supervise.Claim{Token: checker, Project: "legion", Issue: issue.Key, Tree: issue.Tree,
				Role: check.Role, State: supervise.StateLaunching, Generation: 1, LastStartRow: id,
				BootTokenHash: supervise.HashBootToken("interrupted-launch")}); err != nil {
				t.Fatal(err)
			}
			cfg := testConfig(t)
			cfg.Project, cfg.PostgresDSN = "LEGION", r.dsn()
			writePrompt(t, cfg, checker)
			rt := &roundObservingRuntime{Runtime: fake.NewRuntime(), launched: make(chan runtime.SpawnSpec, 2)}
			var builtDaemon built
			startDaemonLogging(t, cfg, fakeRuntime(rt, &builtDaemon), quietLogger())
			if current {
				spec := testwait.Receive(t, "daemon boot to reach the Pod launch boundary for its interrupted check", rt.launched)
				if spec.Claim != checker || spec.Generation != 2 || spec.RoundFence == nil ||
					spec.RoundFence.PodUID != uid || spec.RoundFence.Operation != operation {
					t.Fatalf("daemon boot tried %s generation %d with fence %+v; want the original claim and round at generation 2",
						spec.Claim, spec.Generation, spec.RoundFence)
				}
				return
			}
			testwait.WithinPolling(t, 5*time.Second, 10*time.Millisecond, "daemon boot to review the superseded claim", func() bool {
				c, found, err := r.st.ReadClaim(t.Context(), checker)
				if err != nil {
					t.Fatal(err)
				}
				return found && c.Generation == 2 && c.State == supervise.StateQueued && c.Locator == nil
			})
			select {
			case spec := <-rt.launched:
				t.Fatalf("daemon boot started the superseded claim %s at generation %d", spec.Claim, spec.Generation)
			default:
			}
		})
	}
}

type roundObservingRuntime struct {
	*fake.Runtime
	launched chan runtime.SpawnSpec
}

func (r *roundObservingRuntime) Spawn(_ context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	r.launched <- spec
	return runtime.Locator{}, fmt.Errorf("%w: hold the launch at the Pod round", runtime.ErrAwaitingPodRound)
}

func checkPodReplacement(t *testing.T, decline string, change checkPodChange) {
	t.Helper()
	r := newBuilderRig(t)
	issue := checkRoot()
	issue.Repo, issue.GitHubRepo = "legion/legion", "legion/legion"
	check := openCheck(issue, "a1b2c3d4")
	var correction intake.PullRequestMerged
	if change == checkPodCorrectiveMerge {
		issue, correction = seedCheckPodCorrectiveMerge(t, r, issue, check)
	} else {
		r.put(issue)
	}
	r.openTree(issue.Key)
	r.sup.store = r.st
	ordinary := mustClaimToken(t, issue.Key, claim.RoleTester)
	name := sandbox.SandboxName(ordinary)
	object := keptIssueSandbox(name, "sandbox-uid", issue.Tree, issue.Key, "Running")
	template := object["spec"].(map[string]any)["podTemplate"].(map[string]any)
	template["metadata"] = map[string]any{"labels": object["metadata"].(map[string]any)["labels"]}
	podSpec := template["spec"].(map[string]any)
	podSpec["containers"] = []any{map[string]any{
		"name": runtime.IssuePodContainer, "image": "ghcr.io/example/worker",
		"command":      []any{"/opt/legion/bin/legion", "launcher", "--role", string(claim.RoleTester)},
		"volumeMounts": []any{map[string]any{"name": "tester-boot", "mountPath": "/var/run/legion/tester", "readOnly": true}},
	}}
	podSpec["volumes"] = append(podSpec["volumes"].([]any), map[string]any{
		"name": "tester-boot", "secret": map[string]any{"secretName": name + "-tester-boot"},
	})
	api := newIssueSandboxAPI(object)
	api.reconcile()
	old, present := api.controllerSandboxPodOf(name)
	if !present {
		t.Fatal("the Kubernetes fixture did not create the original pod")
	}
	const testerLauncherToken = "fixture-tester-launcher"
	bootName := name + "-tester-boot"
	api.objects["secrets"][bootName] = map[string]any{
		"apiVersion": "v1", "kind": "Secret",
		"metadata": map[string]any{
			"name": bootName, "namespace": sandboxNamespace, "uid": "uid-" + bootName, "resourceVersion": "1",
			"annotations": map[string]any{launcherPodUID: old.uid, "legion.dev/issue": issue.Key},
			"ownerReferences": []any{map[string]any{
				"apiVersion": "agents.x-k8s.io/v1beta1", "kind": "Sandbox", "name": name, "uid": "sandbox-uid", "controller": true,
			}},
		},
		"data": map[string]any{sandbox.LauncherTokenFile: base64.StdEncoding.EncodeToString([]byte(testerLauncherToken))},
	}
	evictions := make(chan string, 1)
	var markWrites atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodPatch && strings.HasSuffix(req.URL.Path, "/sandboxes/"+name) {
			body, err := io.ReadAll(req.Body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			_ = req.Body.Close()
			req.Body = io.NopCloser(bytes.NewReader(body))
			if bytes.Contains(body, []byte(`"legion.dev/round-displaced-pod"`)) {
				markWrites.Add(1)
			}
		}
		if req.Method != http.MethodPost || req.URL.Path != "/api/v1/namespaces/"+sandboxNamespace+"/pods/"+name+"/eviction" {
			api.ServeHTTP(w, req)
			return
		}
		var eviction struct {
			DeleteOptions struct {
				Preconditions struct{ UID string }
			}
		}
		if err := json.NewDecoder(req.Body).Decode(&eviction); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		expected := eviction.DeleteOptions.Preconditions.UID
		api.mu.Lock()
		defer api.mu.Unlock()
		pod, exists := api.objects["pods"][name]
		if !exists {
			http.Error(w, "no such pod", http.StatusNotFound)
			return
		}
		actual := pod["metadata"].(map[string]any)["uid"].(string)
		if expected == "" || expected != actual {
			http.Error(w, "the requested UID is not the current pod", http.StatusConflict)
			return
		}
		select {
		case evictions <- actual:
		default:
			t.Error("the fresh tester requested another eviction")
		}
		api.deleteLocked("pods", name)
		w.WriteHeader(http.StatusCreated)
	}))
	t.Cleanup(server.Close)
	url := server.URL
	ctx, stop := context.WithCancel(t.Context())
	t.Cleanup(stop)
	opts := issueSandboxOptions(t, sandboxAgentStore{r.st}, quietLogger())
	opts.BootTimeout = 5 * time.Second
	opts.Sandbox = sandbox.SandboxConfig{Type: sandbox.SandboxMicroVM, MicroVM: &sandbox.MicroVM{
		ComputeClass: "example-microvm", StorageClass: "example-microvm-rwo", RuntimeClass: "microvm", DefaultMemory: 256, KeepVolume: true,
	}}
	rt, err := sandbox.New(ctx, sandboxRESTConfig(url), opts)
	if err != nil {
		t.Fatal(err)
	}
	r.sup.deps.Runtime = rt
	prompt := filepath.Join(t.TempDir(), "tester.md")
	if err := os.WriteFile(prompt, []byte("Check the merge."), 0o600); err != nil {
		t.Fatal(err)
	}
	r.sup.deps.Specs = checkRoundSpecs{Specs: checkPodSpecs{prompt: prompt}, pool: r.pool, records: r.records}

	testwait.WithinPolling(t, 5*time.Second, 10*time.Millisecond, "the existing pod with the ordinary tester slot and without an extra slot", func() bool {
		pod, lack := rt.PodLacks(issue.Key, "unmounted-test-slot", claim.RoleTester)
		return pod != "" && lack.Slot && !lack.Role
	})
	if claims, err := r.st.IssueClaims(r.ctx, "legion", issue.Key); err != nil || len(claims) != 0 {
		t.Fatalf("before the check opens the issue has %d claims, %v, want no owner of the pod", len(claims), err)
	}

	reads, started := make(chan string, 4), make(chan shimwire.LauncherHello, 2)
	ready := make(chan struct{})
	workspace := shimwire.WorkspaceWorkResult{OK: true, Head: "0000000000000000000000000000000000000000", SideHeads: true}
	switch decline {
	case pods.DeclineUnpushedWork:
		workspace.Changed = true
	case pods.DeclineWorkspaceUnread:
		workspace.OK, workspace.Error, workspace.Head = false, "could not read the working copy", ""
	}
	serve := func(hello shimwire.LauncherHello, result shimwire.WorkspaceWorkResult, ready chan<- struct{}) {
		go func() {
			if err := serveCheckPodLauncher(ctx, rt, hello, result, reads, started, ready); err != nil && ctx.Err() == nil &&
				!errors.Is(err, io.EOF) && !errors.Is(err, io.ErrClosedPipe) && !errors.Is(err, net.ErrClosed) {
				t.Errorf("launcher %s of pod %s: %v", hello.Role, hello.PodUID, err)
			}
		}()
	}
	serve(shimwire.LauncherHello{Token: testerLauncherToken, Sandbox: name, Role: string(claim.RoleTester),
		PodUID: old.uid, LauncherID: "old-tester", ReadsWorkspace: true}, workspace, ready)
	testwait.Receive(t, "the original pod's launcher to be ready to read its workspace", ready)
	if decline != "" {
		_, _ = r.runner.readIssueWorkspace(r.ctx, issue.Key, record.IssueWorkspaceCheck{Launcher: true, PodUID: old.uid})
		if pod := testwait.Receive(t, "the planted workspace probe to reach the original launcher", reads); pod != old.uid {
			t.Fatalf("workspace probe saw %s, want the original Pod %s", pod, old.uid)
		}
	}
	defer func() {
		select {
		case pod := <-reads:
			t.Errorf("checked replacement inspected the workspace in %s", pod)
		default:
		}
	}()

	check.OpenedAt = time.Now().UTC().Truncate(time.Microsecond)
	check.BoundAt, check.LookIDOpenedAt = check.OpenedAt.Add(6*time.Hour), check.OpenedAt
	check.LookWakeAt, check.LastWakeAt = &check.OpenedAt, &check.OpenedAt
	check.Task, check.Role = "deliver", claim.RoleTester
	check.Generation, check.OpenedGeneration = issue.Generation, issue.Generation
	if change == checkPodCorrectiveMerge {
		check.Repo, check.RelookSeq = issue.Repo, 1
	}
	putProductionCheck(t, r.pool, r.records, check)
	slot := string(check.FreshWorkerSlot())
	checker, err := claim.AgentToken("legion", issue.Key, claim.Agent(slot))
	if err != nil {
		t.Fatal(err)
	}
	if change == checkPodOtherSession {
		if _, err := r.st.PutClaim(r.ctx, supervise.Claim{Token: checker, Project: "legion", Issue: issue.Key, Tree: issue.Tree,
			Role: check.Role, State: supervise.StateQueued, Generation: 1, Session: "previous-check-session"}); err != nil {
			t.Fatal(err)
		}
	}
	api.onPodReady = func(name, uid string, roles map[string]string) {
		if token := roles[slot]; token != "" {
			serve(shimwire.LauncherHello{Token: token, Sandbox: name, Role: slot, PodUID: uid, LauncherID: "check-tester"},
				workspace, make(chan struct{}))
		}
	}
	api.run(t)
	named := checker
	if decline == pods.DeclineUnpushedWork {
		named = ""
	}
	row := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: check.Role,
		Claim: named, Generation: issue.Generation, CheckLook: check.Looks, CheckOpenedAt: check.OpenedAt,
		LookID: check.CurrentLookID(), Task: "Production check at " + check.MergeSHA}, check.OpenedAt)
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.Enqueue(ctx, tx, row)
	}); err != nil {
		t.Fatalf("queue the first look: %v", err)
	}
	now := time.Now().UTC()
	r.runner.now = func() time.Time { return now }
	run := func(kind record.OutboxKind) {
		t.Helper()
		rows, err := r.runner.listDue(r.ctx, issue.Key, []record.OutboxKind{kind}, now)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) == 0 {
			next, found, err := r.runner.nextDue(r.ctx, issue.Key, []record.OutboxKind{kind}, now)
			if err != nil || !found || !next.Before(check.BoundAt) {
				t.Fatalf("next %s row before the check bound = %s, found=%t, %v", kind, next, found, err)
			}
			now = next
			rows, err = r.runner.listDue(r.ctx, issue.Key, []record.OutboxKind{kind}, now)
		}
		if err != nil || len(rows) != 1 {
			t.Fatalf("due %s rows = %d, %v, want one", kind, len(rows), err)
		}
		if err := r.runner.runRow(r.ctx, rows[0]); err != nil {
			t.Fatal(err)
		}
	}
	run(record.OutboxKindSupervise)
	run(record.OutboxKindSupervise)
	if got := outboxRowsOfKind(t, r.pool, issue.Key, record.OutboxKindIssueBundle); got != 0 {
		t.Fatalf("the checked replacement queued %d workspace reads, want none", got)
	}
	receiptAbort := change == checkPodReceiptAbort || change == checkPodReceiptAbortThenNewLook
	foreignMark := change == checkPodForeignMark || change == checkPodForeignOperation
	const otherOperation runtime.RoundOperation = "a-different-production-check-start"
	switch change {
	case checkPodNewLookID:
		changed := readCheckOpenedAt(t, r.pool, r.records, check)
		changed.LookID = "replacement-look"
		putProductionCheck(t, r.pool, r.records, changed)
	case checkPodCorrectiveMerge:
		correction.MergedAt = now
		requireCheckPodCorrectionPullRequest(t, r, issue, correction)
		r.apply("corrective-merge-during-pod-release", correction)
		requireSupersededCheckPodAssessment(t, r, issue, check, correction)
	case checkPodOtherGeneration:
		if _, err := r.pool.Exec(r.ctx, `update issues set generation = generation + 1 where key = $1`, issue.Key); err != nil {
			t.Fatal(err)
		}
	case checkPodOtherTreeRun:
		if _, err := r.pool.Exec(r.ctx, `update issues set tree_generation = greatest(tree_generation, generation) + 1 where key = $1`, issue.Tree); err != nil {
			t.Fatal(err)
		}
	case checkPodOtherPod:
		if _, err := r.pool.Exec(r.ctx, `update outbox set payload = jsonb_set(payload, '{podUid}', to_jsonb('another-pod'::text))
			where issue = $1 and kind = 'issue_suspend'`, issue.Key); err != nil {
			t.Fatal(err)
		}
	case checkPodSiblingClaim:
		if _, err := r.pool.Exec(r.ctx, `update outbox set payload = jsonb_set(payload, '{checkReplacement,claim}', to_jsonb($2::text))
			where issue = $1 and kind = 'issue_suspend'`, issue.Key, ordinary); err != nil {
			t.Fatal(err)
		}
	case checkPodStartApplied:
		if _, err := r.pool.Exec(r.ctx, `delete from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'`, issue.Key); err != nil {
			t.Fatal(err)
		}
	case checkPodOtherSession:
		if _, err := r.pool.Exec(r.ctx, `update claims set session = 'replacement-check-session' where token = $1`, checker); err != nil {
			t.Fatal(err)
		}
	case checkPodReceiptAbort, checkPodReceiptAbortThenNewLook:
		if _, err := r.pool.Exec(r.ctx, `create function test_refuse_check_pod_receipt() returns trigger language plpgsql as $$
			begin raise exception 'test: the checked Pod receipt could not commit'; end; $$;
			create constraint trigger test_refuse_check_pod_receipt after update on outbox
			deferrable initially deferred for each row when (new.payload->'roundFence' ? 'operation'
			and not coalesce(old.payload->'roundFence' ? 'operation', false)) execute function test_refuse_check_pod_receipt()`); err != nil {
			t.Fatal(err)
		}
	case checkPodForeignMark, checkPodForeignOperation:
		var mark runtime.RoundMark
		var err error
		if change == checkPodForeignOperation {
			mark, err = rt.ReplaceCheckedIssuePod(r.ctx, issue.Key, old.uid, otherOperation,
				func(_ context.Context, mark func() error, replay bool) error {
					if replay {
						return errors.New("the foreign operation was already marked")
					}
					return mark()
				})
		} else {
			mark, err = rt.ReplaceIssuePod(r.ctx, issue.Key, old.uid, func(context.Context) error { return nil })
		}
		if err != nil || mark != runtime.Marked {
			t.Fatalf("another round could not mark the original Pod: %v, %v", mark, err)
		}
		testwait.WithinPolling(t, 5*time.Second, 10*time.Millisecond, "the runtime to see the other round's exact mark", func() bool {
			_, err := rt.IssuePodDrift(r.ctx, issue.Key, old.uid, nil)
			return errors.Is(err, runtime.ErrPodDecided)
		})
	}
	run(record.OutboxKindIssueSuspend)
	if change != checkPodUnchanged && !receiptAbort && !foreignMark {
		select {
		case uid := <-evictions:
			t.Fatalf("the refused release evicted %s", uid)
		default:
		}
		if pod, present := api.controllerSandboxPodOf(name); !present || pod.uid != old.uid {
			t.Fatalf("the pod after refusing release = %q, present=%t, want the original pod %s", pod.uid, present, old.uid)
		}
		if held, err := r.st.IdleDeclineOf(r.ctx, "legion", issue.Key); err != nil || held.Reason != "" {
			t.Fatalf("the checked replacement recorded a workspace decline: %+v, %v", held, err)
		}
		var releasePending bool
		if err := r.pool.QueryRow(r.ctx, `select exists (select 1 from outbox where issue = $1 and kind = 'issue_suspend'
			and payload ? 'checkReplacement')`, issue.Key).Scan(&releasePending); err != nil || releasePending {
			t.Fatalf("release still pending after the pod stayed = %t, %v, want the release cancelled", releasePending, err)
		}
		claims, err := r.st.IssueClaims(r.ctx, "legion", issue.Key)
		if err != nil {
			t.Fatal(err)
		}
		if change == checkPodOtherSession {
			if len(claims) != 1 || claims[0].Token != checker || claims[0].Session != "replacement-check-session" || claims[0].LastStartRow != 0 {
				t.Fatalf("claims after the stale replacement = %+v, want the checker left queued with its new session", claims)
			}
		} else if len(claims) != 0 {
			t.Fatalf("claims of the issue whose pod stayed = %d, want none", len(claims))
		}
		return
	}
	if pod, present := api.controllerSandboxPodOf(name); !present || pod.uid != old.uid || api.mode(name) != "Running" {
		t.Fatalf("after marking, the pod should still be %s and its sandbox should be running; got %q, present=%t, mode=%s",
			old.uid, pod.uid, present, api.mode(name))
	}
	metadata := api.sandbox(name)["metadata"].(map[string]any)
	annotations, _ := metadata["annotations"].(map[string]any)
	if mark := annotations["legion.dev/round-displaced-pod"]; mark != old.uid {
		t.Fatalf("the release marked %q, want only the recorded pod %s", mark, old.uid)
	}
	select {
	case uid := <-evictions:
		t.Fatalf("the release evicted %s before the tester's launcher was prepared", uid)
	default:
	}
	testwait.WithinPolling(t, 5*time.Second, 10*time.Millisecond, "the runtime to see the marked pod still occupying the tester's slot boundary", func() bool {
		uid, read := rt.IssuePod(issue.Key)
		_, err := rt.IssuePodDrift(r.ctx, issue.Key, old.uid, nil)
		return read && uid == old.uid && errors.Is(err, runtime.ErrPodDecided)
	})
	waiting, err := r.runner.listDue(r.ctx, issue.Key, []record.OutboxKind{record.OutboxKindSupervise}, check.BoundAt)
	if err != nil || len(waiting) != 1 || waiting[0].AwaitsPodSince == nil {
		t.Fatalf("waiting starts after the mark = %+v, %v; want the original held start", waiting, err)
	}
	if receiptAbort || foreignMark {
		receiptExists := func() bool {
			t.Helper()
			var found bool
			if err := r.pool.QueryRow(r.ctx, `select exists (select 1 from outbox where id = $1
				and payload->'roundFence' ? 'operation')`, waiting[0].ID).Scan(&found); err != nil {
				t.Fatal(err)
			}
			return found
		}
		if receiptExists() {
			t.Fatal("the first replacement left a local receipt without a committed owned mark")
		}
		if held, err := r.runner.roleWaitsForItsPod(r.ctx, waiting[0], issue, claim.Agent(slot), check.Role, &check); held || !errors.Is(err, runtime.ErrAwaitsPodUpdate) {
			t.Fatalf("the same UID without a local receipt authorized this start: held=%t, err=%v", held, err)
		}
		if foreignMark {
			if got := outboxRowsOfKind(t, r.pool, issue.Key, record.OutboxKindIssueSuspend); got != 0 {
				t.Fatalf("the old suspension still owns %d replacement requests", got)
			}
			if writes := markWrites.Load(); writes != 1 {
				t.Fatalf("the fresh check rewrote another operation's mark; saw %d mark writes", writes)
			}
			run(record.OutboxKindSupervise)
			select {
			case uid := <-evictions:
				t.Fatalf("a foreign mark authorized eviction of %s", uid)
			default:
			}
			t.Logf("the other round's mark for %s did not authorize our start", old.uid)
			return
		}
		var reason string
		if err := r.pool.QueryRow(r.ctx, `select last_error from outbox where issue = $1 and kind = 'issue_suspend'`,
			issue.Key).Scan(&reason); err != nil || !strings.Contains(reason, "test: the checked Pod receipt could not commit") {
			t.Fatalf("retry row after the durable mark has error %q, query %v; want the injected receipt failure", reason, err)
		}
		t.Logf("observed mark on %s with the database receipt rolled back", old.uid)
		if _, err := r.pool.Exec(r.ctx, `drop trigger test_refuse_check_pod_receipt on outbox`); err != nil {
			t.Fatal(err)
		}
		if change == checkPodReceiptAbortThenNewLook {
			changed := readCheckOpenedAt(t, r.pool, r.records, check)
			changed.LookID = "superseding-look"
			putProductionCheck(t, r.pool, r.records, changed)
		}
		run(record.OutboxKindIssueSuspend)
		if writes := markWrites.Load(); writes != 1 {
			t.Fatalf("the retry changed the durable Pod mark; saw %d writes, want one", writes)
		}
		if change == checkPodReceiptAbortThenNewLook {
			if receiptExists() {
				t.Fatal("the original mark yielded a receipt after the look moved")
			}
			run(record.OutboxKindSupervise)
			changed := readCheckOpenedAt(t, r.pool, r.records, check)
			newStart := mustOutboxRow(t, issue.Key, record.SuperviseRequest{
				Op: "start", Tree: issue.Tree, Role: changed.Role, Claim: checker, Generation: issue.Generation,
				CheckLook: changed.Looks, CheckOpenedAt: changed.OpenedAt, LookID: changed.CurrentLookID(),
				Task: "Production check at " + changed.MergeSHA,
			}, now)
			if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
				return r.records.Enqueue(ctx, tx, newStart)
			}); err != nil {
				t.Fatal(err)
			}
			run(record.OutboxKindSupervise)
			after, err := r.runner.listDue(r.ctx, issue.Key, []record.OutboxKind{record.OutboxKindSupervise}, check.BoundAt)
			if err != nil || len(after) != 2 || receiptExists() {
				t.Fatalf("expected the fenced old start and the new wait without its mark: starts=%+v, %v", after, err)
			}
			for _, row := range after {
				saved, err := record.DecodeOutboxPayload(row)
				current, ok := saved.(record.SuperviseRequest)
				if err != nil || !ok || row.AwaitsPodSince == nil {
					t.Fatalf("start %d is not waiting for its Pod: %+v, %v", row.ID, row, err)
				}
				if row.ID == waiting[0].ID {
					if current.RoundFence == nil || current.RoundFence.Operation != "" || current.LookID != check.CurrentLookID() {
						t.Fatalf("superseded start lost its recovery hold or gained a mark: %+v", current)
					}
				} else if current.RoundFence != nil || current.LookID != changed.CurrentLookID() {
					t.Fatalf("new start inherited the original fence or look: %+v", current)
				}
			}
			select {
			case uid := <-evictions:
				t.Fatalf("the superseded look evicted %s", uid)
			default:
			}
			return
		}
		if !receiptExists() {
			t.Fatal("retry of the original start did not recover its local receipt from the durable mark")
		}
	}
	unrelated := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: check.Role,
		Claim: checker, Generation: issue.Generation, CheckLook: check.Looks, CheckOpenedAt: check.OpenedAt,
		LookID: check.CurrentLookID(), Task: "Another start of this production look"}, now)
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		unrelated.ID, err = r.records.EnqueueID(ctx, tx, unrelated)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := r.runner.runRow(r.ctx, unrelated); err != nil {
		t.Fatal(err)
	}
	var foreignFence bool
	var waitSince *time.Time
	if err := r.pool.QueryRow(r.ctx, `select payload ? 'roundFence', awaits_pod_since from outbox where id = $1`, unrelated.ID).
		Scan(&foreignFence, &waitSince); err != nil || foreignFence || waitSince == nil {
		t.Fatalf("the unrelated start is fenced=%t waiting=%t, query %v; want a wait without the original decision", foreignFence, waitSince != nil, err)
	}
	select {
	case uid := <-evictions:
		t.Fatalf("the unrelated start evicted %s", uid)
	default:
	}
	if now.Before(waiting[0].NextAt) {
		now = waiting[0].NextAt
	}
	if err := r.runner.runRow(r.ctx, waiting[0]); err != nil {
		t.Fatal(err)
	}
	r.settle()
	launch := testwait.Receive(t, "the fresh tester's launcher to receive its start", started)
	if launch.PodUID == old.uid || launch.Role != slot {
		t.Fatalf("the launcher starts as %s on pod %s, want slot %s on a replacement for %s", launch.Role, launch.PodUID, slot, old.uid)
	}
	if evicted := testwait.Receive(t, "the checked eviction requested by the fresh launch", evictions); evicted != old.uid {
		t.Fatalf("the fresh launch evicted %s, want the recorded pod %s", evicted, old.uid)
	}
	claims, err := r.st.IssueClaims(r.ctx, "legion", issue.Key)
	if err != nil || len(claims) != 1 {
		t.Fatalf("the replacement pod's tester claims = %d, %v, want one", len(claims), err)
	}
	held := claims[0]
	got := readCheckOpenedAt(t, r.pool, r.records, check)
	if held.Token == ordinary || held.Role != claim.RoleTester || held.Pending == nil || held.Pending.CheckLook.Look != check.Looks ||
		!held.Pending.CheckLook.OpenedAt.Equal(check.OpenedAt) || !got.Open() || !got.LookOpen {
		t.Fatalf("the new tester %s holds %+v, want the original open look of the production check", held.Token, held.Pending)
	}
}

func seedCheckPodCorrectiveMerge(t *testing.T, r *builderRig, issue record.Issue, check record.ProductionCheck) (record.Issue, intake.PullRequestMerged) {
	t.Helper()
	issue.Phase, issue.Status, issue.LingerUntil = phase.Merging, "retro", nil
	issue.Generation = 2
	issue.NextChange, issue.NextChangeFollows, issue.NextChangeFollowsRepo = issue.Generation, check.Number, issue.Repo
	issue.Merge = record.Merge{Repo: issue.Repo, Number: check.Number, SHA: check.MergeSHA,
		Head: stepRecordsHead, Base: issue.DefaultBranch, MergedAt: check.OpenedAt.Add(-time.Hour)}
	wait, err := json.Marshal(record.StoredWait{NextChange: &record.WaitChange{
		Generation: issue.Generation, Reasons: []record.WaitReason{{ID: 1, Kind: record.DefectKindProduction, Head: check.MergeSHA}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	issue.CloseWait = wait
	r.put(issue)
	correction := intake.PullRequestMerged{Repo: issue.Repo, Number: check.Number + 1, HeadSHA: stepRecordsHead,
		MergeSHA: "b2c3d4e5", Base: issue.DefaultBranch}
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := r.records.PutMergeSnapshot(ctx, tx, issue.Key, issue.Merge); err != nil {
			return err
		}
		given := check.OpenedAt.Add(-time.Minute)
		version := record.PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1,
			ArtifactID: "corrective-delivery", Source: record.PlanSourceOwner, GivenAt: given}
		tasks := []record.PlanTask{
			{Issue: issue.Key, Generation: issue.Generation, Task: "deliver", PlanVersion: 1, Merges: true,
				State: record.TaskWaiting},
			{Issue: issue.Key, Generation: issue.Generation, Task: "independent", PlanVersion: 1, DoesNotMerge: true,
				State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}},
		}
		steps := []record.PlanStep{
			{Issue: issue.Key, Generation: issue.Generation, Task: "deliver", Position: 1,
				Role: "implementer", Agent: "implementer", Type: "implementation"},
			{Issue: issue.Key, Generation: issue.Generation, Task: "independent", Position: 1,
				Role: "implementer", Agent: "implementer-2", Type: "implementation"},
		}
		entries := map[string]record.RunEntry{
			"independent": {Entry: 1, Task: "Continue the independent task."},
		}
		if err := seedRunningPlan(ctx, tx, r.records, version, tasks, steps, entries, nil); err != nil {
			return err
		}
		delivery := storedTaskID(t, tx, r.records, issue.Key, issue.Generation, "deliver")
		branch, err := r.records.AssignTaskBranch(ctx, tx, delivery)
		if err != nil {
			return err
		}
		pr := record.PullRequest{Issue: issue.Key, Task: "deliver", Generation: int64(issue.Generation), Repo: correction.Repo,
			Number: correction.Number, Branch: branch, Base: correction.Base, HeadSHA: correction.HeadSHA,
			State: record.PullRequestOpen, Failing: []string{}}
		if err := r.records.PutPullRequest(ctx, tx, pr); err != nil {
			return err
		}
		pull, err := r.records.PullRequestRowOfTask(ctx, tx, delivery)
		if err != nil {
			return err
		}
		if pull == nil || pull.Repo != correction.Repo || pull.Number != correction.Number {
			return fmt.Errorf("the delivery task selects %+v, want %s#%d on %s", pull, correction.Repo, correction.Number, branch)
		}
		place := record.TaskPlace{Kind: record.PlaceMerge}
		if err := r.records.MoveTask(ctx, tx, delivery, place, record.TaskRunning); err != nil {
			return err
		}
		merger := mustClaimToken(t, issue.Key, claim.RoleMerger)
		if _, err := r.records.StartRun(ctx, tx, delivery, place, record.RunStart{Claim: merger, StartedAt: given,
			PullRequestRead: true, PullRequest: pull, Entry: record.RunEntry{Entry: 1, Task: "Merge the correction."},
			Record: func(ref record.StepRef) record.StepRecord {
				return record.StepRecord{ID: workflow.StepID(issue.Key, issue.Generation, ref.Place(), ref.Starts()),
					Task: "deliver", Kind: place.Kind, Role: string(claim.RoleMerger), Agent: string(merger),
					Generation: issue.Generation, StartedAt: &given}
			}}); err != nil {
			return err
		}
		if err := r.records.SetPassedHead(ctx, tx, issue.Key, issue.Generation, "deliver", correction.HeadSHA); err != nil {
			return err
		}
		return r.records.MarkRunStarted(ctx, tx, issue.Key, issue.Generation, issue.Tree, given, true)
	}); err != nil {
		t.Fatalf("record the retained merge and the two corrective-generation tasks: %v", err)
	}
	return issue, correction
}

func requireCheckPodCorrectionPullRequest(t *testing.T, r *builderRig, issue record.Issue, correction intake.PullRequestMerged) {
	t.Helper()
	pr, err := store.ReadOnly(r.ctx, r.pool, "read the open corrective merge run's pull request row", func(ctx context.Context, tx pgx.Tx) (*record.PullRequest, error) {
		deliver := record.StepPlace{Task: "deliver", Kind: record.PlaceMerge}
		run, found, err := r.records.LatestRun(ctx, tx, issue.Key, deliver)
		if err != nil {
			return nil, err
		}
		if !found || run.Ref.Generation() != issue.Generation || run.Mark != record.RunOpen {
			return nil, fmt.Errorf("delivery's latest merge run is %+v, found=%t, want an open run in generation %d", run, found, issue.Generation)
		}
		return r.records.PullRequestRowOfRun(ctx, tx, run.Ref)
	})
	if err != nil || pr == nil || pr.Issue != issue.Key || pr.Task != "deliver" || pr.Generation != int64(issue.Generation) ||
		pr.Repo != correction.Repo || pr.Number != correction.Number || pr.HeadSHA != correction.HeadSHA ||
		pr.Base != correction.Base || pr.State != record.PullRequestOpen {
		t.Fatalf("the open merger run selects %+v, %v; want open %s#%d for delivery at head %s onto %s",
			pr, err, correction.Repo, correction.Number, correction.HeadSHA, correction.Base)
	}
}

func requireSupersededCheckPodAssessment(t *testing.T, r *builderRig, issue record.Issue, check record.ProductionCheck, correction intake.PullRequestMerged) {
	t.Helper()
	current, err := r.runner.issue(r.ctx, issue.Key)
	if err != nil || current.Generation != issue.Generation || current.NextChange != issue.Generation ||
		current.Merge.Number != correction.Number || current.Merge.SHA != correction.MergeSHA {
		t.Fatalf("issue after the correction = %+v, %v, want that merge in the same active change", current, err)
	}
	prior := readCheckOpenedAt(t, r.pool, r.records, check)
	if !prior.Open() || !prior.LookOpen || prior.Looks != check.Looks || prior.CurrentLookID() != check.CurrentLookID() {
		t.Fatalf("the prior assessment after the correction = %+v, want the original open look and ID", prior)
	}
	look := supervise.CheckLook{Look: check.Looks, OpenedAt: check.OpenedAt}
	if !prior.ReplacedAssessment(current) || record.LookHolds(&current, &prior, check.Role, look, check.CurrentLookID()) {
		t.Fatalf("the canonical eligibility fence still accepts the prior assessment after the corrective merge: %+v", prior)
	}
	var independent, waiting bool
	if err := r.pool.QueryRow(r.ctx, `select
		exists (select 1 from plan_tasks where issue = $1 and generation = $2 and task = 'independent' and state = 'running'),
		exists (select 1 from outbox teardown join outbox start
			on start.id = (teardown.payload->'checkReplacement'->>'startRow')::bigint
			and start.issue = teardown.issue and start.project = teardown.project
			where teardown.issue = $1 and teardown.kind = 'issue_suspend'
			and (teardown.payload->>'generation')::bigint = $2
			and teardown.payload->'checkReplacement'->>'lookId' = $3
			and start.kind = 'supervise' and start.payload->>'op' = 'start'
			and (start.payload->>'generation')::bigint = $2
			and (start.payload->>'checkOpenedAt')::timestamptz = (teardown.payload->'checkReplacement'->>'openedAt')::timestamptz
			and start.payload->>'checkLook' = teardown.payload->'checkReplacement'->>'look'
			and start.payload->>'role' = teardown.payload->'checkReplacement'->>'role'
			and start.payload->>'claim' = teardown.payload->'checkReplacement'->>'claim'
			and start.awaits_pod_since is not null and start.payload->>'lookId' = $3)`,
		issue.Key, int64(issue.Generation), check.CurrentLookID()).Scan(&independent, &waiting); err != nil || !independent || !waiting {
		t.Fatalf("after the correction independent work stands=%t, the marked start still waits=%t, %v; want both", independent, waiting, err)
	}
}

func TestProductionLookHoldsWhenNothingCanReplaceItsPod(t *testing.T) {
	t.Parallel()
	t.Run("the pod has no workspace reader", func(t *testing.T) {
		productionLookHoldsOnItsPod(t, workflow.IdleHoldUnownedWorkspaceNoReader)
	})
	t.Run("the pod holds unpushed work", func(t *testing.T) {
		productionLookHoldsOnItsPod(t, workflow.IdleHoldUnownedUnpushedWork)
	})
	t.Run("a failed read has a retry time", func(t *testing.T) {
		productionLookHoldsOnItsPod(t, workflow.IdleHoldUnownedWorkspaceUnread)
	})
}

func productionLookHoldsOnItsPod(t *testing.T, hold workflow.IdleHold) {
	t.Helper()
	r := newBuilderRig(t)
	issue := checkRoot()
	r.put(issue)
	r.openTree(issue.Key)
	r.sup.store = r.st
	r.sup.deps.Runtime = podFacts{lacks: map[claim.Role]string{claim.RoleTester: "old-pod"}}.over(r.rt)

	now := time.Now().UTC().Truncate(time.Microsecond)
	if hold != workflow.IdleHoldNone {
		var decline store.IdleReleaseDecline
		switch hold {
		case workflow.IdleHoldUnownedWorkspaceNoReader:
			var err error
			decline, err = noReaderDecline(issue.Key, claim.RoleArchitect, store.PodReleaseUpdateRound, now.Add(-2*time.Hour),
				noReaderRead(issue.Key, "old-pod"), store.DeclinedWork{})
			if err != nil {
				t.Fatal(err)
			}
		case workflow.IdleHoldUnownedUnpushedWork:
			const head = "4c1b8e2a6f9d3047b5e1c8a2f6d940b3e7c5a128"
			decline = declineOf(claim.RoleImplementer, "old-pod", now.Add(-2*time.Hour),
				runtime.WorkspaceWork{Head: head, Commits: []string{head}, Count: 1}, nil)
		case workflow.IdleHoldUnownedWorkspaceUnread:
			decline = declineOf(claim.RoleImplementer, "old-pod", now.Add(-10*time.Minute),
				runtime.WorkspaceWork{}, errors.New("the launcher could not read the workspace"))
		default:
			t.Fatalf("unexpected fixture hold %s", hold)
		}
		if _, err := r.st.DeclinePodReplacement(r.ctx, "legion", issue.Key, decline); err != nil {
			t.Fatalf("save the pod's decline: %v", err)
		}
	}
	clock := func() time.Time { return now }
	engine := workflow.New(r.records, workflow.Config{Project: builderProject, Clock: clock}, quietLogger(), workflowtest.Core)
	r.runner.handlers, r.runner.now = []intake.Handler{engine}, clock
	check := openCheck(issue, "a1b2c3d4")
	check.Role, check.BoundAt = claim.RoleTester, now.Add(6*time.Hour)
	if hold == workflow.IdleHoldUnownedWorkspaceUnread {
		putProductionCheck(t, r.pool, r.records, check)
		row := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: check.Role,
			Generation: issue.Generation, CheckLook: check.Looks, CheckOpenedAt: check.OpenedAt,
			LookID: check.CurrentLookID(), Task: "Production check of " + issue.Key}, now)
		row.ID = 103
		if err := r.runner.execute(r.ctx, row); !errors.Is(err, runtime.ErrAwaitsPodUpdate) {
			t.Fatalf("the temporarily unread pod returned %v; want a retryable pod wait", err)
		}
		if got := readCheckOpenedAt(t, r.pool, r.records, check); !got.LookOpen {
			t.Fatal("the temporarily unread pod ended the current look")
		}
		if notices := outboxPodWaitHeld(t, r.runner, issue.Key); len(notices) != 1 {
			t.Fatalf("the temporarily unread pod queued %d ordinary wait notices; want one", len(notices))
		}
		return
	}
	wake := now
	check.LookOpen, check.WakeAt = false, &wake
	putProductionCheck(t, r.pool, r.records, check)
	runProductionLookWake(t, r, check)
	r.run()

	now = now.Add(2 * workflow.CheckLookBound)
	if got := readCheckOpenedAt(t, r.pool, r.records, check); !got.Open() || got.LookOpen || got.WakeAt != nil {
		t.Fatalf("the check on the deficient pod is open=%t, look open=%t, wake=%v; want it held until its bound",
			got.Open(), got.LookOpen, got.WakeAt)
	}
	wantOneHeldNotice(t, r, check)
	if notices := outboxPodWaitHeld(t, r.runner, issue.Key); len(notices) != 0 {
		t.Fatalf("the held production check also queued pod wait notices: %v", notices)
	}

	now = check.BoundAt
	bound := mustOutboxRow(t, issue.Key, record.CheckBound{OpenedAt: check.OpenedAt}, now)
	bound.ID = 102
	if err := r.runner.execute(r.ctx, bound); err != nil {
		t.Fatalf("execute the check's bound: %v", err)
	}
	r.run()
	if got := readCheckOpenedAt(t, r.pool, r.records, check); got.Open() || got.Outcome != record.CheckNotRun {
		t.Fatalf("at its bound the check is open=%t with outcome %q; want not run", got.Open(), got.Outcome)
	}
	if got := len(r.rt.CallsOf("Spawn")) + len(r.rt.CallsOf("Resume")); got != 0 {
		t.Fatalf("the deficient pod got %d launches; want none", got)
	}
	wantOneHeldNotice(t, r, check)
}

func TestProductionLookRejectsAnIneligibleClaimFoundDuringCreate(t *testing.T) {
	t.Parallel()
	r := newBuilderRig(t)
	issue := checkRoot()
	r.put(issue)
	r.openTree(issue.Key)
	r.sup.store = r.st
	check := openCheck(issue, "a1b2c3d4")
	check.Role = claim.RoleTester
	putProductionCheck(t, r.pool, r.records, check)

	worker := r.live(issue.Key, issue.Key, claim.RoleTester)
	worker.Role = claim.RoleReviewer
	conn := r.worker(worker.Token)
	admitted := false
	r.runner.acts = outboxActs{provision: func(_ context.Context, req workspace.Request) (workspace.Workspace, error) {
		r.admitClaims(worker)
		admitted = true
		return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + req.Issue}, nil
	}}
	row := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: check.Role,
		Generation: issue.Generation, CheckLook: check.Looks, CheckOpenedAt: check.OpenedAt, LookID: check.CurrentLookID(),
		Task: "Production check of " + issue.Key}, check.OpenedAt)
	row.ID = 93
	err := r.runner.execute(r.ctx, row)
	if !admitted || err == nil {
		t.Fatalf("provision admitted the competing claim = %t, start error = %v; want admission followed by refusal", admitted, err)
	}
	r.settle()
	held, found, err := r.st.ClaimOfProject(r.ctx, "legion", worker.Token)
	if err != nil || !found || held.Role != claim.RoleReviewer {
		t.Fatalf("the competing reviewer claim was not stored: found=%t, role=%q, error=%v", found, held.Role, err)
	}
	if held.Pending != nil || held.Start != worker.Start || held.State != worker.State {
		t.Fatalf("the ineligible claim recorded a start or delivery: start=%+v, pending=%+v, state=%s",
			held.Start, held.Pending, held.State)
	}
	if got := len(conn.Prompts()); got != 0 {
		t.Fatalf("the ineligible claim received %d prompts; want none", got)
	}
}

func TestAHeldProductionLookRechecksBeforeItsBound(t *testing.T) {
	t.Parallel()
	t.Run("the tree reopens", func(t *testing.T) { heldProductionLookRechecks(t, true, false) })
	t.Run("the pod is replaced", func(t *testing.T) { heldProductionLookRechecks(t, false, false) })
	t.Run("the decline clears before the pod is replaced", func(t *testing.T) {
		heldProductionLookRechecks(t, false, true)
	})
}

func heldProductionLookRechecks(t *testing.T, closedTree, clearDecline bool) {
	t.Helper()
	r := newBuilderRig(t)
	issue := checkRoot()
	issue.LingerUntil = nil
	r.put(issue)
	r.openTree(issue.Key)
	r.sup.store = r.st
	if closedTree {
		closeProductionLookTree(t, r, issue.Key)
	} else {
		r.sup.deps.Runtime = podFacts{lacks: map[claim.Role]string{claim.RoleTester: "old-pod"}}.over(r.rt)
	}

	now := time.Now().UTC().Truncate(time.Microsecond)
	if !closedTree {
		decline, err := noReaderDecline(issue.Key, claim.RoleArchitect, store.PodReleaseUpdateRound, now.Add(-time.Hour),
			noReaderRead(issue.Key, "old-pod"), store.DeclinedWork{})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.st.DeclinePodReplacement(r.ctx, "legion", issue.Key, decline); err != nil {
			t.Fatalf("save the pod's no-reader decline: %v", err)
		}
	}
	clock := func() time.Time { return now }
	engine := workflow.New(r.records, workflow.Config{Project: builderProject, Clock: clock}, quietLogger(), workflowtest.Core)
	r.runner.handlers, r.runner.now = []intake.Handler{engine}, clock
	check := openCheck(issue, "a1b2c3d4")
	check.Role, check.BoundAt, check.FailedLooks = claim.RoleTester, now.Add(8*workflow.CheckLookBound), 1
	putProductionCheck(t, r.pool, r.records, check)
	initial := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: check.Role,
		Generation: issue.Generation, CheckLook: check.Looks, CheckOpenedAt: check.OpenedAt,
		LookID: check.CurrentLookID(), Task: "Production check of " + issue.Key}, now)
	initial.ID = 107
	if err := r.runner.execute(r.ctx, initial); err != nil {
		t.Fatalf("hold the first look: %v", err)
	}
	wantOneHeldNotice(t, r, check)

	runDue := func() int {
		t.Helper()
		rows, err := r.runner.listDue(r.ctx, issue.Key, []record.OutboxKind{record.OutboxKindCheckWake}, now)
		if err != nil {
			t.Fatalf("read due wakes: %v", err)
		}
		for _, row := range rows {
			if err := r.runner.runRow(r.ctx, row); err != nil {
				t.Fatalf("run the due wake: %v", err)
			}
		}
		return len(rows)
	}
	checks := 0
	for range 3 {
		now = now.Add(workflow.CheckLookBound)
		if ran := runDue(); ran > 0 {
			checks += ran
			next, found, err := r.runner.nextDue(r.ctx, issue.Key, []record.OutboxKind{record.OutboxKindCheckWake}, now)
			if err != nil || !found || !next.Equal(now.Add(workflow.CheckLookBound)) {
				t.Fatalf("a blocked recheck scheduled %v (found=%t, error=%v); want one ordinary retry interval", next, found, err)
			}
		}
		got := readCheckOpenedAt(t, r.pool, r.records, check)
		if !got.Open() || got.LookOpen || got.Looks != check.Looks ||
			got.LookID != check.LookID || got.FailedLooks != check.FailedLooks {
			t.Fatalf("the check changed its look while the hold stood: open=%t, look open=%t, look=%d, failed=%d, same id=%t",
				got.Open(), got.LookOpen, got.Looks, got.FailedLooks, got.LookID == check.LookID)
		}
		wantOneHeldNotice(t, r, check)
		if notices := outboxPodWaitHeld(t, r.runner, issue.Key); len(notices) != 0 {
			t.Fatalf("the recheck queued %d ordinary pod-wait notices; want none", len(notices))
		}
	}
	if starts := len(r.rt.CallsOf("Spawn")) + len(r.rt.CallsOf("Resume")); starts != 0 {
		t.Fatalf("the checker started %d times while the hold stood", starts)
	}

	if closedTree {
		r.openTree(issue.Key)
	} else if clearDecline {
		if err := r.st.ForgetIdleDecline(r.ctx, "legion", issue.Key); err != nil {
			t.Fatalf("clear the pod's decline: %v", err)
		}
	} else {
		r.sup.deps.Runtime = r.rt
	}
	now = now.Add(workflow.CheckLookBound)
	runDue()
	got := readCheckOpenedAt(t, r.pool, r.records, check)
	if !got.LookOpen || got.Looks != check.Looks+1 || got.Last {
		t.Fatalf("the hold cleared before the bound but its retry started no regular look: open=%t, look=%d, last=%t",
			got.LookOpen, got.Looks, got.Last)
	}
	if checks != 3 {
		t.Fatalf("the outbox executed %d rechecks while the hold stood; want three", checks)
	}
	if clearDecline {
		rows, err := r.runner.listDue(r.ctx, issue.Key, []record.OutboxKind{record.OutboxKindSupervise}, now)
		if err != nil {
			t.Fatalf("read the new start: %v", err)
		}
		for _, row := range rows {
			payload, err := record.DecodeOutboxPayload(row)
			if err != nil {
				t.Fatal(err)
			}
			start := payload.(record.SuperviseRequest)
			if start.Op != "start" || start.CheckLook != got.Looks {
				continue
			}
			if err := r.runner.execute(r.ctx, row); !errors.Is(err, runtime.ErrAwaitsPodUpdate) {
				t.Fatalf("the actual start returned %v; want the ordinary pod wait", err)
			}
			wantOneHeldNotice(t, r, check)
			if notices := outboxPodWaitHeld(t, r.runner, issue.Key); len(notices) != 0 {
				t.Fatalf("auto-replaceable pod got %d ordinary hold notices; want none", len(notices))
			}
			return
		}
		t.Fatal("the check opened a look but queued no ordinary start for it")
	}
	r.run()
	r.boot(issue.Key, claim.RoleTester)
	held := r.claimOf(issue.Key, claim.RoleTester)
	if held.Pending == nil || held.Pending.CheckLook.Look != got.Looks || len(r.delivered(issue.Key, claim.RoleTester)) != 1 {
		t.Fatal("the recorded tester did not receive the look after the hold cleared")
	}
	wantOneHeldNotice(t, r, check)
}
