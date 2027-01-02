package store

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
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
	taskReconcileTree = "LEGION-208"
	taskReconcileDoc  = "worker-design-spec"
)

func TestTaskSessionRegistrationKeepsTheConcurrentApprovalOwed(t *testing.T) {
	t.Parallel()
	st, worker := seedTaskDesignReconcile(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	take, err := st.ReserveTaskTake(ctx, worker.Issue, "work", 1)
	if err != nil {
		t.Fatal(err)
	}
	key := claim.TaskLaunch{Issue: take.Issue, Task: take.Task, Attempt: uuid.NewString(), Launch: 1}
	if err := st.RecordTaskTake(ctx, take, key.Attempt); err != nil {
		t.Fatal(err)
	}
	launch, err := st.ReserveTaskLaunch(ctx, key, take.TeamRun, worker.Token)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.BindTaskProcess(ctx, launch, worker.Generation); err != nil {
		t.Fatal(err)
	}
	wantTaskDesignReconcileRows(t, st, 0)

	approvalStore := reopenStore(t, st)
	approvalStore.Pool().UseProject("LEGION")
	beforeCommit := make(chan int, 1)
	commit := make(chan struct{})
	st.PG().SetBeforeCommit(func(ctx context.Context, tx pgx.Tx) error {
		var pid, version int
		var session string
		if err := tx.QueryRow(ctx, `select pg_backend_pid(), session, coalesce((design_versions->>'spec:worker-design-spec')::int, 0)
			from task_agent_launches where binding_id = $1::uuid`, launch.BindingID).Scan(&pid, &session, &version); err != nil {
			return err
		}
		if session != worker.Session || version != 4 {
			return fmt.Errorf("registration staged session %q at spec version %d, want %q at version 4", session, version, worker.Session)
		}
		select {
		case beforeCommit <- pid:
		case <-ctx.Done():
			return ctx.Err()
		}
		select {
		case <-commit:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	defer st.PG().SetBeforeCommit(nil)
	registered := make(chan error, 1)
	go func() { registered <- st.RecordTaskSession(ctx, launch, worker.Session) }()

	var registrationPID int
	select {
	case registrationPID = <-beforeCommit:
	case err := <-registered:
		t.Fatalf("registration returned before its commit boundary: %v", err)
	case <-ctx.Done():
		t.Fatalf("wait for the registration commit boundary: %v", ctx.Err())
	}
	approved := make(chan error, 1)
	go func() { approved <- approveTaskDesignReconcile(ctx, approvalStore.Pool(), 5, true) }()
	testwait.WithinPolling(t, 20*time.Second, testwait.Poll, "approval to wait on the registration's PostgreSQL lock", func() bool {
		select {
		case err := <-approved:
			t.Fatalf("approval returned before the registration committed: %v", err)
		default:
		}
		var waiting bool
		if err := approvalStore.Pool().QueryRow(ctx, `select exists (select 1 from pg_locks
			where locktype = 'advisory' and not granted and $1::int = any(pg_blocking_pids(pid)))`, registrationPID).Scan(&waiting); err != nil {
			t.Fatalf("observe the blocked approval: %v", err)
		}
		return waiting
	})
	close(commit)
	if err := testwait.ReceiveWithin(t, 20*time.Second, "registration commit", "the commit hook was released", registered); err != nil {
		t.Fatal(err)
	}
	st.PG().SetBeforeCommit(nil)
	if err := testwait.ReceiveWithin(t, 20*time.Second, "approval commit", "registration released the tree lock", approved); err != nil {
		t.Fatal(err)
	}

	wantTaskDesignApprovalOwed(t, st, launch.TaskLaunch, launch.TaskLaunchProof, worker, 4)
	t.Log("approval waited for registration, then left one due reconciliation for version 5 from committed version 4")
}

func TestImportedTaskDesignQueuesLiveReconciliation(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"initial import", "continuation"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			st, worker := seedTaskDesignReconcile(t)
			ctx := t.Context()
			pool := st.Pool()
			if err := FillLaunchDesign(ctx, pool, "LEGION"); err != nil {
				t.Fatalf("fill open task launches at startup: %v", err)
			}
			team, err := ReserveImportedTaskTeam(ctx, pool, worker.Issue)
			if err != nil {
				t.Fatal(err)
			}
			process := ImportedTaskProcess{
				TaskLaunch:      claim.TaskLaunch{Issue: worker.Issue, Task: "work", Attempt: uuid.NewString(), Launch: worker.Generation},
				TaskLaunchProof: claim.TaskLaunchProof{TeamRun: team, BindingID: uuid.NewString()},
				Claim:           string(worker.Token), Session: worker.Session, Generation: worker.Generation,
			}
			if err := approveTaskDesignReconcile(ctx, pool, 5, true); err != nil {
				t.Fatal(err)
			}
			finishTaskDesignReconcileBeforeImport(t, st)
			wantTaskDesignReconcileRows(t, st, 0)

			completeTaskDesignReconcileImport(t, st, process, mode == "continuation")
			held, err := TaskDeliveryHeld(ctx, pool, process.TaskLaunch, process.TaskLaunchProof, worker.Token, worker.Generation, worker.Session)
			if err != nil || !held {
				t.Fatalf("imported task binding %s live = %t, want true: %v", process.BindingID, held, err)
			}
			wantTaskDesignApprovalOwed(t, st, process.TaskLaunch, process.TaskLaunchProof, worker, 0)
			t.Log("after approval reconciliation finished, the live imported binding committed an empty baseline and queued one due reconciliation for version 5")
		})
	}
}

func seedTaskDesignReconcile(t *testing.T) (*Store, supervise.Claim) {
	t.Helper()
	st := migratedStore(t)
	st.Pool().UseProject("LEGION")
	recordtest.Seed(t, st.Pool(), record.Issue{Key: taskReconcileTree, Tree: taskReconcileTree, Project: "LEGION",
		Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main", Title: "Worker design",
		Generation: 1, Status: "in_progress", Rank: "B"}, phase.Admitted)
	seedTaskCustodyIssue(t, st)
	worker := tmuxClaim("legion-LEGION-209-implementer")
	if _, err := st.PutClaim(t.Context(), worker); err != nil {
		t.Fatal(err)
	}
	if err := approveTaskDesignReconcile(t.Context(), st.Pool(), 4, false); err != nil {
		t.Fatal(err)
	}
	return st, worker
}

func approveTaskDesignReconcile(ctx context.Context, pool *Pool, version int, queue bool) error {
	return TransactKept(ctx, pool, "approve the worker's spec", func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		if err := records.PutGate(ctx, tx, record.DesignGate{Issue: taskReconcileTree, Step: record.DesignStepSpec, ArtifactID: taskReconcileDoc,
			LatestVersion: version, ApprovedVersion: &version, ApprovedMark: record.EventMark{Seq: int64(version)}, EverOpened: true}); err != nil {
			return err
		}
		if !queue {
			return nil
		}
		var now time.Time
		if err := tx.QueryRow(ctx, `select clock_timestamp()`).Scan(&now); err != nil {
			return err
		}
		return record.QueueDesignNews(ctx, records, tx, taskReconcileTree, now)
	})
}

func taskDesignReconcileOwed(ctx context.Context, tx pgx.Tx) ([]record.WorkerApproval, error) {
	facts, err := record.TreeNewsFacts(ctx, record.NewStore(), tx, []record.DesignStep{record.DesignStepSpec}, taskReconcileTree)
	if err != nil {
		return nil, err
	}
	if version := facts.Gates[record.DesignStepSpec].ApprovedVersion; version == nil || *version != 5 {
		return nil, fmt.Errorf("did not read committed approval version 5: %+v", facts.Gates)
	}
	return record.OwedWorkerApprovals(ctx, tx, taskReconcileTree, facts)
}

func finishTaskDesignReconcileBeforeImport(t *testing.T, st *Store) {
	t.Helper()
	wantTaskDesignReconcileRows(t, st, 1)
	if err := TransactScoped(t.Context(), st.Pool(), "finish the approval reconcile before import", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		var id int64
		var now time.Time
		if err := tx.QueryRow(ctx, `select id, clock_timestamp() from outbox where kind = 'design_changes' and issue = $1`, taskReconcileTree).Scan(&id, &now); err != nil {
			return err
		}
		records := record.NewStore()
		row, claimed, err := records.ClaimRow(ctx, tx, id, now, time.Minute)
		if err != nil {
			return err
		}
		if !claimed {
			return fmt.Errorf("approval reconcile %d was not available to claim", id)
		}
		workers, err := taskDesignReconcileOwed(ctx, tx)
		if err != nil {
			return err
		}
		if len(workers) != 0 {
			return fmt.Errorf("approval reconcile saw workers before their live launch was imported: %+v", workers)
		}
		return records.FinishLeasedOutbox(ctx, tx, row.ID, row.LeaseToken)
	}); err != nil {
		t.Fatal(err)
	}
}

func wantTaskDesignReconcileRows(t *testing.T, st *Store, want int) {
	t.Helper()
	var total, due int
	err := st.Pool().QueryRow(t.Context(), `select count(*), count(*) filter (where issue = $1 and next_at <= now()
		and (lease_until is null or lease_until <= now())) from outbox where kind = 'design_changes'`, taskReconcileTree).Scan(&total, &due)
	if err != nil || total != want || due != want {
		t.Fatalf("design_changes rows = %d total, %d due for %s, want %d of each: %v", total, due, taskReconcileTree, want, err)
	}
}

func wantTaskDesignApprovalOwed(t *testing.T, st *Store, launch claim.TaskLaunch, proof claim.TaskLaunchProof, worker supervise.Claim, from int) {
	t.Helper()
	var start, credit map[string]int
	var session string
	err := st.Pool().QueryRow(t.Context(), `select session, design_start_versions, design_versions
		from task_agent_launches where binding_id = $1::uuid`, proof.BindingID).Scan(&session, &start, &credit)
	want := map[string]int{}
	if from != 0 {
		want["spec:worker-design-spec"] = from
	}
	if err != nil || session != worker.Session || start == nil || credit == nil || !maps.Equal(start, want) || !maps.Equal(credit, want) {
		t.Fatalf("committed binding %s has session %q, start %v, credit %v, want %q with start and credit %v: %v",
			proof.BindingID, session, start, credit, worker.Session, want, err)
	}
	wantTaskDesignReconcileRows(t, st, 1)
	var workers []record.WorkerApproval
	if err := ReadScoped(t.Context(), st.Pool(), "read the committed worker approval", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		workers, err = taskDesignReconcileOwed(ctx, tx)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(workers) != 1 || workers[0].TaskLaunch != launch || workers[0].TaskLaunchProof != proof ||
		workers[0].Claim != worker.Token || workers[0].Session != worker.Session || !workers[0].Open || len(workers[0].Items) != 1 {
		t.Fatalf("owed worker approvals = %+v, want one for exact launch %+v binding %+v and session %q", workers, launch, proof, worker.Session)
	}
	item := workers[0].Items[0]
	if item.Step != record.DesignStepSpec || item.ArtifactID != taskReconcileDoc || item.To != 5 ||
		(from == 0 && item.From != nil) || (from != 0 && (item.From == nil || *item.From != from)) {
		t.Fatalf("owed item = %+v, want %s version 5 from %d (zero means unknown)", item, taskReconcileDoc, from)
	}
}

func completeTaskDesignReconcileImport(t *testing.T, st *Store, process ImportedTaskProcess, continuation bool) {
	t.Helper()
	ctx, issue := t.Context(), process.Issue
	pool := st.Pool()
	importID, planID := uuid.NewString(), uuid.NewString()
	const tasks = `[{"id":"work","legacy_task":"work","legacy_place":1,"generation":1,"role":"implementer","type":"implementation"}]`
	run := LegacyTaskRun{Generation: 1, Task: "work", Kind: "step", Place: 1, Starts: 1, Entry: 1, Claim: process.Claim, Role: "implementer", State: "open"}
	run.Record.ID, run.Record.Session = process.Attempt, process.Session
	legacy, err := json.Marshal(LegacyTaskSource{Runs: []LegacyTaskRun{run}, Claims: []LegacyTaskClaim{{Token: process.Claim,
		Session: process.Session, Generation: process.Generation, Role: "implementer", State: "idle", ServingGeneration: 1}}})
	if err != nil {
		t.Fatal(err)
	}
	attempt := fmt.Sprintf(`{"id":%q,"task":"work","team_run":%q,"current":true,"launches":[{"number":%d,"session":%q,"agent_key":%q,"binding_id":%q,"retired":false}]}`,
		process.Attempt, process.TeamRun, process.Launch, process.Session, process.Claim, process.BindingID)
	importLegacy, attempts := legacy, attempt
	processes := []ImportedTaskProcess{process}
	if continuation {
		importLegacy, attempts, processes = json.RawMessage(`{}`), "", nil
	}
	if _, err := pool.Exec(ctx, `insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy)
		values ($1, 'LEGION', $2::uuid, 1, $3::jsonb, $4::jsonb)`, issue, importID, tasks, importLegacy); err != nil {
		t.Fatal(err)
	}
	stage, err := ReadTaskWorkflowImport(ctx, pool, issue)
	if err != nil {
		t.Fatal(err)
	}
	payload := fmt.Appendf(nil, `{"import_id":%q,"team_run":%q,"plan":{"id":%q,"generation":1,"tasks":[{"id":"work","role":"implementer","type":"implementation"}]},"attempts":[%s]}`,
		importID, process.TeamRun, planID, attempts)
	if _, err := KeepTaskWorkflowImport(ctx, pool, issue, stage, payload); err != nil {
		t.Fatal(err)
	}
	receipt := fmt.Appendf(nil, `{"import_id":%q,"plan_id":%q}`, importID, planID)
	if err := CompleteTaskWorkflowImport(ctx, pool, issue, importID, receipt, processes); err != nil {
		t.Fatal(err)
	}
	if continuation {
		wantTaskDesignReconcileRows(t, st, 0)
		if _, err := pool.Exec(ctx, `insert into task_workflow_continuations (issue, run, legacy) values ($1, $2::uuid, $3::jsonb)`, issue, process.Attempt, legacy); err != nil {
			t.Fatal(err)
		}
		stage, err = ReadTaskWorkflowImport(ctx, pool, issue)
		if err != nil || !stage.Imported || stage.PendingRun != process.Attempt {
			t.Fatalf("staged continuation for attempt %s = %+v: %v", process.Attempt, stage, err)
		}
		request := fmt.Appendf(nil, `{"import_id":%q,"plan_id":%q,"generation":1,"start":1,"attempt":%s}`, importID, planID, attempt)
		stage.PendingRequest, err = KeepTaskContinuation(ctx, pool, issue, stage, request)
		if err != nil {
			t.Fatal(err)
		}
		receipt = fmt.Appendf(nil, `{"import_id":%q,"plan_id":%q,"run":%q}`, importID, planID, process.Attempt)
		if err := CompleteTaskContinuation(ctx, pool, issue, stage, &process, receipt); err != nil {
			t.Fatal(err)
		}
	}
	stage, err = ReadTaskWorkflowImport(ctx, pool, issue)
	if err != nil || !stage.Imported || stage.PendingRun != "" {
		t.Fatalf("settled import for attempt %s = %+v: %v", process.Attempt, stage, err)
	}
}
