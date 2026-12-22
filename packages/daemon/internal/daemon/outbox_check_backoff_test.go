package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// failedImplementer is issue's implementer failed under cause with budgets, its session kept:
// the claim a production check's look finds when its checking role failed in an earlier look.
func failedImplementer(t *testing.T, sup *supervisor, issue record.Issue, cause supervise.FailureCause, budgets supervise.Budgets) *supervise.Machine {
	t.Helper()
	token, err := claim.NewToken("legion", issue.Key, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	machine, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: claim.RoleImplementer, Generation: 1,
		State: supervise.StateFailed, Failure: "the claim failed for the test", FailureCause: cause, FailedAt: time.Now().Add(-time.Hour), Budgets: budgets,
		Session: "ses_implementer", SessionFile: "/sessions/implementer.jsonl"}, "")
	if err != nil {
		t.Fatal(err)
	}
	return machine
}

// checkLookRetry runs the start of look 1 of root's open production check against its
// implementer failed under cause with budgets, and answers the claim after it and the runtime's
// resumes of it. The outbox supervisor's limits are 2 launch failures, 2 prompt failures and 2
// prompt retirements (newOutboxSupervisor).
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

// A production check look's start against its checking role's claim failed at a budget's limit is
// the half-open trial of a role that keeps failing: it retries the claim with one attempt left of
// each budget the failure spent, not a fresh budget, so one more failure of the same kind fails the
// claim again and the look ends at once, and every count the failure did not spend stands as the
// failure left it. The launch budget for a failure whose launch failures reached the launch
// failure limit, the death budget for one whose deaths did (measured against the same limit), and
// both prompt counts for one whose prompt retirements ran out. The retry relaunches the recorded
// session, as every retry that asks for no new one does. At main the retry zeroed every budget
// (supervise's retry), so the role was launched a whole budget's worth of times at every look.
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

// A failure that spent no budget the claim records is retried by a look's start as every retry
// is, with a fresh run: a provider error that cannot clear, whose counts are the run of refused
// turns the claim keeps apart from its budgets, and a launch the runtime refused in a way no try
// changes (a system prompt past the start frame), which fails the claim with no budget spent. The
// one-attempt rule has nothing to keep of either, and the look after the next failure backs off
// all the same (workflow's TestACheckRoleFailureDoublesTheNextLookInterval).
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

// checkLookStart is the start row the workflow queued for look of issue's production check.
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

// The half-open trial of a checking role that keeps failing is that one attempt and no more. A
// look's start retries the claim, failed at its launch budget, with one attempt left; the runtime
// refuses that launch as it refused the ones before, so the claim fails again at once, and its
// failure ends the look it was started for as the second failed look in a row, which names the
// next look twice the look bound out. The same start row run again, as the outbox runs a row again
// after an error, finds its look ended and launches nothing: the runtime is asked for no launch past
// the one attempt, and the claim stays failed for the next look's start. A retry at a fresh budget
// would have launched the role twice in the look, and at a start that is not fenced on its look,
// again at the rerun.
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
	failed.State, failed.SuspendedBy = supervise.StateFailed, ""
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
		tester.State, tester.Locator = supervise.StateRetired, nil
	}
	r.admitClaims(tester, reviewer)
	r.restoreClaims()

	check := openCheck(issue, "a1b2c3d4")
	wake := check.OpenedAt.Add(time.Minute)
	check.LookOpen, check.FailedLooks, check.WakeAt = false, 1, &wake
	check.Role, check.Generation = claim.RoleTester, issue.Generation
	worked := tester.Token
	if retired {
		// An ended step can record a different role from the claim that worked it.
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
		tester.State, tester.Locator = supervise.StateRetired, nil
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

func wantOneHeldNotice(t *testing.T, r *builderRig, check record.ProductionCheck) string {
	t.Helper()
	var notices int
	var reason string
	if err := r.pool.QueryRow(r.ctx, `select count(*), coalesce(max(payload->>'reason'), '') from outbox where issue = $1 and kind = 'controller_notice'
		and payload->>'kind' = 'production-check-held' and payload->>'role' = $2`,
		check.Issue, string(check.Role)).Scan(&notices, &reason); err != nil || notices != 1 {
		t.Fatalf("the held check queued %d held notices for %s (%v); want one", notices, check.Role, err)
	}
	return reason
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
			r.handle(issue.Key, role, supervise.RequestRuleResume{Claim: worker.Token, Reason: "resume the saved session"})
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

func TestProductionLookHoldsWhenNothingCanReplaceItsPod(t *testing.T) {
	t.Parallel()
	t.Run("idle release is off", func(t *testing.T) { productionLookHoldsOnItsPod(t, workflow.IdleHoldNone) })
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
		r.runner.idleReleases = true
		var decline store.IdleReleaseDecline
		switch hold {
		case workflow.IdleHoldUnownedWorkspaceNoReader:
			var err error
			decline, err = noReaderDecline(issue.Key, claim.RoleArchitect, store.PodReleaseUpdateRound, now.Add(-2*time.Hour),
				noReaderRead(issue.Key, "old-pod"), store.DeclinedWork{}, false)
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
	reason := wantOneHeldNotice(t, r, check)
	if hold == workflow.IdleHoldUnownedWorkspaceNoReader {
		if strings.Contains(reason, "Follow the steps of that notice") {
			t.Errorf("the held check tells the controller to act on a notice it does not receive: %q", reason)
		}
		if !strings.Contains(reason, "the issue's architect") || !strings.Contains(reason, "on the issue") {
			t.Errorf("the held check does not say who gets the workspace-no-reader notice or where it is recorded: %q", reason)
		}
	}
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
	if clearDecline {
		r.runner.idleReleases = true
		decline, err := noReaderDecline(issue.Key, claim.RoleArchitect, store.PodReleaseUpdateRound, now.Add(-time.Hour),
			noReaderRead(issue.Key, "old-pod"), store.DeclinedWork{}, false)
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
		// The release has cleared the workspace decline, but the old pod is still present.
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
