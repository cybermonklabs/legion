package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"hash/crc32"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The tests in this file run the daemon's own task path (workflowRuntime.launchSelectedTask and
// applyTaskSnapshot, then runSelectedTask) against a real scratch Dispatch, built from this tree, for the
// checker of a production check whose issue is done (INFRA-10393, option B). The rules they rest on:
//   - R13 (spec#b-w-retro-merge): "A configured production check runs for each actual merge. It holds close."
//   - R22 (spec#b-w-done): "Cancellation and manual close create neither delivery nor a pass." An ordinary
//     close (a status write with no close request, envoy api/core/issue_close.go:191-194) runs no close
//     blockers, so it can leave a configured production check open, and that check is still owed.
//   - dispatch://INFRA-3570/artifact/verification-md#b-v-done@v160 (check v-done): a configured, open
//     production check holds a verified close (envoy api/core/issue_close.go:201-265, closeProductionChecks
//     :464-496). A verified close while that check is open came too early, and nothing relaunches past it.
//   - The daemon's design (docs/site/src/content/docs/legion/concepts.md:928-934, 980, 988-989): the
//     checking session stays live and reachable between looks, including after the issue closes, and a
//     message reaches it; when the last check closes, the ordinary close takes the remaining resources.
// The checker's claim is the role claim the daemon's check names (record.CheckWorker) only when the
// production attempt's agent is the passing tester's (envoy workflowstore/task_generated_roles.go:123-133,
// productionTesterAgent; daemon task_launch.go:261-292, taskAgentKey). So the plan holds a tester task, of
// agent tester, that attests the merged input and whose pass stands.

const (
	relaunchRepo   = "acme/widgets"
	relaunchPull   = 70
	relaunchHead   = "0123456789abcdef0123456789abcdef01234567"
	relaunchRule   = 20 // envoy delivery.AttributionRuleVersion
	relaunchTester = "tester"
)

var (
	relaunchBase  = strings.Repeat("b", 40)
	relaunchMerge = strings.Repeat("a", 40)
)

// relaunchPullIDs are GitHub's ids of the repository and of its pull request as envoy's fixtures give them
// (apitest.TestPullIDs).
func relaunchPullIDs() (int64, int64) {
	repositoryID := int64(crc32.ChecksumIEEE([]byte(relaunchRepo))) + 1
	return repositoryID, repositoryID*1_000_000_000 + relaunchPull
}

// relaunchClose says how the issue closes in Dispatch once its production check is open.
type relaunchClose int

const (
	// relaunchOrdinaryClose is a person's status write to done with no close request.
	relaunchOrdinaryClose relaunchClose = iota
	// relaunchVerifiedClose is that close recorded as verified: a premature close, which Dispatch's own close
	// route refuses while the configured production check is open.
	relaunchVerifiedClose
)

type dispatchRelaunchRig struct {
	t       *testing.T
	ctx     context.Context
	board   *scratchDispatch
	client  *dispatch.HTTPClient
	issue   string
	st      *store.Store
	r       *issueRig
	w       *workflowRuntime
	logs    *syncBuffer
	team    string
	key     string // the generated production task
	attempt string // the production attempt Dispatch granted the daemon
	launch  store.SavedTaskLaunch
	machine *supervise.Machine
	check   record.ProductionCheck
	errs    []error
	// queue is the daemon's issue worker, which reconciles the issue on each Dispatch event of it.
	queue *taskIssueQueue
}

// newDispatchRelaunchRig builds, on a scratch Dispatch, an issue whose input task merged and whose tester's
// pass stands, has the daemon take and launch the generated production check through its own task path, opens
// the daemon's production check of the merge for the tester role, and closes the issue in Dispatch as closing
// says. The daemon's issue is done.
func newDispatchRelaunchRig(t *testing.T, closing relaunchClose) *dispatchRelaunchRig {
	t.Helper()
	ctx := t.Context()
	board := startScratchDispatchOn(t, scratchDispatchOptions{github: relaunchGitHub(t)})
	dispatchCall(t, board.base, http.MethodPost, "/api/v1/projects", map[string]string{"key": "LEGION", "name": "Scratch Legion"}, nil)
	dispatchCall(t, board.base, http.MethodPut, "/api/v1/projects/LEGION/default-repository", map[string]any{"repo": relaunchRepo}, nil)
	var created scratchIssue
	dispatchCall(t, board.base, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "LEGION", "title": "Check the delivered change in production", "labels": []string{"legion"},
	}, &created)
	if created.Key == "" {
		t.Fatal("setup: scratch Dispatch created the issue without a key")
	}
	setDispatchStatus(t, board.base, created.Key, "in_progress")

	st := openOutboxStore(t, isolatedOutboxPool(t))
	if _, err := st.Pool().Exec(ctx, `insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq)
		values ($1, 'LEGION', $1, 'Check the delivered change in production', 'implementing', 1, 'in_progress', 'A', 1)`, created.Key); err != nil {
		t.Fatal(err)
	}
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	// The task path owns a task claim's process end (supervise.Machine.taskProcessDied): the claim waits,
	// queued, for the daemon's task reconcile, and its machine starts nothing itself.
	r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
	logs := &syncBuffer{}
	client := dispatch.New(board.base, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, "LEGION", nil))
	rig := &dispatchRelaunchRig{t: t, ctx: ctx, board: board, client: client, issue: created.Key, st: st, r: r, logs: logs}
	rig.w = &workflowRuntime{pool: st.Pool(), bootStore: st, records: record.NewStore(), dispatch: client, dispatchProject: "LEGION",
		projectID: r.project, outbox: &outbox{supervisor: r.sup}, log: jsonLogger(logs)}
	queue, err := newTaskIssueQueue(rig.w, client, func(ctx context.Context, snapshot dispatch.WorkflowSnapshot) error {
		return rig.w.applyTaskSnapshot(ctx, snapshot, nil, nil)
	})
	if err != nil {
		t.Fatalf("setup: the daemon's issue worker: %v", err)
	}
	rig.queue = queue
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the daemon's log:\n%s", logs.String())
		}
	})

	// The issue's own team holds its plan task (@plan) and its architect selects the plan under it, as the
	// daemon's admission does: a closed issue's launch is the issue's own team's only while that plan grant
	// stands (envoy api/core/workflow_tasks.go RequireCurrentTaskLaunchTeam).
	const architect = "session-architect"
	if err := client.PutRoleHolders(ctx, rig.issue, []dispatch.RoleHolder{{Role: string(claim.RoleArchitect), Session: architect}}); err != nil {
		t.Fatalf("setup: publish the issue's architect: %v", err)
	}
	planAttempt := rig.take("@plan")
	role := relaunchTester
	if _, err := client.PutTaskPlan(ctx, rig.issue, workflow.PlanID(rig.issue, 1), dispatch.TaskPlanWrite{
		Generation: 1, Source: "default", Group: string(config.PlanGroupOwner), ProductionCheckRole: &role,
		PlanAttempt: planAttempt, ArchitectSession: architect,
		Tasks: []dispatch.WorkflowTask{
			{ID: "input", Role: "implementer", Type: "implementation", Agent: "implementer", Needs: []string{}, Merges: new(true)},
			{ID: "test", Role: relaunchTester, Type: "testing", Agent: relaunchTester, Needs: []string{"input"}, Attests: []string{"input"}},
		},
	}); err != nil {
		t.Fatalf("setup: select the task plan with production verification by %s: %v", role, err)
	}
	// The Verification configures work after the merge, so Dispatch offers the production duty at the merge
	// (envoy c7840af0, SAMI-1), as envoy's TestGeneratedProductionChecksTheVerifiedProtectedDelivery uploads it.
	dispatchCallAs(t, board.base, http.MethodPost, "/api/v1/issues/"+rig.issue+"/artifacts",
		map[string]string{"name": "verification.md", "content": relaunchAfterMergeVerification}, nil, asPerson)
	rig.seedOpenPull()

	inputKey, testKey := rig.taskKey("input"), rig.taskKey("test")
	inputAttempt := rig.take(inputKey)
	repositoryID, pullID := relaunchPullIDs()
	inputBinding := rig.confirm(inputKey, inputAttempt, "ses-input-worker", "implementer", report.Binding{Repository: relaunchRepo})
	rig.submit(inputAttempt, inputBinding, "ses-input-worker", report.Facts{Summary: "Work published", Body: "{}", Commit: relaunchHead,
		PullRequest: &report.ResultPullRequest{Repository: relaunchRepo, Number: relaunchPull, RepositoryID: repositoryID, PullID: pullID}})
	merged := false
	if slot, _ := relaunchSlot(rig.snapshot(), testKey); !slot.Ready {
		rig.seedMerge()
		merged = true
	}
	testAttempt := rig.take(testKey)
	testBinding := rig.confirm(testKey, testAttempt, "ses-test-worker", relaunchTester, report.Binding{Repository: relaunchRepo, Revision: relaunchHead})
	tested := rig.submit(testAttempt, testBinding, "ses-test-worker",
		report.Facts{Summary: "Test passed", Body: "{}", Commit: relaunchHead, Verdict: "pass"})
	// Scratch Dispatch reads no CI, so the tester's report waits for check sets; the pass is recorded as
	// TaskWorkflow.RecordTaskDecision records a final one (envoy workflowstore/task_rounds.go:105).
	rig.dispatchExecOne("record the tester's final pass", `update workflow_run_reports set task_decision = 'pass', check_serial = null
		where id::text = $1`, tested.ID)
	if !merged {
		rig.seedMerge()
	}
	if a, found := taskAttemptOf(rig.snapshot(), testAttempt); !found || !a.PassStands || !slices.Contains(a.Independent, inputKey) {
		t.Fatalf("setup: the tester's pass does not stand independent of the merged input: %+v, found %t\n%s", a, found, relaunchShow(rig.snapshot()))
	}

	production, found := relaunchProductionSlot(rig.snapshot(), inputKey)
	if !found {
		t.Fatalf("setup: the merged input yielded no production check:\n%s", relaunchShow(rig.snapshot()))
	}
	rig.key = production.Key
	rig.attempt = rig.take(rig.key)
	rig.quiet("setup: before the daemon's launch of the production check")
	snapshot := rig.snapshot()
	slot, _ := relaunchSlot(snapshot, rig.key)
	attempt, found := taskAttemptOf(snapshot, rig.attempt)
	if !found || attempt.Definition.Agent != relaunchTester {
		t.Fatalf("setup: the production attempt's agent is %q, want %q: without the passing tester's agent the daemon names the "+
			"checker claim task-<sha>, which is not the role claim its production check names (record.CheckWorker), so the done "+
			"issue never keeps it (Slot.Checking): %+v", attempt.Definition.Agent, relaunchTester, attempt)
	}
	if !slot.LaunchReady {
		t.Fatalf("setup: Dispatch does not ready the taken production check's launch:\n%s", relaunchShow(snapshot))
	}
	// The rig sends the production check's first launch itself, with the daemon's launch call, and not through a
	// reconcile of the open issue. It reads once Dispatch's check-state settler owes the issue nothing (quiet); when
	// Dispatch still moved the production slot after this read and refused the confirm (movedSlotEvents), the rig
	// makes its own launch call again on a new read, as take and confirm do, for at most relaunchSettle.
	deadline := time.Now().Add(testwait.Bounded(t, relaunchSettle, testwait.Margin()))
	for {
		if err := rig.w.launchSelectedTask(ctx, snapshot, slot); err != nil {
			t.Fatalf("setup: the daemon's launch of the production check: %v", err)
		}
		launched, found, err := st.LatestTaskLaunch(ctx, rig.issue, rig.key, rig.attempt)
		if err != nil || !found || launched.ProcessGeneration != 0 || time.Now().After(deadline) {
			break
		}
		now := rig.snapshot()
		if _, moved := rig.movedSlotEvents("setup: the daemon's launch of the production check", snapshot, now); !moved {
			break
		}
		snapshot = now
		slot, _ = relaunchSlot(now, rig.key)
	}
	launch, found, err := st.LatestTaskLaunch(ctx, rig.issue, rig.key, rig.attempt)
	worker, tokenErr := claim.AgentToken(r.project, rig.issue, relaunchTester)
	if err != nil || tokenErr != nil || !found || launch.Launch != 1 || launch.ProcessGeneration == 0 || launch.ProcessLocator == nil || launch.Claim != worker {
		t.Fatalf("setup: the daemon's production launch is %+v, found %t, %v, %v; want launch 1 of %s bound to its process", launch, found, err, tokenErr, worker)
	}
	if dispatched := relaunchLaunchOf(rig.snapshot(), rig.attempt, 1); dispatched == nil || dispatched.Retired || dispatched.Placement == nil ||
		dispatched.Placement.Revision != relaunchMerge || dispatched.Placement.PullRequest != relaunchPull {
		t.Fatalf("setup: Dispatch holds the production check's launch 1 as %+v, want it confirmed at the merge %s of #%d", dispatched, relaunchMerge, relaunchPull)
	}
	machine, unpin, found, err := r.sup.MachineOf(ctx, launch.Claim)
	if err != nil || !found {
		t.Fatalf("setup: the checker's claim found %t, %v", found, err)
	}
	t.Cleanup(unpin)
	r.conns.Register(launch.Claim, fake.NewConn())
	r.sayReady(launch.Claim, machine)
	// The checker's first look is over: it waits for its next look.
	if err := machine.DropTaskDelivery(ctx, launch.TaskLaunch); err != nil {
		t.Fatal(err)
	}
	rig.launch, rig.machine = launch, machine

	issue := readIssue(t, st.Pool(), rig.issue)
	check := openCheck(*issue, relaunchMerge)
	wake := time.Now().Add(time.Hour).UTC().Truncate(time.Microsecond)
	check.Number, check.Role, check.LookOpen, check.WakeAt = relaunchPull, claim.RoleTester, false, &wake
	check.Generation, check.OpenedGeneration = issue.Generation, issue.Generation
	putProductionCheck(t, st.Pool(), record.NewStore(), check)
	checker, err := store.ReadOnly(ctx, st.Pool(), "read the check's worker", func(ctx context.Context, tx pgx.Tx) (claim.Token, error) {
		return record.CheckWorker(ctx, record.NewStore(), tx, issue.Key, issue.Project, check)
	})
	if err != nil || checker != launch.Claim {
		t.Fatalf("setup: the open production check's worker is %s (%v), want the claim %s that runs the production launch", checker, err, launch.Claim)
	}
	rig.check = check

	// Since SAMI-1 (envoy c7840af0) an issue with a merged pull request is done only when the checks of its
	// Verification pass, so the after_merge check passes at the merge before the person's close, as envoy's
	// passAfterMerge records it. The production task stays open: its report is not the check's result.
	dispatchCallAs(t, board.base, http.MethodPost, "/api/v1/issues/"+rig.issue+"/results", map[string]any{
		"check": "k1", "verdict": "pass", "commit": relaunchMerge,
		"observed":         "Production answers at the merged commit.",
		"negative_control": "Stop production at the merged commit. The check must fail.",
	}, nil, asPerson)
	setDispatchStatus(t, board.base, rig.issue, "done")
	if got := rig.closeDisposition(); got != "ordinary" {
		t.Fatalf("setup: the person's status write closed the issue as %q, want an ordinary close", got)
	}
	if closing == relaunchVerifiedClose {
		rig.dispatchExecOne("record the close as verified while the production check is open", `update events
			set payload = jsonb_set(payload, '{close}', jsonb_build_object('disposition', 'verified',
				'request_id', gen_random_uuid()::text, 'actor', payload->'close'->'actor'))
			where issue_key = $1 and type = 'issue.closed'
				and seq = (select max(seq) from events where issue_key = $1 and type = 'issue.closed')`, rig.issue)
		if got := rig.closeDisposition(); got != "verified" {
			t.Fatalf("setup: the seeded close reads as %q, want verified", got)
		}
	}
	if _, err := st.Pool().Exec(ctx, `update issues set phase = 'done', status = 'done', linger_until = now() + interval '1 hour'
		where key = $1`, rig.issue); err != nil {
		t.Fatal(err)
	}
	closed := rig.snapshot()
	if slot, _ := relaunchSlot(closed, rig.key); closed.Open || closed.Status != "done" || slot.Attempt != rig.attempt || slot.ClosedAt != nil {
		t.Fatalf("setup: after the close Dispatch shows the issue open=%t status %q and the production slot %+v, want it done with the slot held",
			closed.Open, closed.Status, slot)
	}
	return rig
}

func (rig *dispatchRelaunchRig) snapshot() dispatch.WorkflowSnapshot {
	rig.t.Helper()
	snapshot, err := rig.client.WorkflowSnapshot(rig.ctx, rig.issue)
	if err != nil {
		rig.t.Fatalf("read %s's workflow from Dispatch: %v", rig.issue, err)
	}
	return snapshot
}

// taskKey answers the key of the slot Dispatch made for the plan task id. Dispatch keys a plan task's slot by
// workflowstore's PlanTask.TaskKey, "default/" and the id for a task outside a block (envoy
// workflowstore/task_plan.go:43-51, 343), and names the task by that key: the daemon takes the slot by it, an
// attempt's independent_for holds it (task_snapshot.go:1772-1775), and a generated slot serves it
// (task_generated_roles.go:56, 140).
func (rig *dispatchRelaunchRig) taskKey(id string) string {
	rig.t.Helper()
	snapshot := rig.snapshot()
	for _, slot := range snapshot.Tasks {
		if slot.ID == id && slot.Key != "" {
			return slot.Key
		}
	}
	rig.t.Fatalf("setup: Dispatch holds no slot of the plan task %s:\n%s", id, relaunchShow(snapshot))
	return ""
}

// Dispatch settles a write in the background and then moves the readiness revision of the slots the write
// touched, so a slot the rig read at one revision can stand at the next when the rig's take or confirm
// arrives. Dispatch refuses that take or confirm as stale, and the daemon reads the slot again on its next
// reconcile. So the rig takes and confirms again from a new read while the slot's revision moves, for at most
// relaunchSettle.
const (
	relaunchSettle = 30 * time.Second
	relaunchPoll   = 50 * time.Millisecond
)

// take has the daemon take the ready task through its own take path (launchSelectedTask) and answers the
// attempt Dispatch granted.
func (rig *dispatchRelaunchRig) take(key string) string {
	rig.t.Helper()
	deadline := time.Now().Add(testwait.Bounded(rig.t, relaunchSettle, testwait.Margin()))
	for {
		snapshot := rig.snapshot()
		slot, found := relaunchSlot(snapshot, key)
		if !found || !slot.Ready {
			rig.t.Fatalf("setup: task %s is not ready to take:\n%s", key, relaunchShow(snapshot))
		}
		if err := rig.w.launchSelectedTask(rig.ctx, snapshot, slot); err != nil {
			rig.t.Fatalf("setup: the daemon's take of task %s: %v", key, err)
		}
		team, err := rig.st.TaskTeamRun(rig.ctx, rig.issue)
		if err != nil {
			rig.t.Fatal(err)
		}
		held, _ := relaunchSlot(rig.snapshot(), key)
		if held.Attempt != "" && team != "" && held.TeamRun == team {
			rig.team = team
			return held.Attempt
		}
		if held.Attempt != "" || held.ReadinessRevision == slot.ReadinessRevision || time.Now().After(deadline) {
			rig.t.Fatalf("setup: after the daemon's take at readiness revision %d, task %s is %+v in Dispatch and the daemon's team is %q",
				slot.ReadinessRevision, key, held, team)
		}
		time.Sleep(relaunchPoll)
	}
}

// confirm confirms launch 1 of a task the daemon took, for the worker session that runs it, as the daemon does.
func (rig *dispatchRelaunchRig) confirm(key, attempt, session, agent string, binding report.Binding) string {
	rig.t.Helper()
	binding.TeamRun, binding.Session, binding.AgentKey = rig.team, session, agent
	deadline := time.Now().Add(testwait.Bounded(rig.t, relaunchSettle, testwait.Margin()))
	for {
		slot, _ := relaunchSlot(rig.snapshot(), key)
		binding.BindingID, binding.ReadinessRevision = uuid.NewString(), slot.ReadinessRevision
		_, err := rig.client.ConfirmTaskLaunch(rig.ctx, rig.issue, attempt, 1, binding)
		if err == nil {
			return binding.BindingID
		}
		now := rig.snapshot()
		after, _ := relaunchSlot(now, key)
		var refused *dispatch.Error
		if !errors.As(err, &refused) || refused.Code != "RUN_REPORT_CONFLICT" || after.ReadinessRevision == slot.ReadinessRevision ||
			time.Now().After(deadline) {
			rig.t.Fatalf("setup: confirm launch 1 of task %s at readiness revision %d (the slot now %+v): %v\n%s",
				key, slot.ReadinessRevision, after, err, relaunchShow(now))
		}
		time.Sleep(relaunchPoll)
	}
}

// submit forwards the worker session's report of launch 1, as the daemon forwards a worker's report.
func (rig *dispatchRelaunchRig) submit(attempt, binding, session string, facts report.Facts) report.Receipt {
	rig.t.Helper()
	receipt, err := rig.client.SubmitRunReport(rig.ctx, rig.issue, attempt, report.Submission{Launch: 1, BindingID: binding, Session: session, Facts: facts})
	if err != nil || receipt.Status != report.Accepted {
		rig.t.Fatalf("setup: report %q of attempt %s = %+v, %v; want accepted", facts.Summary, attempt, receipt, err)
	}
	return receipt
}

// seedOpenPull writes GitHub's facts of the input's open pull request into scratch Dispatch's database with
// the statements envoy's fixtures write them with (apitest.WriteHead, apitest.VerifyFixturePullRepository,
// and the project's repository id that mergewindowtest records), as the protected-delivery test does
// (envoy api/tests/legion/workflow_production_delivery_test.go:46-70).
func (rig *dispatchRelaunchRig) seedOpenPull() {
	rig.t.Helper()
	repositoryID, _ := relaunchPullIDs()
	rig.dispatchExec("read the default branch", `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, relaunchRepo, relaunchBase)
	rig.dispatchExec("record the project's repository id", `insert into project_repository_ids (project, repo, repository_id)
		select n.project, lower($1), nullif($2::bigint, 0) from (select key from projects where lower(default_repo) = lower($1)
			union select project_key from issues where lower(repo) = lower($1)) n(project)
		on conflict (project, repo) do update set repository_id = excluded.repository_id
		where project_repository_ids.repository_id is null and excluded.repository_id is not null`, relaunchRepo, repositoryID)
	var recorded int64
	if err := rig.dispatchQuery(`select coalesce(repository_id, 0) from project_repository_ids where project = 'LEGION' and repo = lower($1)`,
		[]any{relaunchRepo}, &recorded); err != nil || recorded != repositoryID {
		rig.t.Fatalf("setup: LEGION records repository id %d for %s (%v), want %d", recorded, relaunchRepo, err, repositoryID)
	}
	rig.writeHead("open", nil, 0)
	rig.verifyPull()
	rig.dispatchExecOne("complete the pull's attribution", `update pull_request_heads set attribution_complete = true
		where repo = $1 and number = $2`, relaunchRepo, relaunchPull)
}

// seedMerge records the input's pull request merged into the protected default branch at relaunchMerge, as
// apitest.WriteKnownMergeOnBase does, and GitHub's read of its repository again.
func (rig *dispatchRelaunchRig) seedMerge() {
	rig.t.Helper()
	mergedAt := time.Date(2026, time.November, 1, 0, 0, relaunchPull, 0, time.UTC)
	rig.writeHead("merged", &mergedAt, relaunchRule)
	rig.dispatchExecOne("fill the merge", `update pull_request_heads set merge_commit_sha = $3, merged_at = $4,
		attribution_rule = $5, checked_at = clock_timestamp() where repo = $1 and number = $2`,
		relaunchRepo, relaunchPull, relaunchMerge, time.Date(2026, time.November, 20, 12, 0, 0, 0, time.UTC), relaunchRule)
	rig.verifyPull()
}

func (rig *dispatchRelaunchRig) writeHead(state string, mergedAt *time.Time, rule int) {
	rig.t.Helper()
	repositoryID, pullID := relaunchPullIDs()
	rig.dispatchExec("store the pull's head", `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, event_at, checked_at,
			merged_at, attribution_rule, pull_repository_id, pull_request_id)
		values ($1, $2, $3, 'legion/work', 'main', $4, $5, now(), now(), $6, $7, $8, $9)
		on conflict (repo, number) do update set head_sha = excluded.head_sha, base_ref = excluded.base_ref,
			state = excluded.state, issue_key = excluded.issue_key, merged_at = excluded.merged_at,
			pull_repository_id = excluded.pull_repository_id, pull_request_id = excluded.pull_request_id,
			attribution_rule = case when excluded.state = 'merged'
				then excluded.attribution_rule else pull_request_heads.attribution_rule end`,
		relaunchRepo, relaunchPull, relaunchHead, state, rig.issue, mergedAt, rule, repositoryID, pullID)
}

func (rig *dispatchRelaunchRig) verifyPull() {
	rig.t.Helper()
	rig.dispatchExecOne("verify the pull's repository", `update pull_request_heads
		set event_at = observed.at, verified_head_repository = repo,
			verified_repository_head_sha = head_sha, verified_repository_event_at = observed.at
		from (select clock_timestamp() as at) observed
		where repo = $1 and number = $2`, relaunchRepo, relaunchPull)
}

func (rig *dispatchRelaunchRig) dispatchConn() *pgx.Conn {
	rig.t.Helper()
	conn, err := pgx.Connect(rig.ctx, rig.board.database)
	if err != nil {
		rig.t.Fatalf("open scratch Dispatch's database: %v", err)
	}
	return conn
}

func (rig *dispatchRelaunchRig) dispatchExec(what, statement string, args ...any) int64 {
	rig.t.Helper()
	conn := rig.dispatchConn()
	defer conn.Close(rig.ctx)
	tag, err := conn.Exec(rig.ctx, statement, args...)
	if err != nil {
		rig.t.Fatalf("setup: %s in scratch Dispatch's database: %v", what, err)
	}
	return tag.RowsAffected()
}

func (rig *dispatchRelaunchRig) dispatchExecOne(what, statement string, args ...any) {
	rig.t.Helper()
	if rows := rig.dispatchExec(what, statement, args...); rows != 1 {
		rig.t.Fatalf("setup: %s changed %d rows of scratch Dispatch's database, want one", what, rows)
	}
}

func (rig *dispatchRelaunchRig) dispatchQuery(statement string, args []any, into ...any) error {
	rig.t.Helper()
	conn := rig.dispatchConn()
	defer conn.Close(rig.ctx)
	return conn.QueryRow(rig.ctx, statement, args...).Scan(into...)
}

// closeDisposition reads how Dispatch recorded the issue's last close (envoy model.IssueCloseMark).
func (rig *dispatchRelaunchRig) closeDisposition() string {
	rig.t.Helper()
	var disposition string
	if err := rig.dispatchQuery(`select coalesce(payload->'close'->>'disposition', '') from events
		where issue_key = $1 and type = 'issue.closed' order by seq desc limit 1`, []any{rig.issue}, &disposition); err != nil {
		rig.t.Fatalf("setup: read %s's close: %v", rig.issue, err)
	}
	return disposition
}

// endProcess ends the checker's process while its production check is open, as the runtime reports a gone
// process.
func (rig *dispatchRelaunchRig) endProcess() {
	rig.t.Helper()
	c := rig.machine.Claim()
	if c.Locator == nil {
		rig.t.Fatalf("setup: the checker %s runs no process to end", c.Token)
	}
	if err := rig.machine.Handle(rig.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *c.Locator, Kind: runtime.Gone, At: time.Now()}}); err != nil {
		rig.t.Fatalf("setup: end the checker's process: %v", err)
	}
	testwait.Returns(rig.t, "the checker's machine's decisions in flight to end", rig.machine.Wait)
	if ended := rig.machine.Claim(); ended.ProcessEndedAt().IsZero() || supervise.ClaimOver(&ended) {
		rig.t.Fatalf("setup: after its process ended the checker's claim is %+v, want it to hold the ended process", ended)
	}
}

// reconcile runs the done issue's task reconcile on a fresh read of Dispatch, as the daemon's task issue
// queue does, and answers that read.
func (rig *dispatchRelaunchRig) reconcile(why string) dispatch.WorkflowSnapshot {
	rig.t.Helper()
	read := rig.snapshot()
	rig.apply(why, read)
	return read
}

// reconcileMoved runs the done issue's task reconcile on a read of Dispatch after which Dispatch moved the
// production slot's readiness (moveSlotAfter), as when a settle commits between the daemon's read and its
// launch, and answers that read. The daemon applies the read that the move made stale.
func (rig *dispatchRelaunchRig) reconcileMoved(why string) dispatch.WorkflowSnapshot {
	rig.t.Helper()
	rig.quiet(why)
	read := rig.snapshot()
	rig.moveSlotAfter(why, read)
	rig.apply(why, read)
	return read
}

func (rig *dispatchRelaunchRig) apply(why string, read dispatch.WorkflowSnapshot) {
	rig.t.Helper()
	if err := rig.w.applyTaskSnapshot(rig.ctx, read, nil, nil); err != nil {
		rig.t.Logf("%s: the reconcile returned: %v", why, err)
		rig.errs = append(rig.errs, fmt.Errorf("%s: %w", why, err))
	}
	testwait.Returns(rig.t, "the checker's machine's decisions in flight to end", rig.machine.Wait)
}

// quiet waits, for at most relaunchSettle, until scratch Dispatch's check-state settler owes the issue nothing,
// by the reads its pass picks issues by (checkStatesSettler.owedIssues, envoy api/delivery/check_states.go:319-354).
// A read taken then holds each readiness move that the settler owed before it.
func (rig *dispatchRelaunchRig) quiet(why string) {
	rig.t.Helper()
	var owed string
	settled := func() bool {
		if err := rig.dispatchQuery(`select coalesce(string_agg(owed, ', '), '') from (
			select 'a due mark' as owed where exists (select 1 from check_states_owed where issue_key = $1 and due_at <= now())
			union all select 'a check state to publish' where exists (select 1 from check_states where issue_key = $1 and event_seq = 0)
			union all select 'a check set to publish' where exists (select 1 from check_state_sets where issue_key = $1
				and (event_seq = 0 or verification_serial is null or pull_checks->>'event_seq' is distinct from event_seq::text))
			union all select 'a scope mark' where exists (select 1 from check_state_pull_scope_owed where issue_key = $1)
			union all select 'a basis to restamp' where exists (select 1 from check_state_serials where issue_key = $1
				and (basis_owed is not null or verification_serial <> serial or parent_verification_owed is not null))
			union all select 'a review read' where exists (select 1 from workflow_review_checks_owed where issue_key = $1)
			union all select 'a GitHub readiness read' where exists (select 1 from workflow_task_github_readiness_owed
				where issue_key = $1 and pending)
		) o`, []any{rig.issue}, &owed); err != nil {
			rig.t.Fatalf("%s: read what scratch Dispatch's check-state settler owes %s: %v", why, rig.issue, err)
		}
		return owed == ""
	}
	if !testwait.Holds(testwait.Bounded(rig.t, relaunchSettle, testwait.Margin()), relaunchPoll, settled) {
		rig.t.Fatalf("%s: scratch Dispatch's check-state settler still owes %s %s after %s", why, rig.issue, owed, relaunchSettle)
	}
}

// moveSlotAfter has scratch Dispatch move the production slot's readiness after the read, every time. It writes
// what a Verification approval writes, without its scope mark (check_states_owe_verification_approval, envoy
// store/migrations/20261227102834_check_scope_input_wakes.up.sql:181-195): the issue owes a restamp of its
// check basis. The check-state settler then settles each task check of the issue again
// (checkStatesSettler.publish, check_states.go:1400-1434; TaskWorkflow.SettleTaskChecks,
// workflowstore/task_checks.go:227-276), which moves the readiness of the merged input's production check
// (TaskReadinessChanged), in the transaction that clears the owed basis. The rig waits for that, for at most
// relaunchSettle, and fails unless the slot moved past the read.
func (rig *dispatchRelaunchRig) moveSlotAfter(why string, read dispatch.WorkflowSnapshot) {
	rig.t.Helper()
	rig.dispatchExecOne(why+": owe the issue a restamp of its check basis", `with stamped as (
			insert into check_state_serials (issue_key, serial, basis_owed) values ($1, 0, pg_current_xact_id())
			on conflict (issue_key) do update set basis_owed = excluded.basis_owed returning issue_key)
		select check_states_owe(issue_key) from stamped`, rig.issue)
	took := func() bool {
		var owed bool
		if err := rig.dispatchQuery(`select exists (select 1 from check_state_serials where issue_key = $1 and basis_owed is not null)`,
			[]any{rig.issue}, &owed); err != nil {
			rig.t.Fatalf("%s: read whether scratch Dispatch restamped the check basis of %s: %v", why, rig.issue, err)
		}
		return !owed
	}
	if !testwait.Holds(testwait.Bounded(rig.t, relaunchSettle, testwait.Margin()), relaunchPoll, took) {
		rig.t.Fatalf("%s: scratch Dispatch's check-state settler did not restamp the check basis of %s within %s", why, rig.issue, relaunchSettle)
	}
	before, _ := relaunchSlot(read, rig.key)
	after, _ := relaunchSlot(rig.snapshot(), rig.key)
	if after.ReadinessRevision == before.ReadinessRevision {
		rig.t.Fatalf("%s: the restamp of the check basis left the production slot at the read's readiness revision %d, so the "+
			"daemon's read is not stale and the test does not hold a move after the read", why, before.ReadinessRevision)
	}
	rig.t.Logf("%s: Dispatch moved the production slot from readiness revision %d to %d after the read at issue revision %d",
		why, before.ReadinessRevision, after.ReadinessRevision, read.Revision)
}

// movedSlotEvents answers whether Dispatch moved the production slot past the readiness revision of the read
// applied, which a daemon pass applied and whose work is not done, and then Dispatch's events of the issue after
// that read. Dispatch moves a slot's readiness revision in the writes it settles after another write
// (TaskReadinessChanged), and refuses a launch confirmed at the revision of an older read as stale. The daemon
// then finds the launch not owed at that revision and leaves it to its next reconcile (settleRefusedLaunch,
// task_launch.go:237-247), which its issue worker runs on each event Dispatch publishes for the issue (intake
// handoffIssue, intake/task_issue.go:1043-1080). It fails when Dispatch moved the slot and appended no event, so
// nothing in the daemon would run the work. A slot that did not move leaves the work missing for another reason,
// which the caller's own checks name.
func (rig *dispatchRelaunchRig) movedSlotEvents(why string, applied, now dispatch.WorkflowSnapshot) ([]json.RawMessage, bool) {
	rig.t.Helper()
	read, _ := relaunchSlot(applied, rig.key)
	moved, _ := relaunchSlot(now, rig.key)
	if moved.ReadinessRevision == read.ReadinessRevision {
		rig.t.Logf("%s: the pass over the read at issue revision %d did not do its work, and the production slot still stands at "+
			"that read's readiness revision %d", why, applied.Revision, read.ReadinessRevision)
		return nil, false
	}
	events, err := rig.client.EventsAfter(rig.ctx, rig.issue, applied.Revision)
	if err != nil {
		rig.t.Fatalf("%s: read Dispatch's events of %s after revision %d: %v", why, rig.issue, applied.Revision, err)
	}
	if len(events) == 0 {
		rig.t.Fatalf("%s: Dispatch moved the production slot from readiness revision %d to %d after the read at issue revision %d and "+
			"appended no event of %s, so nothing runs the daemon's next reconcile: the work is lost", why, read.ReadinessRevision,
			moved.ReadinessRevision, applied.Revision, rig.issue)
	}
	for _, raw := range events {
		rig.t.Logf("%s: Dispatch moved the production slot from readiness revision %d to %d after the read at issue revision %d, "+
			"with the event %s", why, read.ReadinessRevision, moved.ReadinessRevision, applied.Revision, raw)
	}
	return events, true
}

// settleMovedSlot runs after a daemon reconcile that applied the read applied, until the work done waits for has
// happened. When Dispatch moved the production slot after that read (movedSlotEvents), the rig hands the daemon's
// issue worker each event Dispatch appended after the read, with the hint intake builds for it
// (taskIssueQueue.reconcile, task_reconcile.go:202-337, whose apply is applyTaskSnapshot,
// workflow_configuration.go:35-36), for at most 3 rounds.
func (rig *dispatchRelaunchRig) settleMovedSlot(why string, applied dispatch.WorkflowSnapshot, done func() bool) {
	rig.t.Helper()
	for round := 1; !done(); round++ {
		if round > 3 {
			rig.t.Fatalf("%s: the work is not done after 3 rounds of Dispatch's events; reconcile errors %v", why, rig.errs)
		}
		now := rig.snapshot()
		events, moved := rig.movedSlotEvents(why, applied, now)
		if !moved {
			return
		}
		for _, raw := range events {
			hint, err := intake.IssueEventHint(raw)
			if err != nil || hint.Issue != rig.issue {
				rig.t.Fatalf("%s: Dispatch's event %s of %s gives the hint %+v, %v", why, raw, rig.issue, hint, err)
			}
			rig.t.Logf("%s: the issue worker reconciles on %s at revision %d (event %d)", why, hint.Kind, hint.Revision, hint.Event)
			if err := rig.queue.reconcile(rig.ctx, hint); err != nil {
				rig.t.Logf("%s: the issue worker's reconcile on %s returned: %v", why, hint.Kind, err)
				rig.errs = append(rig.errs, fmt.Errorf("%s: %s: %w", why, hint.Kind, err))
			}
			if rig.machine != nil {
				testwait.Returns(rig.t, "the checker's machine's decisions in flight to end", rig.machine.Wait)
			}
		}
		applied = now
	}
}

// starts counts the processes the runtime started for the checker's claim, new and resumed.
func (rig *dispatchRelaunchRig) starts() int {
	starts := 0
	for _, method := range []string{"Spawn", "Resume"} {
		for _, call := range rig.r.rt.CallsOf(method) {
			if call.Spec.Claim == rig.launch.Claim {
				starts++
			}
		}
	}
	return starts
}

// dispatchLaunches answers the launches Dispatch holds for the production attempt and for every attempt.
func (rig *dispatchRelaunchRig) dispatchLaunches(snapshot dispatch.WorkflowSnapshot) (production []dispatch.WorkflowLaunch, total int) {
	for _, a := range snapshot.Attempts {
		total += len(a.Launches)
		if a.ID == rig.attempt {
			production = a.Launches
		}
	}
	return production, total
}

func (rig *dispatchRelaunchRig) newestLaunch() store.SavedTaskLaunch {
	rig.t.Helper()
	launch, found, err := rig.st.LatestTaskLaunch(rig.ctx, rig.issue, rig.key, rig.attempt)
	if err != nil || !found {
		rig.t.Fatalf("read the daemon's newest launch of the production check: found %t, %v", found, err)
	}
	return launch
}

func (rig *dispatchRelaunchRig) closeCheck() {
	rig.t.Helper()
	check := rig.check
	now := time.Now().UTC().Truncate(time.Microsecond)
	check.ClosedAt, check.Outcome, check.LookOpen, check.WakeAt = &now, record.CheckRecorded, false, nil
	putProductionCheck(rig.t, rig.st.Pool(), record.NewStore(), check)
	rig.check = check
}

func (rig *dispatchRelaunchRig) stop() {
	rig.t.Helper()
	if _, err := rig.st.Pool().Exec(rig.ctx, `update issues set stopped_by = key where key = $1`, rig.issue); err != nil {
		rig.t.Fatal(err)
	}
}

// requireNoRelaunch fails if a process started for the checker since before, or Dispatch or the daemon holds a
// launch of the production attempt after launch 1.
func (rig *dispatchRelaunchRig) requireNoRelaunch(why string, before int) {
	rig.t.Helper()
	if got := rig.starts() - before; got != 0 {
		rig.t.Errorf("%s: %d processes started for the checker %s, want none", why, got, rig.launch.Claim)
	}
	snapshot := rig.snapshot()
	if launches, _ := rig.dispatchLaunches(snapshot); slices.ContainsFunc(launches, func(l dispatch.WorkflowLaunch) bool { return l.Number > 1 }) {
		rig.t.Errorf("%s: Dispatch holds launches %s of the production check, want none after launch 1", why, relaunchShowLaunches(launches))
	}
	if newest := rig.newestLaunch(); newest.Launch != 1 {
		rig.t.Errorf("%s: the daemon's newest launch of the production check is %d, want launch 1: %+v", why, newest.Launch, newest)
	}
}

// requireReleased fails unless Dispatch shows the production task closed and the daemon recorded the end of
// its launch.
func (rig *dispatchRelaunchRig) requireReleased(why string, launch claim.TaskLaunch) {
	rig.t.Helper()
	snapshot := rig.snapshot()
	if slot, found := relaunchSlot(snapshot, rig.key); !found || slot.ClosedAt == nil {
		rig.t.Errorf("%s: Dispatch shows the production task %+v (found %t), want it released (closed)", why, slot, found)
	}
	saved, err := rig.st.ReadTaskLaunch(rig.ctx, launch, rig.team)
	if err != nil || saved.EndedAt == nil {
		rig.t.Errorf("%s: the daemon holds launch %d of the production check as %+v, %v; want its end recorded", why, launch.Launch, saved, err)
	}
}

func relaunchSlot(snapshot dispatch.WorkflowSnapshot, key string) (dispatch.WorkflowTaskSlot, bool) {
	for _, slot := range taskSlots(snapshot) {
		if slot.Key == key {
			return slot, true
		}
	}
	return dispatch.WorkflowTaskSlot{}, false
}

// relaunchProductionSlot answers the generated production check that serves the task whose slot key is serves.
func relaunchProductionSlot(snapshot dispatch.WorkflowSnapshot, serves string) (dispatch.WorkflowTaskSlot, bool) {
	for _, slot := range snapshot.Tasks {
		if strings.HasPrefix(slot.Key, "generated/production/") && slot.Serves != nil && *slot.Serves == serves {
			return slot, true
		}
	}
	return dispatch.WorkflowTaskSlot{}, false
}

func relaunchLaunchOf(snapshot dispatch.WorkflowSnapshot, attempt string, number uint64) *dispatch.WorkflowLaunch {
	a, found := taskAttemptOf(snapshot, attempt)
	if !found {
		return nil
	}
	for i := range a.Launches {
		if a.Launches[i].Number == number {
			return &a.Launches[i]
		}
	}
	return nil
}

func relaunchShowLaunches(launches []dispatch.WorkflowLaunch) string {
	parts := make([]string, 0, len(launches))
	for _, l := range launches {
		placed := "unconfirmed"
		if l.Placement != nil {
			placed = "confirmed at " + l.Placement.Revision
		}
		parts = append(parts, fmt.Sprintf("{%d retired=%t %s session=%q agent=%q}", l.Number, l.Retired, placed, l.Session, l.Agent))
	}
	return "[" + strings.Join(parts, " ") + "]"
}

func relaunchShow(snapshot dispatch.WorkflowSnapshot) string {
	shown, err := json.Marshal(struct {
		Open     bool                        `json:"open"`
		Status   string                      `json:"status"`
		PlanTask *dispatch.WorkflowTaskSlot  `json:"plan_task"`
		Tasks    []dispatch.WorkflowTaskSlot `json:"tasks"`
		Attempts []dispatch.WorkflowAttempt  `json:"attempts"`
		Pulls    []dispatch.WorkflowPull     `json:"pull_requests"`
	}{snapshot.Open, snapshot.Status, snapshot.PlanTask, snapshot.Tasks, snapshot.Attempts, snapshot.PullRequests})
	if err != nil {
		return err.Error()
	}
	return string(shown)
}

// TestADoneIssuesCheckerWhoseProcessEndsStartsAgainOnceWithDispatch: an ordinary close, which runs no close
// blockers (R22, spec#b-w-done), left the configured production check of the merge open (R13,
// spec#b-w-retro-merge), so the check is still owed, and its checking session stays live and reachable after
// the close (concepts.md:928-934, 980, 988-989). When the checker's process ends while the check is open, the
// done issue's task reconcile starts it again once: Dispatch confirms exactly one launch 2, the daemon leaves
// no unconfirmed launch behind, a second reconcile starts nothing more, a message then reaches the new process,
// and the check's close releases the task. Both paths of the launch are held: Dispatch confirms launch 2 on the
// first try when nothing moves the production slot after the daemon's read, and Dispatch moves the slot's
// readiness between the daemon's read and its launch.
func TestADoneIssuesCheckerWhoseProcessEndsStartsAgainOnceWithDispatch(t *testing.T) {
	t.Parallel()
	for _, moved := range []bool{false, true} {
		name := "launch 2 confirms on the first try"
		if moved {
			name = "Dispatch moves the production slot after the read"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			requireOneRelaunch(t, moved)
		})
	}
}

func requireOneRelaunch(t *testing.T, moved bool) {
	rig := newDispatchRelaunchRig(t, relaunchOrdinaryClose)
	live := rig.starts()
	rig.reconcile("the done issue's reconcile with its checker live")
	if got := rig.starts() - live; got != 0 {
		t.Fatalf("the done issue's reconcile with its checker live started %d processes, want none", got)
	}
	if slot, _ := relaunchSlot(rig.snapshot(), rig.key); slot.ClosedAt != nil {
		t.Fatalf("the done issue's reconcile released the production task of the open check: %+v", slot)
	}

	rig.endProcess()
	_, totalBefore := rig.dispatchLaunches(rig.snapshot())
	before := rig.starts()
	if moved {
		// Dispatch moves the production slot after this reconcile's read, every time (reconcileMoved). So the
		// daemon's confirm of launch 2 is refused as stale, and its issue worker relaunches on the event of that
		// move (settleMovedSlot). A move with no event loses the relaunch (movedSlotEvents).
		applied := rig.reconcileMoved("the first reconcile after the checker's process ended")
		rig.settleMovedSlot("the relaunch after the checker's process ended", applied, func() bool { return rig.starts() != before })
	} else {
		// Nothing is owed to the settler when the reconcile reads (quiet), so Dispatch confirms launch 2 on the
		// daemon's first try: the reconcile returns no error and no event-driven retry runs.
		rig.quiet("the first reconcile after the checker's process ended")
		errs := len(rig.errs)
		rig.reconcile("the first reconcile after the checker's process ended")
		if got := rig.starts() - before; got != 1 || len(rig.errs) != errs {
			t.Fatalf("the first reconcile after the checker's process ended, with nothing moved after its read, started %d processes "+
				"and returned %v, want launch 2 started and confirmed on the first try", got, rig.errs[errs:])
		}
	}
	snapshot := rig.snapshot()
	launches, total := rig.dispatchLaunches(snapshot)
	if got := rig.starts() - before; got != 1 {
		t.Fatalf("the done issue's reconcile started %d replacement processes of the checker %s, whose process ended while its "+
			"production check is open after an ordinary close, want exactly one (R13 spec#b-w-retro-merge, R22 spec#b-w-done, "+
			"concepts.md:928-934); Dispatch holds launches %s; reconcile errors %v",
			got, rig.launch.Claim, relaunchShowLaunches(launches), rig.errs)
	}
	second := relaunchLaunchOf(snapshot, rig.attempt, 2)
	if len(launches) != 2 || !launches[0].Retired || second == nil || second.Retired || second.Placement == nil ||
		second.Placement.Revision != relaunchMerge || second.Placement.PullRequest != relaunchPull {
		t.Errorf("Dispatch holds launches %s of the production check, want launch 1 retired and launch 2 confirmed at the merge %s",
			relaunchShowLaunches(launches), relaunchMerge)
	}
	if total != totalBefore+1 {
		t.Errorf("Dispatch holds %d launches of the issue's attempts after the replacement, want %d: one new launch", total, totalBefore+1)
	}
	if slot, _ := relaunchSlot(snapshot, rig.key); slot.Attempt != rig.attempt || slot.ClosedAt != nil {
		t.Errorf("after the replacement Dispatch shows the production task %+v, want it held by attempt %s", slot, rig.attempt)
	}
	newest := rig.newestLaunch()
	held := rig.machine.Claim()
	if newest.Launch != 2 || newest.EndedAt != nil || newest.ProcessGeneration == 0 || newest.ProcessGeneration != held.Generation ||
		second != nil && second.BindingID != "" && second.BindingID != newest.BindingID {
		t.Errorf("the daemon's newest launch of the production check is %+v, want launch 2, bound to the new process (generation %d) "+
			"and confirmed by Dispatch (%+v)", newest, held.Generation, second)
	}
	if t.Failed() {
		return
	}

	again := rig.starts()
	rig.reconcile("a second reconcile after the replacement")
	if got := rig.starts() - again; got != 0 {
		t.Errorf("a second reconcile of the done issue started %d more processes of the checker, want none", got)
	}
	if after, total2 := rig.dispatchLaunches(rig.snapshot()); len(after) != 2 || total2 != total {
		t.Errorf("after a second reconcile Dispatch holds launches %s of the production check (%d in all), want the same two (%d)",
			relaunchShowLaunches(after), total2, total)
	}
	if latest := rig.newestLaunch(); latest.Launch != 2 {
		t.Errorf("after a second reconcile the daemon's newest launch of the production check is %d, want 2", latest.Launch)
	}

	conn := fake.NewConn()
	rig.r.conns.Register(rig.launch.Claim, conn)
	rig.r.sayReady(rig.launch.Claim, rig.machine)
	if err := rig.machine.DropTaskDelivery(rig.ctx, newest.TaskLaunch); err != nil {
		t.Fatal(err)
	}
	const message = "a message to the checker that started again"
	started := rig.starts()
	if err := rig.machine.Handle(rig.ctx, supervise.RequestDeliver{Claim: rig.launch.Claim, Task: message, ID: "outbox:message-relaunched-checker"}); err != nil {
		t.Fatalf("send a message to the checker: %v", err)
	}
	testwait.Returns(t, "the checker's machine's decisions in flight to end", rig.machine.Wait)
	if !slices.ContainsFunc(conn.Prompts(), func(p fake.Prompt) bool { return strings.Contains(p.Message, message) }) {
		t.Errorf("the message %q reached no live checker process; the new process's prompts are %+v", message, conn.Prompts())
	}
	if got := rig.starts() - started; got != 0 {
		t.Errorf("the message to the checker started %d processes, want none", got)
	}

	// When the check closes, the ordinary close takes the remaining resources (concepts.md:980): the task is
	// released and nothing starts again.
	rig.closeCheck()
	closing := rig.starts()
	rig.reconcile("the reconcile after the production check closed")
	rig.requireReleased("the reconcile after the production check closed", newest.TaskLaunch)
	if got := rig.starts() - closing; got != 0 {
		t.Errorf("the reconcile after the production check closed started %d processes, want none", got)
	}
}

// TestADoneIssuesCheckerStartsAgainOnlyForItsOpenCheck holds the cases in which the checker of a done issue
// does not start again.
func TestADoneIssuesCheckerStartsAgainOnlyForItsOpenCheck(t *testing.T) {
	t.Parallel()
	// A stop ends the issue's work and releases each of its tasks, an open production check's included, as the
	// grant route keeps no worker of a stopped issue (task_close_checkers.go:19-25, closedTaskCheckers;
	// taskgraph.Decide releases every own slot of a stopped issue, core/taskgraph/decide.go:73-78).
	t.Run("an explicit stop", func(t *testing.T) {
		t.Parallel()
		rig := newDispatchRelaunchRig(t, relaunchOrdinaryClose)
		rig.endProcess()
		rig.stop()
		before := rig.starts()
		rig.reconcile("the stopped done issue's first reconcile")
		rig.reconcile("the stopped done issue's second reconcile")
		rig.requireNoRelaunch("the stopped done issue's reconciles", before)
		rig.requireReleased("the stopped done issue's reconciles", rig.launch.TaskLaunch)
	})
	// When the check closes, the ordinary close takes the remaining resources (concepts.md:980, 988-989): the
	// checker is no longer owed, so its task is released, and once its process has ended nothing starts it.
	t.Run("the check closed before the process ended", func(t *testing.T) {
		t.Parallel()
		rig := newDispatchRelaunchRig(t, relaunchOrdinaryClose)
		rig.closeCheck()
		before := rig.starts()
		rig.reconcile("the first reconcile after the check closed")
		rig.requireReleased("the first reconcile after the check closed", rig.launch.TaskLaunch)
		rig.reconcile("a second reconcile after the check closed")
		rig.requireNoRelaunch("the reconciles after the check closed", before)
	})
	// A configured, open production check holds a verified close (dispatch://INFRA-3570/artifact/verification-md
	// #b-v-done@v160, check v-done; R13 spec#b-w-retro-merge; envoy api/core/issue_close.go:529-566,
	// closeProductionChecks). A verified close while the check is open came too early: Dispatch refuses its
	// checker's new launch, and no relaunch hides the premature close.
	t.Run("a premature verified close", func(t *testing.T) {
		t.Parallel()
		rig := newDispatchRelaunchRig(t, relaunchVerifiedClose)
		rig.endProcess()
		before := rig.starts()
		rig.reconcile("the prematurely closed issue's first reconcile")
		rig.reconcile("the prematurely closed issue's second reconcile")
		rig.requireNoRelaunch("the prematurely closed issue's reconciles", before)
		if t.Failed() {
			return
		}
		// Dispatch itself refuses the replacement, whoever asks: retire launch 1, then confirm launch 2 as the
		// daemon would.
		if _, err := rig.client.RetireReportLaunch(rig.ctx, rig.issue, rig.attempt, 1); err != nil {
			t.Fatalf("retire the ended launch 1 of the production check: %v", err)
		}
		slot, _ := relaunchSlot(rig.snapshot(), rig.key)
		_, err := rig.client.ConfirmTaskLaunch(rig.ctx, rig.issue, rig.attempt, 2, report.Binding{TeamRun: rig.team, BindingID: uuid.NewString(),
			ReadinessRevision: slot.ReadinessRevision, AgentKey: relaunchTester})
		var refused *dispatch.Error
		if !errors.As(err, &refused) || refused.Status != http.StatusConflict {
			t.Errorf("Dispatch answered the confirm of launch 2 of the prematurely closed issue's production check with %v, want 409", err)
		} else {
			t.Logf("Dispatch refused launch 2 after the premature close: %d %s: %s", refused.Status, refused.Code, refused.Message)
		}
		if launches, _ := rig.dispatchLaunches(rig.snapshot()); slices.ContainsFunc(launches, func(l dispatch.WorkflowLaunch) bool { return l.Number > 1 }) {
			t.Errorf("Dispatch holds launches %s of the prematurely closed issue's production check, want none after launch 1", relaunchShowLaunches(launches))
		}
	})
}

// relaunchAfterMergeVerification is envoy's ownCheckAfterMerge (workflow_production_own_checks_test.go): a
// Verification check that runs after the merge.
const relaunchAfterMergeVerification = ":::check{#k1 when=\"after_merge\"}\nProduction answers at the merged commit.\n:::\n"

// relaunchGitHub is scratch Dispatch's GitHub stand-in, as parentWaitGitHub is. It answers the reads by
// which Dispatch judges a result of an after_merge check at the merge (envoy's recordPassAt answers the
// same: commits/<merge>, commits/<merge>/pulls and compare/main...<merge>), with the merge as main's head.
func relaunchGitHub(t *testing.T) string {
	t.Helper()
	return githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app/installations/1":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 1, "account": map[string]string{"login": "acme"}, "permissions": parentWaitReads})
			return
		case "/app":
			_, _ = io.WriteString(w, `{"id":1,"slug":"relaunch-app"}`)
			return
		case "/app/hook/deliveries":
			_, _ = io.WriteString(w, `[]`)
			return
		case "/app/installations":
			_, _ = io.WriteString(w, `[{"id":1,"account":{"login":"acme"}}]`)
			return
		case "/installation/repositories":
			_, _ = io.WriteString(w, `{"total_count":1,"repositories":[{"full_name":"`+relaunchRepo+`"}]}`)
			return
		case "/app/installations/1/access_tokens":
			w.WriteHeader(http.StatusCreated)
			mintedToken(w, "relaunch-app-token", parentWaitReads)
			return
		}
		tail, ours := strings.CutPrefix(r.URL.Path, "/repos/"+relaunchRepo)
		tail = strings.TrimPrefix(tail, "/")
		switch {
		case !ours || r.Method != http.MethodGet:
		case tail == "installation":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 1, "account": map[string]string{"login": "acme"}, "permissions": parentWaitReads})
			return
		case tail == "":
			_, _ = io.WriteString(w, `{"full_name":"`+relaunchRepo+`","default_branch":"main"}`)
			return
		case tail == "branches/main":
			_, _ = io.WriteString(w, `{"name":"main","commit":{"sha":"`+relaunchMerge+`"}}`)
			return
		case tail == "git/ref/heads/main":
			_, _ = io.WriteString(w, `{"ref":"refs/heads/main","object":{"sha":"`+relaunchMerge+`","type":"commit"}}`)
			return
		case tail == "commits/"+relaunchMerge || tail == "commits/main":
			if r.Header.Get("Accept") == "application/vnd.github.sha" {
				_, _ = io.WriteString(w, relaunchMerge)
				return
			}
			_, _ = io.WriteString(w, `{"sha":"`+relaunchMerge+`"}`)
			return
		case tail == "commits/"+relaunchMerge+"/pulls":
			_, _ = io.WriteString(w, `[]`)
			return
		case tail == "compare/main..."+relaunchMerge:
			_, _ = io.WriteString(w, `{"status":"identical","ahead_by":0,"behind_by":0,"total_commits":0,"commits":[],`+
				`"base_commit":{"sha":"`+relaunchMerge+`"},"merge_base_commit":{"sha":"`+relaunchMerge+`"}}`)
			return
		}
		t.Logf("the GitHub stand-in answered 404 to %s %s", r.Method, r.URL.Path)
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
	}})
}
