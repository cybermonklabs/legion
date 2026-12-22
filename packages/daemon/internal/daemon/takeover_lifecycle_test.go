package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

type movedTestingRun struct {
	*tasksRig
	issue, managing string
	worker          *stepClaimant
	step            taskStep
	generation      uint64
}

func newMovedTestingRun(t *testing.T) movedTestingRun {
	t.Helper()
	r := newTakeInRig(t, 2, nil, func(r *tasksRig) { r.cfg.Linger = time.Hour })
	managing, issue := r.key, r.issues[1].key
	taker := r.workerOf(managing, claim.RoleArchitect)
	former := r.workerOf(issue, claim.RoleArchitect)
	r.on(issue)
	r.giveTasksPlan(tasksPlan{
		order: []string{"a", "finish"},
		needs: map[string][]string{"finish": {"a"}},
		steps: map[string]string{"a": "implementer tester", "finish": "tester"},
	})
	r.openGate(phase.Implementing)
	implementer, implementation := r.stepWhere("the issue's implementation", func(s taskStep) bool {
		return s.task == "a" && s.phase == string(phase.Implementing)
	})
	r.workStep(implementer, implementation)
	worker, step := r.stepWhere("the issue's live tester", func(s taskStep) bool {
		return s.task == "a" && s.phase == string(phase.Testing)
	})
	generation := r.d.state().Issues[issue].Generation
	terms := takeoverTerms{Issue: issue, Tree: managing, Parent: managing, Operation: uuid.NewString()}
	status, body := terms.acknowledge(r, former.grant())
	acceptTakeoverAcknowledgement(t, terms.Operation, status, body)
	takeOver(r, terms, taker, &managing)

	// Leave only the open test run holding the environment move, not the former architect.
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the former architect's session to end", func() bool {
		held, found, err := r.st.ReadClaim(t.Context(), former.token)
		return err == nil && found && held.Session == ""
	})
	m := movedTestingRun{tasksRig: r, issue: issue, managing: managing, worker: worker, step: step, generation: generation}
	m.assertUnjoined()
	if got := r.d.claim(worker.token); got.State != string(supervise.StateWorking) || got.Tree != issue || got.Session != worker.session {
		t.Fatalf("the running tester did not survive takeover in the old environment: %+v", got)
	}
	return m
}

func (m movedTestingRun) assertUnjoined() {
	m.t.Helper()
	got := readIssue(m.t, m.st.Pool(), m.issue)
	if got == nil || got.Tree != m.issue || got.Managing != m.managing || !got.ManagedAway || got.Generation != m.generation {
		m.t.Fatalf("%s = %+v, want generation %d in the original environment under management of %s", m.issue, got, m.generation, m.managing)
	}
}

func (m movedTestingRun) openTesterRun() record.Run {
	m.t.Helper()
	runs, err := store.ReadOnly(m.t.Context(), m.st.Pool(), "read the test's open attempt", func(ctx context.Context, tx pgx.Tx) ([]record.Run, error) {
		return m.records.OpenRuns(ctx, tx, []string{m.issue})
	})
	if err != nil || len(runs) != 1 || runs[0].Claim != m.worker.token ||
		runs[0].Ref.Place().Task != m.step.task || runs[0].Ref.Position() != m.step.place {
		m.t.Fatalf("open attempts of %s = %+v (err %v), want just the tester's attempt on %s step %d", m.issue, runs, err, m.step.task, m.step.place)
	}
	return runs[0]
}

func (m movedTestingRun) assertAttemptEnded(ref record.StepRef) {
	m.t.Helper()
	got, err := store.ReadOnly(m.t.Context(), m.st.Pool(), "read the parked test's exact attempt", func(ctx context.Context, tx pgx.Tx) (record.Run, error) {
		run, _, err := m.records.Run(ctx, tx, ref)
		return run, err
	})
	if err != nil || got.Mark != record.RunEnded || got.Claim != m.worker.token {
		m.t.Fatalf("attempt %d of %s = %+v (err %v), want the original tester's attempt retained and ended", ref.Starts(), m.issue, got, err)
	}
}

func (m movedTestingRun) parkManagingRoot() {
	m.t.Helper()
	m.beginManagingRootLinger()
	m.finishManagingRootPark()
}

func (m movedTestingRun) beginManagingRootLinger() {
	m.t.Helper()
	m.person(http.MethodPatch, "/api/v1/issues/"+m.managing, map[string]string{"status": "backlog"}, http.StatusOK, nil)
	testwait.WithinPolling(m.t, stepRecordsWait, testwait.Poll, "the managing root to enter backlog with a linger", func() bool {
		root := m.d.state().Issues[m.managing]
		return root.Phase == phase.Done && root.Status == "backlog" && root.LingerUntil != nil
	})
	m.assertUnjoined()
}

func (m movedTestingRun) finishManagingRootPark() {
	m.t.Helper()
	m.worker.endTurn()
	m.worker.waitState(supervise.StateSuspended)
	if got := m.d.claim(m.worker.token); got.Tree != m.issue || got.Session != m.worker.session || got.SuspendedBy != string(supervise.SuspendedByDaemon) {
		m.t.Fatalf("the managing root's backlog did not suspend the tester in its old environment and session: %+v", got)
	}
	m.assertUnjoined()
}

func TestManagingRootBacklogAndReturnStopAndResumeTheUnjoinedWorker(t *testing.T) {
	m := newMovedTestingRun(t)
	before := m.openTesterRun().Ref
	report := api.HandoffCompleteRequest{
		GrantID: m.worker.grant(), Summary: "every criterion holds", Verdict: "pass",
		Commit: m.repo.Head(t, m.step.branch), Report: m.report(m.worker.session, "test"),
	}
	m.beginManagingRootLinger()
	status, body := m.d.request(http.MethodPost, "/legion/v1/handoff/complete", report, false)
	requireTakeoverHandoffRefusal(t, status, body, http.StatusConflict, "TREE_LINGERING")
	refused := takeoverTestHandoffs(m.tasksRig, m.issue)
	if len(refused) != 1 || refused[0].ID == "" || refused[0].Version != 1 || refused[0].StepSession != m.worker.session {
		t.Fatalf("Dispatch holds %+v after the spent refusal, want one test handoff from %s", refused, m.worker.session)
	}
	m.finishManagingRootPark()
	m.assertAttemptEnded(before)

	generation := m.d.state().Issues[m.managing].Generation
	m.person(http.MethodPatch, "/api/v1/issues/"+m.managing, map[string]string{"status": "todo"}, http.StatusOK, nil)
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the managing root to return from backlog", func() bool {
		root := m.d.state().Issues[m.managing]
		return root.Generation > generation && root.LingerUntil == nil
	})
	// A role can wait for another role in the pod to register. Meet every relaunched pane
	// as it appears rather than waiting for the tester's launch before attaching.
	for token := range m.claims {
		m.ended[token] = true
	}
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the tester to relaunch when its managing root returns", func() bool {
		m.attach()
		return m.claims[m.worker.token] != m.worker
	})
	launch := lastLaunch(t, m.rt, m.worker.token)
	if resumedSession(launch) != m.worker.session || (launch.Tree != m.issue && launch.Tree != m.managing) {
		t.Fatalf("the return launched the tester in %s on session %q, want the retained session %s in the old or joined environment",
			launch.Tree, resumedSession(launch), m.worker.session)
	}
	resumed := m.claims[m.worker.token]
	worker, step := m.stepWhere("the resumed test at the same plan position", func(s taskStep) bool {
		return s.task == m.step.task && s.place == m.step.place && s.phase == m.step.phase
	})
	if worker != resumed || worker.token != m.worker.token || worker.session != m.worker.session || step.branch != m.step.branch {
		t.Fatalf("resumed %s/%s on %s, want the old worker %s/%s on %s",
			worker.token, worker.session, step.branch, m.worker.token, m.worker.session, m.step.branch)
	}
	after := m.openTesterRun().Ref
	if after.Generation() != before.Generation() || after.Place() != before.Place() || after.Starts() <= before.Starts() {
		t.Fatalf("return opened attempt %+v, want a new attempt at the original generation and place %+v", after, before)
	}
	m.assertAttemptEnded(before)

	// Returning can keep the transcript, but the claim registration that served the old
	// attempt must no longer authorize the old worker.
	status, body = m.d.request(http.MethodPost, "/legion/v1/grants", api.GrantRequest{
		SessionID: m.worker.session, Secret: m.worker.secret, Tree: worker.tree, Issue: m.issue,
	}, false)
	requireTakeoverHandoffRefusal(t, status, body, http.StatusForbidden, "INVALID_SESSION_SECRET")
	if status, body := m.complete(worker, report); status != http.StatusOK {
		t.Fatalf("the returned tester's completion = %d %s, want 200 rather than the earlier attempt's receipt", status, body)
	}
	written := takeoverTestHandoffs(m.tasksRig, m.issue)
	if len(written) != 2 || written[0].ID == "" || written[0].ID == refused[0].ID || written[0].Version != 2 || written[1].ID != refused[0].ID {
		t.Fatalf("Dispatch holds %+v after the return, want a new handoff and the earlier %s", written, refused[0].ID)
	}
	if id, version := takeoverTesterReceipt(m.tasksRig, worker, step, report.Commit); id != written[0].ID || version != written[0].Version {
		t.Fatalf("the returned attempt recorded %s version %d, want %s version %d", id, version, written[0].ID, written[0].Version)
	}
}

func requireTakeoverHandoffRefusal(t *testing.T, status int, body []byte, wantStatus int, wantCode string) {
	t.Helper()
	var refusal api.Failure
	if err := json.Unmarshal(body, &refusal); err != nil || status != wantStatus || refusal.Code != wantCode {
		t.Fatalf("answer = %d %s, want %d %s", status, body, wantStatus, wantCode)
	}
}

type takeoverTestHandoff struct {
	ID          string `json:"id"`
	Phase       string `json:"phase"`
	StepSession string `json:"step_session"`
	Version     int    `json:"version"`
}

func takeoverTestHandoffs(r *tasksRig, issue string) []takeoverTestHandoff {
	r.t.Helper()
	var handoffs []takeoverTestHandoff
	r.person(http.MethodGet, "/api/v1/issues/"+issue+"/handoffs", nil, http.StatusOK, &handoffs)
	return slices.DeleteFunc(handoffs, func(h takeoverTestHandoff) bool { return h.Phase != "test" })
}

func takeoverTesterReceipt(r *tasksRig, worker *stepClaimant, step taskStep, commit string) (string, int) {
	r.t.Helper()
	var id, session string
	var version int
	if err := r.st.Pool().QueryRow(r.t.Context(), `select handoff_record, handoff_version, handoff_session from phases
		where issue = $1 and role = $2 and step_task = $3 and step_place = $4 and handoff_commit = $5`,
		worker.issue, claim.RoleTester, step.task, step.place, commit).Scan(&id, &version, &session); err != nil || session != worker.session {
		r.t.Fatalf("read the test receipt for %s task %s step %d: ID %q version %d session %q (err %v), want session %q",
			worker.issue, step.task, step.place, id, version, session, err, worker.session)
	}
	return id, version
}

func TestUnjoinedRunEndingDoesNotEnterALingeringOrExpiredManagingRoot(t *testing.T) {
	m := newMovedTestingRun(t)
	before := m.openTesterRun().Ref
	m.parkManagingRoot()
	m.assertAttemptEnded(before)
	pool := m.st.Pool()
	engine := workflow.New(m.records, workflow.Config{Project: m.cfg.Project}, quietLogger(), workflowtest.Core)
	// The park ended the last run while the managing root lingered. Exercise a late settlement
	// of that same end after the linger expires: it must still not join the expired destination.
	endLinger(t, pool, m.managing, func(what string, cond func() bool) {
		testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, what, cond)
	})
	m.on(m.managing)
	m.waitLingerEnded(m.d.state().Issues[m.managing].Generation)
	m.worker.waitState(supervise.StateRetired)
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		open, err := m.records.OpenRuns(ctx, tx, []string{m.issue})
		if err != nil {
			return err
		}
		operations, err := m.records.TakeoversWaitingFor(ctx, tx, []string{m.issue})
		if err != nil {
			return err
		}
		if len(open) != 0 || len(operations) != 1 {
			return fmt.Errorf("late settlement needs one takeover ready to join: open runs %+v, operations %v", open, operations)
		}
		return engine.JoinAfterTakeover(ctx, tx, []string{m.issue}, nil)
	}); err != nil {
		t.Fatalf("settle the ended run again after the linger expired: %v", err)
	}
	m.assertUnjoined()
}

func TestVerifyingUnjoinedMemberHoldsOnlyItsManagingRootsClose(t *testing.T) {
	t.Parallel()
	const old, managing, moved = "LEGION-208", "LEGION-209", "LEGION-210"
	pool, records := isolatedOutboxPool(t), record.NewStore()
	for _, tree := range []string{old, managing} {
		putOutboxIssue(t, pool, records, record.Issue{Key: tree, Tree: tree, Project: "LEGION", Repo: "acme/widgets",
			DefaultBranch: "main", GitHubRepo: "acme/widgets", Title: tree, Phase: phase.Admitted, Status: "in_progress", Generation: 1})
	}
	putOutboxIssue(t, pool, records, record.Issue{Key: moved, Tree: old, Project: "LEGION", Repo: "acme/widgets",
		DefaultBranch: "main", GitHubRepo: "acme/widgets", Title: moved, Phase: phase.Verifying, Status: "testing", Generation: 1,
		Parent: record.ParentOf(managing)})
	putTakeoverTestManager(t, pool, records, moved, record.Manager{Tree: managing, ManagedAway: true, Operation: uuid.NewString()})
	engine := workflow.New(records, workflow.Config{Project: "LEGION"}, quietLogger(), workflowtest.Core)
	closeRefusal := func(root string) *intake.Refusal {
		t.Helper()
		got, err := store.ReadOnly(t.Context(), pool, "judge a root's close", func(ctx context.Context, tx pgx.Tx) (*intake.Refusal, error) {
			return engine.CloseRootRefusal(ctx, tx, intake.CloseRoot{Issue: root, Reason: "the work is no longer needed"})
		})
		if err != nil {
			t.Fatalf("judge close of %s: %v", root, err)
		}
		return got
	}
	if refusal := closeRefusal(managing); refusal == nil || refusal.Code != "SIGNOFF_CHILD_IN_WORKFLOW" || !strings.Contains(refusal.Message, moved) {
		t.Fatalf("close of managing root %s = %+v, want a refusal naming verifying member %s", managing, refusal, moved)
	}
	if refusal := closeRefusal(old); refusal != nil {
		t.Fatalf("close of the old environment root %s = %+v, want no refusal after management moved", old, refusal)
	}
}

func TestChildFiledUnderUnjoinedParentEntersTheManagingTree(t *testing.T) {
	m := newMovedTestingRun(t)
	var created createdIssue
	m.person(http.MethodPost, "/api/v1/issues", map[string]string{
		"project": m.cfg.Project, "title": "Expose the scanner's raw input range", "parent": m.issue,
	}, http.StatusCreated, &created)
	m.person(http.MethodPatch, "/api/v1/issues/"+created.Key, map[string]string{"status": "todo"}, http.StatusOK, nil)
	var tree string
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the new child to have a recorded tree", func() bool {
		tree = m.d.state().Issues[created.Key].Tree
		return tree != ""
	})
	if tree != m.managing {
		t.Fatalf("new child %s entered %s, want the unjoined parent's managing tree %s", created.Key, tree, m.managing)
	}
	m.assertUnjoined()
}

type reparentedTestingRuns struct {
	*tasksRig
	oldRoot, source     string
	generation          uint64
	worker, inputTester *stepClaimant
	step, inputTest     taskStep
}

func newReparentedTestingRuns(t *testing.T, configure func(*tasksRig)) reparentedTestingRuns {
	t.Helper()
	r := newTakeInRig(t, 2, nil, func(r *tasksRig) {
		r.cfg.Linger = time.Hour
		if configure != nil {
			configure(r)
		}
	})
	oldRoot, destination := r.key, r.issues[1].key
	oldOwner := r.workerOf(oldRoot, claim.RoleArchitect)
	taker := r.workerOf(destination, claim.RoleArchitect)
	r.givePlan("implementer", "tester")
	r.openGate(phase.Implementing)
	source := r.childInBacklog()
	r.key = source
	artifact := r.documentOf(source, "plan.md", r.planText(tasksPlan{
		order: []string{"transfer", "input", "dependent", "finish"},
		needs: map[string][]string{"dependent": {"input"}, "finish": {"transfer", "dependent"}},
		steps: map[string]string{
			"transfer":  "implementer tester",
			"input":     "implementer:input tester:check",
			"dependent": "implementer:dependent tester:verify",
			"finish":    "tester",
		},
	}))
	// The old root's architect gives the plan before the wave admits the child and starts its own architect.
	if status, body := r.d.request(http.MethodPost, "/legion/v1/plans/register", api.PlanRegisterRequest{
		GrantID: oldOwner.grant(), Issue: source, ArtifactID: artifact, Version: 1,
	}, false); status != http.StatusOK {
		t.Fatalf("the old root's architect registers the child's plan before release = %d %s, want 200", status, body)
	}
	if plan := r.storedPlan(source, 0); plan == nil || plan.Version.ArtifactID != artifact || plan.Version.GivenBy != oldOwner.token {
		t.Fatalf("unreleased child's plan = %+v, want the selected plan %s given by %s", plan, artifact, oldOwner.token)
	}
	if status, body := r.d.request(http.MethodPost, "/legion/v1/waves/release", api.WaveReleaseRequest{
		GrantID: oldOwner.grant(), Issues: []string{source},
	}, false); status != http.StatusOK {
		t.Fatalf("release the child under its old root = %d %s, want 200", status, body)
	}
	implementer, implementation := r.stepWhere("the child's implementation", func(s taskStep) bool {
		return s.task == "transfer" && s.phase == string(phase.Implementing)
	})
	r.workStep(implementer, implementation)
	worker, step := r.stepWhere("the child's running test", func(s taskStep) bool {
		return s.task == "transfer" && s.phase == string(phase.Testing)
	})
	inputImplementer, inputImplementation := r.stepWhere("the input task's implementation", func(s taskStep) bool {
		return s.task == "input" && s.phase == string(phase.Implementing)
	})
	r.workStep(inputImplementer, inputImplementation)
	inputTester, inputTest := r.stepWhere("the input task's running test", func(s taskStep) bool {
		return s.task == "input" && s.phase == string(phase.Testing)
	})
	manager := r.workerOf(source, claim.RoleArchitect)
	awaitTakeInHolder(r, manager)
	terms := takeoverTerms{Issue: source, Tree: destination, Parent: destination, Operation: uuid.NewString()}
	for _, owner := range []*stepClaimant{oldOwner, manager} {
		status, body := terms.acknowledge(r, owner.grant())
		acceptTakeoverAcknowledgement(t, terms.Operation, status, body)
	}
	takeOver(r, terms, taker, &destination)
	current := r.d.state().Issues[source]
	if current.Tree != oldRoot || worker.tree != oldRoot {
		t.Fatalf("the child's environment and worker must still be in the old tree before close: %+v, worker tree %s", current, worker.tree)
	}
	return reparentedTestingRuns{tasksRig: r, oldRoot: oldRoot, source: source, generation: current.Generation,
		worker: worker, inputTester: inputTester, step: step, inputTest: inputTest}
}

func TestOldRootClosesWhileAReparentedWorkerKeepsRunning(t *testing.T) {
	m := newReparentedTestingRuns(t, func(r *tasksRig) {
		r.cfg.Runtime.Kubernetes.IdleRelease = config.IdleReleaseConfig{IdleMinutes: 10, BackstopMinutes: 24 * 60}
		r.tune = func(o *overrides) {
			o.runtime = fakeRuntime(&takeoverIdlePod{r.pod}, r.built).runtime
			o.idleTick = idleRigTick
		}
	})
	r, oldRoot, source := m.tasksRig, m.oldRoot, m.source
	worker, step := m.worker, m.step
	before := r.d.claim(worker.token)
	ctx, pool := t.Context(), r.st.Pool()

	r.person(http.MethodPatch, "/api/v1/issues/"+oldRoot, map[string]string{"status": "done"}, http.StatusOK, nil)
	r.waitPhaseOf(oldRoot, phase.Done)
	await := func(what string, cond func() bool) {
		testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, what, cond)
	}
	// Queue a historical linger stop for the transferred worker as if it were already pending
	// at takeover. The executor must use the row's operation and scope, not its reason text.
	row := mustOutboxRow(t, source, record.SuperviseRequest{
		Op: record.SuperviseTreeLingerSuspend, Tree: oldRoot, Role: claim.RoleTester, Claim: worker.token,
		Generation: m.generation, Reason: "closing the old tree after a grace period",
	}, time.Now())
	records := record.NewStore()
	var stopID int64
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		stopID, err = records.EnqueueID(ctx, tx, row)
		return err
	}); err != nil {
		t.Fatalf("queue the old tree's linger suspension: %v", err)
	}
	await("the outbox to finish the old tree's linger suspension", func() bool {
		var lastError *string
		if err := pool.QueryRow(ctx, `select (select last_error from outbox where id = $1)`, stopID).Scan(&lastError); err != nil {
			t.Fatalf("read the queued linger suspension %d: %v", stopID, err)
		}
		if lastError != nil && *lastError != "" {
			t.Fatalf("outbox retried linger suspension %d instead of exempting the transferred worker: %s", stopID, *lastError)
		}
		return lastError == nil
	})
	await("the old root's scheduled linger expiry", func() bool {
		var pending bool
		if err := pool.QueryRow(ctx, `select exists (select from outbox where issue = $1 and kind = 'linger_close' and next_at > now())`,
			oldRoot).Scan(&pending); err != nil {
			t.Fatalf("read the old root's queued linger expiry: %v", err)
		}
		return pending
	})
	if held := r.d.claim(worker.token); held.State != string(supervise.StateWorking) || held.Session != worker.session ||
		held.Tree != oldRoot || held.Generation != before.Generation || held.SuspensionHeld {
		t.Fatalf("closing the old root stopped, replaced, or held a suspension for the original worker: %+v", held)
	}
	assertOpenInOldEnvironment := func() {
		t.Helper()
		if got := r.d.state().Issues[source].Tree; got != oldRoot {
			t.Fatalf("the child joined %s while the original test run was still open in %s", got, oldRoot)
		}
		var open bool
		if err := pool.QueryRow(ctx, `select exists(select from step_starts where issue = $1 and task = $2 and place = $3
			and claim = $4 and run = 'open')`, source, step.task, step.place, worker.token).Scan(&open); err != nil || !open {
			t.Fatalf("the original worker's run did not survive closing its old root: open=%t err=%v", open, err)
		}
	}
	assertOpenInOldEnvironment()

	// Passing the input's test makes the dependent's join runnable, while transfer still
	// has an open test from before takeover that keeps the environment from joining.
	r.workStep(m.inputTester, m.inputTest)
	dependent, joinedStep := r.stepWhere("the dependent's first step while the old root lingers", func(s taskStep) bool {
		return s.task == "dependent" && s.phase == string(phase.Implementing)
	})
	assertOpenInOldEnvironment()
	if inputHead, joinedHead := r.lasts["input"], r.repo.Head(t, joinedStep.branch); !r.ancestor(inputHead, joinedHead) {
		t.Fatalf("the dependent started on %s without the input's %s", joinedHead, inputHead)
	}
	dependent.endTurn()
	worker.endTurn()

	publishWake := func(kind string, token claim.Token) time.Time {
		t.Helper()
		at := time.Now().UTC().Truncate(time.Millisecond)
		report, err := json.Marshal(map[string]any{"kind": kind, "role": token, "at": at.UnixMilli()})
		if err != nil {
			t.Fatal(err)
		}
		r.publish("notifications.legion.wake", "envoy", uuid.NewString(), string(report))
		return at
	}
	awaitListener := func() {
		t.Helper()
		sentAt := publishWake("listener_ready", "")
		await("the daemon to record the listener's fresh readiness report", func() bool {
			live, at, _, err := r.st.ListenerLive(ctx, r.project, time.Now(), listenerReadyWindow)
			if err != nil {
				t.Fatalf("read the idle release's listener gate: %v", err)
			}
			return live && !at.Before(sentAt)
		})
	}
	awaitListener()
	firstRelease := releaseTakeoverWorker(r, worker, 0, "while the old root lingers")
	assertOpenInOldEnvironment()
	publishWake("role_message", worker.token)
	resumeTakeoverWorker(r, worker, "the listener's role message while the old root lingers")
	wakePrompt := worker.receive()
	if !strings.Contains(wakePrompt.Message, "The wake is a message somebody published to your role topic") {
		t.Fatalf("the resumed tester got %q instead of the role-message wake", wakePrompt.Message)
	}
	r.passOver(worker, wakePrompt)
	assertOpenInOldEnvironment()

	endLinger(t, pool, oldRoot, await)
	r.on(oldRoot)
	r.waitLingerEnded(r.d.state().Issues[oldRoot].Generation)
	r.key = source
	assertOpenInOldEnvironment()
	awaitListener()
	secondRelease := releaseTakeoverWorker(r, worker, firstRelease, "after the old root's linger ended")
	assertOpenInOldEnvironment()
	const message = "The transferred test can finish now."
	enqueueOutbox(t, pool, records, mustOutboxRow(t, source, record.CapPrompt{
		Role: worker.role, Claim: worker.token, Body: message,
	}, time.Now()))
	resumeTakeoverWorker(r, worker, "the daemon's delivery after the old root's linger ended")
	r.notices.holds(string(worker.token), worker.session)
	await("the kept message to reach the resumed tester's role", func() bool {
		return slices.ContainsFunc(r.notices.acceptedOn(notify.RoleTopicPrefix+string(worker.token)), func(sent listenerPublish) bool {
			return sent.Message == message
		})
	})
	for _, receipt := range []struct {
		release int64
		kind    string
	}{{firstRelease, "role_message"}, {secondRelease, "delivery"}} {
		var resumed bool
		if err := pool.QueryRow(ctx, `select exists (select from pod_resumes where issue = $1 and claim = $2 and release_id = $3 and kind = $4)`,
			source, worker.token, receipt.release, receipt.kind).Scan(&resumed); err != nil || !resumed {
			t.Fatalf("release %d has no %s resume for %s (err %v)", receipt.release, receipt.kind, worker.token, err)
		}
	}
	assertOpenInOldEnvironment()

	r.workStep(worker, step)
	var session string
	if err := r.st.Pool().QueryRow(t.Context(), `select handoff_session from phases where issue = $1 and step_task = $2
		and step_place = $3 and handoff_commit = $4`, source, step.task, step.place, r.lasts[step.task]).Scan(&session); err != nil || session != worker.session {
		t.Fatalf("the accepted report belongs to session %q (err %v), want the original worker %s", session, err, worker.session)
	}
}

func TestTransferredHandoffReplaysAfterPhysicalRootReadmission(t *testing.T) {
	m := newReparentedTestingRuns(t, nil)
	ctx, pool := t.Context(), m.st.Pool()
	readAttempt := func(c *stepClaimant) record.Run {
		t.Helper()
		run, err := store.ReadOnly(ctx, pool, "read the transferred attempt", func(ctx context.Context, tx pgx.Tx) (record.Run, error) {
			selected, _, err := m.records.RunOfClaim(ctx, tx, m.source, m.generation, c.token)
			return selected, err
		})
		if err != nil || run.Ref.Kind() == "" {
			t.Fatalf("read the saved attempt of %s: %+v (err %v)", c.token, run, err)
		}
		return run
	}
	blocking, reporting := readAttempt(m.worker), readAttempt(m.inputTester)
	if blocking.Mark != record.RunOpen || reporting.Mark != record.RunOpen || blocking.Ref == reporting.Ref {
		t.Fatalf("takeover took attempts %+v and %+v, want two distinct open runs", blocking, reporting)
	}
	report := api.HandoffCompleteRequest{
		Summary: "every criterion holds", Verdict: "pass",
		Commit: m.repo.Head(t, m.inputTest.branch), Report: m.report(m.inputTester.session, "test"),
	}
	// Drop the reply on the client side. The stored receipt proves the completion committed.
	m.complete(m.inputTester, report)
	m.inputTester.endTurn()
	id, version := takeoverTesterReceipt(m.tasksRig, m.inputTester, m.inputTest, report.Commit)
	if got := takeoverTestHandoffs(m.tasksRig, m.source); len(got) != 1 || id == "" || got[0].ID != id || got[0].Version != version {
		t.Fatalf("Dispatch holds %+v after the lost reply, want only workflow receipt %s version %d", got, id, version)
	}

	// A parked root returns directly to admission. Reopening a root closed as done instead
	// asks for new work and must first read its merge.
	m.person(http.MethodPatch, "/api/v1/issues/"+m.oldRoot, map[string]string{"status": "backlog"}, http.StatusOK, nil)
	var parked *record.Issue
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the old physical root to park with a linger", func() bool {
		parked = readIssue(t, pool, m.oldRoot)
		return parked != nil && parked.Status == "backlog" && parked.Lingers()
	})
	var returned createdIssue
	m.person(http.MethodPatch, "/api/v1/issues/"+m.oldRoot, map[string]string{"status": "todo"}, http.StatusOK, &returned)
	if returned.LastSeq <= parked.LastDispatchSeq {
		t.Fatalf("Dispatch returned sequence %d for %s, want a new todo event after %d", returned.LastSeq, m.oldRoot, parked.LastDispatchSeq)
	}
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the old physical root to start a new tree generation", func() bool {
		root := readIssue(t, pool, m.oldRoot)
		return root != nil && root.TreeRun() > parked.TreeRun() && !root.Lingers() && root.LastDispatchSeq >= returned.LastSeq
	})
	if got := readIssue(t, pool, m.source); got == nil || got.Tree != m.oldRoot || got.Generation != m.generation || !got.ManagedAway {
		t.Fatalf("after readmission the transferred issue is %+v, want generation %d still in %s", got, m.generation, m.oldRoot)
	}
	if got := readAttempt(m.worker); got.Ref != blocking.Ref || got.Mark != record.RunOpen {
		t.Fatalf("after readmission the join blocker is %+v, want the original open attempt %+v", got, blocking.Ref)
	}
	if got := readAttempt(m.inputTester); got.Ref != reporting.Ref || got.Mark != record.RunEnded {
		t.Fatalf("after readmission the reporting attempt is %+v, want the original ended attempt %+v", got, reporting.Ref)
	}

	status, body := m.complete(m.inputTester, report)
	var failure api.Failure
	if err := json.Unmarshal([]byte(body), &failure); err != nil || status != http.StatusConflict || failure.Code != "HANDOFF_ALREADY_RECORDED" {
		t.Errorf("retry after physical root readmission = %d %s, want HANDOFF_ALREADY_RECORDED for %s version %d", status, body, id, version)
	}
	if got := takeoverTestHandoffs(m.tasksRig, m.source); len(got) != 1 || got[0].ID != id || got[0].Version != version {
		t.Fatalf("Dispatch holds %+v after replay, want only the original receipt %s version %d", got, id, version)
	}
	if gotID, gotVersion := takeoverTesterReceipt(m.tasksRig, m.inputTester, m.inputTest, report.Commit); gotID != id || gotVersion != version {
		t.Fatalf("workflow receipt after replay = %s version %d, want %s version %d", gotID, gotVersion, id, version)
	}
}

// takeoverIdlePod keeps the task rig's disk but removes its pod at the executor's authorized
// teardown, so resuming has to create a new pod and register on the kept session.
type takeoverIdlePod struct{ *tasksPod }

var _ issuePods = (*takeoverIdlePod)(nil)
var _ runtime.IssueReleaser = (*takeoverIdlePod)(nil)

func (p *takeoverIdlePod) IssuePodImage(issue string) runtime.PodImage {
	if uid, _ := p.IssuePod(issue); uid != "" {
		return runtime.PodImageConfigured
	}
	return runtime.PodImageUnread
}

func (p *takeoverIdlePod) IssueSandbox(issue string) (string, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	name := "sandbox-" + strings.ToLower(issue)
	_, present := p.pods[name]
	return name, present
}

func (p *takeoverIdlePod) ReleaseIssue(ctx context.Context, issue, _ string, authorize func(context.Context) (bool, error),
	writing func(context.Context) error) (bool, error) {
	if act, err := authorize(ctx); err != nil || !act {
		return false, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	name := "sandbox-" + strings.ToLower(issue)
	if p.pods[name] == "" {
		return false, nil
	}
	if writing != nil {
		if err := writing(ctx); err != nil {
			return false, err
		}
	}
	p.pods[name] = ""
	p.ScriptIssuePod(issue, "")
	return true, nil
}

func releaseTakeoverWorker(r *tasksRig, worker *stepClaimant, after int64, when string) int64 {
	t := r.t
	t.Helper()
	ctx, pool := t.Context(), r.st.Pool()
	var id int64
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the tester's idle release "+when, func() bool {
		// Age the last activity without changing what the fake agents reported at turn end.
		if _, err := pool.Exec(ctx, `update claims set updated_at = now() - interval '30 minutes' where issue = $1`, worker.issue); err != nil {
			t.Fatalf("age the idle claims of %s: %v", worker.issue, err)
		}
		held := r.d.claim(worker.token)
		if held.State != string(supervise.StateSuspended) || held.SuspendedBy != string(supervise.SuspendedByReleased) {
			return false
		}
		var clearing bool
		if err := pool.QueryRow(ctx, `select coalesce(max(id), 0),
			exists (select from issue_releases where issue = $1) from pod_releases where issue = $1`, worker.issue).Scan(&id, &clearing); err != nil {
			t.Fatalf("read the completed idle release of %s: %v", worker.issue, err)
		}
		return id > after && !clearing
	})
	if pod, _ := r.pod.IssuePod(worker.issue); pod != "" {
		t.Fatalf("idle release %d left the original pod %s", id, pod)
	}
	return id
}

func resumeTakeoverWorker(r *tasksRig, worker *stepClaimant, by string) {
	t := r.t
	t.Helper()
	var launch runtime.SpawnSpec
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the original tester to resume for "+by, func() bool {
		launch = lastLaunch(t, r.rt, worker.token)
		return launch.BootToken != worker.bootToken
	})
	if launch.ResumeSessionID != worker.session || resumedSession(launch) != worker.session || launch.Tree != worker.tree {
		t.Fatalf("%s launched the tester in session %q under %s, want %s under %s", by,
			launch.ResumeSessionID, launch.Tree, worker.session, worker.tree)
	}
	r.paneAgain(worker)
}
