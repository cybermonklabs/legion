//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	coredaemon "github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestTaskStateOutboxToRealDispatch(t *testing.T) {
	rig := newDispatchBrokerRig(t, 15*time.Minute)
	ctx := t.Context()
	issue := rig.pDaemon
	subject, _ := rig.daemonSubject()
	client, transport := rig.daemonClient(subject)
	pool := isolatedOutboxPool(t)
	oldRecords := record.NewStore()
	if err := client.PutPlan(ctx, issue, "6569c6db-c4c0-54f8-a2a5-b8e4054ba539", dispatch.PlanWrite{
		Generation: 1, Source: "default", Tasks: []dispatch.PlanTask{
			{ID: "default", Steps: []string{"implementer"}}, {ID: "side", Steps: []string{"reviewer"}},
		},
	}); err != nil {
		t.Fatal(err)
	}
	readRevision := func(key string, want int, await bool) {
		t.Helper()
		var reply struct {
			TaskStateRevision *int `json:"task_state_revision"`
			RunsRevision      int  `json:"runs_revision"`
		}
		read := func() bool {
			rig.call(http.MethodGet, "/api/v1/issues/"+key+"/legion", true, nil, http.StatusOK, &reply)
			if reply.TaskStateRevision == nil || reply.RunsRevision != 0 {
				t.Fatalf("%s: task revision %v and runs revision %d, want a task revision and no runs", key, reply.TaskStateRevision, reply.RunsRevision)
			}
			return *reply.TaskStateRevision == want
		}
		if await {
			testwait.WithinPolling(t, 10*time.Second, 100*time.Millisecond, key+" task state revision", read)
		} else if !read() {
			t.Fatalf("%s: task state revision = %d, want %d", key, *reply.TaskStateRevision, want)
		}
		t.Logf("%s: task_state_revision=%d runs_revision=%d", key, *reply.TaskStateRevision, reply.RunsRevision)
	}
	write := func(change func(context.Context, pgx.Tx) error, want int) {
		t.Helper()
		if err := store.Transact(ctx, pool, change); err != nil {
			t.Fatal(err)
		}
		readRevision(issue, want, true)
	}
	readRevision(issue, 0, false)
	var main, side record.TaskID
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		root := runningRoot(issue, phase.Implementing)
		if err := oldRecords.PutStanding(ctx, tx, root, record.PhaseCopy{Phase: root.Phase}); err != nil {
			return err
		}
		v := record.PlanVersion{Issue: issue, Generation: 1, Source: record.PlanSourceDefault, GivenAt: time.Now()}
		if err := oldRecords.PutPlan(ctx, tx, v, []record.PlanTask{
			{Issue: issue, Generation: 1, Task: "default", State: record.TaskWaiting},
			{Issue: issue, Generation: 1, Task: "side", State: record.TaskWaiting},
		}, nil); err != nil {
			return err
		}
		plan, err := oldRecords.Plan(ctx, tx, issue, 1)
		if err != nil {
			return err
		}
		a, _ := plan.TaskOf("default")
		b, _ := plan.TaskOf("side")
		main, side = a.ID, b.ID
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	project, err := claim.ProjectToken(rigP)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{Project: rigP, DispatchURL: rig.url, DispatchTokenBroker: true, StateDir: t.TempDir(), AdmissionCap: 1,
		Projects: map[string]config.Project{rigP: {}}}
	tokens := loginTokens{appauth.Implement: "legion-implementer[bot]", appauth.Review: "legion-reviewer[bot]"}
	var logs syncBuffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("daemon boot and outbox log:\n%s", logs.String())
		}
	})
	w, err := openWorkflow(ctx, cfg, st, project, transport, nil, newRepositories(cfg.Project, cfg.RepositoryRenames),
		appauth.NewInstalled(), logger, tokens, repositoriesGitHub(t), nil, "", time.Now, nil, nil, ownActs{}, coredaemon.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(w.stop)
	var pending int
	if err := pool.QueryRow(ctx, `select count(*) from outbox where kind = 'task_states' and issue = $1`, issue).Scan(&pending); err != nil || pending != 1 {
		t.Fatalf("boot queued %d task-state snapshots for %s, want 1: %v", pending, issue, err)
	}
	runner := w.newOutbox(nil, nil, nil, w.gatedSteps, false)
	// Only the first sweep can find the boot row; the later writes need the
	// production commit hook to wake the board lane.
	runner.sweepEvery = time.Hour
	w.outboxWake.Store(runner)
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		runner.Run(pg.Worker(runCtx, pg.ClassSupervise))
	}()
	t.Cleanup(func() { cancel(); <-done })
	readRevision(issue, 1, true)
	for i, state := range []record.TaskState{record.TaskRunning, record.TaskPassed, record.TaskDone} {
		write(func(ctx context.Context, tx pgx.Tx) error {
			return w.records.MoveTask(ctx, tx, main, record.TaskPlace{}, state)
		}, i+2)
	}
	write(func(ctx context.Context, tx pgx.Tx) error {
		return w.records.StopTask(ctx, tx, side, "work stopped by its owner")
	}, 5)
	old := json.RawMessage(`[{"task_id":"default","state":"running"}]`)
	if err := client.PutTaskStates(ctx, issue, 1, 1, old); err != nil {
		t.Fatalf("replay an older snapshot: %v", err)
	}
	readRevision(issue, 5, false)
	readRevision(rig.qIssue, 0, false)
	architect := rig.registeredRole("architect")
	token, err := claim.NewToken(project, rig.qIssue, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.PutRoleHolders(ctx, rig.qIssue, []dispatch.RoleHolder{{Role: "architect", Session: architect.session, Claim: string(token)}}); err != nil {
		t.Fatalf("record the other project's claim: %v", err)
	}
	if err := client.PutTaskStates(ctx, rig.qIssue, 1, 1, old); err != nil {
		t.Fatalf("publish to a different project's issue: %v", err)
	}
	readRevision(rig.qIssue, 1, false)
}
