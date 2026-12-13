package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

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
// or slot with the uid of the pod (runtime.IssuePodRoles), lacksTaskBranch names the uid of the
// pod that lacks task-branch adoption (runtime.IssuePodTaskBranches), oldLaunchers names each
// slot whose launcher lacks credentialWait or startRoleInit until its pod is replaced, made is the
// contract the issue's live pod records its maker at, with that pod's uid, read against this
// daemon's contracts as the Sandbox runtime reads it (runtime.IssuePodMergedHeads,
// sandboxContracts, sandbox.Contracts.BelowMergedHeads), and slotsDrift, where a test sets it, is
// the pod's drift from the slots the issue's plan names (runtime.PlanSlotsDrift); nil answers
// nothing, which every sweep test that sets no slots reads. The zero value is a pod built with
// every role, with task-branch adoption, launchers and by this daemon: a made that names no pod
// lacks nothing.
type podFacts struct {
	lacks           map[claim.Role]string
	lacksTaskBranch string
	oldLaunchers    map[claim.Agent]string
	made            sandbox.PodContract
	slotsDrift      func(issue, podUID string) (runtime.DriftReasons, error)
}

// over is the runtime rt answering f (podRolesRuntime), and rt itself where f names no lacked role,
// no pod that lacks task-branch adoption, no old launcher, no pod a contract records and no
// plan-slot drift.
// newPodUpdateRigWith and the rig's restart both read it, so the two build the sweep's runtime the
// one way.
func (f podFacts) over(rt *fake.Runtime) runtime.Runtime {
	if f.lacks == nil && f.lacksTaskBranch == "" && f.oldLaunchers == nil && f.made.Pod == "" && f.slotsDrift == nil {
		return rt
	}
	return podRolesRuntime{Runtime: rt, podFacts: f}
}

// podRolesRuntime is the fake runtime with an issue pod built before some roles of the
// deployment, before a slot of its plan, before task-branch adoption, before a safe re-role or
// below the workspace-merged-heads entry, as its podFacts say.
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

func (r podRolesRuntime) PodLacksTaskBranch(_ string) (string, bool) {
	if r.lacksTaskBranch == "" {
		return "", false
	}
	return r.lacksTaskBranch, true
}

func (r podRolesRuntime) PodLacksMergedHeads(string) (string, bool) {
	if r.made.Pod == "" || !sandboxContracts().BelowMergedHeads(r.made) {
		return "", false
	}
	return r.made.Pod, true
}

// SlotWaitsForCredential answers the pod's uid and false for a slot of oldLaunchers while its
// pod stands, and otherwise true, as the Sandbox runtime answers a connected launcher of this
// release (which says both credentialWait and startRoleInit): the pod that replaces an old one is
// built by this release. It reads no slot as one whose launcher has not connected
// (runtime.ErrSlotLauncherUnread), which slotLauncherUnread answers.
func (r podRolesRuntime) SlotWaitsForCredential(_ string, slot claim.Agent) (string, bool, error) {
	pod, old := r.oldLaunchers[slot]
	if !old || r.replaced(pod) {
		return "", true, nil
	}
	return pod, false, nil
}

var _ runtime.IssuePodRoles = podRolesRuntime{}

// replaced is whether a replacement took pod: a round's through a process (ReplacePod) or by the
// issue (ReplaceIssuePod).
func (r podRolesRuntime) replaced(pod string) bool {
	return slices.ContainsFunc(r.CallsOf("ReplacePod"), func(call fake.Call) bool { return podOf(call.Pod.Locator) == pod }) ||
		slices.ContainsFunc(r.CallsOf("ReplaceIssuePod"), func(call fake.Call) bool { return call.PodUID == pod })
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
// `implementer:a prober:a` instead uses prober's own claim (record.PlanStep.RunsAsAgent).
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

// outboxPodWaitHeld are the reasons of the pod-wait-held controller notices the runner's pool
// holds for issue.
func outboxPodWaitHeld(t *testing.T, runner *outbox, issue string) []string {
	t.Helper()
	rows, err := runner.pool.Query(context.Background(), `select coalesce(payload->>'reason', '') from outbox
		where issue = $1 and kind = $2 and payload->>'kind' = $3 order by id`,
		issue, string(record.OutboxKindControllerNotice), string(record.PodWaitHeldNotice))
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var reasons []string
	for rows.Next() {
		var reason string
		if err := rows.Scan(&reason); err != nil {
			t.Fatal(err)
		}
		reasons = append(reasons, reason)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return reasons
}

// Under a deployment with no idle release (idle_minutes: 0), the idle release of a pod no claim
// holds (releaseUnownedPod) never ends a wait for a pod built before a role, and where no claim
// records a process in that pod no update round opens over it either: nothing ends the wait until
// an operator acts, so the controller is told, once for each wait that finds no process in the pod.
// Where a claim records a process there, the round the wait opens asks each role to push and
// replaces the pod once its read of the workspace is clean (TestARoundForAWaitingStartKeepsAPodThatHoldsWorkUntilAClaimTurns),
// and the controller is told nothing; where the idle release is on, it ends the wait.
//
// The mark that the wait was told is the text of the row's last error, read only while the row's
// own wait stands (its awaits_pod_since). A start of another role written over a told row carries
// that text and no wait (record.Store.EnqueueStart), so its own wait is told again, here through
// the outbox's whole run of each row: the lane's claim, the fence, the settle and its retry. The
// control is the fence reading the mark from the text alone, which tells the second start's wait
// to nobody.
func TestAWaitUnderADeploymentWithNoIdleReleaseIsToldOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	implementer, err := claim.NewToken("legion", "LEGION-208", claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	setup := func(t *testing.T, idleReleases bool, lacks map[claim.Role]string) (*outbox, func(state supervise.ClaimState, recorded bool), record.Issue) {
		t.Helper()
		runner, sup, _, issue := podWaitRunner(t, lacks)
		runner.idleReleases = idleReleases
		implementerIs := func(state supervise.ClaimState, recorded bool) {
			t.Helper()
			c := supervise.Claim{Token: implementer, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: claim.RoleImplementer,
				TreeEpoch: 1, Generation: 1, State: state}
			if state == supervise.StateSuspended {
				c.SuspendedBy = supervise.SuspendedByOperator
			}
			if recorded {
				c.Locator = podUpdateLocator(implementer, issue.Key, "pod-1")
			}
			if err := sup.store.PutClaim(ctx, c); err != nil {
				t.Fatal(err)
			}
		}
		return runner, implementerIs, issue
	}
	// tries runs the checker's start, held in memory, as the lane runs it (execute), and leaves it
	// as the retry does (retriedAfter).
	tries := func(t *testing.T, runner *outbox, issue record.Issue) func() error {
		row := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: "checker", Task: "Check it.", Generation: issue.Generation}, time.Now())
		row.ID = 94
		return func() error {
			err := runner.execute(ctx, row)
			if err != nil {
				row = retriedAfter(row, err, time.Now().UTC())
			}
			return err
		}
	}
	checkerLacked := map[claim.Role]string{"checker": "pod-1"}

	t.Run("no claim records a process", func(t *testing.T) {
		runner, implementerIs, issue := setup(t, false, checkerLacked)
		implementerIs(supervise.StateSuspended, false)
		try := tries(t, runner, issue)
		first := try()
		notices := outboxPodWaitHeld(t, runner, "LEGION-208")
		if len(notices) != 1 {
			t.Fatalf("the first try queued %d pod-wait-held notices, want one", len(notices))
		}
		for _, want := range []string{"checker", "LEGION-208", "pod-1", "idle_minutes: 0", "can hold work that a role did not push"} {
			if !strings.Contains(notices[0], want) {
				t.Errorf("the notice's reason %q does not name %q", notices[0], want)
			}
		}
		for _, never := range []string{"remove", "delete"} {
			if strings.Contains(notices[0], never) {
				t.Errorf("the notice's reason %q says %q: it tells nobody to delete the pod", notices[0], never)
			}
		}
		if first == nil || !strings.HasPrefix(first.Error(), startWaitToldPrefix) {
			t.Errorf("the first try = %v, want a wait that begins %q", first, startWaitToldPrefix)
		}
		_ = try()
		if notices := outboxPodWaitHeld(t, runner, "LEGION-208"); len(notices) != 1 {
			t.Errorf("after the row's second try the outbox holds %d pod-wait-held notices, want the first alone", len(notices))
		}
	})

	t.Run("a claim records a process in the pod", func(t *testing.T) {
		runner, implementerIs, issue := setup(t, false, checkerLacked)
		implementerIs(supervise.StateIdle, true)
		try := tries(t, runner, issue)
		for _, attempt := range []string{"first", "second"} {
			err := try()
			if notices := outboxPodWaitHeld(t, runner, "LEGION-208"); len(notices) != 0 {
				t.Errorf("the %s try queued %d pod-wait-held notices, want none: the round replaces that pod after each role pushed", attempt, len(notices))
			}
			if err == nil || !strings.HasPrefix(err.Error(), pods.StartWaitsForPodPrefix) || strings.HasPrefix(err.Error(), startWaitToldPrefix) {
				t.Errorf("the %s try = %v, want a wait that begins %q and not %q", attempt, err, pods.StartWaitsForPodPrefix, startWaitToldPrefix)
			}
		}
		// The claim's process ended before a round opened over the pod.
		implementerIs(supervise.StateSuspended, false)
		_ = try()
		if notices := outboxPodWaitHeld(t, runner, "LEGION-208"); len(notices) != 1 {
			t.Errorf("after the process ended the outbox holds %d pod-wait-held notices, want one", len(notices))
		}
		_ = try()
		if notices := outboxPodWaitHeld(t, runner, "LEGION-208"); len(notices) != 1 {
			t.Errorf("after the try after it the outbox holds %d pod-wait-held notices, want the one", len(notices))
		}
	})

	t.Run("the idle release is on", func(t *testing.T) {
		runner, implementerIs, issue := setup(t, true, checkerLacked)
		implementerIs(supervise.StateSuspended, false)
		try := tries(t, runner, issue)
		_ = try()
		_ = try()
		if notices := outboxPodWaitHeld(t, runner, "LEGION-208"); len(notices) != 0 {
			t.Errorf("the tries queued %d pod-wait-held notices, want none: the idle release of a pod no claim holds ends that wait", len(notices))
		}
	})

	t.Run("a start of another role written over the told row", func(t *testing.T) {
		runner, implementerIs, issue := setup(t, false, map[claim.Role]string{"checker": "pod-1", "critic": "pod-1"})
		implementerIs(supervise.StateSuspended, false)
		clock := time.Now().UTC()
		runner.now = func() time.Time { return clock }
		// run queues the start of role over the issue's owed start, as the workflow writes a phase
		// worker's start (record.Store.EnqueueStart), and runs that row once it is due.
		run := func(t *testing.T, role claim.Role, enqueue bool) string {
			t.Helper()
			var id int64
			var lastError string
			if err := store.Transact(ctx, runner.pool, func(ctx context.Context, tx pgx.Tx) error {
				if enqueue {
					// Replace the task's step before its next start, as the workflow does. Each
					// deployment role must own the open run the shared start fence reads.
					open, err := runner.records.OpenRuns(ctx, tx, []string{issue.Key})
					if err != nil {
						return err
					}
					for _, run := range open {
						if _, _, err := runner.records.EndRun(ctx, tx, run.Ref, ""); err != nil {
							return err
						}
					}
					if err := runner.records.DeletePlan(ctx, tx, issue.Key, issue.Generation); err != nil {
						return err
					}
					version := record.PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1,
						ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
						GivenBy: mustClaimToken(t, issue.Key, claim.RoleArchitect), GivenAt: clock}
					task := record.PlanTask{Issue: issue.Key, Generation: issue.Generation, Task: "a", PlanVersion: 1,
						BlockText: "Check the widget.", State: record.TaskWaiting}
					steps := record.NameAgents(nil, nil, nil, []record.PlanStep{
						{Issue: issue.Key, Generation: issue.Generation, Task: "a", Position: 1, Role: string(role), Type: "testing"},
					})
					if err := runner.records.PutPlan(ctx, tx, version, []record.PlanTask{task}, steps); err != nil {
						return err
					}
					if _, err := seedIssueAt(ctx, tx, runner.records, issue, phase.Step); err != nil {
						return err
					}
					start := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: role, Phase: phase.Step,
						PlanTask: "a", Task: "Run the " + string(role) + ".", Generation: issue.Generation}, clock)
					if err := runner.records.EnqueueStart(ctx, tx, start); err != nil {
						return err
					}
				}
				return tx.QueryRow(ctx, `select id from outbox where issue = $1 and kind = 'supervise'`, issue.Key).Scan(&id)
			}); err != nil {
				t.Fatalf("queue the start of the %s: %v", role, err)
			}
			clock = clock.Add(time.Hour)
			if err := runner.runRow(ctx, record.OutboxRow{ID: id, Kind: record.OutboxKindSupervise, Issue: issue.Key}); err != nil {
				t.Fatalf("run the start of the %s: %v", role, err)
			}
			if err := runner.pool.QueryRow(ctx, `select coalesce(last_error, '') from outbox where id = $1`, id).Scan(&lastError); err != nil {
				t.Fatalf("read the start of the %s after its try: %v", role, err)
			}
			return lastError
		}
		if lastError := run(t, "critic", true); !strings.HasPrefix(lastError, startWaitToldPrefix) {
			t.Fatalf("the critic's start after its try has the last error %q, want the told wait: this test proves nothing", lastError)
		}
		if notices := outboxPodWaitHeld(t, runner, issue.Key); len(notices) != 1 || !strings.HasPrefix(notices[0], "critic of ") {
			t.Fatalf("the critic's try queued the pod-wait-held notices %q, want one of the critic", notices)
		}
		_ = run(t, "checker", true)
		notices := outboxPodWaitHeld(t, runner, issue.Key)
		if len(notices) != 2 || !strings.HasPrefix(notices[1], "checker of ") {
			t.Fatalf("after the checker's start took the critic's told row the outbox holds the pod-wait-held notices %q, want a second, of the checker: its row carried the critic's text and no wait", notices)
		}
		_ = run(t, "checker", false)
		if notices := outboxPodWaitHeld(t, runner, issue.Key); len(notices) != 2 {
			t.Errorf("after the checker's second try the outbox holds the pod-wait-held notices %q, want the two", notices)
		}
	})
}

// A round open over the issue's pod where no claim records that pod, no process in it and no
// launch that waits on it (the case podlessRound handles), makes the pod the walk's
// (walkOwnsPod). So the fence of a start of the checker, a role the pod was built without, tells
// the controller nothing of its wait under a deployment with no idle release, over two tries, and
// marks no notice on the row, where with no round open it tells that the start waits until an
// operator acts (TestAWaitUnderADeploymentWithNoIdleReleaseIsToldOnce). The controls are the
// walk's ownership without the open round and the fence telling whatever the walk's ownership
// answers, each of which told the wait as one nothing but an operator ends while the walk's round
// decided the pod.
func TestAStartsFenceTellsNothingWhileARoundIsOpenOverAPodNoClaimRecords(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	runner, sup, _, issue := podWaitRunner(t, map[claim.Role]string{"checker": "pod-1"})
	implementer, err := claim.NewToken("legion", issue.Key, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	opened := time.Now().UTC()
	if err := sup.store.PutClaim(ctx, supervise.Claim{Token: implementer, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: claim.RoleImplementer,
		TreeEpoch: 1, Generation: 1, State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByOperator,
		UpdateRound: supervise.PodRound("pod-1"), UpdateReasons: "roles implementer, without checker", UpdateOpenedAt: &opened}); err != nil {
		t.Fatal(err)
	}
	claims, err := sup.EveryClaimOfProject(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_, byIssue := sup.podUpdateGroups(claims)
	if pod, split := groupPod(byIssue[issue.Key]); openPodRound(byIssue[issue.Key]) != supervise.PodRound("pod-1") || pod != "" || split {
		t.Fatalf("the issue's claims read round %q and pod %q (split %t), want the round open over pod-1 and no pod a claim records",
			openPodRound(byIssue[issue.Key]), pod, split)
	}
	row := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: "checker", Task: "Check it.", Generation: issue.Generation}, time.Now())
	row.ID = 96
	for _, attempt := range []string{"first", "second"} {
		err := runner.execute(ctx, row)
		if notices := outboxPodWaitHeld(t, runner, issue.Key); len(notices) != 0 {
			t.Fatalf("the %s try queued the pod-wait-held notices %q, want none: the round open over the pod is the walk's to end or to tell of", attempt, notices)
		}
		if err == nil || !strings.HasPrefix(err.Error(), pods.StartWaitsForPodPrefix) || strings.HasPrefix(err.Error(), startWaitToldPrefix) {
			t.Fatalf("the %s try = %v, want a wait that begins %q and not %q", attempt, err, pods.StartWaitsForPodPrefix, startWaitToldPrefix)
		}
		row = retriedAfter(row, err, time.Now().UTC())
	}
}

// A start of the checker that waits on the pod while a decline of that pod stands, where no claim
// of the issue records a pod (a process in it, or a launch that waits on it), is told to the
// controller once by its own fence: no round can open, and the idle release holds the pod for the
// decline. The notice names the checker, the pod, what the read found, what ends the wait and how
// to start a role in the pod, and offers no update round on request, which the request refuses
// where no claim records the pod (requestPodUpdate); the row's next try tells nobody. Where a
// claim records a process in the pod, the walk owns the pod (walkOwnsPod) and decides the round,
// so the fence tells nobody, whenever the decline was read. The controls are the fence reading no
// decline as standing, which told only a wait under no idle release with no process in the pod,
// and the notice offering the refused request.
func TestAStartThatWaitsBehindAStandingDeclineIsToldOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	implementer, err := claim.NewToken("legion", "LEGION-208", claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	queued := time.Now().UTC().Add(-time.Hour)
	work := runtime.WorkspaceWork{Head: "4c1b8e2a6f9d3047b5e1c8a2f6d940b3e7c5a128", Commits: []string{"4c1b8e2a6f9d3047b5e1c8a2f6d940b3e7c5a128"}, Count: 1}
	for _, tc := range []struct {
		name         string
		idleReleases bool
		recorded     bool
		declinedAt   time.Time
		told         bool
	}{
		{name: "a keep read after the start was queued, the idle release on", idleReleases: true, recorded: true,
			declinedAt: queued.Add(time.Minute)},
		{name: "a keep read after the start was queued, the idle release off", recorded: true,
			declinedAt: queued.Add(time.Minute)},
		{name: "a keep read before the start was queued", idleReleases: true, recorded: true,
			declinedAt: queued.Add(-time.Minute)},
		{name: "a keep of a pod no claim records a process in, the idle release on", idleReleases: true,
			declinedAt: queued.Add(-time.Minute), told: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runner, sup, _, issue := podWaitRunner(t, map[claim.Role]string{"checker": "pod-1"})
			runner.idleReleases = tc.idleReleases
			c := supervise.Claim{Token: implementer, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: claim.RoleImplementer,
				TreeEpoch: 1, Generation: 1, State: supervise.StateIdle}
			if tc.recorded {
				c.Locator = podUpdateLocator(implementer, issue.Key, "pod-1")
			} else {
				c.State, c.SuspendedBy = supervise.StateSuspended, supervise.SuspendedByOperator
			}
			if err := sup.store.PutClaim(ctx, c); err != nil {
				t.Fatal(err)
			}
			if _, err := sup.store.DeclinePodReplacement(ctx, "legion", issue.Key, declineOf(claim.RoleImplementer, "pod-1", tc.declinedAt, work, nil)); err != nil {
				t.Fatal(err)
			}
			row := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: "checker", Task: "Check it.", Generation: issue.Generation}, queued)
			row.ID, row.CreatedAt = 95, queued
			try := func() error {
				err := runner.execute(ctx, row)
				if err != nil {
					row = retriedAfter(row, err, time.Now().UTC())
				}
				return err
			}
			first := try()
			notices := outboxPodWaitHeld(t, runner, issue.Key)
			if !tc.told {
				if len(notices) != 0 {
					t.Errorf("the try queued the pod-wait-held notices %q, want none: a claim records a process in the pod, so the walk decides its round", notices)
				}
				if first == nil || strings.HasPrefix(first.Error(), startWaitToldPrefix) {
					t.Errorf("the try = %v, want a wait that does not begin %q", first, startWaitToldPrefix)
				}
				return
			}
			if len(notices) != 1 {
				t.Fatalf("the first try queued %d pod-wait-held notices (%q), want one", len(notices), notices)
			}
			var role string
			if err := runner.pool.QueryRow(ctx, `select coalesce(payload->>'role', '') from outbox where issue = $1 and kind = $2`,
				issue.Key, string(record.OutboxKindControllerNotice)).Scan(&role); err != nil || role != "checker" {
				t.Errorf("the controller notice is of the role %q (%v), want the checker", role, err)
			}
			for _, want := range []string{"checker", issue.Key, "pod-1", "work that no branch or tag on origin holds", "starts or runs a turn",
				"opens no update round", "legion claims resume"} {
				if !strings.Contains(notices[0], want) {
					t.Errorf("the notice %q does not name %q", notices[0], want)
				}
			}
			if strings.Contains(notices[0], "ask for an update round") {
				t.Errorf("the notice %q offers an update round on request, which the request refuses where no claim records the pod", notices[0])
			}
			if first == nil || !strings.HasPrefix(first.Error(), startWaitToldPrefix) {
				t.Errorf("the first try = %v, want a wait that begins %q", first, startWaitToldPrefix)
			}
			_ = try()
			if notices := outboxPodWaitHeld(t, runner, issue.Key); len(notices) != 1 {
				t.Errorf("after the row's second try the outbox holds %d pod-wait-held notices, want the first alone", len(notices))
			}
		})
	}
}

// refusePodWaitHeld has pool's database refuse every outbox row of a pod-wait-held controller
// notice, as a store that fails the write does, until the func it answers lifts the refusal. pool
// must be a database of the test's own (isolatedOutboxPool), since the trigger stays on it.
func refusePodWaitHeld(t *testing.T, pool *store.Pool) (lift func()) {
	t.Helper()
	ctx := context.Background()
	for _, statement := range []string{
		`create function refuse_pod_wait_held() returns trigger language plpgsql as $$
		begin
			if new.kind = '` + string(record.OutboxKindControllerNotice) + `' and (new.payload::jsonb)->>'kind' = '` + string(record.PodWaitHeldNotice) + `' then
				raise exception 'the store refuses the pod-wait-held notice';
			end if;
			return new;
		end $$`,
		`create trigger refuse_pod_wait_held before insert on outbox for each row execute function refuse_pod_wait_held()`,
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatalf("make the store refuse the pod-wait-held notice: %v", err)
		}
	}
	return func() {
		t.Helper()
		if _, err := pool.Exec(ctx, `drop trigger refuse_pod_wait_held on outbox`); err != nil {
			t.Fatalf("lift the store's refusal of the pod-wait-held notice: %v", err)
		}
	}
}

// A write the fence makes to tell the controller of a start's wait, or a read it makes for it,
// that fails leaves the wait untold and the row a start that waits for its pod: the try answers
// the untold wait (runtime.ErrAwaitsPodUpdate, beginning pods.StartWaitsForPodPrefix), so the row's
// retry keeps the wait dated from that try (record.Store.RetryOutbox's awaits_pod_since), and the
// next try, once the store takes the notice, tells the controller once with that date unmoved.
// Here the store refuses the pod-wait-held notice under a deployment with no idle release, where no
// claim records the pod. The control is the fence answering the failure as the try's error, which
// the retry reads as a failed delivery: it clears the wait, whose date then starts again.
func TestAStartWhoseNoticeTheStoreRefusedStaysAWaitAndIsToldOnceTheStoreTakesIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	runner, sup, _, issue := podWaitRunner(t, map[claim.Role]string{"checker": "pod-1"})
	implementer, err := claim.NewToken("legion", issue.Key, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	if err := sup.store.PutClaim(ctx, supervise.Claim{Token: implementer, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: claim.RoleImplementer,
		TreeEpoch: 1, Generation: 1, State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByOperator}); err != nil {
		t.Fatal(err)
	}
	lift := refusePodWaitHeld(t, runner.pool)
	row := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: "checker", Task: "Check it.", Generation: issue.Generation}, time.Now())
	row.ID = 97
	first := runner.execute(ctx, row)
	if !errors.Is(first, runtime.ErrAwaitsPodUpdate) || !strings.HasPrefix(first.Error(), pods.StartWaitsForPodPrefix) || strings.HasPrefix(first.Error(), startWaitToldPrefix) {
		t.Fatalf("the try whose notice the store refused = %v, want the untold wait for the pod: runtime.ErrAwaitsPodUpdate, beginning %q and not %q",
			first, pods.StartWaitsForPodPrefix, startWaitToldPrefix)
	}
	if notices := outboxPodWaitHeld(t, runner, issue.Key); len(notices) != 0 {
		t.Fatalf("the try whose notice the store refused left the pod-wait-held notices %q, want none", notices)
	}
	waited := time.Now().UTC()
	row = retriedAfter(row, first, waited)

	lift()
	second := runner.execute(ctx, row)
	if second == nil || !strings.HasPrefix(second.Error(), startWaitToldPrefix) {
		t.Errorf("the try after the store takes the notice = %v, want a wait that begins %q", second, startWaitToldPrefix)
	}
	if notices := outboxPodWaitHeld(t, runner, issue.Key); len(notices) != 1 || !strings.HasPrefix(notices[0], "checker of ") {
		t.Fatalf("the try after the store takes the notice queued the pod-wait-held notices %q, want one of the checker", notices)
	}
	if second != nil {
		row = retriedAfter(row, second, time.Now().UTC())
	}
	if row.AwaitsPodSince == nil || !row.AwaitsPodSince.Equal(waited) {
		t.Errorf("after the told try the row's wait is dated %v, want %v, the try whose notice the store refused", row.AwaitsPodSince, waited)
	}
	_ = runner.execute(ctx, row)
	if notices := outboxPodWaitHeld(t, runner, issue.Key); len(notices) != 1 {
		t.Errorf("after the row's third try the outbox holds the pod-wait-held notices %q, want the one", notices)
	}
}

// The fence tells the controller of a decline only where the decline holds the pod against the
// idle release of a pod no claim holds, by that release's own rule (workflow.NoRoleDiskHold) over
// the facts that release reads: every claim of the issue, the retired among them, and whether the
// issue's Sandbox keeps a volume the issue's next pod mounts. A read that found work holds the pod
// until a claim of the issue starts or runs a turn after it, a stopped or a retired claim's turn
// included, whatever read failed after it and however long ago; a read that failed holds the pod
// for an hour where the Sandbox keeps no volume, and not at all where it keeps one, which the
// release keeps, so it deletes no disk. Each notice says what holds the pod. Each subtest reads the
// clock once it starts, after its t.Parallel, and dates every read, turn, volume and row from it,
// because the fence ages a decline by the daemon's own clock and a parallel subtest can start an
// hour after its parent's body, behind the package's long tests. The control is the fence reading
// the decline as standing (pods.IdleDecline.Stands), which told the turn of a stopped claim after
// the read that found work.
func TestAStartsFenceTellsADeclineOnlyWhereItHoldsThePodAgainstTheRelease(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	implementer, err := claim.NewToken("legion", "LEGION-208", claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	tester, err := claim.NewToken("legion", "LEGION-208", claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	work := runtime.WorkspaceWork{Head: "4c1b8e2a6f9d3047b5e1c8a2f6d940b3e7c5a128", Commits: []string{"4c1b8e2a6f9d3047b5e1c8a2f6d940b3e7c5a128"}, Count: 1}
	unread := errors.New("the launcher could not read the workspace")
	// A read is a decline recorded of the pod, dated ago before the clock its subtest reads; a read
	// that cannot be made fails that subtest (t).
	type read func(t *testing.T, now time.Time) store.IdleReleaseDecline
	found := func(ago time.Duration) read {
		return func(_ *testing.T, now time.Time) store.IdleReleaseDecline {
			return declineOf(claim.RoleImplementer, "pod-1", now.Add(-ago), work, nil)
		}
	}
	failed := func(ago time.Duration) read {
		return func(_ *testing.T, now time.Time) store.IdleReleaseDecline {
			return declineOf(claim.RoleImplementer, "pod-1", now.Add(-ago), runtime.WorkspaceWork{}, unread)
		}
	}
	noReader := func(ago time.Duration) read {
		return func(t *testing.T, now time.Time) store.IdleReleaseDecline {
			t.Helper()
			decline, err := noReaderDecline("LEGION-208", claim.RoleArchitect, store.PodReleaseUpdateRound, now.Add(-ago),
				noReaderRead("LEGION-208", "pod-1"), store.DeclinedWork{})
			if err != nil {
				t.Fatal(err)
			}
			return decline
		}
	}
	for _, tc := range []struct {
		name string
		// declines are the reads recorded of the pod, oldest first.
		declines []read
		// turned is how long before the subtest's clock the stopped implementer's last turn
		// started, and retired how long before it a retired tester's did; zero is no turn, and no
		// retired claim.
		turned, retired time.Duration
		keptVolume      bool
		// says are what the notice says, and none where nothing is told; never are what it does
		// not: what does not end this hold.
		says  []string
		never []string
	}{
		{name: "a read that found work, then a stopped claim's turn", declines: []read{found(2 * time.Hour)},
			turned: time.Hour},
		{name: "a read that found work, then a retired claim's turn", declines: []read{found(2 * time.Hour)},
			retired: time.Hour},
		{name: "a read that found work, then a read that failed over an hour ago",
			declines: []read{found(3 * time.Hour), failed(2 * time.Hour)},
			says:     []string{"found work that no branch or tag on origin holds", "starts or runs a turn"}, never: []string{"one hour after that read"}},
		{name: "a read that failed inside the hour, no kept volume", declines: []read{failed(10 * time.Minute)},
			says: []string{"The last read of its workspace failed.", "one hour after that read"}},
		{name: "a read that failed inside the hour, a kept volume", declines: []read{failed(10 * time.Minute)},
			keptVolume: true},
		// A pod no path can read is held whatever time passed. The notice names the pod, the
		// waiting role and the workspace-no-reader notice whose steps the controller follows.
		{name: "a read that found no path of the pod over an hour ago", declines: []read{noReader(2 * time.Hour)},
			says: []string{"checker of LEGION-208 cannot start", "pod pod-1", "No role runs in the pod",
				"No path in the pod can read its workspace", "workspace-no-reader"},
			never: []string{"found work that no branch or tag on origin holds", "confirms that the workspace"}},
		// The work a read found survives a later read of the same pod that found no reader: the
		// pod is held for that work, and no confirmation ends the wait.
		{name: "a read that found work, then a read that found no path of the same pod",
			declines: []read{found(3 * time.Hour), noReader(2 * time.Hour)},
			says:     []string{"found work that no branch or tag on origin holds", "starts or runs a turn"}, never: []string{"confirms that the workspace"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			now := time.Now().UTC()
			runner, sup, rt, issue := podWaitRunner(t, map[claim.Role]string{"checker": "pod-1"})
			runner.idleReleases = true
			if tc.keptVolume {
				rt.ScriptKeptVolume(issue.Key, now.Add(-24*time.Hour))
			}
			var turned time.Time
			if tc.turned != 0 {
				turned = now.Add(-tc.turned)
			}
			if err := sup.store.PutClaim(ctx, supervise.Claim{Token: implementer, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: claim.RoleImplementer,
				TreeEpoch: 1, Generation: 1, State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByOperator, LastTurnStart: turned}); err != nil {
				t.Fatal(err)
			}
			if tc.retired != 0 {
				if err := sup.store.PutClaim(ctx, supervise.Claim{Token: tester, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: claim.RoleTester,
					TreeEpoch: 1, Generation: 1, State: supervise.StateRetired, LastTurnStart: now.Add(-tc.retired)}); err != nil {
					t.Fatal(err)
				}
			}
			for _, decline := range tc.declines {
				if _, err := sup.store.DeclinePodReplacement(ctx, "legion", issue.Key, decline(t, now)); err != nil {
					t.Fatal(err)
				}
			}
			row := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: "checker", Task: "Check it.", Generation: issue.Generation}, now)
			row.ID = 98
			err := runner.execute(ctx, row)
			notices := outboxPodWaitHeld(t, runner, issue.Key)
			if len(tc.says) == 0 {
				if len(notices) != 0 {
					t.Errorf("the try queued the pod-wait-held notices %q, want none: the idle release of a pod no claim holds does not hold the pod for that decline", notices)
				}
				if err == nil || !strings.HasPrefix(err.Error(), pods.StartWaitsForPodPrefix) || strings.HasPrefix(err.Error(), startWaitToldPrefix) {
					t.Errorf("the try = %v, want a wait that begins %q and not %q", err, pods.StartWaitsForPodPrefix, startWaitToldPrefix)
				}
				return
			}
			if len(notices) != 1 {
				t.Fatalf("the try queued the pod-wait-held notices %q, want one: the decline holds the pod against the idle release", notices)
			}
			for _, want := range tc.says {
				if !strings.Contains(notices[0], want) {
					t.Errorf("the notice %q does not say %q", notices[0], want)
				}
			}
			for _, not := range tc.never {
				if strings.Contains(notices[0], not) {
					t.Errorf("the notice %q says %q, which it does not say of this hold", notices[0], not)
				}
			}
			if err == nil || !strings.HasPrefix(err.Error(), startWaitToldPrefix) {
				t.Errorf("the try = %v, want a wait that begins %q", err, startWaitToldPrefix)
			}
		})
	}
}

// A task with no implementation step gives its retro to the owner. The retro's work and entries
// belong to the implementer role, but the owner keeps its architect claim and App.
func TestAnOwnersRetroKeepsItsArchitectClaimsRole(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	runner, sup, _, pool := reroleRunner(t, phase.Retro, "retro")
	issue := readIssue(t, pool, "LEGION-208")
	owner := mustClaimToken(t, issue.Key, claim.RoleArchitect)
	machine := suspendedKeyedClaim(t, sup, owner, claim.RoleArchitect, "ses-owner", supervise.SuspendedByDaemon, "the owner's step ended")
	start := record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleImplementer,
		Claim: owner, Phase: phase.Retro, Generation: issue.Generation, Entry: 1, Task: "Do the owner's retro."}
	row := mustOutboxRow(t, issue.Key, start, time.Now())
	work := supervise.StartWork{Phase: start.Phase, Generation: start.Generation}
	if err := runner.readyClaimForStart(ctx, machine, owner, claim.Agent(claim.RoleArchitect), row, *issue, start, work); err != nil {
		t.Fatalf("ready the owner's claim for its retro: %v", err)
	}
	if held := machine.Claim(); held.Role != claim.RoleArchitect || held.RoleChange.From != "" {
		t.Fatalf("the owner's claim after its retro's preparation = %+v, want its architect role unchanged and no role change", held)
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
		runner.idleReleases = true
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
		if !errors.Is(first, wait.ErrWaiting) || !strings.HasPrefix(first.Error(), pods.StartWaitsForPodPrefix) || strings.HasPrefix(first.Error(), startWaitToldPrefix) {
			t.Fatalf("the try that cannot read the plan = %v, want the start's own wait, which begins %q and does not begin %q",
				first, pods.StartWaitsForPodPrefix, startWaitToldPrefix)
		}
		if notices := outboxPodWaitHeld(t, runner, issue.Key); len(notices) != 0 {
			t.Fatalf("the try that cannot read the plan queued the pod-wait-held notices %q, want none", notices)
		}

		restore()
		next := try()
		if !errors.Is(next, wait.ErrWaiting) || !strings.HasPrefix(next.Error(), pods.StartWaitsForPodPrefix) || strings.HasPrefix(next.Error(), startWaitToldPrefix) {
			t.Errorf("once the plan reads, the try = %v, want the start's wait, which begins %q and does not begin %q", next, pods.StartWaitsForPodPrefix, startWaitToldPrefix)
		}
		if notices := outboxPodWaitHeld(t, runner, issue.Key); len(notices) != 0 {
			t.Errorf("once the plan reads, the outbox holds the pod-wait-held notices %q, want none: a claim records a process in the pod", notices)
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
