package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptrace"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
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
		if taskAdmissionSlot(req.Context(), t, r, issue) {
			select {
			case woken <- struct{}{}:
			default:
			}
		}
		writeBoardAdmissionSnapshot(t, r, w, issue)
		return true
	})
	r.boot(func(o *overrides) {
		o.holdOutbox = func(row record.OutboxRow) bool {
			return row.Issue == issue && row.Kind == record.OutboxKindSupervise
		}
	})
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
	if taskAdmissionSlot(t.Context(), t, r, unlabelled) {
		t.Fatalf("unlabelled issue %s received an admission slot", unlabelled)
	}
}

func TestAProviderHoldWaitsForTheCheckedDispatchGrant(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		pacer := wakepace.NewPacer(wakepace.New(8, 1, nil), time.Now, func(time.Time, func()) {})
		w := workflowRuntime{admission: admit.New(nil, nil, 1, "LEGION", quietLogger())}
		w.admission.UseProviderCapacityHold(pacer.CapacityHeld, pacer.BeginAdmission)
		pacer.ReportCapacityRefusal("first", 429, time.Now())
		pacer.ReportCapacityRefusal("second", 529, time.Now())
		innerWritten := make(chan struct{})
		finishDispatch := make(chan struct{})
		var heldAtDispatch bool
		client := dispatch.New("https://dispatch.example", 1, roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if trace := httptrace.ContextClientTrace(req.Context()); trace != nil && trace.WroteRequest != nil {
				trace.WroteRequest(httptrace.WroteRequestInfo{})
			}
			close(innerWritten)
			<-finishDispatch
			heldAtDispatch = pacer.CapacityHeld()
			if req.Method != http.MethodPatch || req.URL.Path != "/api/v1/issues/LEGION-1" ||
				req.Header.Get("Idempotency-Key") != "legion:admission:grant-1" {
				t.Errorf("Dispatch grant request = %s %s, key %s", req.Method, req.URL, req.Header.Get("Idempotency-Key"))
			}
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{
				"Content-Type": {"application/json"}, dispatch.IdempotencyKeyHeader: {req.Header.Get(dispatch.IdempotencyKeyHeader)},
			},
				Body: io.NopCloser(strings.NewReader(`{"key":"LEGION-1","status":"in_progress","last_seq":2,"labels":["legion"],"admission_checked":true}`))}, nil
		}))
		type checkedGrant struct {
			revision int64
			err      error
		}
		checked := make(chan checkedGrant, 1)
		reservation := record.SlotReservation{Slot: record.Slot{Issue: "LEGION-1"}, ID: "grant-1", Revision: 1, MoveToActive: true}
		go func() {
			revision, err := w.sendTaskGrant(t.Context(), client, reservation)
			checked <- checkedGrant{revision, err}
		}()
		<-innerWritten
		reported := make(chan struct{})
		go func() {
			pacer.ReportCapacityRefusal("first", 429, time.Now())
			close(reported)
		}()
		synctest.Wait()
		heldBeforeDispatch := pacer.CapacityHeld()
		close(finishDispatch)
		result := <-checked
		<-reported
		if heldBeforeDispatch || heldAtDispatch {
			t.Fatal("provider hold began before the checked Dispatch grant completed")
		}
		if result.err != nil || result.revision != 2 || !pacer.CapacityHeld() {
			t.Fatalf("checked grant = %+v, hold active = %t", result, pacer.CapacityHeld())
		}
	})
}

func TestProviderCapacityExpiryKeepsThePausedGrantUnsent(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	ctx := t.Context()
	issue := r.rootAt(r.key(1), phase.Admitted)
	r.seedRoot(issue)
	pool, records := r.st.Pool(), record.NewStore()
	at := time.Now().UTC()
	var reservation record.SlotReservation
	if err := store.TransactAdmission(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		reservation, err = records.ReserveAdmissionSlot(ctx, tx, issue, record.Slot{Issue: issue.Key, AdmittedAt: at}, 1, true)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	admission := admit.New(records, nil, 1, r.cfg.Project, quietLogger())
	var sent []string
	admission.UseTaskGrantFence(func(_ context.Context, row record.SlotReservation) (int64, error) {
		sent = append(sent, row.ID)
		return 0, nil
	})
	w := workflowRuntime{pool: pool, records: records, admission: admission, dispatchProject: r.cfg.Project, taskIssues: &taskIssueQueue{}}
	paused, _, err := r.st.Pause(ctx, store.PauseRequest{
		Project: r.cfg.Project, By: store.PauseActor{Kind: store.PauseByOperator}, At: at, Reason: "keep the grant unsent",
		StopRow: func(_ store.Pause, stop store.PauseStopClaim) (store.PauseRow, error) {
			t.Fatalf("pause fixture has an unexpected live role: %+v", stop)
			return store.PauseRow{}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.readTaskGrantChecks(ctx); err != nil || len(sent) != 0 {
		t.Fatalf("the paused expiry sent %v; read error %v", sent, err)
	}
	endLegionPause(t, pool, paused.ID, at.Add(time.Second))
	if _, err := w.readTaskGrantChecks(ctx); err != nil || !slices.Equal(sent, []string{reservation.ID}) {
		t.Fatalf("after the pause, grant sends %v, want %s on the original reservation; read error %v", sent, reservation.ID, err)
	}
}

func TestAPauseAfterPreflightDefersTheCheckedDispatchGrant(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	ctx := t.Context()
	issue := r.rootAt(r.key(1), phase.Admitted)
	r.seedRoot(issue)
	pool, records := r.st.Pool(), record.NewStore()
	var reservation record.SlotReservation
	now := time.Now().UTC()
	if err := store.TransactAdmission(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		reservation, err = records.ReserveAdmissionSlot(ctx, tx, issue, record.Slot{Issue: issue.Key, AdmittedAt: now}, 1, true)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	paused, _, err := r.st.Pause(ctx, store.PauseRequest{
		Project: r.cfg.Project, By: store.PauseActor{Kind: store.PauseByOperator}, At: now, Reason: "pause after the reservation was read",
		StopRow: func(_ store.Pause, stop store.PauseStopClaim) (store.PauseRow, error) {
			t.Fatalf("pause fixture has an unexpected live role: %+v", stop)
			return store.PauseRow{}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	w := workflowRuntime{pool: pool, dispatchProject: r.cfg.Project, admission: admit.New(records, nil, 1, r.cfg.Project, quietLogger())}
	var sent []string
	client := dispatch.New("https://dispatch.example", 1, roundTripFunc(func(req *http.Request) (*http.Response, error) {
		sent = append(sent, req.Header.Get("Idempotency-Key"))
		body, err := json.Marshal(map[string]any{"key": issue.Key, "status": "in_progress",
			"last_seq": 2, "labels": []string{"legion"}, "admission_checked": true})
		if err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{
			"Content-Type": {"application/json"}, dispatch.IdempotencyKeyHeader: {req.Header.Get(dispatch.IdempotencyKeyHeader)},
		},
			Body: io.NopCloser(strings.NewReader(string(body)))}, nil
	}))
	var standing *store.AlreadyPausedError
	if revision, err := w.checkTaskGrant(ctx, client, reservation); revision != 0 || !errors.As(err, &standing) || len(sent) != 0 {
		t.Fatalf("the checked grant crossed a late project pause: revision %d, error %v, sent %v", revision, err, sent)
	}
	endLegionPause(t, pool, paused.ID, now.Add(time.Second))
	if revision, err := w.checkTaskGrant(ctx, client, reservation); revision != 2 || err != nil ||
		!slices.Equal(sent, []string{"legion:admission:" + reservation.ID}) {
		t.Fatalf("the original checked grant did not issue once after resume: revision %d, error %v, sent %v", revision, err, sent)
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
		writeBoardAdmissionSnapshot(t, r, w, key)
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

func writeBoardAdmissionSnapshot(t *testing.T, r *busRig, w http.ResponseWriter, key string) {
	t.Helper()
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
