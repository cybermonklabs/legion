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

	"github.com/cybermonklabs/legion/packages/daemon/internal/admit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/appauth"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelifecycle"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

func TestTheControllerTickQueuesOneWakeWhileASlotIsFree(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	st, err := testpg.OpenStore(context.Background(), pool.Config().ConnString())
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
		if err := pool.QueryRow(context.Background(), `select count(*) from processed_events where event_id like 'controller-tick:CAPTURE:test-boot:%'`).Scan(&n); err != nil {
			t.Fatalf("read the processed ticks: %v", err)
		}
		return n
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { w.tickController(ctx); close(done) }()
	testwait.Eventually(t, "three ticks applied", func() bool { return processed() >= 3 })
	cancel()
	testwait.Receive(t, "the controller tick loop to return after its cancel", done)
	if rows, issue := ticks(); rows != 1 || issue != "CAPTURE" {
		t.Fatalf("tick notices = %d on %q; want one, named by the project", rows, issue)
	}
}

func TestTheControllerTickComesShortlyAfterTheRuntimeStarts(t *testing.T) {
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
		if err := pool.QueryRow(context.Background(), `select count(*) from processed_events where event_id like 'controller-tick:CAPTURE:test-boot:%'`).Scan(&n); err != nil {
			t.Fatalf("read the processed ticks: %v", err)
		}
		return n == 1
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { w.tickController(ctx); close(done) }()
	testwait.Eventually(t, "the first tick, an hour before the interval's", processed)
	cancel()
	testwait.Receive(t, "the controller tick loop to return after its cancel", done)
}

func TestControllerTickOfABootedWorkflowNamesTheSilentWorker(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	w := bootedTickWorkflow(t, pool)
	seedSilentPhaseWorker(t, pool, "CAPTURE-700", time.Now().Add(-2*time.Hour).UTC())

	w.applyControllerTick(ctx, time.Now())

	if silent := queuedTickNotice(t, pool).Silent; len(silent) != 1 {
		t.Fatalf("the tick names %#v as silent, want the one worker whose last step passed the bound the boot registered", silent)
	}
}

func TestControllerTickOfABootedWorkflowNamesTheBackgroundStalledWorker(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	w := bootedTickWorkflow(t, pool)
	seedSilentPhaseWorker(t, pool, "CAPTURE-700", time.Now().Add(-6*time.Hour).UTC())
	reported := time.Now().Add(-5 * time.Hour).UTC().Truncate(time.Microsecond)
	if _, err := pool.Exec(ctx, `update claims set activity_at = $2, activity_background = true,
		activity_background_since = $2, activity_kinds = 'async-job' where issue = $1`, "CAPTURE-700", reported); err != nil {
		t.Fatalf("record the background report of CAPTURE-700's implementer: %v", err)
	}

	w.applyControllerTick(ctx, time.Now())

	if silent := queuedTickNotice(t, pool).Silent; len(silent) != 1 || !silent[0].BackgroundSince.Equal(reported) {
		t.Fatalf("the tick names %#v as silent, want CAPTURE-700's implementer with its work running since %s: it has run past the bound the boot registered",
			silent, reported)
	}
}

func bootedTickWorkflow(t *testing.T, pool *store.Pool) *workflowRuntime {
	t.Helper()
	return bootedTickWorkflowOn(t, pool, time.Now)
}

func bootedTickWorkflowOn(t *testing.T, pool *store.Pool, clock func() time.Time) *workflowRuntime {
	t.Helper()
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	registerProjectController(t, pool, "CAPTURE")
	board := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if servedBootCall(t, w, r, "CAPTURE") {
			return
		}
		http.Error(w, "not found", http.StatusNotFound)
	}))
	t.Cleanup(board.Close)
	cfg := config.Config{
		Project: "CAPTURE", DispatchURL: board.URL, AdmissionCap: 1, WorkerSilence: 30 * time.Minute,
		WorkerBackground: 4 * time.Hour, Projects: map[string]config.Project{"CAPTURE": {}},
	}
	tokens := loginTokens{appauth.Implement: "legion-implementer[bot]", appauth.Review: "legion-reviewer[bot]"}
	w, err := openWorkflow(ctx, cfg, st, stateTestRun, "project-id", dispatch.BearerTransport("dispatch-token", nil), nil,
		newRepositories(cfg.Project, cfg.RepositoryRenames), appauth.NewInstalled(), log, tokens, repositoriesGitHub(t), nil, "", clock, nil, nil, ownActs{}, nil, func() {})
	if err != nil {
		t.Fatalf("open the workflow: %v", err)
	}
	w.bootID = "test-boot"
	return w
}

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
		if err := testpg.TakeExclusive(ctx, tx); err != nil {
			return err
		}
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

func queuedTickNotice(t *testing.T, pool *store.Pool) record.ControllerNotice {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select id, kind, issue, payload from outbox
		where kind = $1 order by id`, string(record.OutboxKindControllerNotice))
	if err != nil {
		t.Fatalf("read the controller notices: %v", err)
	}
	defer rows.Close()
	var queued []record.ControllerNotice
	for rows.Next() {
		var row record.OutboxRow
		if err := rows.Scan(&row.ID, &row.Kind, &row.Issue, &row.Payload); err != nil {
			t.Fatalf("scan a controller notice: %v", err)
		}
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			t.Fatalf("decode a controller notice: %v", err)
		}
		queued = append(queued, payload.(record.ControllerNotice))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the controller notices: %v", err)
	}
	if len(queued) != 1 || queued[0].Kind != record.TickNotice {
		t.Fatalf("the controller notices = %#v, want the one tick this pass queued", queued)
	}
	return queued[0]
}
