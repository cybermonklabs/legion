package workflow

import (
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// seedRuleSuspendedOwner records the phase owner of issue as a claim the daemon's own rule
// suspended, the one state the boot's resume acts on (booted).
func seedRuleSuspendedOwner(t *testing.T, pool *pgxpool.Pool, project string, issue string, role claim.Role) {
	t.Helper()
	token, err := claim.NewToken(project, issue, role)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, suspended_by)
		values ($1, $2, $3, $3, $4, 1, 'ses', '/sessions/ses.jsonl', 'suspended', 0, 0, 0, 0, 'daemon')`,
		string(token), project, issue, string(role)); err != nil {
		t.Fatalf("seed the suspended %s of %s: %v", role, issue, err)
	}
}

// The boot's resume by rule marks its one start row for a slot when StartOrOwe finds the issue
// needs a slot in the phase it resumes (record.SlotRule.KeepsSlotAt). In accepting, retro and
// merging, that requires a live binding. The merger in this fixture has no live binding, so
// its start is unmarked and runnable as soon as the boot writes it. The other issue needs a
// slot but holds none. Its start waits for the slot rather than putting a worker to work on
// an issue admission has not admitted.
//
// The unbound merger can work without a slot. Its own merge ends the phase.
//
// The two issues differ in their phase and in the mark their resume carries: each is a root of
// its own running tree whose phase owner the daemon's rule suspended.
func TestTheBootsResumeRunsPastAReviewAndWaitsWhereTheIssueHoldsNoRow(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	project, err := claim.ProjectToken("LEGION")
	if err != nil {
		t.Fatal(err)
	}
	const unslotted, merging = "LEGION-208", "LEGION-209"
	seedAt(t, pool, record.Issue{Key: unslotted, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: unslotted, Project: "LEGION", Title: "waiting for a slot", Phase: phase.Implementing, Generation: 1,
		Status: "in_progress", Rank: "U"}, phase.Implementing)
	seedTreeLifecycle(t, pool, unslotted)
	seedAt(t, pool, record.Issue{Key: merging, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: merging, Project: "LEGION", Title: "merging its reviewed head", Phase: phase.Merging, Generation: 1,
		Status: "retro", Rank: "V"}, phase.Merging)
	seedRuleSuspendedOwner(t, pool, project, unslotted, claim.RoleImplementer)
	seedRuleSuspendedOwner(t, pool, project, merging, claim.RoleMerger)
	engine := testEngine(config.DesignGateRootIssues, nil)
	now := engine.now()
	// The merging issue has no live binding. Open its tree's lifecycle without seeding a slot.
	seedTreeLifecycle(t, pool, merging)

	if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "daemon", "boot:LEGION:1", intake.DaemonBooted{Boot: 1}, engine, admissionStub{}); err != nil {
		t.Fatalf("apply the boot: %v", err)
	}

	slotted := oneStartRowsOf(t, pool, merging, now)
	if len(slotted) != 1 || slotted[0].role != claim.RoleMerger || slotted[0].task == "" {
		t.Fatalf("the start rows of %s = %+v, want one row for its merger carrying its resume task", merging, slotted)
	}
	if slotted[0].needsSlot || !slotted[0].claimable {
		t.Fatalf("the boot's resume of %s = %+v, want it marked for no admission slot and runnable at once: the merging issue has no live binding",
			merging, slotted[0])
	}

	waiting := oneStartRowsOf(t, pool, unslotted, now)
	if len(waiting) != 1 || waiting[0].role != claim.RoleImplementer || waiting[0].task == "" {
		t.Fatalf("the start rows of %s = %+v, want one row for its implementer carrying its resume task", unslotted, waiting)
	}
	if !waiting[0].needsSlot || waiting[0].claimable {
		t.Fatalf("the boot's resume of %s = %+v, want it held for the issue's admission slot: the issue holds none, and a row runnable now would put its worker to work on an issue the cap has not admitted",
			unslotted, waiting[0])
	}

	seedSlot(t, pool, record.Slot{Issue: unslotted, Index: 1, AdmittedAt: now})

	after := oneStartRowsOf(t, pool, unslotted, now)
	if len(after) != 1 || after[0].id != waiting[0].id || !after[0].claimable {
		t.Fatalf("the start rows of %s once a slot names it = %+v, want the one row %d, now runnable: the row waits for the slot rather than being dropped",
			unslotted, after, waiting[0].id)
	}
	if after[0].task != waiting[0].task {
		t.Fatalf("the runnable row of %s carries task %q, want the %q the boot wrote it with", unslotted, after[0].task, waiting[0].task)
	}
}

const bootTakenOldRoot, bootTakenRoot, bootTakenMember = "LEGION-208", "LEGION-209", "LEGION-210"

// The member's run survives takeover in the old environment. Either root can be in linger
// while that run is open, but only the receiving root decides if the worker resumes.
func seedBootTakeover(t *testing.T, pool *pgxpool.Pool, parked string) {
	t.Helper()
	for i, root := range []string{bootTakenOldRoot, bootTakenRoot} {
		issue := record.Issue{Key: root, Tree: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Project: "LEGION", Title: root, Status: "in_progress", Rank: root, Generation: uint64(i + 2)}
		at := phase.Implementing
		if root == parked {
			at, issue.Status = phase.Done, "backlog"
			until := time.Now().Add(time.Hour)
			issue.LingerUntil = &until
		}
		seedAt(t, pool, issue, at)
		seedTreeLifecycle(t, pool, root)
	}
	seedAt(t, pool, record.Issue{Key: bootTakenMember, Tree: bootTakenOldRoot, Parent: new(bootTakenRoot),
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Title: "worker with an open run at takeover", Status: "in_progress", Rank: "C", Generation: 1}, phase.Implementing)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().PutIssueManager(t.Context(), tx, bootTakenMember, record.Manager{
			Tree: bootTakenRoot, ManagedAway: true, Operation: "53d3c7f4-fce4-45e6-8e68-9700f4aeb03d",
		})
	})
	seedRuleSuspendedOwner(t, pool, "legion", bootTakenMember, claim.RoleImplementer)
	if _, err := pool.Exec(t.Context(), `update claims set tree = $1 where issue = $2`, bootTakenOldRoot, bootTakenMember); err != nil {
		t.Fatalf("keep the worker's claim in the old environment: %v", err)
	}
}

func TestBootResumeFollowsLifecycleWithoutMovingTheWorker(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		parked string
		name   string
		want   int
	}{
		{bootTakenOldRoot, "old_tree_parked", 1},
		{bootTakenRoot, "receiving_tree_parked", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedBootTakeover(t, pool, tc.parked)
			engine := testEngine(config.DesignGateRootIssues, nil)
			if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "daemon", "boot:LEGION:1", intake.DaemonBooted{Boot: 1}, engine, admissionStub{}); err != nil {
				t.Fatalf("apply the boot: %v", err)
			}
			starts := superviseRowsOf(t, pool, bootTakenMember, "start")
			if len(starts) != tc.want {
				t.Fatalf("with %s parked, boot queued %d worker starts, want %d: the receiving tree governs the resume", tc.parked, len(starts), tc.want)
			}
			for _, start := range starts {
				if start.Tree != bootTakenOldRoot || start.Generation != 1 || start.Role != claim.RoleImplementer || !start.RuleResume {
					t.Fatalf("worker start = %+v, want a rule resume of the original implementer in %s at generation 1", start, bootTakenOldRoot)
				}
			}
		})
	}
}

func TestProjectReleaseBootResumesTheTransferredWorkerInItsEnvironment(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		parked string
		want   int
	}{
		{bootTakenOldRoot, 1},
		{bootTakenRoot, 0},
	} {
		t.Run(tc.parked, func(t *testing.T) {
			pool := migratedPool(t)
			seedBootTakeover(t, pool, tc.parked)
			if _, err := pool.Exec(t.Context(), `update claims set suspended_by = $1 where issue = $2`,
				supervise.SuspendedByProjectRelease, bootTakenMember); err != nil {
				t.Fatal(err)
			}
			engine := testEngine(config.DesignGateRootIssues, nil)
			if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "daemon", "boot:LEGION:1",
				intake.DaemonBooted{Boot: 1}, engine, admissionStub{}); err != nil {
				t.Fatal(err)
			}
			starts := superviseRowsOf(t, pool, bootTakenMember, "start")
			if len(starts) != tc.want {
				t.Fatalf("with %s parked, project release boot queued %d starts, want %d", tc.parked, len(starts), tc.want)
			}
			for _, start := range starts {
				if start.Tree != bootTakenOldRoot || start.Generation != 1 || start.Role != claim.RoleImplementer || !start.RuleResume {
					t.Fatalf("project release start = %+v, want the retained implementer in %s", start, bootTakenOldRoot)
				}
			}
		})
	}
}

func TestStrandedFollowsLifecycleBeforeEnvironmentJoin(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		parked string
		name   string
		want   int
	}{
		{bootTakenOldRoot, "old_tree_parked", 1},
		{bootTakenRoot, "receiving_tree_parked", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedBootTakeover(t, pool, tc.parked)
			failed := strandedClaim(t, bootTakenOldRoot, bootTakenMember, claim.RoleImplementer, supervise.StateFailed)
			if _, err := pool.Exec(t.Context(), `update claims set state = 'failed', suspended_by = '' where token = $1`, failed.Token); err != nil {
				t.Fatalf("record the failed worker: %v", err)
			}
			seedRecord(t, pool, func(tx pgx.Tx) error {
				named, err := Stranded(t.Context(), tx, record.NewStore(), "LEGION", nil, []supervise.Claim{failed}, nil, time.Now())
				if err != nil {
					return err
				}
				if len(named) != tc.want || (len(named) != 0 && named[0].Token != failed.Token) {
					t.Errorf("with %s parked, stranded claims = %v, want %d of the failed worker %s: the receiving tree governs the report",
						tc.parked, tokensOf(named), tc.want, failed.Token)
				}
				return nil
			})
		})
	}
}

// The boot's resume by rule leaves a root's architect alone, at admitted as in accepting, though
// the architect works both: admitted is its own, and accepting is the owner's acceptance, the step
// its claim works (record.PlaceRole). The architect's claim
// is started with its tree by admission and sent the work of its entry by admission's sweep, so
// the phase owners the boot reads (suspendedPhaseOwners) name no architect, and the boot writes
// no start for one whatever source suspended its claim. The control is a phase worker of a
// running tree, which the same boot resumes.
func TestTheBootsResumeStartsNoArchitectAtAdmittedOrAccepting(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	project, err := claim.ProjectToken("LEGION")
	if err != nil {
		t.Fatal(err)
	}
	const admitted, accepting, working = "LEGION-210", "LEGION-211", "LEGION-212"
	for _, seeded := range []struct {
		key   string
		stand phase.Phase
		role  claim.Role
	}{
		{admitted, phase.Admitted, claim.RoleArchitect},
		{accepting, phase.Accepting, claim.RoleArchitect},
		{working, phase.Implementing, claim.RoleImplementer},
	} {
		seedAt(t, pool, record.Issue{Key: seeded.key, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
			Tree: seeded.key, Project: "LEGION", Title: "a root in " + string(seeded.stand), Phase: seeded.stand, Generation: 1,
			Status: "in_progress", Rank: seeded.key}, seeded.stand)
		seedTreeLifecycle(t, pool, seeded.key)
		seedRuleSuspendedOwner(t, pool, project, seeded.key, seeded.role)
	}
	engine := testEngine(config.DesignGateRootIssues, nil)
	now := engine.now()

	if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "daemon", "boot:LEGION:1", intake.DaemonBooted{Boot: 1}, engine, admissionStub{}); err != nil {
		t.Fatalf("apply the boot: %v", err)
	}

	for _, root := range []string{admitted, accepting} {
		if rows := oneStartRowsOf(t, pool, root, now); len(rows) != 0 {
			t.Fatalf("the start rows of %s after the boot = %+v, want none: the boot's resume reads no architect as a phase owner", root, rows)
		}
	}
	if rows := oneStartRowsOf(t, pool, working, now); len(rows) != 1 || rows[0].role != claim.RoleImplementer {
		t.Fatalf("the start rows of %s after the boot = %+v, want the one resume of its implementer: the control that the boot ran", working, rows)
	}
}

// The boot resumes both suspended agents when two open steps have the same role. The role's
// current phases row deliberately belongs to b, not a. Each start must name its own claim, task
// and entry work. Two steps sharing keyed agent k remain one owner and one start. Task z, needing a
// and b and not started, is the plan's one task that no task needs, as intake requires
// (record.HoldPlanSinks).
//
// Negative control: keep only the first open step before resolving suspended workers. Task b
// then gets no start in the distinct-agents case.
func TestTheBootResumesEachTasksSuspendedClaimOfOneRole(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		agents []claim.Agent
		key    string
	}{
		{name: "two distinct claims", agents: []claim.Agent{"implementer-a", "implementer-b"}},
		{name: "one shared keyed claim", agents: []claim.Agent{"k", "k"}, key: ":k"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			root := stepRoot(t, pool, phase.Implementing)
			seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
			seedTasks(t, pool, root.Key, root.Generation,
				planTask{id: "a", steps: []string{"implementer" + tc.key}, agents: tc.agents[:1], state: record.TaskRunning, place: stepPlace(1)},
				planTask{id: "b", steps: []string{"implementer" + tc.key}, agents: tc.agents[1:], state: record.TaskRunning, place: stepPlace(1)},
				planTask{id: "z", steps: []string{"reviewer"}, agents: []claim.Agent{"reviewer-z"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
			type resumed struct {
				token claim.Token
				task  string
			}
			var want []resumed
			for i, task := range []string{"a", "b"} {
				token := agentClaim(t, root.Key, tc.agents[i])
				seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleImplementer, Claim: token,
					StepTask: task, StepPlace: 1, Entry: int64(i + 1), EntryTask: "work of " + task})
				seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: task, Kind: record.PlaceStep, Place: 1}, token,
					record.RunEntry{Entry: int64(i + 1), Task: "work of " + task}, stepClock, true)
				if !slices.ContainsFunc(want, func(other resumed) bool { return other.token == token }) {
					seedSuspendedAgent(t, pool, root.Key, claim.RoleImplementer, tc.agents[i])
					want = append(want, resumed{token: token, task: task})
				}
			}
			// This suspended role-level claim works neither task.
			seedSuspendedAgent(t, pool, root.Key, claim.RoleImplementer, "implementer")
			engine := testEngine(config.DesignGateRootIssues, nil)
			var got []resumed
			for _, owner := range bootOwners(t, pool, engine) {
				if owner.role != claim.RoleImplementer || owner.scope.issue.Phase != phase.Implementing {
					t.Fatalf("the boot's owner = %+v, want the implementer at implementing", owner)
				}
				got = append(got, resumed{token: owner.token, task: owner.scope.Task()})
			}
			if !slices.Equal(got, want) {
				t.Fatalf("the boot's owners = %+v, want %+v: each distinct task claim once", got, want)
			}

			if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "daemon", "boot:LEGION:1", intake.DaemonBooted{Boot: 1}, engine, admissionStub{}); err != nil {
				t.Fatalf("apply the boot: %v", err)
			}

			got = nil
			for _, start := range superviseRowsOf(t, pool, root.Key, "start") {
				if start.Role != claim.RoleImplementer || start.Phase != phase.Implementing || !start.RuleResume || start.Task != "work of "+start.PlanTask {
					t.Fatalf("the boot's start = %+v, want the implementer's rule resume on its own task's work", start)
				}
				got = append(got, resumed{token: start.Claim, task: start.PlanTask})
			}
			if !slices.Equal(got, want) {
				t.Fatalf("the boot's resumes = %+v, want %+v: each distinct task claim on its own task", got, want)
			}
		})
	}
}
