package daemon

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	coredaemon "github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestAReconcileTimerKeepsRunningWithoutWakingTheController(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	// The daemon's own path: `legion controller start` mints the capability and its session
	// registers with it, both under the project token (api/controller.go).
	st, err := store.Open(context.Background(), pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	defer st.Close()
	token, err := claim.ProjectToken("CAPTURE")
	if err != nil {
		t.Fatal(err)
	}
	generation, err := st.MintController(context.Background(), token, []byte("capability"))
	if err != nil {
		t.Fatalf("mint the controller capability: %v", err)
	}
	if ok, err := st.RegisterController(context.Background(), token, generation, "ses-controller", []byte("secret"), time.Now(), 0); err != nil || !ok {
		t.Fatalf("register the controller = %t, %v", ok, err)
	}
	engine := workflow.New(record.NewStore(), workflow.Config{Project: "CAPTURE", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
	admission := admit.New(record.NewStore(), engine, 1, "CAPTURE", log)
	w := &workflowRuntime{
		pool: pool, records: tickRecords(), admission: admission, handlers: []intake.Handler{engine, admission},
		dispatchProject: "CAPTURE", bootID: "test-boot", log: log, controllerWake: 10 * time.Millisecond,
	}
	ticks := func() (rows int, issue string) {
		t.Helper()
		if err := pool.QueryRow(context.Background(), `select count(*), coalesce(min(issue), '') from outbox
			where kind = $1 and payload->>'kind' = 'tick'`, string(record.OutboxKindControllerNotice)).Scan(&rows, &issue); err != nil {
			t.Fatalf("read the tick notices: %v", err)
		}
		return rows, issue
	}
	processed := func() (n int) {
		t.Helper()
		if err := pool.QueryRow(context.Background(), `select count(*) from processed_events where event_id like 'reconcile-tick:CAPTURE:test-boot:%'`).Scan(&n); err != nil {
			t.Fatalf("read the processed ticks: %v", err)
		}
		return n
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { w.tickReconcile(ctx); close(done) }()
	testwait.Eventually(t, "three ticks applied", func() bool { return processed() >= 3 })
	cancel()
	<-done
	if rows, issue := ticks(); rows != 0 {
		t.Fatalf("tick notices = %d on %q; want none", rows, issue)
	}
}

// A daemon that restarts more often than the interval must still reconcile.
func TestTheReconcileTickComesShortlyAfterTheRuntimeStarts(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	engine := workflow.New(record.NewStore(), workflow.Config{Project: "CAPTURE", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
	admission := admit.New(record.NewStore(), engine, 1, "CAPTURE", log)
	w := &workflowRuntime{
		pool: pool, records: tickRecords(), admission: admission, handlers: []intake.Handler{engine, admission},
		dispatchProject: "CAPTURE", bootID: "test-boot", log: log,
		controllerWake: time.Hour, controllerFirstWake: 10 * time.Millisecond,
	}
	processed := func() bool {
		var n int
		if err := pool.QueryRow(context.Background(), `select count(*) from processed_events where event_id like 'reconcile-tick:CAPTURE:test-boot:%'`).Scan(&n); err != nil {
			t.Fatalf("read the processed ticks: %v", err)
		}
		return n == 1
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { w.tickReconcile(ctx); close(done) }()
	testwait.Eventually(t, "the first tick, an hour before the interval's", processed)
	cancel()
	<-done
}

// bootedTickWorkflow opens the production workflow with a registered controller and a scratch board.
func bootedTickWorkflow(t *testing.T, pool *store.Pool) *workflowRuntime {
	t.Helper()
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	st, err := store.Open(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	registerProjectController(t, pool, "CAPTURE")
	board := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if servedBootCall(t, w, r, "CAPTURE") {
			return
		}
		// Nothing waits on anything here, so the turn reads no issue from Dispatch at all
		// (observeWaitedOn); a read that does arrive is answered as a board that serves the
		// issue no longer answers, which costs the tick nothing.
		http.Error(w, "not found", http.StatusNotFound)
	}))
	t.Cleanup(board.Close)
	cfg := config.Config{
		Project: "CAPTURE", DispatchURL: board.URL, AdmissionCap: 1, WorkerSilence: 30 * time.Minute,
		WorkerBackground: 4 * time.Hour, Projects: map[string]config.Project{"CAPTURE": {}},
	}
	tokens := loginTokens{appauth.Implement: "legion-implementer[bot]", appauth.Review: "legion-reviewer[bot]"}
	w, err := openWorkflow(ctx, cfg, st, stateTestRun, "project-id", dispatch.BearerTransport("dispatch-token", nil), nil,
		newRepositories(cfg.Project, cfg.RepositoryRenames), appauth.NewInstalled(), log, tokens, repositoriesGitHub(t), nil, "", time.Now, nil, nil, ownActs{}, coredaemon.Limits{})
	if err != nil {
		t.Fatalf("open the workflow: %v", err)
	}
	w.bootID = "test-boot"
	return w
}

// seedSilentPhaseWorker records key as a running root of this project in implementing, holding
// an admission slot with its tree lifecycle open under the workflow, as promotion leaves a root
// it admitted, with its implementer's claim up and between turns (supervise.StateReady) holding
// no task, and the moment its agent last stepped. That is every term of the rule the tick reads
// (workflow.SilentPhaseWorker) with a step old enough to answer it.
//
// The turn the step was taken in started ten minutes before the step itself, so the claim holds
// both the columns the rule reads one moment from (record.RoleClaim.Step,
// supervise.StepRecord.LastStep).
func seedSilentPhaseWorker(t *testing.T, pool *store.Pool, key string, lastStep time.Time) {
	t.Helper()
	ctx := context.Background()
	seedTickIssue(t, pool, record.Issue{
		Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "CAPTURE",
		Title: key, Tree: key, Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "A",
		HandedOver: true, LastDispatchSeq: 1,
	})
	project, err := claim.ProjectToken("CAPTURE")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Transact(pg.InClass(ctx, pg.ClassFacts), pool, func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		if _, err := records.OpenTreeLifecycle(ctx, tx, project, key, treelifecycle.AuthorityWorkflow); err != nil {
			return err
		}
		return records.PutSlot(ctx, tx, record.Slot{Issue: key, Index: 0, AdmittedAt: time.Now()})
	}); err != nil {
		t.Fatalf("record the admission slot and the tree lifecycle of %s: %v", key, err)
	}
	token, err := claim.NewToken(project, key, claim.RoleImplementer)
	if err != nil {
		t.Fatalf("claim token of the implementer of %s: %v", key, err)
	}
	if _, err := pool.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, serving_generation, last_start_row, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, 'CAPTURE', $2, $2, 'implementer', 1, 'ses-implementer', '', $3, 1, 0, 0, 0, 0, 0)`,
		string(token), key, string(supervise.StateReady)); err != nil {
		t.Fatalf("record the implementer claim of %s: %v", key, err)
	}
	if _, err := pool.Exec(ctx, `update claims set step_at = $2, turn_started_at = $3 where token = $1`,
		string(token), lastStep, lastStep.Add(-10*time.Minute)); err != nil {
		t.Fatalf("record the last step of the claim %s: %v", token, err)
	}
}
