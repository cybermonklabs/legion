package daemon

import (
	"context"
	"errors"
	"slices"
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
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// podRolesRuntime is the fake runtime with an issue pod built before some roles of the
// deployment: lacks names each such role, and each slot the pod has none of, with the uid of the
// pod (runtime.IssuePodRoles). A slot is the name its claim's token ends in. oldLaunchers names
// each slot whose launcher in the pod of that uid said in its hello no credential wait, as a
// launcher of an image before that wait says it, until a replacement takes that pod (replaced);
// nil is a pod whose launchers all wait.
type podRolesRuntime struct {
	*fake.Runtime
	lacks        map[claim.Role]string
	oldLaunchers map[claim.Agent]string
}

func (r podRolesRuntime) PodLacksRole(_ string, role claim.Role) (string, bool) {
	pod, lacks := r.lacks[role]
	return pod, lacks
}

// SlotWaitsForCredential answers the pod's uid and no wait for a slot of oldLaunchers while its
// pod stands, and otherwise that the launcher waits for a start's credential, as the Sandbox
// runtime answers a launcher of this release and a slot with no launcher connected: the pod that
// replaces an old one is built by this release.
func (r podRolesRuntime) SlotWaitsForCredential(_ string, slot claim.Agent) (string, bool, error) {
	pod, old := r.oldLaunchers[slot]
	if !old || r.replaced(pod) {
		return "", true, nil
	}
	return pod, false, nil
}

// replaced is whether a replacement took pod: a round's through a process (ReplacePod) or by the
// issue (ReplaceIssuePod).
func (r podRolesRuntime) replaced(pod string) bool {
	for _, call := range r.CallsOf("ReplacePod") {
		if call.Pod.Locator != nil && call.Pod.Locator.Sandbox != nil && call.Pod.Locator.Sandbox.PodUID == pod {
			return true
		}
	}
	return slices.ContainsFunc(r.CallsOf("ReplaceIssuePod"), func(call fake.Call) bool { return call.PodUID == pod })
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
	sup.deps.Runtime = podRolesRuntime{Runtime: rt, lacks: lacks}
	sup.store = outboxTreeStore(t, pool, issue.Key)
	runner := &outbox{log: quietLogger(), now: time.Now, pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
		},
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
			if err == nil || !strings.HasPrefix(err.Error(), pods.StartWaitsForPodPrefix) {
				t.Errorf("the start's text = %v, want it to begin %q", err, pods.StartWaitsForPodPrefix)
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

// A start reaches the claim its row names, which runs in the slot of its agent, on the role of
// the step: a keyed agent, `implementer` here, on the step of a role the pod was built before,
// `checker`. The launch needs both of the pod (the runtime's kept-pod fence reads both), so the
// start waits on its row where the pod lacks either, its text naming the one it lacks and how the
// pod was made: before the deployment defined the role, or without the slot, which the plan, not
// the deployment, names. It asks the runtime for nothing: a launch refused for the role would be
// charged as a launch failure.
func TestAKeyedAgentsStartWaitsWhereThePodLacksItsSlotOrTheRoleOfItsStep(t *testing.T) {
	t.Parallel()
	implementer, err := claim.NewToken("legion", "LEGION-208", claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	checker, err := claim.NewToken("legion", "LEGION-208", "checker")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		claim claim.Token
		role  claim.Role
		// names is what the wait's text says of the pod it lacks, and told what the controller's
		// notice says of it.
		names, told string
	}{
		{"the pod holds the slot and lacks the role of the step", implementer, "checker",
			"was built before the deployment defined checker, the role of its step", "was made before the deployment defined checker, the role of its step"},
		{"the pod lacks the slot and holds the role of the step", checker, claim.RoleTester,
			"was built without checker, the slot of the claim's agent", "was made without checker, the slot of the claim's agent"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runner, sup, rt, issue := podWaitRunner(t, map[claim.Role]string{"checker": "pod-1"})
			row := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: tc.role, Claim: tc.claim, Task: "Check it.", Generation: issue.Generation}, time.Now())
			row.ID = 95

			err := runner.execute(context.Background(), row)
			if !errors.Is(err, wait.ErrWaiting) || !errors.Is(err, runtime.ErrAwaitsPodUpdate) {
				t.Errorf("the start = %v, want a wait that is runtime.ErrAwaitsPodUpdate", err)
			}
			if err == nil || !strings.HasPrefix(err.Error(), pods.StartWaitsForPodPrefix) || !strings.Contains(err.Error(), tc.names) {
				t.Errorf("the start's text = %v, want it to begin %q and name %q", err, pods.StartWaitsForPodPrefix, tc.names)
			}
			if _, found := sup.Machine(tc.claim); found {
				t.Errorf("the start made the claim %s, want none while it waits", tc.claim)
			}
			if spawns, resumes := rt.CallsOf("Spawn"), rt.CallsOf("Resume"); len(spawns)+len(resumes) > 0 {
				t.Errorf("the runtime was asked %d spawns and %d resumes, want none", len(spawns), len(resumes))
			}
			// No claim records a process in the pod and the idle release is off, so the controller
			// is told of the wait, naming the same.
			if notices := outboxPodWaitHeld(t, runner, issue.Key); len(notices) != 1 || !strings.Contains(notices[0], tc.told) {
				t.Errorf("the pod-wait-held notices = %q, want one that says %q", notices, tc.told)
			}
			// The notice names the start as `legion state` names a claim (api.ClaimNameInIssue):
			// neither claim here is named for the role of its step, so each is named by that role
			// with its token beside it, and two claims of one role read apart.
			start := api.ClaimNameInIssue(tc.role, tc.claim)
			if notices := outboxPodWaitHeld(t, runner, issue.Key); len(notices) == 1 &&
				!strings.Contains(notices[0], start) {
				t.Errorf("the pod-wait-held notice %q does not name the start %q", notices[0],
					start)
			}
		})
	}
}

// A role the issue's plan defines has no pod resources of its own: it takes none of the settings
// the deployment keys by its name (runtime.SpawnSpec.PlanRole), and it acts as the App of its type
// in the slot it runs in. So the start of its step, run by a keyed agent in the slot of another
// role (plan `implementer:a prober:a`), judges the pod by that slot alone: no pod of the issue is
// built with a slot named for the plan's role, and no drift adds one, so a wait for it would never
// end. Where the pod lacks the slot, the start still waits, naming the slot.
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

// Under a deployment with no idle release (idle_minutes: 0), main's rule never ends a wait for a
// pod built before a role, and where no claim records a process in that pod no update round opens
// over it either: nothing ends the wait until an operator acts, so the controller is told, once
// for each wait that finds no process in the pod.
// Where a claim records a process there, the round the wait opens asks each role to push and
// replaces the pod once its read of the workspace is clean (TestARoundForAWaitingStartKeepsAPodThatHoldsWorkUntilAClaimTurns),
// and the controller is told nothing; where the idle release is on, main's rule ends the wait.
func TestAWaitUnderADeploymentWithNoIdleReleaseIsToldOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	implementer, err := claim.NewToken("legion", "LEGION-208", claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	setup := func(t *testing.T, idleReleases bool) (*outbox, func(state supervise.ClaimState, recorded bool), func() error) {
		t.Helper()
		runner, sup, _, issue := podWaitRunner(t, map[claim.Role]string{"checker": "pod-1"})
		st := sup.store
		runner.idleReleases = idleReleases
		store := func(state supervise.ClaimState, recorded bool) {
			t.Helper()
			c := supervise.Claim{Token: implementer, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: claim.RoleImplementer,
				TreeEpoch: 1, Generation: 1, State: state}
			if state == supervise.StateSuspended {
				c.SuspendedBy = supervise.SuspendedByOperator
			}
			if recorded {
				c.Locator = podUpdateLocator(implementer, issue.Key, "pod-1")
			}
			if err := st.PutClaim(ctx, c); err != nil {
				t.Fatal(err)
			}
		}
		row := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: "checker", Task: "Check it.", Generation: issue.Generation}, time.Now())
		row.ID = 94
		try := func() error {
			err := runner.execute(ctx, row)
			if err != nil {
				row.LastError = err.Error()
			}
			return err
		}
		return runner, store, try
	}

	t.Run("no claim records a process", func(t *testing.T) {
		runner, store, try := setup(t, false)
		store(supervise.StateSuspended, false)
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
		// The start names no claim, so it starts the checker's own claim, which the notice names
		// by its role alone (api.ClaimNameInIssue).
		own, err := claim.NewToken("legion", "LEGION-208", "checker")
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(notices[0], string(own)) {
			t.Errorf("the notice's reason %q names the checker's own claim by its token %s, "+
				"want its role alone", notices[0], own)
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
		runner, store, try := setup(t, false)
		store(supervise.StateIdle, true)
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
		store(supervise.StateSuspended, false)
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
		runner, store, try := setup(t, true)
		store(supervise.StateSuspended, false)
		_ = try()
		_ = try()
		if notices := outboxPodWaitHeld(t, runner, "LEGION-208"); len(notices) != 0 {
			t.Errorf("the tries queued %d pod-wait-held notices, want none: main's rule ends that wait", len(notices))
		}
	})
}

// A start of the checker that waits on the pod while a decline of that pod stands is told to the
// controller once, whatever the idle release is, where the walk holds the pod's round back for
// that decline: a claim records a process in the pod and the decline's read came after the start
// was queued (podKeepStands), or no claim records a process in the pod or waits on it, so no round
// can open and the idle release holds the pod for the decline. The notice names the checker, the
// pod, what the read found and what ends the wait; the row's next try tells nobody. A decline read
// before the start was queued holds no round back, since the walk opens the round over it, and
// the start tells nobody. The control is the fence as it stood, which told only a wait under no
// idle release with no process in the pod, so every case here was silent.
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
		round        bool
	}{
		{name: "a keep read after the start was queued, the idle release on", idleReleases: true, recorded: true,
			declinedAt: queued.Add(time.Minute), told: true, round: true},
		{name: "a keep read after the start was queued, the idle release off", recorded: true,
			declinedAt: queued.Add(time.Minute), told: true, round: true},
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
					row.LastError = err.Error()
				}
				return err
			}
			first := try()
			notices := outboxPodWaitHeld(t, runner, issue.Key)
			if !tc.told {
				if len(notices) != 0 {
					t.Errorf("the try queued the pod-wait-held notices %q, want none: the walk opens the round over a decline read before the start", notices)
				}
				if first == nil || strings.HasPrefix(first.Error(), startWaitToldPrefix) {
					t.Errorf("the try = %v, want a wait that does not begin %q", first, startWaitToldPrefix)
				}
				return
			}
			if len(notices) != 1 {
				t.Fatalf("the first try queued %d pod-wait-held notices (%q), want one", len(notices), notices)
			}
			wants := []string{"checker", issue.Key, "pod-1", "work that no branch or tag on origin holds", "starts or runs a turn"}
			if tc.round {
				wants = append(wants, "opens the update round")
			} else {
				wants = append(wants, "opens no update round", "legion claims resume")
			}
			for _, want := range wants {
				if !strings.Contains(notices[0], want) {
					t.Errorf("the notice %q does not name %q", notices[0], want)
				}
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

// A start that waits on its pod keeps the text of its wait while the outbox cannot read whether
// the issue's plan defines a role it judges a wait by: the walk lists a waiting start by that text
// alone (record.Store.StartsWaitingForPod), and reads the same failure, so the start must stay in
// that list. Two reads can fail. The fence's: a start of the checker waits behind a decline read
// after it was queued, and another start waits on the pod, a keyed agent's of prober in the
// reviewer's slot, whose role the fence must read to date the oldest wait (startHeldByDecline). No
// decline holds the start then, so it keeps its own wait and nobody is told; once the read answers,
// the next try tells the controller once, as for any start that waits behind a decline. And the
// start's own: a keyed agent's start of prober in the implementer's slot, whose role decides what
// the pod lacks of it (roleWaitsForItsPod), keeps the wait its last try left, and a start that does
// not wait yet fails with the read's error.
//
// The fault it guards: the failed read's error replaces the row's wait, the walk no longer lists
// the start, and a boot reading then ends a round only that start opened, as one over drift that
// drains.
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

	t.Run("the fence's read of another wait", func(t *testing.T) {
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
		if _, err := runner.pool.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, created_at)
			values ($1, $2, $3, 1, now() + interval '1 day', $4, $5)`, string(probe.Kind), probe.Issue, probe.Payload,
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
		if next == nil || !strings.HasPrefix(next.Error(), startWaitToldPrefix) {
			t.Errorf("once the plan reads, the try = %v, want a wait that begins %q", next, startWaitToldPrefix)
		}
		if notices := outboxPodWaitHeld(t, runner, issue.Key); len(notices) != 1 || !strings.Contains(notices[0], "checker") {
			t.Errorf("once the plan reads, the outbox holds the pod-wait-held notices %q, want one that names the checker", notices)
		}
	})

	t.Run("the start's own read", func(t *testing.T) {
		t.Parallel()
		runner, _, _, issue := podWaitRunner(t, map[claim.Role]string{"prober": "pod-1", claim.RoleImplementer: "pod-1"})
		restore := unreadablePlanRoles(t, runner.pool)
		defer restore()
		waits := pods.StartWaitsForPodPrefix + "prober of " + issue.Key + ": the pod pod-1 was built without implementer, the slot of the claim's agent; its update round or its release replaces it"
		row := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: "prober", Claim: implementer, Task: "Probe it.", Generation: issue.Generation}, queued)
		row.ID, row.LastError = 98, waits
		if err := runner.execute(ctx, row); !errors.Is(err, wait.ErrWaiting) || err.Error() != waits {
			t.Errorf("the try of a start that waits = %v, want the wait its last try left, %q", err, waits)
		}
		row.LastError = ""
		if err := runner.execute(ctx, row); err == nil || errors.Is(err, wait.ErrWaiting) || !strings.Contains(err.Error(), "read whether its plan defines the role prober") {
			t.Errorf("the first try of the start = %v, want the read's error, which is no wait", err)
		}
	})
}
