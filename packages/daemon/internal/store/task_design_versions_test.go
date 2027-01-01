package store

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

const (
	taskDesignProject = "LEGION"
	taskDesignTree    = "LEGION-208"
	taskDesignIssue   = "LEGION-209"
	taskDesignDoc     = "worker-design-spec"
	taskDesignTask    = "default/work"
)

func TestTaskSessionRegistrationKeepsTheConcurrentApprovalOwed(t *testing.T) {
	t.Parallel()
	r := newTaskDesignRig(t)
	worker := r.worker("session-registering", 4)
	launch := r.reserve(worker)
	r.wantReconcile(false)

	approval := reopenStore(t, r.st)
	approval.Pool().UseProject(taskDesignProject)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	beforeCommit := make(chan int, 1)
	commitRegistration := make(chan struct{})
	r.st.PG().SetBeforeCommit(func(ctx context.Context, tx pgx.Tx) error {
		select {
		case <-commitRegistration:
			return nil
		default:
		}
		var pid, version int
		var session string
		if err := tx.QueryRow(ctx, `select pg_backend_pid(), session, coalesce((design_versions->>'spec')::int, 0)
			from task_agent_launches where binding_id = $1::uuid`, launch.BindingID).Scan(&pid, &session, &version); err != nil {
			return err
		}
		if session != worker.Session || version != 4 {
			return fmt.Errorf("registration staged session %q at spec version %d, want %q at version 4", session, version, worker.Session)
		}
		beforeCommit <- pid
		select {
		case <-commitRegistration:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	defer r.st.PG().SetBeforeCommit(nil)
	registered := make(chan error, 1)
	go func() { registered <- r.st.RecordTaskSession(ctx, launch, worker.Session) }()

	var registrationPID int
	select {
	case registrationPID = <-beforeCommit:
	case err := <-registered:
		t.Fatalf("registration returned before reaching its commit boundary: %v", err)
	case <-ctx.Done():
		t.Fatalf("wait for registration at its commit boundary: %v", ctx.Err())
	}

	approved := make(chan error, 1)
	go func() { approved <- r.approve(ctx, approval.Pool(), 5, true) }()
	ticks := time.NewTicker(testwait.Poll)
	defer ticks.Stop()
	approvalBlocked := false
approveWhileRegistering:
	for {
		select {
		case err := <-approved:
			if err != nil {
				t.Fatalf("commit approval while registration is still open: %v", err)
			}
			facts := r.finishApprovalReconcile(ctx, approval.Pool())
			if len(facts.Workers) != 0 {
				t.Fatalf("approval reconcile saw workers before the registration committed: %+v", facts.Workers)
			}
			r.wantReconcile(false)
			break approveWhileRegistering
		case <-ticks.C:
			if err := approval.Pool().QueryRow(ctx, `select exists (select 1 from pg_stat_activity
				where datname = current_database() and $1::int = any(pg_blocking_pids(pid)))`, registrationPID).Scan(&approvalBlocked); err != nil {
				t.Fatalf("observe whether PostgreSQL is holding approval behind registration: %v", err)
			}
			if approvalBlocked {
				break approveWhileRegistering
			}
		case <-ctx.Done():
			t.Fatalf("approval neither committed nor waited on registration: %v", ctx.Err())
		}
	}
	close(commitRegistration)
	if err := testwait.ReceiveWithin(t, 20*time.Second, "registration commit", "the commit hook has been released", registered); err != nil {
		t.Fatal(err)
	}
	if approvalBlocked {
		if err := testwait.ReceiveWithin(t, 20*time.Second, "approval commit", "registration has released its database locks", approved); err != nil {
			t.Fatal(err)
		}
	}

	r.wantReconcile(true)
	news := r.wantVersion5Owed(launch, worker.Session)
	if news.Versions[record.DesignStepSpec] != 4 {
		t.Fatalf("registered session's baseline = %v, want spec version 4", news.Versions)
	}
}

func TestLegacyTaskDesignKeepsApprovalOwed(t *testing.T) {
	t.Parallel()
	t.Run("open launch at upgrade", func(t *testing.T) {
		t.Parallel()
		r := newTaskDesignRig(t)
		worker := r.worker("session-from-before-upgrade", 4)
		launch := r.reserve(worker)
		r.recordLegacySession(launch, worker.Session)
		r.approveVersion5()
		if err := FillLaunchDesign(t.Context(), r.st.Pool(), taskDesignProject); err != nil {
			t.Fatal(err)
		}
		r.wantVersion5Owed(launch, worker.Session)
	})

	t.Run("open launch with an exact legacy holder", func(t *testing.T) {
		t.Parallel()
		r := newTaskDesignRig(t)
		worker := r.worker("session-with-legacy-receipt", 4)
		launch := r.reserve(worker)
		r.recordLegacySession(launch, worker.Session)
		r.recordLegacyHolder(taskDesignIssue, "implementer", worker.Session)
		r.approveVersion5()
		r.recordLegacyHolder(taskDesignTree, "implementer", worker.Session)
		r.recordLegacyHolder(taskDesignIssue, "tester", "another-session")
		if err := FillLaunchDesign(t.Context(), r.st.Pool(), taskDesignProject); err != nil {
			t.Fatal(err)
		}
		news := r.wantVersion5Owed(launch, worker.Session)
		if news.Versions[record.DesignStepSpec] != 4 {
			t.Fatalf("launch basis = %v, want spec version 4 from its own legacy holder", news.Versions)
		}
	})

	t.Run("earlier session returns after another was told", func(t *testing.T) {
		t.Parallel()
		r := newTaskDesignRig(t)
		first := r.worker("session-a", 4)
		launchA := r.reserve(first)
		r.recordLegacySession(launchA, first.Session)
		r.end(launchA, first)

		second := r.worker("session-b", 5)
		launchB := r.next(launchA, second)
		r.register(launchB, second.Session)
		r.approveVersion5()
		if err := FillLaunchDesign(t.Context(), r.st.Pool(), taskDesignProject); err != nil {
			t.Fatal(err)
		}
		owedB := r.wantVersion5Owed(launchB, second.Session)
		if err := TransactScoped(t.Context(), r.st.Pool(), "credit B's binding", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
			return record.TellTaskWorker(ctx, tx, owedB.TaskWorker, owedB.Items, time.Now())
		}); err != nil {
			t.Fatal(err)
		}
		facts := r.finishApprovalReconcile(t.Context(), r.st.Pool())
		if len(facts.Workers) != 1 || facts.Workers[0].BindingID != launchB.BindingID ||
			facts.Workers[0].Session != second.Session || facts.Workers[0].Versions[record.DesignStepSpec] != 5 {
			t.Fatalf("after recording B's credit, live workers = %+v, want only B at version 5", facts.Workers)
		}
		r.end(launchB, second)
		r.wantReconcile(false)

		returning := r.worker(first.Session, 6)
		returned := r.next(launchB, returning)
		r.register(returned, returning.Session)
		r.wantReconcile(true)
		r.wantVersion5Owed(returned, first.Session)
	})
}

func TestImportedTaskDesignQueuesLiveReconciliation(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"initial import", "continuation"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newTaskDesignRig(t)
			ctx := t.Context()
			if err := FillLaunchDesign(ctx, r.st.Pool(), taskDesignProject); err != nil {
				t.Fatalf("fill launches at startup: %v", err)
			}
			worker := r.worker("session-imported", 4)
			team, err := ReserveImportedTaskTeam(ctx, r.st.Pool(), taskDesignIssue)
			if err != nil {
				t.Fatal(err)
			}
			process := ImportedTaskProcess{
				TaskLaunch:      claim.TaskLaunch{Issue: taskDesignIssue, Task: taskDesignTask, Attempt: uuid.NewString(), Launch: worker.Generation},
				TaskLaunchProof: claim.TaskLaunchProof{TeamRun: team, BindingID: uuid.NewString()},
				Claim:           string(worker.Token), Session: worker.Session, Generation: worker.Generation,
			}
			r.approveVersion5()
			if workers := r.finishApprovalReconcile(ctx, r.st.Pool()).Workers; len(workers) != 0 {
				t.Fatalf("approval reconcile saw workers before importing the launch: %+v", workers)
			}
			r.wantReconcile(false)

			r.completeImport(process, name == "continuation")
			if held, err := TaskDeliveryHeld(ctx, r.st.Pool(), process.TaskLaunch, process.TaskLaunchProof, worker.Token, worker.Generation, worker.Session); err != nil || !held {
				t.Fatalf("imported task binding %s held = %t, error %v", process.BindingID, held, err)
			}
			launch := SavedTaskLaunch{TaskLaunch: process.TaskLaunch, TaskLaunchProof: process.TaskLaunchProof, Claim: worker.Token}
			r.wantReconcile(true)
			r.wantVersion5Owed(launch, worker.Session)
		})
	}
}

type taskDesignRig struct {
	t       *testing.T
	st      *Store
	records *record.Postgres
}

func newTaskDesignRig(t *testing.T) *taskDesignRig {
	t.Helper()
	r := &taskDesignRig{t: t, st: migratedStore(t), records: record.NewStore()}
	r.st.Pool().UseProject(taskDesignProject)
	recordtest.Seed(t, r.st.Pool(), record.Issue{Key: taskDesignTree, Tree: taskDesignTree, Project: taskDesignProject,
		Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main",
		Title: "Worker design", Generation: 1, Status: "in_progress", Rank: "A"}, phase.Admitted)
	seedTaskCustodyIssue(t, r.st)
	if err := r.approve(t.Context(), r.st.Pool(), 4, false); err != nil {
		t.Fatal(err)
	}
	return r
}

func (r *taskDesignRig) approve(ctx context.Context, pool *Pool, version int, queue bool) error {
	return TransactKept(ctx, pool, "approve the worker's spec", func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.PutGate(ctx, tx, record.DesignGate{Issue: taskDesignTree, Step: record.DesignStepSpec, ArtifactID: taskDesignDoc,
			LatestVersion: version, ApprovedVersion: &version, ApprovedMark: record.EventMark{Seq: int64(version)}, EverOpened: true}); err != nil {
			return err
		}
		if queue {
			var now time.Time
			if err := tx.QueryRow(ctx, `select clock_timestamp()`).Scan(&now); err != nil {
				return err
			}
			return record.QueueDesignNews(ctx, r.records, tx, taskDesignTree, now)
		}
		return nil
	})
}

func (r *taskDesignRig) approveVersion5() {
	r.t.Helper()
	if err := r.approve(r.t.Context(), r.st.Pool(), 5, true); err != nil {
		r.t.Fatal(err)
	}
}

func (r *taskDesignRig) worker(session string, generation uint64) supervise.Claim {
	r.t.Helper()
	token, err := claim.AgentToken("legion", taskDesignIssue, "implementer")
	if err != nil {
		r.t.Fatal(err)
	}
	worker := tmuxClaim(token)
	worker.Session, worker.Generation = session, generation
	worker.ServingGeneration, worker.ServedEntry = 1, 1
	worker.Locator.Incarnation = fmt.Sprintf("31001:%d", 900000+generation)
	if _, err := r.st.PutClaim(r.t.Context(), worker); err != nil {
		r.t.Fatal(err)
	}
	return worker
}

func (r *taskDesignRig) reserve(worker supervise.Claim) SavedTaskLaunch {
	r.t.Helper()
	ctx := r.t.Context()
	take, err := r.st.ReserveTaskTake(ctx, taskDesignIssue, taskDesignTask, 1)
	if err != nil {
		r.t.Fatal(err)
	}
	attempt := uuid.NewString()
	if err := r.st.RecordTaskTake(ctx, take, attempt); err != nil {
		r.t.Fatal(err)
	}
	return r.bind(claim.TaskLaunch{Issue: take.Issue, Task: take.Task, Attempt: attempt, Launch: 1}, take.TeamRun, worker)
}

func (r *taskDesignRig) next(previous SavedTaskLaunch, worker supervise.Claim) SavedTaskLaunch {
	r.t.Helper()
	launch := previous.TaskLaunch
	launch.Launch++
	return r.bind(launch, previous.TeamRun, worker)
}

func (r *taskDesignRig) bind(launch claim.TaskLaunch, team string, worker supervise.Claim) SavedTaskLaunch {
	r.t.Helper()
	ctx := r.t.Context()
	saved, err := r.st.ReserveTaskLaunch(ctx, launch, team, worker.Token)
	if err != nil {
		r.t.Fatal(err)
	}
	if err := r.st.BindTaskProcess(ctx, saved, worker.Generation); err != nil {
		r.t.Fatal(err)
	}
	return saved
}

func (r *taskDesignRig) register(launch SavedTaskLaunch, session string) {
	r.t.Helper()
	if err := r.st.RecordTaskSession(r.t.Context(), launch, session); err != nil {
		r.t.Fatal(err)
	}
}

func (r *taskDesignRig) recordLegacySession(launch SavedTaskLaunch, session string) {
	r.t.Helper()
	if err := TransactScoped(r.t.Context(), r.st.Pool(), "seed the registration of an earlier release", treelock.ForIssues(launch.Issue), func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update task_agent_launches set session = $2 where binding_id = $1::uuid and session = ''`, launch.BindingID, session)
		if err == nil && tag.RowsAffected() != 1 {
			return fmt.Errorf("seed legacy binding %s: updated %d launches", launch.BindingID, tag.RowsAffected())
		}
		return err
	}); err != nil {
		r.t.Fatal(err)
	}
}

func (r *taskDesignRig) recordLegacyHolder(issue string, agent claim.Agent, session string) {
	r.t.Helper()
	if err := TransactScoped(r.t.Context(), r.st.Pool(), "record a legacy holder", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		return r.records.BaselineAgentTold(ctx, tx, issue, record.ToldAgent{Name: agent, Session: session}, taskDesignTree, time.Now())
	}); err != nil {
		r.t.Fatal(err)
	}
}

func (r *taskDesignRig) end(launch SavedTaskLaunch, worker supervise.Claim) {
	r.t.Helper()
	ctx := r.t.Context()
	worker.ProcessEnded = supervise.EndedProcess{At: time.Now(), Generation: worker.Generation, Incarnation: worker.Locator.Incarnation}
	if _, err := r.st.PutClaim(ctx, worker); err != nil {
		r.t.Fatal(err)
	}
	if err := r.st.RecordTaskProcessExit(ctx, launch); err != nil {
		r.t.Fatal(err)
	}
}

func (r *taskDesignRig) treeNewsFacts(ctx context.Context, tx pgx.Tx) (record.NewsFacts, error) {
	return record.TreeNewsFacts(ctx, r.records, tx, []record.DesignStep{record.DesignStepSpec}, taskDesignTree)
}

func (r *taskDesignRig) finishApprovalReconcile(ctx context.Context, pool *Pool) record.NewsFacts {
	r.t.Helper()
	var facts record.NewsFacts
	if err := TransactScoped(ctx, pool, "finish the queued version 5 reconcile", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		var id int64
		var now time.Time
		if err := tx.QueryRow(ctx, `select id, clock_timestamp() from outbox where kind = $1 and issue = $2`,
			record.OutboxKindDesignChanges, taskDesignTree).Scan(&id, &now); err != nil {
			return fmt.Errorf("find the committed approval's reconcile: %w", err)
		}
		row, claimed, err := r.records.ClaimRow(ctx, tx, id, now, time.Minute)
		if err != nil {
			return err
		}
		if !claimed {
			return fmt.Errorf("approval reconcile %d was not available to claim", id)
		}
		facts, err = r.treeNewsFacts(ctx, tx)
		if err != nil {
			return err
		}
		if version := facts.Gates[record.DesignStepSpec].ApprovedVersion; version == nil || *version != 5 {
			return fmt.Errorf("approval reconcile did not read committed version 5: %+v", facts.Gates)
		}
		if workers := record.OwedNews(facts).Workers; len(workers) != 0 {
			return fmt.Errorf("approval reconcile should have no worker to tell at this point: %+v", workers)
		}
		return r.records.FinishLeasedOutbox(ctx, tx, row.ID, row.LeaseToken)
	}); err != nil {
		r.t.Fatal(err)
	}
	return facts
}

func (r *taskDesignRig) wantVersion5Owed(launch SavedTaskLaunch, session string) record.WorkerNews {
	r.t.Helper()
	var facts record.NewsFacts
	ctx := r.t.Context()
	if err := ReadScoped(ctx, r.st.Pool(), "read the worker's design news", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		facts, err = r.treeNewsFacts(ctx, tx)
		return err
	}); err != nil {
		r.t.Fatal(err)
	}
	workers := record.OwedNews(facts).Workers
	for _, news := range workers {
		if news.TaskLaunch != launch.TaskLaunch || news.TaskLaunchProof != launch.TaskLaunchProof || news.Claim != launch.Claim || news.Session != session {
			continue
		}
		if news.Versions == nil || news.Untold != "" || len(news.Items) != 1 || news.Items[0].Step != record.DesignStepSpec ||
			news.Items[0].ArtifactID != taskDesignDoc || news.Items[0].To != 5 {
			r.t.Fatalf("binding %s for %q has news %+v, want spec version 5 eligible to deliver", launch.BindingID, session, news)
		}
		return news
	}
	r.t.Fatalf("no version 5 news for binding %s and session %q: live workers %+v, owed news %+v", launch.BindingID, session, facts.Workers, workers)
	return record.WorkerNews{}
}

func (r *taskDesignRig) wantReconcile(want bool) {
	r.t.Helper()
	var queued bool
	err := r.st.Pool().QueryRow(r.t.Context(), `select exists (select 1 from outbox
		where kind = $1 and issue = $2 and next_at <= now() and (lease_until is null or lease_until <= now()))`,
		record.OutboxKindDesignChanges, taskDesignTree).Scan(&queued)
	if err != nil {
		r.t.Fatalf("read queued design reconciliation for %s: %v", taskDesignTree, err)
	}
	if queued != want {
		r.t.Errorf("queued live design reconciliation for %s = %t, want %t, error %v", taskDesignTree, queued, want, err)
	}
}

func (r *taskDesignRig) completeImport(process ImportedTaskProcess, continuation bool) {
	r.t.Helper()
	ctx, pool := r.t.Context(), r.st.Pool()
	importID, planID := uuid.NewString(), uuid.NewString()
	const tasks = `[{"id":"work","legacy_task":"work","legacy_place":1,"generation":1,"role":"implementer","type":"implementation"}]`
	const emptyLegacy = `{}`
	run := LegacyTaskRun{Generation: 1, Task: "work", Kind: "step", Place: 1, Starts: 1, Entry: 1, Claim: process.Claim, Role: "implementer", State: "open"}
	run.Record.ID, run.Record.Session = process.Attempt, process.Session
	legacy, err := json.Marshal(LegacyTaskSource{
		Runs: []LegacyTaskRun{run},
		Claims: []LegacyTaskClaim{{Token: process.Claim, Session: process.Session, Generation: process.Generation,
			Role: "implementer", State: "idle", ServingGeneration: 1, ServedEntry: 1}},
	})
	if err != nil {
		r.t.Fatal(err)
	}
	attempt := fmt.Sprintf(`{"id":%q,"task":"work","team_run":%q,"current":true,"launches":[{"number":%d,"session":%q,"agent_key":%q,"binding_id":%q,"retired":false}]}`,
		process.Attempt, process.TeamRun, process.Launch, process.Session, process.Claim, process.BindingID)
	importLegacy, attempts := string(legacy), attempt
	var processes []ImportedTaskProcess
	if continuation {
		importLegacy, attempts = emptyLegacy, ""
	} else {
		processes = []ImportedTaskProcess{process}
	}
	if _, err := pool.Exec(ctx, `insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy)
		values ($1, $2, $3::uuid, 1, $4::jsonb, $5::jsonb)`, taskDesignIssue, taskDesignProject, importID, tasks, importLegacy); err != nil {
		r.t.Fatal(err)
	}
	stage, err := ReadTaskWorkflowImport(ctx, pool, taskDesignIssue)
	if err != nil {
		r.t.Fatal(err)
	}
	payload := fmt.Appendf(nil, `{"import_id":%q,"team_run":%q,"plan":{"id":%q,"generation":1,"tasks":[{"id":"work","role":"implementer","type":"implementation"}]},"attempts":[%s]}`,
		importID, process.TeamRun, planID, attempts)
	if _, err := KeepTaskWorkflowImport(ctx, pool, taskDesignIssue, stage, payload); err != nil {
		r.t.Fatal(err)
	}
	receipt := fmt.Appendf(nil, `{"import_id":%q,"plan_id":%q}`, importID, planID)
	if err := CompleteTaskWorkflowImport(ctx, pool, taskDesignIssue, importID, receipt, processes); err != nil {
		r.t.Fatal(err)
	}
	if continuation {
		if _, err := pool.Exec(ctx, `insert into task_workflow_continuations (issue, run, legacy) values ($1, $2::uuid, $3::jsonb)`,
			taskDesignIssue, process.Attempt, string(legacy)); err != nil {
			r.t.Fatal(err)
		}
		stage, err = ReadTaskWorkflowImport(ctx, pool, taskDesignIssue)
		if err != nil || !stage.Imported || stage.PendingRun != process.Attempt {
			r.t.Fatalf("read staged continuation for attempt %s: %+v, %v", process.Attempt, stage, err)
		}
		request := fmt.Appendf(nil, `{"import_id":%q,"plan_id":%q,"generation":1,"start":1,"attempt":%s}`, importID, planID, attempt)
		stage.PendingRequest, err = KeepTaskContinuation(ctx, pool, taskDesignIssue, stage, request)
		if err != nil {
			r.t.Fatal(err)
		}
		receipt = fmt.Appendf(nil, `{"import_id":%q,"plan_id":%q,"run":%q}`, importID, planID, process.Attempt)
		if err := CompleteTaskContinuation(ctx, pool, taskDesignIssue, stage, &process, receipt); err != nil {
			r.t.Fatal(err)
		}
	}
	stage, err = ReadTaskWorkflowImport(ctx, pool, taskDesignIssue)
	if err != nil || !stage.Imported || stage.PendingRun != "" {
		r.t.Fatalf("read settled import after completing attempt %s: %+v, %v", process.Attempt, stage, err)
	}
}
