//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/cipherclient"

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
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestTaskStateOutboxToRealDispatch(t *testing.T) {
	rig := newDispatchBrokerRig(t, 15*time.Minute)
	ctx := t.Context()
	issue := rig.pDaemon
	closedIssue := rig.pIssue
	const primaryPlanID = "6569c6db-c4c0-54f8-a2a5-b8e4054ba539"
	const closedPlanID = "13525248-011f-5891-ab3c-e4a4dd11516b"
	subject, _ := rig.daemonSubject()
	client, transport := rig.daemonClient(subject)
	var openWrites, closedWrites atomic.Int32
	var loseReply atomic.Bool
	openSnapshotPath := "/api/v2/issues/" + issue + "/task-state-set"
	counted := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.Method == http.MethodPut {
			switch req.URL.Path {
			case openSnapshotPath:
				openWrites.Add(1)
			case "/api/v2/issues/" + closedIssue + "/task-state-set":
				closedWrites.Add(1)
			}
		}
		response, err := transport.RoundTrip(req)
		if err == nil && response.StatusCode == http.StatusOK && req.Method == http.MethodPut &&
			req.URL.Path == openSnapshotPath && loseReply.Swap(false) {
			_ = response.Body.Close()
			return nil, errors.New("test lost the task-state acknowledgement")
		}
		return response, err
	})
	pool := isolatedOutboxPool(t)
	oldRecords := record.NewStore()
	rig.call(http.MethodPatch, "/api/v1/issues/"+issue, true, map[string]any{"labels_add": []string{"legion"}}, http.StatusOK, nil)
	if err := client.PutPlan(ctx, issue, primaryPlanID, dispatch.PlanWrite{
		Generation: 1, Source: "default", Tasks: []dispatch.PlanTask{
			{ID: "default", Steps: []string{"implementer"}}, {ID: "side", Steps: []string{"reviewer"}},
		},
	}); err != nil {
		t.Fatal(err)
	}
	rig.call(http.MethodPatch, "/api/v1/issues/"+closedIssue, true,
		map[string]any{"labels_add": []string{"legion"}, "status": "done"}, http.StatusOK, nil)
	if err := client.PutPlan(ctx, closedIssue, closedPlanID, dispatch.PlanWrite{
		Generation: 1, Source: "default", Tasks: []dispatch.PlanTask{{ID: "default", Steps: []string{"implementer"}}},
	}); err != nil {
		t.Fatal(err)
	}
	reader := rig.registeredRole("architect")
	cli := os.Getenv("LEGION_TEST_ITEMS_CLI")
	if cli == "" {
		cli = filepath.Join(rig.root, "packages", "envoy-client", "bin", "dispatch.ts")
	}
	readItem := func(key, planID, id, want string, revision int) {
		t.Helper()
		command := exec.CommandContext(ctx, rig.bun, cli, "items", "--issue", key)
		command.Dir, command.Env = reader.home, rig.environment(reader, "")
		output, err := command.CombinedOutput()
		if err != nil {
			t.Fatalf("dispatch items --issue %s: %v\n%s", key, err, output)
		}
		var view struct {
			Items []struct {
				ID       string `json:"item_id"`
				Kind     string `json:"kind"`
				State    string `json:"task_state"`
				Revision int    `json:"revision"`
			} `json:"items"`
		}
		if err := json.Unmarshal(output, &view); err != nil {
			t.Fatalf("decode dispatch items: %v\n%s", err, output)
		}
		itemID := planID + "/" + id
		for _, item := range view.Items {
			if item.ID == itemID && item.Kind == "legion" && item.State == want && item.Revision == revision {
				t.Logf("dispatch items --issue %s: task %s state=%s revision=%d", key, id, item.State, item.Revision)
				return
			}
		}
		t.Fatalf("dispatch items --issue %s: want %s with state=%s revision=%d, got %s", key, itemID, want, revision, output)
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
	readRevision(closedIssue, 0, false)
	seedLegacy := func(ctx context.Context, tx pgx.Tx, key string, ph phase.Phase, observed string, state record.TaskState) error {
		root := runningRoot(key, ph)
		root.DispatchStatus = observed
		if err := oldRecords.PutStanding(ctx, tx, root, record.PhaseCopy{Phase: root.Phase}); err != nil {
			return err
		}
		return oldRecords.PutPlan(ctx, tx, record.PlanVersion{Issue: key, Generation: 1, Source: record.PlanSourceDefault, GivenAt: time.Now()},
			[]record.PlanTask{{Issue: key, Generation: 1, Task: "default", State: state}}, nil)
	}
	var main, side record.TaskID
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := seedLegacy(ctx, tx, closedIssue, phase.Done, "done", record.TaskDone); err != nil {
			return err
		}
		root := runningRoot(issue, phase.Implementing)
		if err := oldRecords.PutStanding(ctx, tx, root, record.PhaseCopy{Phase: root.Phase}); err != nil {
			return err
		}
		v := record.PlanVersion{Issue: issue, Generation: 1, Source: record.PlanSourceDefault, GivenAt: time.Now()}
		if err := oldRecords.PutPlan(ctx, tx, v, []record.PlanTask{
			{Issue: issue, Generation: 1, Task: "default", State: record.TaskWaiting},
			{Issue: issue, Generation: 1, Task: "side", State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}},
		}, []record.PlanStep{
			{Issue: issue, Generation: 1, Task: "default", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"},
			{Issue: issue, Generation: 1, Task: "side", Position: 1, Role: "reviewer", Type: "review", Agent: "reviewer"},
		}); err != nil {
			return err
		}
		plan, err := oldRecords.Plan(ctx, tx, issue, 1)
		if err != nil {
			return err
		}
		a, _ := plan.TaskOf("default")
		b, _ := plan.TaskOf("side")
		main, side = a.ID, b.ID
		return oldRecords.MarkRunStarted(ctx, tx, issue, 1, issue, time.Now(), true)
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
	boot := func() *workflowRuntime {
		t.Helper()
		w, err := openWorkflow(ctx, cfg, st, project, counted, nil, newRepositories(cfg.Project, cfg.RepositoryRenames),
			appauth.NewInstalled(), logger, tokens, repositoriesGitHub(t), nil, "", time.Now, nil, nil, ownActs{}, coredaemon.Limits{})
		if err != nil {
			t.Fatal(err)
		}
		return w
	}
	w := boot()
	stopWorkflow := sync.OnceFunc(w.stop)
	t.Cleanup(stopWorkflow)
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
	stopRunner := sync.OnceFunc(func() { cancel(); <-done })
	t.Cleanup(stopRunner)
	readRevision(issue, 1, true)
	readItem(issue, primaryPlanID, "default", "waiting", 1)
	readRevision(closedIssue, 1, true)
	readItem(closedIssue, closedPlanID, "default", "done", 1)
	place := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
	worker, err := claim.NewToken(project, issue, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	var run record.Run
	write(func(ctx context.Context, tx pgx.Tx) error {
		if err := w.records.MoveTask(ctx, tx, main, place, record.TaskRunning); err != nil {
			return err
		}
		at := time.Now()
		var err error
		run, err = w.records.StartRun(ctx, tx, main, place, record.RunStart{
			Claim: worker, StartedAt: at, Entry: record.RunEntry{Entry: 1, Task: "Implement the task"},
			Record: func(ref record.StepRef) record.StepRecord {
				return record.StepRecord{ID: "f4095ca2-4381-5dad-81e0-6d89192a4a57", Task: ref.Task().String(),
					Step: 1, Kind: record.PlaceStep, Role: "implementer", Agent: string(worker), Generation: 1, StartedAt: &at}
			},
		})
		return err
	}, 2)
	readItem(issue, primaryPlanID, "default", "running", 2)
	head := strings.Repeat("a", 40)
	write(func(ctx context.Context, tx pgx.Tx) error {
		if _, _, err := w.records.EndRun(ctx, tx, run.Ref, head); err != nil {
			return err
		}
		if err := w.records.SetPassedHead(ctx, tx, issue, 1, "default", head); err != nil {
			return err
		}
		if err := w.records.SetJoinedHeads(ctx, tx, issue, 1, "default", head, nil); err != nil {
			return err
		}
		return w.records.MoveTask(ctx, tx, main, place, record.TaskPassed)
	}, 3)
	readItem(issue, primaryPlanID, "default", "passed", 3)
	stepCount := func() int {
		t.Helper()
		var count int
		if err := pool.QueryRow(ctx, `select count(*) from step_starts where issue = $1 and task = 'default'`, issue).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	if count := stepCount(); count != 1 {
		t.Fatalf("durable step runs before attestation = %d, want 1", count)
	}
	// Drive the workflow's real attestation handler with the ancestry read
	// result for the completed run. The workflow, not this fixture, moves it to done.
	result, err := intake.ApplyFact(ctx, w.pool, "outbox", "verify-selected-head", intake.TaskJoined{
		Issue: issue, Generation: 1, Task: "default", Branch: claim.IssueBranch(issue),
		Head: head, Inputs: map[string]string{record.HeadReadKey("default"): head},
		ReadAttestations: true, AttestationPosition: 1, AttestationEntry: run.Entry.Entry,
	}, w.handlers...)
	if err != nil || result.Refusal != nil {
		t.Fatalf("apply the stored run's attestation: %+v, %v", result.Refusal, err)
	}
	readRevision(issue, 4, true)
	readItem(issue, primaryPlanID, "default", "done", 4)
	if count := stepCount(); count != 1 {
		t.Fatalf("durable step runs after attestation = %d, want 1", count)
	}
	write(func(ctx context.Context, tx pgx.Tx) error {
		return w.records.StopTask(ctx, tx, side, "work stopped by its owner")
	}, 5)
	readItem(issue, primaryPlanID, "side", "stopped", 5)
	old := json.RawMessage(`[{"task_id":"default","state":"running"}]`)
	if exact, err := client.PutTaskStates(ctx, issue, 1, 1, old); err != nil || exact {
		t.Fatalf("replay an older snapshot: exact=%t, %v", exact, err)
	}
	readRevision(issue, 5, false)
	readItem(issue, primaryPlanID, "default", "done", 5)
	readItem(issue, primaryPlanID, "side", "stopped", 5)
	readRevision(rig.qIssue, 0, false)
	architect := rig.registeredRole("cross-project-architect")
	token, err := claim.NewToken(project, rig.qIssue, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.PutRoleHolders(ctx, rig.qIssue, []dispatch.RoleHolder{{Role: "architect", Session: architect.session, Claim: string(token)}}); err != nil {
		t.Fatalf("record the other project's claim: %v", err)
	}
	if exact, err := client.PutTaskStates(ctx, rig.qIssue, 1, 1, old); err != nil || !exact {
		t.Fatalf("publish to a different project's issue: exact=%t, %v", exact, err)
	}
	readRevision(rig.qIssue, 1, false)
	source, err := cipherclient.MachineIdentity(getenvOf(map[string]string{
		cipherclient.IdentityVar: cipherclient.IdentityKubernetes, cipherclient.MachineTokenFileVar: reader.subject,
	}))
	if err != nil {
		t.Fatal(err)
	}
	roleCredential, err := cipherclient.New(cipherclient.Config{
		BrokerURL: cipheraddr.New(rig.broker.URL), Key: reader.key, Subject: source, Session: reader.session,
		NoLauncherCredential: true, HTTP: cipherclient.HTTPClient(),
	})
	if err != nil {
		t.Fatal(err)
	}
	roleClient := dispatch.New(rig.url, cipherclient.NewTokenTransport(roleCredential, http.DefaultTransport))
	_, err = roleClient.PutTaskStates(ctx, issue, 1, 100, old)
	var refusal *dispatch.Error
	if !errors.As(err, &refusal) || refusal.Status != http.StatusForbidden || refusal.Code != "STEP_WRITER" {
		t.Fatalf("architect task-state write = %v, want 403 STEP_WRITER", err)
	}
	t.Logf("architect task-state write: %d %s", refusal.Status, refusal.Code)
	readItem(issue, primaryPlanID, "default", "done", 5)

	testwait.WithinPolling(t, 10*time.Second, 100*time.Millisecond, "open and closed snapshots settled", func() bool {
		var pending int
		if err := pool.QueryRow(ctx, `select count(*) from outbox where kind = 'task_states' and issue = any($1)`,
			[]string{issue, closedIssue}).Scan(&pending); err != nil {
			t.Fatal(err)
		}
		return pending == 0
	})
	if got := closedWrites.Load(); got != 1 {
		t.Fatalf("the first boot sent %d snapshots for the historical closed issue, want one", got)
	}
	stopRunner()
	stopWorkflow()
	coldIssue := rig.createIssue(rigP, "An unsent open snapshot", "")
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return seedLegacy(ctx, tx, coldIssue, phase.Implementing, "in_progress", record.TaskWaiting)
	}); err != nil {
		t.Fatal(err)
	}
	readRevision(coldIssue, 0, false)
	previousOpenWrites := openWrites.Load()
	rebooted := boot()
	stopRebooted := sync.OnceFunc(rebooted.stop)
	t.Cleanup(stopRebooted)
	if err := rebooted.newOutbox(nil, nil, nil, rebooted.gatedSteps, false).RunOnce(pg.Worker(ctx, pg.ClassSupervise)); err != nil {
		t.Fatal(err)
	}
	readRevision(coldIssue, 1, false)
	readRevision(closedIssue, 1, false)
	readRevision(issue, 5, false)
	if c, o := closedWrites.Load(), openWrites.Load(); c != 1 || o != previousOpenWrites {
		t.Fatalf("the second boot sent %d closed and %d unchanged open snapshots, want neither", c-1, o-previousOpenWrites)
	}
	t.Log("the first boot published the historical closed issue; the second published only the unsent open issue")

	// Let Dispatch apply a task change without the daemon seeing its reply.
	// An old daemon then restores the prior local state without publishing it.
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return rebooted.records.MoveTask(ctx, tx, side, record.TaskPlace{}, record.TaskRunning)
	}); err != nil {
		t.Fatal(err)
	}
	loseReply.Store(true)
	if err := rebooted.newOutbox(nil, nil, nil, rebooted.gatedSteps, false).RunOnce(pg.Worker(ctx, pg.ClassSupervise)); err != nil {
		t.Fatal(err)
	}
	readItem(issue, primaryPlanID, "side", "running", 6)
	var pendingState string
	if err := pool.QueryRow(ctx, `select payload->'tasks'->1->>'state' from outbox
		where issue = $1 and kind = 'task_states'`, issue).Scan(&pendingState); err != nil || pendingState != "running" {
		t.Fatalf("the unacknowledged running state must stay pending: state=%q, err=%v", pendingState, err)
	}
	stopRebooted()
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return oldRecords.StopTask(ctx, tx, side, "an older daemon restored the stop")
	}); err != nil {
		t.Fatal(err)
	}
	upgraded := boot()
	t.Cleanup(upgraded.stop)
	if err := upgraded.newOutbox(nil, nil, nil, upgraded.gatedSteps, false).RunOnce(pg.Worker(ctx, pg.ClassSupervise)); err != nil {
		t.Fatal(err)
	}
	readItem(issue, primaryPlanID, "side", "stopped", 7)
}
