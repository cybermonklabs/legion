package daemon

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// podFacts is what the fake runtime's issue pod was built without: lacks names each lacked role
// or slot with the uid of the pod (runtime.IssuePodRoles), made is the contract the issue's live pod
// records its maker at, with that pod's uid, read against this daemon's contracts as the Sandbox
// runtime reads it (runtime.IssuePodMergedHeads, runtime.IssuePodReviewCommits, sandboxContracts,
// sandbox.Contracts.BelowMergedHeads, sandbox.Contracts.ReviewRolesGap), and slotsDrift, where a
// test sets it, is the pod's drift from the slots the issue's plan names (runtime.PlanSlotsDrift);
// nil answers nothing, which every sweep test that sets no slots reads. The zero value is a pod
// built with every role and by this daemon: a made that names no pod lacks nothing.
type podFacts struct {
	lacks      map[claim.Role]string
	made       sandbox.PodContract
	slotsDrift func(issue, podUID string) (runtime.DriftReasons, error)
}

// over is the runtime rt answering f (podRolesRuntime), and rt itself where f names no lacked role,
// no pod a contract records and no plan-slot drift. newPodUpdateRigWith and the rig's restart both
// read it, so the two build the sweep's runtime the one way.
func (f podFacts) over(rt *fake.Runtime) runtime.Runtime {
	if f.lacks == nil && f.made.Pod == "" && f.slotsDrift == nil {
		return rt
	}
	return podRolesRuntime{Runtime: rt, podFacts: f}
}

// podRolesRuntime is the fake runtime with an issue pod built before some roles of the
// deployment, before a slot of its plan or below the workspace-merged-heads entry, as its podFacts
// say.
type podRolesRuntime struct {
	*fake.Runtime
	podFacts
}

func (r podRolesRuntime) PodSlotsDrift(_ context.Context, issue, podUID string) (runtime.DriftReasons, error) {
	if r.slotsDrift == nil {
		return nil, nil
	}
	return r.slotsDrift(issue, podUID)
}

func (r podRolesRuntime) PodLacks(_ string, slot claim.Agent, role claim.Role) (string, runtime.PodLack) {
	var pod string
	lack := runtime.PodLacks(func(name claim.Role) bool {
		uid, lacks := r.lacks[name]
		if lacks {
			pod = uid
		}
		return lacks
	}, slot, role)
	if !lack.Any() {
		return "", lack
	}
	return pod, lack
}

func (r podRolesRuntime) PodLacksMergedHeads(string) (string, bool) {
	if r.made.Pod == "" || !sandboxContracts().BelowMergedHeads(r.made) {
		return "", false
	}
	return r.made.Pod, true
}

// PodLacksReviewCommits answers as the Sandbox runtime does (sandbox's Runtime.PodLacksReviewCommits):
// the live pod made names lacks the role-init that prepares role's recorded review commits where
// its record stands below this daemon's review-commits capability, by the one rule a launch and
// the daemon's waits read (sandbox.Contracts.ReviewRolesGap), which never holds the built-in
// reviewer. Whether role is a review role is the caller's to read.
func (r podRolesRuntime) PodLacksReviewCommits(_ string, role claim.Role) (string, runtime.DriftReason, bool) {
	if r.made.Pod == "" {
		return "", runtime.DriftReason{}, false
	}
	reason, lacks := sandboxContracts().ReviewRolesGap(r.made, role)
	if !lacks {
		return "", runtime.DriftReason{}, false
	}
	return r.made.Pod, reason, true
}

// belowReviewCommits is the record of pod's maker at the workspace-merged-heads entry: at or above
// every capability the sweep reads of a pod but the review-commits one (sandboxContracts), so the
// pod's role-init prepares the recorded review commits of the built-in reviewer alone.
func belowReviewCommits(pod string) sandbox.PodContract {
	return sandbox.PodContract{Pod: pod, Recorded: strconv.Itoa(api.DaemonAPIWorkspaceMergedHeads()), Present: true}
}

// atReviewCommits is the record of pod's maker at the joined-step-reports entry, whose role-init
// prepares the recorded review commits of every review role.
func atReviewCommits(pod string) sandbox.PodContract {
	return sandbox.PodContract{Pod: pod, Recorded: strconv.Itoa(api.DaemonAPIReviewRoles()), Present: true}
}

// podWaitRunner is the outbox over a real PostgreSQL with the issue LEGION-208 stored, the
// supervisor reading the claims of that store and its runtime answering that its pod lacks the
// roles of lacks.
func podWaitRunner(t *testing.T, lacks map[claim.Role]string) (*outbox, *supervisor, *fake.Runtime, record.Issue) {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress"}
	putOutboxIssue(t, pool, records, issue)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.Runtime = podRolesRuntime{Runtime: rt, podFacts: podFacts{lacks: lacks}}
	st := outboxTreeStore(t, pool, issue.Key)
	sup.store = st
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, trees: st, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		now: time.Now,
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
		}},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
	}
	return runner, sup, rt, issue
}

// A start of a role that the issue's pod was built before waits on its row and makes no claim:
// the launch, not the pod's round or its release, would otherwise decide the pod, and a launch
// into it would replace it with the issue's disk. Where the pod holds the role, the
// same row creates the claim and spawns it.
func TestAStartOfARoleThePodLacksWaitsAndMakesNoClaim(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		lacks map[claim.Role]string
	}{
		{"the pod lacks the role", map[claim.Role]string{"checker": "pod-1"}},
		{"the pod holds the role", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runner, sup, rt, issue := podWaitRunner(t, tc.lacks)
			row := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: "checker", Task: "Check it.", Generation: issue.Generation}, time.Now())
			row.ID = 93
			token, err := claim.NewToken("legion", issue.Key, "checker")
			if err != nil {
				t.Fatal(err)
			}

			err = runner.execute(context.Background(), row)
			_, found := sup.Machine(token)
			if tc.lacks == nil {
				if err != nil || !found {
					t.Fatalf("the start = %v (claim made %t), want it to create the checker's claim", err, found)
				}
				testwait.WithinPolling(t, 5*time.Second, 10*time.Millisecond, "the checker's spawn", func() bool { return len(rt.CallsOf("Spawn")) == 1 })
				return
			}
			if !errors.Is(err, wait.ErrWaiting) || !errors.Is(err, runtime.ErrAwaitsPodUpdate) {
				t.Errorf("the start = %v, want a wait that is runtime.ErrAwaitsPodUpdate", err)
			}
			// The text the Added changelog line promises operators, written out rather than built
			// from the constant that writes it.
			const begins = "the start waits for its issue's pod: "
			text := fmt.Sprint(err)
			if !strings.HasPrefix(text, begins) {
				t.Errorf("the start's text = %q, want it to begin %q", text, begins)
			}
			for _, name := range []string{"checker", "LEGION-208", "pod-1"} {
				if !strings.Contains(text, name) {
					t.Errorf("the start's text = %q, want it to name %s", text, name)
				}
			}
			if found {
				t.Errorf("the start made the checker's claim, want none while it waits")
			}
			if spawns, resumes := rt.CallsOf("Spawn"), rt.CallsOf("Resume"); len(spawns)+len(resumes) > 0 {
				t.Errorf("the runtime was asked %d spawns and %d resumes, want none", len(spawns), len(resumes))
			}
		})
	}
}

// A start whose try ends in a wait for its pod is recorded as waiting by its own row, through the
// outbox's whole run of it: the lane's claim, the start's fence, the settle and its retry
// (retryAt, which hands record.Store.RetryOutbox the moment of a wait for the pod). The state then
// names the checker as waiting (record.Store.StartsWaitingForPodSince), and the row holds the moment
// the try ended. A later try that ends in another error clears the wait: here the issue's record
// has moved to another tree while the start backed off, so the start's tree check refuses it
// with a plain error before its fence runs. The control is retryAt handing no moment for any
// cause, which leaves the first try recording no wait.
func TestAStartsRetryRecordsItsWaitForThePodAndAnotherErrorClearsIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	runner, _, _, issue := podWaitRunner(t, map[claim.Role]string{"checker": "pod-1"})
	clock := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	runner.now = func() time.Time { return clock }
	start := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: "checker", Task: "Check it.",
		Generation: issue.Generation}, clock)
	var id int64
	if err := store.Transact(ctx, runner.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := runner.records.Enqueue(ctx, tx, start); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `select id from outbox where issue = $1 and kind = 'supervise'`, issue.Key).Scan(&id)
	}); err != nil {
		t.Fatalf("queue the checker's start: %v", err)
	}
	// read is what the state and the row say of the start after a run.
	read := func(t *testing.T) (map[string][]record.WaitingStart, *time.Time, string) {
		t.Helper()
		var waiting map[string][]record.WaitingStart
		var since *time.Time
		var lastError string
		if err := store.Transact(ctx, runner.pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			if waiting, err = runner.records.StartsWaitingForPodSince(ctx, tx, "LEGION"); err != nil {
				return err
			}
			return tx.QueryRow(ctx, `select awaits_pod_since, last_error from outbox where id = $1`, id).Scan(&since, &lastError)
		}); err != nil {
			t.Fatalf("read the checker's start: %v", err)
		}
		return waiting, since, lastError
	}

	if err := runner.runRow(ctx, record.OutboxRow{ID: id, Kind: start.Kind, Issue: start.Issue}); err != nil {
		t.Fatalf("run the checker's start: %v", err)
	}
	waiting, since, lastError := read(t)
	if got := waiting[issue.Key]; len(got) != 1 || got[0].Role != "checker" {
		t.Fatalf("the starts of %s that wait for their pod after the first try = %v, want the checker's start", issue.Key, waiting[issue.Key])
	}
	if since == nil || !since.Equal(clock) {
		t.Fatalf("the row's wait for its pod is from %v, want the moment its try ended, %s", since, clock)
	}
	if !strings.HasPrefix(lastError, pods.StartWaitsForPodPrefix) {
		t.Fatalf("the row's last error = %q, want the wait's text", lastError)
	}

	moved := issue
	moved.Tree = "LEGION-200"
	putOutboxIssue(t, runner.pool, runner.records, moved)
	clock = clock.Add(time.Hour)
	if err := runner.runRow(ctx, record.OutboxRow{ID: id, Kind: start.Kind, Issue: start.Issue}); err != nil {
		t.Fatalf("run the checker's start again: %v", err)
	}
	waiting, since, lastError = read(t)
	if !strings.Contains(lastError, "does not match issue LEGION-208 tree LEGION-200") {
		t.Fatalf("the row's last error after its second try = %q, want the start's tree check: this test proves nothing", lastError)
	}
	if len(waiting[issue.Key]) != 0 || since != nil {
		t.Fatalf("after a try that ended in another error the starts of %s that wait for their pod = %v and the row's wait is from %v, want none",
			issue.Key, waiting[issue.Key], since)
	}
}

// retriedAfter is row as the outbox's retry leaves it after a try at at that ended in err
// (record.Store.RetryOutbox): err's text as its last error, and its wait for the issue's pod
// (AwaitsPodSince) dated from the first try of that wait, which a try that ends another way
// clears. A row read for its next try carries both.
func retriedAfter(row record.OutboxRow, err error, at time.Time) record.OutboxRow {
	row.LastError = err.Error()
	switch {
	case !errors.Is(err, runtime.ErrAwaitsPodUpdate):
		row.AwaitsPodSince = nil
	case row.AwaitsPodSince == nil:
		row.AwaitsPodSince = &at
	}
	return row
}

// A legacy/injected alias start of a plan role judges the pod by its actual slot alone.
// This fixture deliberately puts prober on the implementer's claim; a new workflow start of
// `implementer:a prober:a` instead uses prober's own claim (record.StepRunClaim,
// PlanStep.OfAnotherRole).
// A missing alias slot still waits and names that slot, not the step's role.
//
// The fault it guards: the start waits for the pod's update round, naming prober as the role of
// its step.
func TestAKeyedStartOfARoleOfThePlanJudgesThePodByItsSlotAlone(t *testing.T) {
	t.Parallel()
	implementer, err := claim.NewToken("legion", "LEGION-208", claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		lacks map[claim.Role]string
		// names is what the wait's text names that the pod lacks, "" for a start that goes on.
		names string
	}{
		{"the pod holds the slot", map[claim.Role]string{"prober": "pod-1"}, ""},
		{"the pod lacks the slot", map[claim.Role]string{"prober": "pod-1", claim.RoleImplementer: "pod-1"}, "without implementer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runner, sup, rt, issue := podWaitRunner(t, tc.lacks)
			seedKeyedPlanRole(t, runner, issue)
			row := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: "prober", Claim: implementer, Task: "Probe it.", Generation: issue.Generation}, time.Now())
			row.ID = 96

			err := runner.execute(context.Background(), row)
			_, found := sup.Machine(implementer)
			if tc.names == "" {
				if err != nil || !found {
					t.Fatalf("the start = %v (claim made %t), want it to create the claim %s", err, found, implementer)
				}
				testwait.WithinPolling(t, 5*time.Second, 10*time.Millisecond, "the prober's spawn", func() bool { return len(rt.CallsOf("Spawn")) == 1 })
				return
			}
			if !errors.Is(err, runtime.ErrAwaitsPodUpdate) || !strings.Contains(err.Error(), tc.names) || strings.Contains(err.Error(), "prober, the role of its step") {
				t.Errorf("the start = %v, want a wait that is runtime.ErrAwaitsPodUpdate naming %q and not the prober", err, tc.names)
			}
			if found {
				t.Errorf("the start made the claim %s, want none while it waits", implementer)
			}
		})
	}
}

// seedKeyedPlanRole gives issue, at its generation, version 1 of a plan whose one task is
// `implementer:a prober:a`, and whose role block defines prober, of the type testing.
func seedKeyedPlanRole(t *testing.T, runner *outbox, issue record.Issue) {
	t.Helper()
	ctx := context.Background()
	if err := store.Transact(ctx, runner.pool, func(ctx context.Context, tx pgx.Tx) error {
		version := record.PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
			GivenBy: mustClaimToken(t, issue.Key, claim.RoleArchitect), GivenAt: time.Now().UTC()}
		task := record.PlanTask{Issue: issue.Key, Generation: issue.Generation, Task: "a", PlanVersion: 1, BlockText: "Build and probe the widget.", State: record.TaskWaiting}
		steps := []record.PlanStep{
			{Issue: issue.Key, Generation: issue.Generation, Task: "a", Position: 1, Role: string(claim.RoleImplementer), Type: stepplan.TypeImplementation, AgentKey: "a", Agent: "implementer"},
			{Issue: issue.Key, Generation: issue.Generation, Task: "a", Position: 2, Role: "prober", Type: stepplan.TypeTesting, AgentKey: "a", Agent: "implementer"},
		}
		if err := runner.records.PutPlan(ctx, tx, version, []record.PlanTask{task}, steps); err != nil {
			return err
		}
		return runner.records.PutPlanRoles(ctx, tx, issue.Key, issue.Generation, 1, []record.PlanRole{{Issue: issue.Key, Generation: issue.Generation, Role: "prober",
			PlanVersion: 1, Type: stepplan.TypeTesting, Prompt: "# Prober\n\nProbe the change."}})
	}); err != nil {
		t.Fatalf("seed the plan of %s: %v", issue.Key, err)
	}
}

// unreadablePlanRoles renames the table of the plans' roles away in pool's database, so each read
// of a role of a plan fails with the server's own error, as a store that does not answer, and gives
// back the function that renames it back.
func unreadablePlanRoles(t *testing.T, pool *store.Pool) func() {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `alter table plan_roles rename to plan_roles_away`); err != nil {
		t.Fatalf("rename the plan's roles away: %v", err)
	}
	return func() {
		t.Helper()
		if _, err := pool.Exec(context.Background(), `alter table plan_roles_away rename to plan_roles`); err != nil {
			t.Fatalf("rename the plan's roles back: %v", err)
		}
	}
}

// A start that waits on its pod keeps its wait while the outbox cannot read whether the issue's
// plan defines a role it judges a wait by: the walk lists a waiting start by its row's wait alone
// (awaits_pod_since, pods.StartWaitsForPodSQL), which the row's retry keeps only for a try that
// ends in runtime.ErrAwaitsPodUpdate (retryAt, record.Store.RetryOutbox), so the start must stay in
// that list. Two starts wait. A start of the checker waits behind a decline read after it was
// queued, of a pod a claim records a process in, beside another start that waits on the pod, a
// deliberately injected prober alias in the reviewer's slot, whose role only the walk reads
// (readPodPlanRoles): the fence reads no plan for it, since the walk owns the pod (walkOwnsPod).
// The checker's start keeps its own wait while the read fails and once it answers, and nobody is
// told either way: the fence tells only of the decline of a pod no claim records a process in
// (TestAStartThatWaitsBehindAStandingDeclineIsToldOnce), and the walk decides this pod's round.
// And the start's own read: an injected prober alias in the implementer's slot, whose role
// decides what the pod lacks of it (roleWaitsForItsPod), keeps the wait its row holds, its date
// and its text, through its settle, and a start that does not wait yet fails with the read's
// error, whatever its last error says.
//
// The fault it guards: the failed read's error, or a wait that is not runtime.ErrAwaitsPodUpdate,
// clears the row's wait, the walk no longer lists the start, and a boot reading then ends a round
// only that start opened, as one over drift that drains.
func TestAStartWhosePlanCannotBeReadKeepsItsWait(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	implementer, err := claim.NewToken("legion", "LEGION-208", claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	reviewer, err := claim.NewToken("legion", "LEGION-208", claim.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	queued := time.Now().UTC().Add(-time.Hour)
	work := runtime.WorkspaceWork{Head: "4c1b8e2a6f9d3047b5e1c8a2f6d940b3e7c5a128", Commits: []string{"4c1b8e2a6f9d3047b5e1c8a2f6d940b3e7c5a128"}, Count: 1}

	t.Run("another start's wait, which the fence reads no plan for", func(t *testing.T) {
		t.Parallel()
		runner, sup, _, issue := podWaitRunner(t, map[claim.Role]string{"checker": "pod-1"})
		if err := sup.store.PutClaim(ctx, supervise.Claim{Token: implementer, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: claim.RoleImplementer,
			TreeEpoch: 1, Generation: 1, State: supervise.StateIdle, Locator: podUpdateLocator(implementer, issue.Key, "pod-1")}); err != nil {
			t.Fatal(err)
		}
		if _, err := sup.store.DeclinePodReplacement(ctx, "legion", issue.Key, declineOf(claim.RoleImplementer, "pod-1", queued.Add(time.Minute), work, nil)); err != nil {
			t.Fatal(err)
		}
		probe := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: "prober", Claim: reviewer, Task: "Probe it.", Generation: issue.Generation}, queued)
		if _, err := runner.pool.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, awaits_pod_since, created_at)
			values ($1, $2, $3, 1, now() + interval '1 day', $4, $5, $5)`, string(probe.Kind), probe.Issue, probe.Payload,
			pods.StartWaitsForPodPrefix+"prober of "+issue.Key+": the pod pod-1 was built without reviewer, the slot of the claim's agent; its update round or its release replaces it", queued); err != nil {
			t.Fatalf("store the waiting start of prober: %v", err)
		}
		row := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: "checker", Task: "Check it.", Generation: issue.Generation}, queued)
		row.ID, row.CreatedAt = 97, queued
		try := func() error {
			err := runner.execute(ctx, row)
			if err != nil {
				row.LastError = err.Error()
			}
			return err
		}
		restore := unreadablePlanRoles(t, runner.pool)
		first := try()
		if !errors.Is(first, wait.ErrWaiting) || !strings.HasPrefix(first.Error(), pods.StartWaitsForPodPrefix) {
			t.Fatalf("the try that cannot read the plan = %v, want the start's own wait", first)
		}

		restore()
		next := try()
		if !errors.Is(next, wait.ErrWaiting) || !strings.HasPrefix(next.Error(), pods.StartWaitsForPodPrefix) {
			t.Errorf("once the plan reads, the try = %v, want the start's wait", next)
		}
	})

	t.Run("the start's own read", func(t *testing.T) {
		t.Parallel()
		runner, _, _, issue := podWaitRunner(t, map[claim.Role]string{"prober": "pod-1", claim.RoleImplementer: "pod-1"})
		waits := pods.StartWaitsForPodPrefix + "prober of " + issue.Key + ": the pod pod-1 was built without implementer, the slot of the claim's agent; its update round or its release replaces it"
		since := queued.Truncate(time.Second)
		start := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: "prober", Claim: implementer, Task: "Probe it.", Generation: issue.Generation}, queued)
		var id int64
		if err := runner.pool.QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, awaits_pod_since, created_at)
			values ($1, $2, $3, 1, $4, $5, $4, $4) returning id`, string(start.Kind), start.Issue, start.Payload, since, waits).Scan(&id); err != nil {
			t.Fatalf("store the waiting start of prober: %v", err)
		}
		restore := unreadablePlanRoles(t, runner.pool)
		defer restore()
		if err := runner.runRow(ctx, record.OutboxRow{ID: id, Kind: start.Kind, Issue: start.Issue}); err != nil {
			t.Fatalf("run the start of prober: %v", err)
		}
		var kept *time.Time
		var lastError string
		if err := runner.pool.QueryRow(ctx, `select awaits_pod_since, last_error from outbox where id = $1`, id).Scan(&kept, &lastError); err != nil {
			t.Fatalf("read the start of prober after its try: %v", err)
		}
		if kept == nil || !kept.Equal(since) || lastError != waits {
			t.Errorf("after the try that cannot read the plan the row waits for its pod since %v with the last error %q, want the wait it held, since %s with %q",
				kept, lastError, since, waits)
		}
		row := start
		row.ID, row.LastError = id, waits
		if err := runner.execute(ctx, row); err == nil || errors.Is(err, wait.ErrWaiting) || !strings.Contains(err.Error(), "read whether its plan defines the role prober") {
			t.Errorf("the try of a start that does not wait yet, its last error the text of a wait = %v, want the read's error, which is no wait", err)
		}
	})
}
