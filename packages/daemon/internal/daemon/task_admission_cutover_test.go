package daemon

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestTaskAdmissionBootDoesNotResendLegacyWorkerEntry(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	issue := r.key(1)
	r.seedRoot(r.rootAt(issue, phase.Implementing))
	r.seed("the standing admission slot", func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutSlot(ctx, tx, record.Slot{Issue: issue, AdmittedAt: time.Now().UTC()})
	})
	const task = "Continue the earlier implementation entry."
	run := seedEntryRun(t, r.st.Pool(), issue, claim.RoleImplementer, record.RunEntry{Entry: 7, Task: task}, time.Now().UTC())
	if run.Entry.Entry != 7 || run.Entry.Task != task {
		t.Fatalf("seeded run entry = %+v, want the earlier implementation entry", run.Entry)
	}
	read := make(chan struct{}, 1)
	cutoverBoard(r, func(w http.ResponseWriter, req *http.Request) bool {
		if !cutoverSnapshot(req, issue) {
			return false
		}
		writeCutoverSnapshot(t, w, r.cfg.Project, issue, 1)
		select {
		case read <- struct{}{}:
		default:
		}
		return true
	})

	r.boot(func(o *overrides) {
		o.holdOutbox = func(row record.OutboxRow) bool {
			if row.Issue != issue || row.Kind != record.OutboxKindSupervise {
				return false
			}
			decoded, err := record.DecodeOutboxPayload(row)
			request, ok := decoded.(record.SuperviseRequest)
			return err == nil && ok && request.Role == claim.RoleImplementer
		}
	})
	testwait.ReceiveWithin(t, taskCutoverObservation, "the current workflow read", "boot must read the slotted issue from Dispatch", read)

	var starts int
	if err := r.st.Pool().QueryRow(t.Context(), `
		select count(*) from outbox where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'start' and payload->>'role' = 'implementer' and payload->>'entry' = '7'`, issue).Scan(&starts); err != nil {
		t.Fatal(err)
	}
	if starts != 0 {
		t.Fatalf("boot queued %d positional implementer starts for %s at entry 7", starts, issue)
	}
	if !taskAdmissionSlot(t.Context(), t, r, issue) {
		t.Fatalf("boot lost the existing admission slot for %s", issue)
	}
}

func TestTaskAdmissionGrantWakesCurrentIssueAfterCommit(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	r.cfg.AdmissionCap = 1
	issue, unlabelled := r.key(1), r.key(2)
	woken := make(chan struct{}, 1)
	cutoverBoard(r, func(w http.ResponseWriter, req *http.Request) bool {
		if !cutoverSnapshot(req, issue) {
			return false
		}
		r.board.mu.Lock()
		status, revision := r.board.issues[issue].status, r.board.lastSeq(issue)
		r.board.mu.Unlock()
		if taskAdmissionSlot(req.Context(), t, r, issue) {
			if revision <= 2 || status != "in_progress" {
				t.Errorf("the post-grant read saw %s at revision %d, want the committed active status after revision 2", status, revision)
			}
			select {
			case woken <- struct{}{}:
			default:
			}
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{
			"issue": issue, "project": r.cfg.Project, "revision": max(2, revision), "repository": liveRepo,
			"open": true, "status": status, "labeled": true,
			"admission": map[string]any{"eligible": true, "blocked_by": []string{}},
		}); err != nil {
			t.Errorf("write workflow snapshot for %s: %v", issue, err)
		}
		return true
	})
	r.boot()
	if taskAdmissionSlot(t.Context(), t, r, issue) {
		t.Fatalf("%s already held a slot before becoming eligible", issue)
	}

	r.board.place(unlabelled, "todo", "", false)
	r.board.show(issue, "todo")
	r.board.sequence(issue, "A1", 2)
	changed := r.issueUpdated(issue, "todo", 2)
	r.store(changed)
	r.publish(changed)
	testwait.ReceiveWithin(t, taskCutoverObservation, "the post-grant workflow read", "the grant must wake the current issue after its slot commits", woken)
	if !r.board.wrote(issue, "in_progress") {
		t.Fatalf("the target %s held a slot without the Dispatch promotion", issue)
	}
	if taskAdmissionSlot(t.Context(), t, r, unlabelled) {
		t.Fatalf("unlabelled issue %s received an admission slot", unlabelled)
	}
}

func TestTaskAdmissionDoesNotResendAReceivedRefusal(t *testing.T) {
	t.Parallel()
	checkThatAdmissionDoesNotResendAReceivedRefusal(t, false)
}

func TestAReceivedAdmissionRefusalDoesNotWaitOnUnrelatedLegacyTreeLock(t *testing.T) {
	t.Parallel()
	checkThatAdmissionDoesNotResendAReceivedRefusal(t, true)
}

func checkThatAdmissionDoesNotResendAReceivedRefusal(t *testing.T, holdLegacyBarrier bool) {
	t.Helper()
	const (
		project  = testpg.Project
		issue    = project + "-1"
		revision = 2
	)
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	cfg := config.Config{Project: project, AdmissionCap: 1}
	var logs syncBuffer
	log := slog.New(slog.NewTextHandler(&logs, nil))
	engine, admission, handlers := composeWorkflow(records, cfg, workflow.Config{Project: project}, workflowtest.Core, time.Now, log)
	runtime := &workflowRuntime{
		pool: pool, records: records, engine: engine, admission: admission, handlers: handlers,
		dispatchProject: project, life: ctx, log: log,
	}
	if _, err := runtime.applyAdmissionFact(ctx, "test", "preceding-admission-pass", intake.ControllerTick{}); err != nil {
		t.Fatalf("apply the preceding admission pass: %v", err)
	}
	var reservation record.SlotReservation
	if err := store.TransactScoped(ctx, pool, "seed the admission reservation", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		queued, err := seedIssueAt(ctx, tx, records, record.Issue{
			Key: issue, Project: project, Tree: issue, Title: issue, Repo: liveRepo, GitHubRepo: liveRepo, DefaultBranch: "main",
			Phase: phase.Admitted, Generation: 1, Status: "todo", DispatchStatus: "todo", Rank: "A", HandedOver: true, LastDispatchSeq: revision,
		}, phase.Admitted)
		if err != nil {
			return err
		}
		reservation, err = records.ReserveAdmissionSlot(ctx, tx, queued, record.Slot{Issue: issue, AdmittedAt: time.Now()}, revision, true)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := runtime.applyAdmissionFact(ctx, "test", "new-admission-debt", intake.TaskConfirmed{Issue: issue, Role: claim.RoleArchitect, Generation: 1}); err != nil {
		t.Fatalf("record new admission debt: %v", err)
	}
	owed, paid, preceding := admission.OwedPasses()
	stale := intake.OwedPass{}
	if !preceding.Began.After(stale.Since) || owed <= paid {
		t.Fatalf("the owed pass is not stale with debt outstanding: preceding=%+v owed=%d paid=%d", preceding, owed, paid)
	}

	var patches atomic.Int32
	var readWorkflow atomic.Bool
	key := "legion:admission:" + reservation.ID
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if cutoverSnapshot(req, issue) {
			w.Header().Set("Content-Type", "application/json")
			if err := json.NewEncoder(w).Encode(dispatch.WorkflowSnapshot{
				Issue: issue, Project: project, Revision: revision + 1, Open: true, Status: "todo", Labeled: true,
			}); err != nil {
				t.Errorf("write the workflow after the refusal: %v", err)
			}
			readWorkflow.Store(true)
			return
		}
		if req.Method != http.MethodPatch || req.URL.Path != "/api/v1/issues/"+issue || req.Header.Get(dispatch.IdempotencyKeyHeader) != key {
			t.Errorf("unexpected Dispatch request %s %s with key %q", req.Method, req.URL.Path, req.Header.Get(dispatch.IdempotencyKeyHeader))
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var grant struct {
			Expected int64  `json:"expected_sequence"`
			Check    bool   `json:"check_admission"`
			Status   string `json:"status"`
		}
		if err := json.NewDecoder(req.Body).Decode(&grant); err != nil || grant.Expected != revision || !grant.Check || grant.Status != "in_progress" {
			t.Errorf("unexpected Dispatch admission write %+v: %v", grant, err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set(dispatch.IdempotencyKeyHeader, key)
		if patches.Add(1) > 1 {
			w.Header().Set(dispatch.IdempotencyReplayedHeader, "?1")
		}
		w.WriteHeader(http.StatusConflict)
		if _, err := w.Write([]byte(`{"code":"ISSUE_CHANGED","error":"the issue changed since the sequence you read"}`)); err != nil {
			t.Errorf("write the admission refusal: %v", err)
		}
	}))
	defer server.Close()
	client := dispatch.New(server.URL, api.DaemonAPIVersion(), server.Client().Transport)
	runtime.dispatch = client
	if err := runtime.configureTaskWorkflow(cfg, client); err != nil {
		t.Fatal(err)
	}

	if holdLegacyBarrier {
		checkRefusalWhileLegacyBarrierIsHeld(t, runtime)
	} else if _, err := runtime.readTaskGrantChecks(ctx); err != nil {
		t.Fatalf("first grant check: %v", err)
	}
	if got := patches.Load(); got != 1 || readWorkflow.Load() || strings.Contains(logs.String(), "could not check the Dispatch revision of a reserved slot") {
		t.Fatalf("the first grant check did not return a handled refusal: patches=%d workflow_read=%t log=%s", got, readWorkflow.Load(), logs.String())
	}
	readReservation := func() bool {
		t.Helper()
		rows, err := store.ReadOnly(ctx, pool, "read the original admission reservation", records.SlotReservations)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) == 0 {
			return false
		}
		if len(rows) != 1 || rows[0].ID != reservation.ID || rows[0].Issue != issue ||
			rows[0].Revision != revision || rows[0].LocalRevision != revision || !rows[0].MoveToActive {
			t.Fatalf("unexpected reservations %+v, want the original reservation %+v or its retirement", rows, reservation)
		}
		return true
	}
	standing := readReservation()

	result, err := runtime.applyOwedAdmissionPass(ctx, "stale-after-admission-refusal", stale)
	if err != nil || result.Duplicate || !readWorkflow.Load() {
		t.Fatalf("the stale owed pass did not make its workflow read and apply: result=%+v read=%t error=%v", result, readWorkflow.Load(), err)
	}
	stillStanding := readReservation()
	afterOwed, afterPaid, afterPass := admission.OwedPasses()
	t.Logf("received the first HTTP 409 before the stale owed pass. Original reservation standing before=%t after=%t, debt before=%d/%d after=%d/%d, preceding pass retained=%t.",
		standing, stillStanding, owed, paid, afterOwed, afterPaid, preceding == afterPass)
	if got := patches.Load(); got != 1 {
		t.Fatalf("the stale owed pass sent the refused admission key again: %d PATCH requests for revision 2, want 1", got)
	}
}

func checkRefusalWhileLegacyBarrierIsHeld(t *testing.T, work *workflowRuntime) {
	t.Helper()
	ctx := t.Context()
	holder, err := work.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if err := treelock.HoldExclusiveForTests(ctx, holder, work.dispatchProject); err != nil {
		t.Fatal(err)
	}
	var lockPID int32
	if err := holder.QueryRow(ctx, "select pg_backend_pid()").Scan(&lockPID); err != nil {
		t.Fatal(err)
	}
	checked := make(chan error, 1)
	go func() {
		_, err := work.readTaskGrantChecks(ctx)
		checked <- err
	}()
	timer := time.NewTimer(taskCutoverObservation)
	defer timer.Stop()
	select {
	case err := <-checked:
		if err != nil {
			t.Fatalf("read the grant while holding the legacy barrier: %v", err)
		}
		t.Log("the refusal settled while the unrelated legacy barrier was held")
	case <-timer.C:
		var waiters int
		if err := work.pool.QueryRow(ctx, `select count(*) from pg_locks
			where locktype = 'advisory' and not granted and $1 = any(pg_blocking_pids(pid))`, lockPID).Scan(&waiters); err != nil {
			t.Fatal(err)
		}
		if err := holder.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		err := testwait.ReceiveWithin(t, taskCutoverObservation, "the refusal after releasing the barrier", "the held job must finish for the control", checked)
		t.Fatalf("the refusal waited on the unrelated legacy barrier: advisory waiters=%d, read error after release=%v", waiters, err)
	}
}

func TestTaskAdmissionDoesNotWaitOnUnrelatedLegacyTreeLock(t *testing.T) {
	t.Parallel()
	t.Run("idle legacy gate", func(t *testing.T) { checkAdmissionPastLegacyGate(t, false) })
	t.Run("retained listing waiting at the legacy gate", func(t *testing.T) { checkAdmissionPastLegacyGate(t, true) })
}

func checkAdmissionPastLegacyGate(t *testing.T, withRetainedListing bool) {
	t.Helper()
	r := newBusRig(t)
	r.cfg.AdmissionCap = 1
	issue, retained := r.key(1), r.key(2)
	if withRetainedListing {
		ended := r.rootAt(retained, phase.Done)
		ended.Status, ended.DispatchStatus = record.DoneStatus, record.DoneStatus
		r.seedRoot(ended)
	}
	cutoverBoard(r, func(w http.ResponseWriter, req *http.Request) bool {
		key := issue
		switch {
		case cutoverSnapshot(req, issue):
		case withRetainedListing && cutoverSnapshot(req, retained):
			key = retained
		default:
			return false
		}
		r.board.mu.Lock()
		status, revision := r.board.issues[key].status, max(2, r.board.lastSeq(key))
		r.board.mu.Unlock()
		if status == "" {
			status = "todo"
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(dispatch.WorkflowSnapshot{
			Issue: key, Project: r.cfg.Project, Revision: revision, Repository: new(liveRepo),
			Open: true, Status: status, Labeled: true, Admission: dispatch.WorkflowAdmission{Eligible: true},
		}); err != nil {
			t.Errorf("write workflow snapshot for %s: %v", key, err)
		}
		return true
	})
	r.boot()
	testwait.Eventually(t, "the daemon to prepare its repository", func() bool {
		return len(r.lines("legion workflow prepared the repositories its records name", nil)) != 0
	})
	if taskAdmissionSlot(t.Context(), t, r, issue) {
		t.Fatalf("%s already held a slot before becoming eligible", issue)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 3*taskCutoverObservation)
	defer cancel()
	holder, err := r.st.Pool().BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if err := treelock.HoldExclusiveForTests(ctx, holder, r.cfg.Project); err != nil {
		t.Fatal(err)
	}
	var pid int32
	if err := holder.QueryRow(ctx, "select pg_backend_pid()").Scan(&pid); err != nil {
		t.Fatal(err)
	}
	advisoryWaiters := func() int {
		var waiting int
		if err := r.st.Pool().QueryRow(ctx, `
			select count(*) from pg_locks
			where locktype = 'advisory' and not granted and $1 = any(pg_blocking_pids(pid))
		`, pid).Scan(&waiting); err != nil {
			t.Fatalf("read lock waits on the unrelated legacy transaction: %v", err)
		}
		return waiting
	}
	if withRetainedListing {
		r.board.show(retained, "todo")
		r.board.sequence(retained, "Z1", 2)
		changed := r.issueUpdated(retained, "todo", 2)
		r.store(changed)
		r.publish(changed)
		if !testwait.Holds(taskCutoverObservation, testwait.Poll, func() bool { return advisoryWaiters() > 0 }) {
			t.Fatal("the retained listing never reached the unrelated legacy transaction")
		}
	}

	r.board.show(issue, "todo")
	r.board.sequence(issue, "A1", 2)
	changed := r.issueUpdated(issue, "todo", 2)
	r.store(changed)
	r.publish(changed)
	admittedAndStarted := func() bool {
		return taskAdmissionSlot(ctx, t, r, issue) && slices.ContainsFunc(r.rt.Calls(), func(call fake.Call) bool {
			return call.Method == "Spawn" && call.Spec.Issue == issue && call.Spec.Role == claim.RoleArchitect
		})
	}
	if testwait.Holds(taskCutoverObservation, testwait.Poll, admittedAndStarted) {
		return
	}
	waiting := advisoryWaiters()
	slotted := taskAdmissionSlot(ctx, t, r, issue)
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	recovered := testwait.Holds(taskCutoverObservation, testwait.Poll, admittedAndStarted)
	t.Fatalf("admission for %s while the legacy lock was held: slot=%v, %d advisory waiters, grant and architect start after release=%v",
		issue, slotted, waiting, recovered)
}

func taskAdmissionSlot(ctx context.Context, t *testing.T, r *busRig, issue string) bool {
	t.Helper()
	var slotted bool
	if err := r.st.Pool().QueryRow(ctx, "select exists (select 1 from slots where issue = $1)", issue).Scan(&slotted); err != nil {
		t.Errorf("read the admission slot for %s: %v", issue, err)
	}
	return slotted
}

func TestTaskAdmissionReadsGatedRootAndChildWithoutPositionalWriter(t *testing.T) {
	t.Parallel()
	const (
		taskID     = "work"
		block      = "67f85d71-257a-4241-9105-a299cee51d8c"
		run        = "93f067a9-c001-43cd-ac0d-7afc390e661f"
		planID     = "3a0df619-5900-48b7-894d-88ca376f380d"
		parentTask = "b239b31c-0026-4fd6-8816-c58b7eda3574"
		head       = "0123456789abcdef0123456789abcdef01234567"
	)
	r := newBusRig(t)
	r.cfg.Gates.Design = config.DesignGateRootIssues.Steps()
	r.cfg.AdmissionCap = 4
	root, child, closedRoot, waitingChild := r.key(1), r.key(2), r.key(3), r.key(4)
	unrelated := r.key(5)
	unbound := r.key(6)
	unlabelledBound := r.key(7)
	r.seedRoot(r.rootAt(root, phase.Admitted), record.DesignGate{
		Step: record.DesignStepSpec, ArtifactID: "approved-spec", LatestVersion: 1,
		ApprovedVersion: new(1), EverOpened: true,
	})
	r.gatedRoot(closedRoot, "pending-spec", 1)
	r.seed("the roots' admission slots", func(ctx context.Context, tx pgx.Tx) error {
		for index, key := range []string{root, closedRoot} {
			if err := r.records.PutSlot(ctx, tx, record.Slot{Issue: key, Index: index, AdmittedAt: time.Now().UTC()}); err != nil {
				return err
			}
		}
		return nil
	})
	r.board.place(unrelated, "in_progress", "", false)
	r.board.place(unbound, "todo", root, false)
	r.board.place(unlabelledBound, "todo", root, false)
	r.board.listing()
	r.board.feed(root, 2)
	r.store(r.issueUpdated(root, "in_progress", 2).with(map[string]any{"changed": []string{"title"}}))

	rootRead, childRead, unrelatedRead := make(chan struct{}, 1), make(chan struct{}, 1), make(chan struct{}, 1)
	unlabelledBoundRead := make(chan struct{}, 1)
	childHistoryRead, childStartConfirmed := make(chan struct{}, 1), make(chan struct{}, 1)
	signal := func(read chan struct{}) {
		select {
		case read <- struct{}{}:
		default:
		}
	}
	var mu sync.Mutex
	var team, launchBindingID string
	var observedChildSlot bool
	childPath := "/api/v2/issues/" + child
	unrelatedPath := "/api/v2/issues/" + unrelated
	childHistoryPath := "/api/v1/issues/" + child + "/events"
	childLaunchPath := childPath + "/runs/" + run + "/launches/1"
	definition := dispatch.WorkflowTask{ID: taskID, BlockID: block, Role: "implementer", Type: "implementation", Needs: []string{}, Merges: new(false)}
	plan := &dispatch.WorkflowPlan{ID: planID, Generation: 1, Source: "default", Tasks: []dispatch.WorkflowTask{definition}}
	cutoverBoard(r, func(w http.ResponseWriter, req *http.Request) bool {
		mu.Lock()
		defer mu.Unlock()
		var answer any
		switch {
		case cutoverSnapshot(req, root):
			answer = dispatch.WorkflowSnapshot{
				Issue: root, Project: r.cfg.Project, Revision: 2, Repository: new(liveRepo),
				Open: true, Status: "in_progress", Labeled: true,
				Plan:  &dispatch.WorkflowPlan{ID: parentTask, Generation: 1, Source: "owner"},
				Tasks: []dispatch.WorkflowTaskSlot{{Key: parentTask, Child: &dispatch.WorkflowIssueState{Issue: child, Open: true, Status: r.board.statusOf(child)}}},
			}
			signal(rootRead)
		case cutoverSnapshot(req, closedRoot):
			writeCutoverSnapshot(t, w, r.cfg.Project, closedRoot, 1)
			return true
		case cutoverSnapshot(req, child):
			task := dispatch.WorkflowTaskSlot{ID: taskID, Key: block, Role: "implementer", ReadinessRevision: 2, Ready: true}
			snapshot := dispatch.WorkflowSnapshot{
				Issue: child, Project: r.cfg.Project, Revision: 2, Repository: new(liveRepo),
				Open: true, Status: r.board.statusOf(child), Labeled: true,
				Approval:  dispatch.WorkflowApprovalBasis{Required: true, Approved: false},
				Parent:    &dispatch.WorkflowTaskReference{Issue: root, TaskKey: parentTask},
				Admission: dispatch.WorkflowAdmission{Eligible: true}, Plan: plan,
			}
			if snapshot.Status == "in_progress" {
				snapshot.Revision++
			}
			if team != "" {
				snapshot.Revision++
				task.ReadinessRevision++
				task.Attempt, task.TeamRun, task.Ready, task.LaunchReady = run, team, false, true
				snapshot.Attempts = []dispatch.WorkflowAttempt{
					{ID: run, Task: taskID, TaskKey: block, TeamRun: team, TeamProject: r.cfg.Project, PlanID: planID, Definition: definition, Current: true},
				}
			}
			snapshot.Tasks = []dispatch.WorkflowTaskSlot{task}
			answer = snapshot
			if !observedChildSlot && taskAdmissionSlot(t.Context(), t, r, child) {
				observedChildSlot = true
				signal(childRead)
			}
		case cutoverSnapshot(req, waitingChild):
			answer = dispatch.WorkflowSnapshot{
				Issue: waitingChild, Project: r.cfg.Project, Revision: 2, Repository: new(liveRepo),
				Open: true, Status: "todo", Labeled: true, Parent: &dispatch.WorkflowTaskReference{Issue: closedRoot, TaskKey: parentTask},
				Admission: dispatch.WorkflowAdmission{Eligible: true},
			}
		case cutoverSnapshot(req, unbound):
			answer = dispatch.WorkflowSnapshot{
				Issue: unbound, Project: r.cfg.Project, Revision: 2, Repository: new(liveRepo),
				Open: true, Status: r.board.statusOf(unbound),
			}
		case cutoverSnapshot(req, unlabelledBound):
			answer = dispatch.WorkflowSnapshot{Issue: unlabelledBound, Project: r.cfg.Project, Revision: 2, Repository: new(liveRepo),
				Open: true, Status: "todo", Parent: &dispatch.WorkflowTaskReference{Issue: root, TaskKey: parentTask}}
			signal(unlabelledBoundRead)
		case cutoverSnapshot(req, unrelated):
			answer = dispatch.WorkflowSnapshot{
				Issue: unrelated, Project: r.cfg.Project, Revision: 2, Repository: new(liveRepo),
				Open: true, Status: "in_progress", Plan: plan,
				Tasks: []dispatch.WorkflowTaskSlot{{ID: taskID, Key: block, Role: "implementer", ReadinessRevision: 2, Ready: true}},
			}
			signal(unrelatedRead)
		case req.Method == http.MethodGet && req.URL.Path == childHistoryPath && req.URL.Query().Get("after") == "2" && r.board.statusOf(child) == "in_progress":
			r.board.ServeHTTP(w, req)
			signal(childHistoryRead)
			return true
		case req.Method == http.MethodPost && req.URL.Path == childPath+"/tasks/"+block+"/take":
			var take struct {
				Team      string `json:"team_run"`
				Request   string `json:"request_id"`
				Readiness int64  `json:"readiness_revision"`
			}
			if err := json.NewDecoder(req.Body).Decode(&take); err != nil || take.Team == "" || take.Request == "" || take.Readiness != 2 ||
				r.board.statusOf(child) != "in_progress" || !taskAdmissionSlot(req.Context(), t, r, child) {
				t.Errorf("child take %+v, decode error %v, want the current attempt after the child's admitted status", take, err)
				w.WriteHeader(http.StatusBadRequest)
				return true
			}
			if team == "" {
				r.board.mu.Lock()
				r.board.appendEvent(child, report.TaskChangedEvent, map[string]string{"kind": "session", "id": dispatch.DaemonSession(child)}, func() map[string]any {
					return map[string]any{"task": taskID}
				})
				r.board.mu.Unlock()
			}
			team = take.Team
			answer = dispatch.TaskGrant{Task: block, Attempt: run, TeamRun: team}
		case req.Method == http.MethodPut && req.URL.Path == childLaunchPath && team != "":
			var binding report.Binding
			if err := json.NewDecoder(req.Body).Decode(&binding); err != nil || binding.TeamRun != team ||
				binding.BindingID == "" || launchBindingID != "" && launchBindingID != binding.BindingID ||
				binding.ReadinessRevision != 3 || binding.Repository != liveRepo || binding.PullRequest != 0 ||
				binding.Revision != "" && binding.Revision != head || req.URL.Query().Get("report_write_route") != report.DurableWriteRoute {
				t.Errorf("child launch binding %+v, route %q, decode error %v", binding, req.URL.RawQuery, err)
				w.WriteHeader(http.StatusConflict)
				return true
			}
			launchBindingID = binding.BindingID
			w.Header().Set("Content-Type", "application/json")
			if err := json.NewEncoder(w).Encode(report.Confirmation{ReportWriteRoute: report.DurableWriteRoute, Placement: &report.Placement{
				Workspace: "issue", PlaceKey: child, Repository: liveRepo, Revision: head,
			}}); err != nil {
				t.Errorf("write the confirmed child launch: %v", err)
				return true
			}
			if binding.Revision == head {
				signal(childStartConfirmed)
			}
			return true
		case req.Method == http.MethodPost && req.URL.Path == unrelatedPath+"/tasks/"+block+"/take":
			t.Errorf("the daemon tried to take a task of unrelated unlabeled root %s", unrelated)
			w.WriteHeader(http.StatusBadRequest)
			return true
		default:
			return false
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(answer); err != nil {
			t.Errorf("write %s: %v", req.URL.Path, err)
		}
		return true
	})
	r.boot(func(o *overrides) {
		o.holdOutbox = func(row record.OutboxRow) bool {
			return row.Issue == child && row.Kind == record.OutboxKindSupervise
		}
	})
	testwait.ReceiveWithin(t, taskCutoverObservation, "the root's current workflow read", "the gated tree must be visible to reconciliation", rootRead)
	testwait.Eventually(t, "the daemon to prepare its repository", func() bool {
		return len(r.lines("legion workflow prepared the repositories its records name", nil)) != 0
	})
	for _, pair := range []struct{ key, parent string }{{child, root}, {waitingChild, closedRoot}} {
		r.board.place(pair.key, "todo", pair.parent, true)
		r.board.sequence(pair.key, "A1", 2)
		r.board.feed(pair.key, 2)
		changed := r.issueUpdated(pair.key, "todo", 2).with(map[string]any{
			"labels": []string{"legion"}, "parent": pair.parent, "changed": []string{"title"},
		})
		r.store(changed)
		r.publish(changed)
	}
	testwait.ReceiveWithin(t, taskCutoverObservation, "the child's current workflow read", "the child must be read after its gated admission commits", childRead)
	testwait.Eventually(t, "Dispatch to accept the child's in_progress status", func() bool {
		return r.board.wrote(child, "in_progress")
	})
	testwait.ReceiveWithin(t, taskCutoverObservation, "the child history after revision 2", "the event read must include Dispatch's promotion at revision 3", childHistoryRead)
	var promotedID int64
	var promoted json.RawMessage
	r.board.mu.Lock()
	for id, raw := range r.board.events[child] {
		if liveEventSeq(t, child, raw) == 3 {
			promotedID, promoted = id, raw
			break
		}
	}
	r.board.mu.Unlock()
	if promotedID == 0 {
		t.Fatal("the board did not record the child's promotion at revision 3")
	}
	subject := dispatchSubject(child, "issue.updated")
	r.publishEnvelope(subject, dispatchEnvelope(subject, promotedID, promoted))
	unrelatedChanged := r.issueUpdated(unrelated, "in_progress", 2).with(map[string]any{"labels": []string{}})
	r.store(unrelatedChanged)
	r.publish(unrelatedChanged)
	testwait.ReceiveWithin(t, taskCutoverObservation, "the unrelated root's current workflow read", "the refusal control must reach reconciliation", unrelatedRead)
	testwait.ReceiveWithin(t, taskCutoverObservation, "the child launch confirmation for its pinned commit", "the supervisor must confirm the same placement before starting a process", childStartConfirmed)
	testwait.Eventually(t, "the confirmed child task to start its implementer", func() bool {
		return slices.ContainsFunc(r.rt.Calls(), func(call fake.Call) bool {
			return call.Method == "Spawn" && call.Spec.Issue == child && call.Spec.Role == claim.RoleImplementer
		})
	})
	if taskAdmissionSlot(t.Context(), t, r, unrelated) || slices.ContainsFunc(r.rt.Calls(), func(call fake.Call) bool {
		return call.Method == "Spawn" && call.Spec.Issue == unrelated
	}) {
		t.Fatalf("unrelated unlabeled root %s was admitted or started", unrelated)
	}

	stored := r.recorded(child)
	if stored.Key != child || stored.Parent == nil || *stored.Parent != root || stored.Tree != root ||
		stored.Project != r.cfg.Project || stored.GitHubRepo != liveRepo || !stored.HandedOver || stored.Phase != phase.Admitted ||
		stored.Status != "in_progress" {
		t.Fatalf("recorded child %+v, want %s admitted under %s with its original repo, key and label", stored, child, root)
	}
	testwait.ReceiveWithin(t, taskCutoverObservation, "the bound unlabelled child's workflow read",
		"the label control must reach reconciliation", unlabelledBoundRead)
	if taskAdmissionSlot(t.Context(), t, r, unlabelledBound) || r.board.wrote(unlabelledBound, "in_progress") {
		t.Fatalf("the bound but unlabelled child %s was admitted", unlabelledBound)
	}
	testwait.Eventually(t, "the closed-gate child to be recorded without a slot", func() bool {
		var found bool
		err := r.st.Pool().QueryRow(t.Context(), "select exists (select 1 from issues where key = $1 and parent = $2)",
			waitingChild, closedRoot).Scan(&found)
		if err != nil {
			t.Fatalf("read the closed-gate child: %v", err)
		}
		return found
	})
	if taskAdmissionSlot(t.Context(), t, r, waitingChild) {
		t.Fatalf("child %s received a slot before the gate of %s opened", waitingChild, closedRoot)
	}
	testwait.Eventually(t, "the unbound child to retain its original lineage without admission", func() bool {
		var found bool
		err := r.st.Pool().QueryRow(t.Context(), "select exists (select 1 from issues where key = $1 and parent = $2 and tree = $2)",
			unbound, root).Scan(&found)
		if err != nil {
			t.Fatalf("read the unbound child: %v", err)
		}
		return found
	})
	if taskAdmissionSlot(t.Context(), t, r, unbound) || r.board.wrote(unbound, "in_progress") || r.recorded(unbound).Status != "todo" {
		t.Fatalf("unlabeled child %s with no bound parent task was admitted", unbound)
	}
	var architectStarts, positionalStarts int
	if err := r.st.Pool().QueryRow(t.Context(), `
		select count(*) filter (where payload->>'role' = 'architect' and (payload->>'generation')::bigint = $2),
		       count(*) filter (where payload->>'role' <> 'architect')
		from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'`,
		child, stored.Generation).Scan(&architectStarts, &positionalStarts); err != nil {
		t.Fatal(err)
	}
	if architectStarts != 1 || positionalStarts != 0 {
		t.Fatalf("admission queued %d current architect starts and %d positional workers for %s, want one architect and one separate typed implementation",
			architectStarts, positionalStarts, child)
	}
}
