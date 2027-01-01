package daemon

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/prompts"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelifecycle"
)

func TestAnOriginalTaskDispatchShowsNotReadyIsRefusedBeforeAnyGitHubRead(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	team, run := seedOutsideTaskQueueTeam(t, r)
	var takes atomic.Int32
	queue, _ := outsideTaskQueueFixture(t, r, team, run, r.cfg.Project, false, func(w http.ResponseWriter, req *http.Request) bool {
		if req.Method != http.MethodPost || !strings.HasSuffix(req.URL.Path, "/take") {
			return false
		}
		takes.Add(1)
		w.WriteHeader(http.StatusConflict)
		return true
	})
	github := newExchangeRecorder(t, nil)
	github.forward(t, blockersGitHub(t))
	queue.work.defaultBranches = newDefaultBranches(roleTokens{}, nil, github.url, defaultBranchTTL, time.Now)
	cfg := r.cfg
	cfg.Runtime.Name = "kubernetes"
	capability := (&supervision{cfg: cfg, log: quietLogger()}).proveOutsideTaskCapability(queue.work)
	ctx := t.Context()
	source, err := queue.client.WorkflowSnapshot(ctx, "SOURCE-102")
	if err != nil {
		t.Fatal(err)
	}
	for i := range source.Plan.Tasks {
		source.Plan.Tasks[i].Role = "fuzzer"
	}
	source.Tasks[0].Ready = false
	_, err = queue.takeOutsideTask(ctx, team, run, "session-authenticated-architect", source, "other", capability, ctx.Err)
	var reserved int
	if err := r.st.Pool().QueryRow(ctx, `select count(*) from task_take_requests where issue = 'SOURCE-102'`).Scan(&reserved); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(err, store.ErrTaskCustodyChanged) || takes.Load() != 0 || reserved != 0 || len(github.exchanges()) != 0 {
		t.Fatalf("the take of a task Dispatch shows not ready returned %v after %d take requests, %d reservations and the GitHub reads %+v; "+
			"want it refused with no take and no read of the default branch or the role", err, takes.Load(), reserved, github.exchanges())
	}

	source.Tasks[0].Ready = true
	_, err = queue.takeOutsideTask(ctx, team, run, "session-authenticated-architect", source, "other", capability, ctx.Err)
	if len(github.exchanges()) == 0 {
		t.Fatalf("the take of the task once Dispatch shows it ready returned %v and read nothing from GitHub, so the count sees no read", err)
	}
}

func TestAnOwnTaskDispatchShowsNotReadyStartsNothingAndReadsNoGitHub(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	github := newExchangeRecorder(t, nil)
	github.forward(t, blockersGitHub(t))
	branches := newDefaultBranches(roleTokens{}, nil, github.url, defaultBranchTTL, time.Now)
	roles := newRepositoryRoles(roleTokens{}, nil, github.url, branches, "LEGION", nil, time.Now, quietLogger())
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r.sup.deps.Specs = specs{stateDir: r.sup.stateDir, project: r.project, prompts: composer, roleFile: roles.read, repositoryRoles: roles.definedRoles,
		repository: func(context.Context, string) (launchRepository, error) {
			return launchRepository{Repo: ghrepo.MustParse("acme/widgets"), DefaultBranch: "main"}, nil
		}}
	if _, err := st.OpenTreeLifecycle(ctx, r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	build := dispatch.WorkflowTask{ID: "build", Role: "implementer", Repository: "acme/widgets"}
	check := dispatch.WorkflowTask{ID: "check", Role: "implementer", Repository: "acme/widgets", Needs: []string{"build"}}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true, Labeled: true, Status: "in_progress",
		Plan: &dispatch.WorkflowPlan{ID: "selected", Tasks: []dispatch.WorkflowTask{build, check}}}
	client := &taskConfirmationTestClient{acceptedRevision: 6}
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: "legion", outbox: &outbox{supervisor: r.sup}}

	waiting := dispatch.WorkflowTaskSlot{ID: "check", Key: "check", ReadinessRevision: 5}
	if err := w.launchSelectedTask(ctx, snapshot, waiting); err != nil {
		t.Fatal(err)
	}
	_, pending, err := st.PendingTaskTake(ctx, custodyTestIssue, "check")
	if err != nil {
		t.Fatal(err)
	}
	if spawns := r.rt.CallsOf("Spawn"); pending || len(spawns) != 0 || len(github.exchanges()) != 0 {
		t.Fatalf("the launch pass over a task Dispatch shows waiting on its needs reserved a take (%t), spawned %d workers and read "+
			"%+v from GitHub; want no take, no start and no read of the default branch or the role file", pending, len(spawns), github.exchanges())
	}

	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "build", 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	client.team = take.TeamRun
	snapshot.Attempts = []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: "build", TeamRun: take.TeamRun, PlanID: "selected",
		Current: true, Definition: build}}
	ready := dispatch.WorkflowTaskSlot{ID: "build", Key: "build", TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
	if err := w.launchSelectedTask(ctx, snapshot, ready); err != nil {
		t.Fatal(err)
	}
	if spawns := r.rt.CallsOf("Spawn"); len(spawns) != 1 || len(github.exchanges()) == 0 {
		t.Fatalf("the launch of the task Dispatch shows ready spawned %d workers after the GitHub reads %+v; want one worker "+
			"and its role file read, so the count sees the launch's reads", len(spawns), github.exchanges())
	}
}
