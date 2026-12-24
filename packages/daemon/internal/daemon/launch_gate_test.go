package daemon

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

type ownedWaitStore struct {
	*outboxClaimStore
	admitUnanswered atomic.Bool
}

func (s *ownedWaitStore) AdmitClaim(ctx context.Context, c supervise.Claim) (supervise.Claim, error) {
	if s.admitUnanswered.Load() {
		return supervise.Claim{}, fmt.Errorf("admit claim %s: %w", c.Token, context.DeadlineExceeded)
	}
	return s.outboxClaimStore.AdmitClaim(ctx, c)
}

type ownedWaitRig struct {
	t          *testing.T
	ctx        context.Context
	pool       *store.Pool
	records    record.Store
	issue      record.Issue
	store      *ownedWaitStore
	clock      *heldClock
	sup        *supervisor
	rt         *fake.Runtime
	runner     *outbox
	token      claim.Token
	machine    *supervise.Machine
	stepUnread atomic.Bool
}

func newOwnedWaitRigOn(t *testing.T, task string, wrap func(*fake.Runtime) runtime.Runtime) *ownedWaitRig {
	t.Helper()
	r := &ownedWaitRig{t: t, ctx: context.Background(), pool: isolatedOutboxPool(t), records: record.NewStore(),
		store: &ownedWaitStore{outboxClaimStore: &outboxClaimStore{}}, clock: &heldClock{at: time.Now().UTC().Truncate(time.Microsecond)}}
	r.issue = record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress"}
	putOutboxIssue(t, r.pool, r.records, r.issue)
	openTree(t, r.pool, "LEGION", r.issue.Tree)
	holdSlot(t, r.pool, r.issue.Key)
	r.token = mustClaimToken(t, r.issue.Key, claim.RoleImplementer)
	r.sup, r.rt = r.boot()
	if wrap != nil {
		r.sup.deps.Runtime = wrap(r.rt)
	}
	m, _, err := createPinnedForTest(t, r.sup, r.ctx, supervise.Claim{Token: r.token, Project: "legion", Tree: r.issue.Tree, Issue: r.issue.Key,
		Role: claim.RoleImplementer, State: supervise.StateQueued}, "")
	if err != nil {
		t.Fatalf("create the implementer claim: %v", err)
	}
	r.machine = m
	enqueueOutbox(t, r.pool, r.records, mustOutboxRow(t, r.issue.Key, record.SuperviseRequest{Op: "start", Tree: r.issue.Tree,
		Role: claim.RoleImplementer, Generation: r.issue.Generation, Phase: r.issue.Phase, Task: task}, r.clock.Now()))
	return r
}

func (r *ownedWaitRig) boot() (*supervisor, *fake.Runtime) {
	sup, rt := newOutboxSupervisor(r.t, "legion", r.t.TempDir())
	sup.deps.Store, sup.deps.Clock = r.store, r.clock
	stands := (&workflowRuntime{pool: r.pool, records: r.records}).stepStands
	sup.deps.StepStands = func(ctx context.Context, c supervise.Claim, d supervise.Delivery) (bool, error) {
		if r.stepUnread.Load() {
			return false, errors.New("read the step of LEGION-208: connection refused")
		}
		return stands(ctx, c, d)
	}
	r.runner = &outbox{log: quietLogger(), pool: r.pool, dispatchProject: "LEGION", records: r.records, supervisor: sup,
		tokens: outboxTokens{}, project: "legion", stateDir: r.t.TempDir(), now: r.clock.Now,
		acts: outboxActs{
			provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
				return workspace.Workspace{Dir: r.t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
			},
		},
	}
	return sup, rt
}

func (r *ownedWaitRig) runOutbox() {
	r.t.Helper()
	if err := r.runner.RunOnce(r.ctx); err != nil {
		r.t.Fatalf("run the outbox: %v", err)
	}
	r.machine.Wait()
}

func (r *ownedWaitRig) launches(rt *fake.Runtime) (int, []string) {
	calls := launchesOf(rt, r.token)
	methods := make([]string, 0, len(calls))
	for _, call := range calls {
		methods = append(methods, call.Method)
	}
	return len(calls), methods
}

const implementTask = "Implement LEGION-208."

type spawnHeldRuntime struct {
	*fake.Runtime
	entered, release chan struct{}
	once             sync.Once
}

func (r *spawnHeldRuntime) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	first := false
	r.once.Do(func() { first = true; close(r.entered) })
	if first {
		<-r.release
	}
	return r.Runtime.Spawn(ctx, spec)
}

// A move of the issue to backlog that commits while its claim's start is being spawned, after the
// launch gate read the issue in the workflow (supervise's gateTry), is met by the move's own end:
// the end_session row the move writes runs through the outbox behind the start and stops the
// process the start launched, so the claim is queued with no process.
//
// The negative control is to omit the end_session emission in workflow's beginLinger. The
// backlog move still commits, but the process the start launched keeps running.
func TestABacklogMoveAfterALaunchsGateReadStopsTheProcessItStarted(t *testing.T) {
	t.Parallel()
	held := &spawnHeldRuntime{entered: make(chan struct{}), release: make(chan struct{})}
	r := newOwnedWaitRigOn(t, implementTask, func(rt *fake.Runtime) runtime.Runtime {
		held.Runtime = rt
		return held
	})
	r.runner.trees = outboxTreeStore(t, r.pool)
	engine := workflow.New(r.records, workflow.Config{Project: r.issue.Project, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: r.clock.Now}, quietLogger(), workflowtest.Core)
	admission := admit.New(r.records, engine, 1, r.issue.Project, quietLogger())
	admission.UseClock(r.clock.Now)

	release := sync.OnceFunc(func() { close(held.release) })
	defer release()
	ran := make(chan error, 1)
	go func() { ran <- r.runner.RunOnce(r.ctx) }()
	select {
	case <-held.entered:
	case err := <-ran:
		t.Fatalf("the start row returned before asking the runtime to spawn: %v", err)
	case <-time.After(time.Minute):
		t.Fatal("the start row never asked the runtime for its process")
	}

	ctx, cancel := context.WithTimeout(r.ctx, time.Minute)
	defer cancel()
	move := intake.DispatchIssue{Key: r.issue.Key, Seq: 2, Type: "issue.updated", Status: "backlog",
		ResolvedRepo: r.issue.Repo, Title: r.issue.Title, Rank: "U", PersonActor: "a-person", StatusChanged: true}
	result, err := intake.ApplyFact(ctx, r.pool, "dispatch", "move-to-backlog", move, engine, admission)
	release()
	if err := <-ran; err != nil {
		t.Fatalf("run the start row: %v", err)
	}
	if err != nil || result.Refusal != nil {
		t.Fatalf("apply the backlog move: refusal %+v, error %v", result.Refusal, err)
	}
	if got := readIssue(t, r.pool, r.issue.Key); got == nil || got.Status != "backlog" || got.Phase != phase.Done {
		t.Fatalf("the move recorded %+v, want the issue in backlog at phase done", got)
	}
	r.machine.Wait()
	launched := r.machine.Claim().Locator
	if launched == nil {
		t.Fatal("the start recorded no process before its outbox lane could run the move's end")
	}

	r.runOutbox()
	if n, calls := r.launches(r.rt); n != 1 {
		t.Fatalf("the claim launched %d processes (%v), want only the start the move overlapped", n, calls)
	}
	stops := 0
	for _, call := range r.rt.CallsOf("Stop") {
		if call.Locator.Claim == r.token {
			if call.Locator.Incarnation != launched.Incarnation {
				t.Fatalf("the move stopped process %s, want the original process %s", call.Locator.Incarnation, launched.Incarnation)
			}
			stops++
		}
	}
	if got := r.machine.Claim(); got.State != supervise.StateQueued || got.Locator != nil || stops != 1 {
		t.Fatalf("after the move's end the claim is %s with process %+v after %d stops, want it queued with its process stopped once",
			got.State, got.Locator, stops)
	}
}
