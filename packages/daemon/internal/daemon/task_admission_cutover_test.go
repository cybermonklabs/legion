package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelock"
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
		o.holdOutbox = func(row record.OutboxRow) bool { return implementerStartOf(row, issue) }
	})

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
	testwait.ReceiveWithin(t, taskCutoverObservation, "the current workflow read", "boot must read the slotted issue from Dispatch", read)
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
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{
			"issue": issue, "project": r.cfg.Project, "revision": 2, "repository": liveRepo,
			"open": true, "status": "todo", "labeled": true,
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
	if taskAdmissionSlot(t.Context(), t, r, unlabelled) {
		t.Fatalf("unlabelled issue %s received an admission slot", unlabelled)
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
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(dispatch.WorkflowSnapshot{
			Issue: key, Project: r.cfg.Project, Revision: 2, Repository: new(liveRepo),
			Open: true, Status: "todo", Labeled: true, Admission: dispatch.WorkflowAdmission{Eligible: true},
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

func TestTaskAdmissionReadsBoundChildrenWithoutPositionalWriter(t *testing.T) {
	t.Parallel()
	const (
		taskID     = "work"
		block      = "67f85d71-257a-4241-9105-a299cee51d8c"
		run        = "93f067a9-c001-43cd-ac0d-7afc390e661f"
		planID     = "3a0df619-5900-48b7-894d-88ca376f380d"
		rootPlan   = "8ddd2650-9525-4528-9ca4-8918fba1a550"
		parentTask = "b239b31c-0026-4fd6-8816-c58b7eda3574"
		waitPlan   = "5eb3fb9c-db5b-45a0-ab2d-befd661ef22c"
		waitTask   = "b68fdd0a-b407-4faf-a7ac-90cb30abbf5d"
		head       = "0123456789abcdef0123456789abcdef01234567"
	)
	r := newBusRig(t)
	r.cfg.AdmissionCap = 4
	root, child, waitingRoot, waitingChild := r.key(1), r.key(2), r.key(3), r.key(4)
	unrelated := r.key(5)
	unbound := r.key(6)
	r.seedRoot(r.rootAt(root, phase.Admitted))
	r.seedRoot(r.rootAt(waitingRoot, phase.Admitted))
	r.seed("the roots' admission slots", func(ctx context.Context, tx pgx.Tx) error {
		for index, key := range []string{root, waitingRoot} {
			if err := r.records.PutSlot(ctx, tx, record.Slot{Issue: key, Index: index, AdmittedAt: time.Now().UTC()}); err != nil {
				return err
			}
		}
		return nil
	})
	r.board.place(unrelated, "in_progress", "", false)
	r.board.place(unbound, "todo", root, false)
	r.board.listing()

	rootRead, childRead, unrelatedRead := make(chan struct{}, 1), make(chan struct{}, 1), make(chan struct{}, 1)
	waitingRead, unboundRead := make(chan struct{}, 1), make(chan struct{}, 1)
	signal := func(read chan struct{}) {
		select {
		case read <- struct{}{}:
		default:
		}
	}
	var mu sync.Mutex
	var team string
	var observedChildSlot bool
	childPath := "/api/v2/issues/" + child
	unrelatedPath := "/api/v2/issues/" + unrelated
	definition := dispatch.WorkflowTask{ID: taskID, BlockID: block, Role: "implementer", Type: "implementation", Needs: []string{}, Merges: new(false)}
	plan := &dispatch.WorkflowPlan{ID: planID, Generation: 1, Source: "default", Tasks: []dispatch.WorkflowTask{definition}}
	ready := dispatch.WorkflowTaskSlot{ID: taskID, Key: block, Role: "implementer", ReadinessRevision: 2, Ready: true}
	approved := &dispatch.WorkflowApprovalBasis{Required: true, Approved: true, Revision: 2}
	unapproved := &dispatch.WorkflowApprovalBasis{Required: true, Approved: false, Revision: 2}
	childApproval := &dispatch.WorkflowApprovalBasis{Required: false, Approved: false, Revision: 2}
	parentSnapshot := func(issue, planID, taskKey, child string) dispatch.WorkflowSnapshot {
		task := dispatch.WorkflowTask{ID: "child", BlockID: taskKey, Role: "architect", ChildIssue: child}
		snapshot := dispatch.WorkflowSnapshot{
			Issue: issue, Project: r.cfg.Project, Revision: 2, Repository: new(liveRepo),
			Open: true, Status: "in_progress", Labeled: true, Admission: dispatch.WorkflowAdmission{Eligible: true}, Approval: unapproved,
			Plan:  &dispatch.WorkflowPlan{ID: planID, Generation: 1, Source: "owner", Tasks: []dispatch.WorkflowTask{task}},
			Tasks: []dispatch.WorkflowTaskSlot{{ID: task.ID, Key: taskKey, Role: task.Role}},
		}
		if status := r.board.statusOf(child); status != "" {
			state := dispatch.WorkflowIssueState{Issue: child, Open: true, Status: status}
			snapshot.Children = []dispatch.WorkflowChild{{WorkflowIssueState: state, TaskKey: taskKey}}
			snapshot.Tasks[0].Child = &state
		}
		return snapshot
	}
	cutoverBoard(r, func(w http.ResponseWriter, req *http.Request) bool {
		mu.Lock()
		defer mu.Unlock()
		var answer any
		switch {
		case cutoverSnapshot(req, root):
			answer = parentSnapshot(root, rootPlan, parentTask, child)
			signal(rootRead)
		case cutoverSnapshot(req, waitingRoot):
			answer = parentSnapshot(waitingRoot, waitPlan, waitTask, waitingChild)
		case cutoverSnapshot(req, child):
			task := ready
			snapshot := dispatch.WorkflowSnapshot{
				Issue: child, Project: r.cfg.Project, Revision: 2, Repository: new(liveRepo),
				Open: true, Status: r.board.statusOf(child), Parent: &dispatch.WorkflowTaskReference{Issue: root, TaskKey: parentTask},
				Admission: dispatch.WorkflowAdmission{Eligible: true}, Approval: childApproval, Plan: plan,
			}
			if snapshot.Status == "in_progress" {
				snapshot.Revision++
			}
			if team != "" {
				snapshot.Revision++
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
				Open: true, Status: "todo", Parent: &dispatch.WorkflowTaskReference{Issue: waitingRoot, TaskKey: waitTask},
				Admission: dispatch.WorkflowAdmission{Eligible: false, BlockedBy: []string{root}},
			}
			signal(waitingRead)
		case cutoverSnapshot(req, unbound):
			answer = dispatch.WorkflowSnapshot{
				Issue: unbound, Project: r.cfg.Project, Revision: 2, Repository: new(liveRepo),
				Open: true, Status: r.board.statusOf(unbound),
				Admission: dispatch.WorkflowAdmission{Eligible: true}, Approval: approved,
				Plan: plan, Tasks: []dispatch.WorkflowTaskSlot{ready},
			}
			signal(unboundRead)
		case cutoverSnapshot(req, unrelated):
			answer = dispatch.WorkflowSnapshot{
				Issue: unrelated, Project: r.cfg.Project, Revision: 2, Repository: new(liveRepo),
				Open: true, Status: "in_progress", Approval: approved, Plan: plan,
				Tasks: []dispatch.WorkflowTaskSlot{ready},
			}
			signal(unrelatedRead)
		case req.Method == http.MethodPost && req.URL.Path == childPath+"/tasks/"+block+"/take":
			var take dispatch.TaskTake
			if err := json.NewDecoder(req.Body).Decode(&take); err != nil || take.TeamRun == "" || take.RequestID == "" || take.ReadinessRevision != 2 ||
				r.board.statusOf(child) != "in_progress" || !taskAdmissionSlot(req.Context(), t, r, child) {
				t.Errorf("child take %+v, decode error %v, want the current attempt after the child's admitted status", take, err)
				w.WriteHeader(http.StatusBadRequest)
				return true
			}
			team = take.TeamRun
			answer = map[string]any{"task": block, "attempt": run, "team_run": team}
		case req.Method == http.MethodPut && req.URL.Path == childPath+"/runs/"+run+"/launches/1" && team != "":
			answer = map[string]any{"placement": map[string]any{"workspace": "issue", "place_key": child, "repository": liveRepo, "revision": head}}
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
	testwait.ReceiveWithin(t, taskCutoverObservation, "the root's current workflow read", "reconciliation must read the plan binding its child", rootRead)
	testwait.Eventually(t, "the daemon to prepare its repository", func() bool {
		return len(r.lines("legion workflow prepared the repositories its records name", nil)) != 0
	})
	for _, pair := range []struct{ key, parent string }{{child, root}, {waitingChild, waitingRoot}} {
		r.board.place(pair.key, "todo", pair.parent, false)
		changed := r.issueUpdated(pair.key, "todo", 2).with(map[string]any{
			"labels": []string{}, "parent": pair.parent, "changed": []string{"title"},
		})
		r.store(changed)
		r.publish(changed)
	}
	testwait.ReceiveWithin(t, taskCutoverObservation, "the child's current workflow read", "the child must be read after its admission commits", childRead)
	testwait.Eventually(t, "Dispatch to accept the child's in_progress status", func() bool {
		return r.board.wrote(child, "in_progress")
	})
	changed := r.issueUpdated(child, "in_progress", 3).with(map[string]any{"labels": []string{}, "parent": root})
	r.store(changed)
	r.publish(changed)
	unrelatedChanged := r.issueUpdated(unrelated, "in_progress", 2).with(map[string]any{"labels": []string{}})
	r.store(unrelatedChanged)
	r.publish(unrelatedChanged)
	testwait.ReceiveWithin(t, taskCutoverObservation, "the unrelated root's current workflow read", "the refusal control must reach reconciliation", unrelatedRead)
	testwait.Eventually(t, "the confirmed child task to start its implementer while the root's approval is pending", func() bool {
		return slices.ContainsFunc(r.rt.Calls(), func(call fake.Call) bool {
			return call.Method == "Spawn" && call.Spec.Issue == child && call.Spec.Role == claim.RoleImplementer
		})
	})
	launch, found, err := r.st.LatestTaskLaunch(t.Context(), child, block, run)
	if err != nil {
		t.Fatal(err)
	}
	if !found || launch.Launch != 1 || launch.ProcessGeneration == 0 || !slices.ContainsFunc(r.rt.Calls(), func(call fake.Call) bool {
		return call.Method == "Spawn" && call.Spec.Claim == launch.Claim && call.Spec.Generation == launch.ProcessGeneration
	}) {
		t.Fatalf("task launch %+v, want the first confirmed launch bound to the spawned child implementer", launch)
	}
	if taskAdmissionSlot(t.Context(), t, r, unrelated) || slices.ContainsFunc(r.rt.Calls(), func(call fake.Call) bool {
		return call.Method == "Spawn" && call.Spec.Issue == unrelated
	}) {
		t.Fatalf("unrelated unlabeled root %s was admitted or started", unrelated)
	}

	stored := r.recorded(child)
	if stored.Key != child || stored.Parent == nil || *stored.Parent != root || stored.Tree != root ||
		stored.Project != r.cfg.Project || stored.GitHubRepo != liveRepo || stored.HandedOver || stored.Phase != phase.Admitted ||
		stored.Status != "in_progress" {
		t.Fatalf("recorded child %+v, want %s admitted under %s with its original repo, key and label", stored, child, root)
	}
	testwait.ReceiveWithin(t, taskCutoverObservation, "the waiting child's current workflow read", "admission must see its unresolved dependency", waitingRead)
	testwait.Eventually(t, "the blocked child to be recorded under its parent", func() bool {
		var found bool
		err := r.st.Pool().QueryRow(t.Context(), "select exists (select 1 from issues where key = $1 and parent = $2)",
			waitingChild, waitingRoot).Scan(&found)
		if err != nil {
			t.Fatalf("read the blocked child: %v", err)
		}
		return found
	})
	if taskAdmissionSlot(t.Context(), t, r, waitingChild) || r.board.wrote(waitingChild, "in_progress") {
		t.Fatalf("child %s was admitted with an unresolved dependency on %s", waitingChild, root)
	}
	testwait.ReceiveWithin(t, taskCutoverObservation, "the unbound child's current workflow read", "admission must see the eligible child has no task binding", unboundRead)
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
	var starts, plainArchitectStarts int
	var startRows string
	if err := r.st.Pool().QueryRow(t.Context(), `
		select count(*),
		       count(*) filter (where payload = jsonb_build_object(
		           'op', 'start', 'tree', $2::text, 'role', 'architect', 'generation', $3::bigint)),
		       coalesce(jsonb_agg(jsonb_build_object('id', id, 'payload', payload) order by id), '[]'::jsonb)::text
		from outbox
		where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'`,
		child, root, int64(stored.Generation)).Scan(&starts, &plainArchitectStarts, &startRows); err != nil {
		t.Fatal(err)
	}
	if starts != plainArchitectStarts || plainArchitectStarts > 1 {
		t.Fatalf("admission queued unexpected supervise starts for %s: %s, want at most one plain architect start", child, startRows)
	}
}
