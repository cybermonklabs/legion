package workflow

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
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

	if _, err := intake.ApplyFact(t.Context(), countedFixturePool(pool), "daemon", "boot:LEGION:1", intake.DaemonBooted{Boot: 1}, engine, admissionStub{}); err != nil {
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

	if _, err := intake.ApplyFact(t.Context(), countedFixturePool(pool), "daemon", "boot:LEGION:1", intake.DaemonBooted{Boot: 1}, engine, admissionStub{}); err != nil {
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
// and entry work. Two steps sharing keyed agent k remain one owner and one start.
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
				planTask{id: "b", steps: []string{"implementer" + tc.key}, agents: tc.agents[1:], state: record.TaskRunning, place: stepPlace(1)})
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

			if _, err := intake.ApplyFact(t.Context(), countedFixturePool(pool), "daemon", "boot:LEGION:1", intake.DaemonBooted{Boot: 1}, engine, admissionStub{}); err != nil {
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

// The boot resumes one task's suspended merger whatever another task that merges by itself holds.
// Tasks a and b of LEGION-208 stand at their merges, each merging by itself, and the merger is the
// rule-suspended claim of the merge of the task whose pull request is open, #42. The other task's
// #45 then merges into the branch of another issue, which moves nothing, so that task stays at its
// merge with nothing left for the merger there; the boot's sweep takes no merge. The boot still
// names the merger, on the open task's merge. Two orders:
//   - the open task a first, the other task b after it: b, the last unfinished task in id order, is
//     the task the issue-wide merge row names;
//   - the other task a first, the open task b after it: one claim works both merges, so a's merge,
//     which has no work, comes first among the steps the boot reads that claim on.
//
// The faults it catches are the boot's resume judged on the issue-wide merge (its control:
// suspendedPhaseOwners skipping the issue while the issue-wide merge row's pull request is merged,
// the former PhaseFinished, under which in the first order b's merged #45 leaves a's merger
// suspended), and a finished merge answering for the claim before it is passed over (its control:
// suspendedPhaseOwners judging a step finished after it marks its claim answered, under which in
// the second order a's finished merge takes the claim and b's merger stays suspended).
func TestTheBootResumesOneTasksMergerBesideAnotherTasksMergeIntoAnotherIssuesBranch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		open, stacked string
	}{
		{name: "the open task first", open: "a", stacked: "b"},
		{name: "the other task first", open: "b", stacked: "a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			root := stepRoot(t, pool, phase.Merging)
			merge := record.TaskPlace{Kind: record.PlaceMerge}
			seedTasks(t, pool, root.Key, root.Generation,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskRunning, place: merge},
				planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-2"}, state: record.TaskRunning, place: merge})
			branches := map[string]string{"a": claim.IssueBranch(root.Key), "b": claim.IssueBranch(root.Key) + ".b"}
			for task, branch := range branches {
				seedTaskBranch(t, pool, root.Key, task, branch)
			}
			seedPR(t, pool, record.PullRequest{Issue: root.Key, Repo: "sjawhar/legion", Branch: branches[tc.open], Number: 42,
				Base: "main", HeadSHA: "head-open", State: record.PullRequestOpen, Failing: []string{}})
			stacked := record.PullRequest{Issue: root.Key, Repo: "sjawhar/legion", Branch: branches[tc.stacked], Number: 45,
				Base: "legion/LEGION-999", HeadSHA: "head-stacked", State: record.PullRequestOpen, Failing: []string{}}
			seedPR(t, pool, stacked)
			token := claim.Token(treeRoleToken(t, root.Key, claim.RoleMerger))
			seedRunAt(t, pool, root.Key, root.Generation, merge.StepPlace(tc.open), token, record.RunEntry{Entry: 1}, stepClock, true)
			seedRuleSuspendedOwner(t, pool, "legion", root.Key, claim.RoleMerger)
			seedTreeLifecycle(t, pool, root.Key)
			engine := returnEngine()
			if owners := bootOwners(t, pool, engine); len(owners) != 1 || owners[0].scope.Task() != "a" {
				t.Fatalf("premise: the boot's owners %+v while both pull requests are open, want the merger on a's merge, the first", owners)
			}

			stacked.State, stacked.MergeSHA, stacked.MergedAt, stacked.MergedIntoIssueBase = record.PullRequestMerged, "merge-stacked", stepClock, true
			seedPR(t, pool, stacked)
			applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error { return engine.sweepMerged(ctx, tx) })
			if owners := bootOwners(t, pool, engine); len(owners) != 1 || owners[0].scope.Task() != tc.open {
				t.Fatalf("after %s's merge into another issue's branch and the boot's sweep, the boot's owners %+v, want the merger on %s's merge: its #42 is open",
					tc.stacked, owners, tc.open)
			}
		})
	}
}
