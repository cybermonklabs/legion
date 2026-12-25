package workflow

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func seedReleaseStopped(t *testing.T, pool *pgxpool.Pool, issue string, role claim.Role, given int64) claim.Token {
	t.Helper()
	project, err := claim.ProjectToken("LEGION")
	if err != nil {
		t.Fatal(err)
	}
	token, tree := claim.ControllerToken(project), ""
	if role != claim.RoleController {
		if token, err = claim.NewToken(project, issue, role); err != nil {
			t.Fatal(err)
		}
		tree = "LEGION-208"
	}
	seedReleaseStoppedToken(t, pool, issue, tree, token, role, given)
	return token
}

func seedReleaseStoppedToken(t *testing.T, pool *pgxpool.Pool, issue, tree string, token claim.Token, role claim.Role, given int64) {
	t.Helper()
	project, err := claim.ProjectToken("LEGION")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, suspended_by, given_entry)
		values ($1, $2, $3, $4, $5, 1, $6, '/sessions/ses.jsonl', 'suspended', 0, 0, 0, 0, 'project_release', $7)`,
		string(token), project, tree, issue, string(role), "ses-"+string(token), given); err != nil {
		t.Fatalf("seed the %s %s the project release stopped: %v", issue, role, err)
	}
}

func TestTheBootStartsEachClaimTheProjectReleaseStoppedOnce(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ctx := t.Context()
	root := "LEGION-208"
	seedAt(t, pool, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root,
		Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", HandedOver: true}, phase.Implementing)
	seedSlot(t, pool, record.Slot{Issue: root, Index: 0})
	child := func(key string, p phase.Phase, status string) {
		issue := record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root,
			Parent: &root, Project: "LEGION", Title: key, Phase: p, Generation: 1, Status: status, Rank: "V"}
		if p == phase.Done {
			seedIssue(t, pool, issue)
		} else {
			seedAt(t, pool, issue, p)
		}
	}
	child("LEGION-209", phase.Testing, "in_progress")
	child("LEGION-210", phase.Implementing, "in_progress")
	child("LEGION-211", phase.Implementing, "in_progress")
	child("LEGION-212", phase.Done, "done")

	seedReleaseStopped(t, pool, root, claim.RoleArchitect, 0)
	levelOwner := seedReleaseStopped(t, pool, root, claim.RoleImplementer, seededEntry)
	seedPhase(t, pool, record.PhaseRow{Issue: root, Role: claim.RoleImplementer, Claim: levelOwner})
	seedEntry(t, pool, root, claim.RoleImplementer, record.RunEntry{Entry: seededEntry, Task: "Implement the root."}, seededRaisedAt)
	seedReleaseStopped(t, pool, root, claim.RolePlanner, 0)

	behindOwner := seedReleaseStopped(t, pool, "LEGION-209", claim.RoleTester, seededEntry-1)
	behindTask := "Test LEGION-209 again: the implementer pushed a fix."
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-209", Role: claim.RoleTester, Claim: behindOwner})
	seedEntry(t, pool, "LEGION-209", claim.RoleTester, record.RunEntry{Entry: seededEntry, Task: behindTask}, seededRaisedAt)

	cutTurn := seedReleaseStopped(t, pool, "LEGION-210", claim.RoleImplementer, 0)
	if _, err := pool.Exec(ctx, `insert into pending_task_deliveries (claim_token, delivery_id, task, phase, generation, queued_at)
		values ($1, 'outbox:7', 'Implement LEGION-210.', 'implementing', 1, now())`, string(cutTurn)); err != nil {
		t.Fatalf("seed the task of the turn the release cut: %v", err)
	}

	started := seedReleaseStopped(t, pool, "LEGION-211", claim.RoleImplementer, seededEntry-1)
	startedTask := "Implement LEGION-211 on entry 4."
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-211", Role: claim.RoleImplementer, Claim: started})
	seedEntry(t, pool, "LEGION-211", claim.RoleImplementer, record.RunEntry{Entry: seededEntry, Task: startedTask}, seededRaisedAt)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		row, err := record.NewOutboxRow("LEGION-211", record.SuperviseRequest{Op: "start", Tree: root, Role: claim.RoleImplementer,
			Task: startedTask, Generation: 1, Phase: phase.Implementing, Entry: seededEntry}, time.Now())
		if err != nil {
			return err
		}
		return record.NewStore().Enqueue(ctx, tx, row)
	})

	lookOpened := time.Date(2026, 9, 22, 0, 0, 0, 0, time.UTC)
	const lookID = "LOOKIDOFLEGION212LOOKTWO00"
	seedReleaseStopped(t, pool, "LEGION-212", claim.RoleTester, 0)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().PutProductionCheck(ctx, tx, record.ProductionCheck{
			Issue: "LEGION-212", Project: "LEGION", Tree: root, Repo: "acme/widgets", Number: 12, MergeSHA: "merge-12",
			OpenedAt: lookOpened, BoundAt: lookOpened.Add(24 * time.Hour), Role: claim.RoleTester, Looks: 2, LookOpen: true,
			LookWakeAt: &lookOpened, LastWakeKind: wakeMerge, LastWakeDetail: "merge-12", LastWakeAt: &lookOpened,
			LookID: lookID, LookIDLook: 2, LookIDOpenedAt: lookOpened,
		})
	})

	seedReleaseStopped(t, pool, "", claim.RoleController, 0)

	if _, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "daemon", "boot:LEGION:1", intake.DaemonBooted{Boot: 1},
		testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
		t.Fatalf("apply the boot: %v", err)
	}

	one := func(t *testing.T, issue string, role claim.Role) record.SuperviseRequest {
		t.Helper()
		starts := roleStartsOf(t, pool, issue, role)
		if len(starts) != 1 {
			t.Fatalf("the boot left %s's %s the starts %+v, want exactly one", issue, role, starts)
		}
		return starts[0]
	}
	taskless := func(t *testing.T, start record.SuperviseRequest, wantPhase phase.Phase) {
		t.Helper()
		if start.Task != "" || start.Entry != 0 || start.Phase != wantPhase || !start.RuleResume || start.NeedsSlot || start.CheckLook != 0 {
			t.Fatalf("the boot's start = %+v, want one with no task, no entry, phase %q, the ruleResume mark and no slot", start, wantPhase)
		}
	}
	resuming := func(t *testing.T, start record.SuperviseRequest, issue record.Issue, entry int64) {
		t.Helper()
		if want := phaseResumeTask(t, pool, testEngine(config.DesignGateRootIssues, nil), issue.Key); start.Task != want || !start.ResumeTask ||
			start.Entry != entry || !start.ResendEntry || start.Phase != issue.Phase || !start.RuleResume || start.NeedsSlot || start.CheckLook != 0 {
			t.Fatalf("the boot's start = %+v, want one of phase %q carrying the resume task %q, marked ResumeTask and ruleResume, a level resume of entry %d and no slot",
				start, issue.Phase, want, entry)
		}
	}

	t.Run("the tree's architect", func(t *testing.T) {
		taskless(t, one(t, root, claim.RoleArchitect), "")
	})
	t.Run("a phase owner level with its entry", func(t *testing.T) {
		resuming(t, one(t, root, claim.RoleImplementer), record.Issue{Key: root, Title: "root", Phase: phase.Implementing}, seededEntry)
	})
	t.Run("a phase owner behind its entry", func(t *testing.T) {
		start := one(t, "LEGION-209", claim.RoleTester)
		if start.Task != behindTask || start.Entry != seededEntry || start.Phase != phase.Testing || !start.RuleResume {
			t.Fatalf("the boot's start of the tester behind its entry = %+v, want entry %d's work %q at that entry, in testing, marked ruleResume",
				start, seededEntry, behindTask)
		}
	})
	t.Run("a role of an earlier phase", func(t *testing.T) {
		taskless(t, one(t, root, claim.RolePlanner), "")
	})
	t.Run("a cut turn holding its task", func(t *testing.T) {
		resuming(t, one(t, "LEGION-210", claim.RoleImplementer), record.Issue{Key: "LEGION-210", Title: "LEGION-210", Phase: phase.Implementing}, 0)
	})
	t.Run("the role of an open production check look", func(t *testing.T) {
		start := one(t, "LEGION-212", claim.RoleTester)
		if start.CheckLook != 2 || !start.CheckOpenedAt.Equal(lookOpened) || start.LookID != lookID || start.Task != "" || start.Phase != "" || !start.RuleResume {
			t.Fatalf("the boot's start of the check's tester = %+v, want look 2 of the check opened %s again with the look's own id, with no task and no phase, marked ruleResume",
				start, lookOpened)
		}
		if check := productionCheck(t, pool, "LEGION-212"); check.Looks != 2 || !check.LookOpen {
			t.Fatalf("the check after the boot = %+v, want it still at look 2, open: the boot opens no next look", check)
		}
	})
	t.Run("a claim admission's pass already started", func(t *testing.T) {
		start := one(t, "LEGION-211", claim.RoleImplementer)
		if start.Task != startedTask || start.RuleResume {
			t.Fatalf("the start of the implementer admission started = %+v, want admission's own and no second", start)
		}
	})
	t.Run("the controller", func(t *testing.T) {
		if got := superviseRequests(t, pool, "start"); got["/"+string(claim.RoleController)] != 0 {
			t.Fatalf("the boot queued starts %v, want none of the controller, which its keeper resumes", got)
		}
	})
	if got, want := superviseRequests(t, pool, "start"), map[string]int{
		root + "/architect": 1, root + "/implementer": 1, root + "/planner": 1, "LEGION-209/tester": 1,
		"LEGION-210/implementer": 1, "LEGION-211/implementer": 1, "LEGION-212/tester": 1,
	}; !sameCounts(got, want) {
		t.Fatalf("the boot queued starts %v, want %v", got, want)
	}
}

func TestTheBootStartsAnArchitectTheProjectReleaseStoppedAtAdmittedWithNoTask(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root := "LEGION-208"
	seedIssue(t, pool, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root,
		Project: "LEGION", Title: "root", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "U"})
	seedTreeLifecycle(t, pool, root)
	architect := seedReleaseStopped(t, pool, root, claim.RoleArchitect, seededEntry-1)
	seedPhase(t, pool, record.PhaseRow{Issue: root, Role: claim.RoleArchitect, Claim: architect, Entry: seededEntry,
		EntryTask: "Write the root's spec.", EntryRaisedAt: seededRaisedAt})

	if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "daemon", "boot:LEGION:1", intake.DaemonBooted{Boot: 1},
		testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
		t.Fatalf("apply the boot: %v", err)
	}

	starts := roleStartsOf(t, pool, root, claim.RoleArchitect)
	if len(starts) != 1 {
		t.Fatalf("the boot left the architect stopped at admitted the starts %+v, want exactly one", starts)
	}
	if start := starts[0]; start.Task != "" || start.Entry != 0 || start.Phase != "" || !start.RuleResume || start.NeedsSlot {
		t.Fatalf("the boot's start of the architect stopped at admitted = %+v, want one with no task, no entry and no phase, marked ruleResume and waiting for no slot",
			start)
	}
}

func TestTheBootStartsARootArchitectTheProjectReleaseStoppedAtTheTreesRun(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root := "LEGION-208"
	seedIssue(t, pool, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root,
		Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 2, TreeGeneration: 1, Status: "in_progress", Rank: "U",
		HandedOver: true})
	seedSlot(t, pool, record.Slot{Issue: root, Index: 0})
	seedReleaseStopped(t, pool, root, claim.RoleArchitect, 0)
	stored := storedIssue(t, pool, root)
	if stored.GenerationOf("start", claim.RoleArchitect) != 1 || stored.Generation != 2 {
		t.Fatalf("the root as stored = generation %d, tree's run %d; want 2 and 1: the case's premise", stored.Generation, stored.TreeGeneration)
	}

	if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "daemon", "boot:LEGION:1", intake.DaemonBooted{Boot: 1},
		testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
		t.Fatalf("apply the boot: %v", err)
	}

	starts := roleStartsOf(t, pool, root, claim.RoleArchitect)
	if len(starts) != 1 {
		t.Fatalf("the boot left the root's architect the starts %+v, want exactly one", starts)
	}
	if start := starts[0]; start.Generation != 1 || start.Task != "" || start.Phase != "" || !start.RuleResume || start.NeedsSlot {
		t.Fatalf("the boot's start of the root's architect = %+v, want one at the tree's run 1 with no task and no phase, marked ruleResume and waiting for no slot",
			start)
	}
}

func deliverRetroAfterClose(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	tag, err := pool.Exec(t.Context(), `delete from outbox where kind = 'supervise' and issue = $1
		and payload->>'op' = 'start' and payload ? 'retroRun'`, key)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("deliver the start of %s's retro after its close: %d rows, %v; want its one queued start", key, tag.RowsAffected(), err)
	}
}

func TestTheBootStartsAClaimTheProjectReleaseStoppedFromTheRowWhereItsTaskStands(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := textEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer")
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	walksTodaysLine(t, pool, root.Key, root.Generation)
	completes(t, pool, engine, claim.RoleImplementer, "implement", 1)
	completes(t, pool, engine, claim.RoleReviewer, "review", 1)
	move(t, pool, engine, root.Key, TriggerReviewApproved, record.TaskPlace{}, record.PhaseRow{})
	assertWalksAt(t, pool, engine, root.Key, phase.Retro, record.TaskPlace{Kind: record.PlaceRetro})

	runs := roleEntryRuns(t, pool, root.Key, claim.RoleImplementer)
	step, stepOK := runs[rowStep{"a", 1}]
	retro, retroOK := runs[rowStep{"a", 0}]
	if len(runs) != 2 || !stepOK || !retroOK || step.Entry.Task == "" || retro.Entry.Task == "" || step.Entry.Task == retro.Entry.Task ||
		retro.Entry.Entry <= step.Entry.Entry {
		t.Fatalf("the implementer's entry runs in the retro = %+v, want its step's and its retro's, each with its own work, the retro's on the higher entry", runs)
	}
	if _, err := pool.Exec(t.Context(), `update step_starts set entry = $3 where issue = $1 and generation = $2 and task = 'a' and kind = 'step'
		and place = 1 and entry = $4`, root.Key, int64(root.Generation), retro.Entry.Entry, step.Entry.Entry); err != nil {
		t.Fatalf("level the implementer's step run with its retro run: %v", err)
	}
	if now := entryOf(t, pool, root.Key, claim.RoleImplementer); runStep(now) != (rowStep{"a", 1}) || now.Entry.Entry != retro.Entry.Entry {
		t.Fatalf("the implementer's entry now = %+v, want its step's run, level with its retro run on entry %d", now, retro.Entry.Entry)
	}
	if _, err := pool.Exec(t.Context(), `delete from outbox where kind = 'supervise' and issue = $1 and payload->>'op' = 'start'`, root.Key); err != nil {
		t.Fatalf("delete the starts the moves queued: %v", err)
	}
	seedReleaseStopped(t, pool, root.Key, claim.RoleImplementer, step.Entry.Entry)

	if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "daemon", "boot:LEGION:1", intake.DaemonBooted{Boot: 1}, engine, admissionStub{}); err != nil {
		t.Fatalf("apply the boot: %v", err)
	}
	starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer)
	if len(starts) != 1 {
		t.Fatalf("the boot left the implementer the starts %+v, want exactly one", starts)
	}
	if start := starts[0]; start.Task != retro.Entry.Task || start.Entry != retro.Entry.Entry || start.Phase != phase.Retro || !start.RuleResume {
		t.Fatalf("the boot's start of the implementer behind its retro's entry = %+v, want the retro run's work %q at entry %d, in retro, marked ruleResume",
			start, retro.Entry.Task, retro.Entry.Entry)
	}
}

func TestTheBootStartsAPlanRolesClaimTheProjectReleaseStopped(t *testing.T) {
	t.Parallel()
	const work = "Check the widget against its spec."
	for _, tc := range []struct {
		name  string
		given int64
		level bool
	}{
		{name: "a claim level with its step's entry", given: seededEntry, level: true},
		{name: "a claim behind its step's entry", given: seededEntry - 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			const key = "LEGION-208"
			standAtStep(t, pool, record.Issue{Key: key, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
				Tree: key, Project: "LEGION", Title: "root", Generation: 1, Status: "in_progress", Rank: "U"}, false)
			seedTreeLifecycle(t, pool, key)
			token := seedReleaseStopped(t, pool, key, deploymentChecker, tc.given)
			seedPhase(t, pool, record.PhaseRow{Issue: key, Role: deploymentChecker, Claim: token, StepTask: "a", StepPlace: 2})
			seedEntry(t, pool, key, deploymentChecker, record.RunEntry{Entry: seededEntry, Task: work}, seededRaisedAt)
			engine := testEngine(config.DesignGateRootIssues, nil)

			if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "daemon", "boot:LEGION:1", intake.DaemonBooted{Boot: 1}, engine, admissionStub{}); err != nil {
				t.Fatalf("apply the boot: %v", err)
			}
			starts := roleStartsOf(t, pool, key, deploymentChecker)
			if len(starts) != 1 {
				t.Fatalf("the boot left the checker the starts %+v, want exactly one", starts)
			}
			start := starts[0]
			if start.Phase != phase.Step || !start.RuleResume {
				t.Fatalf("the boot's start of the checker = %+v, want a start of its phase, step, marked ruleResume", start)
			}
			if tc.level {
				if resume := phaseResumeTask(t, pool, engine, key); start.Task != resume || !start.ResumeTask || start.Entry != seededEntry || !start.ResendEntry || start.NeedsSlot {
					t.Fatalf("the boot's start of the checker level with its entry = %+v, want the phase's resume task %q, marked ResumeTask, a level resume of entry %d and no slot",
						start, resume, seededEntry)
				}
				return
			}
			if start.Task != work || start.Entry != seededEntry || start.ResumeTask {
				t.Fatalf("the boot's start of the checker behind its entry = %+v, want entry %d's work %q at that entry", start, seededEntry, work)
			}
		})
	}
}

func TestTheBootStartsAKeyedAgentTheProjectReleaseStoppedBehindTheStepItWorks(t *testing.T) {
	t.Parallel()
	const (
		key  = "LEGION-208"
		work = "Test the widget against its spec."
	)
	seedKeyedPlan := func(t *testing.T, pool *pgxpool.Pool, worker claim.Token, agent claim.Agent) {
		t.Helper()
		seedIssue(t, pool, record.Issue{Key: key, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
			Tree: key, Project: "LEGION", Title: "root", Phase: phase.Testing, Generation: 1, Status: "in_progress", Rank: "U"})
		seedTreeLifecycle(t, pool, key)
		v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
			GivenBy: claim.Token(treeRoleToken(t, key, claim.RoleArchitect)), GivenAt: stepClock}
		task := record.PlanTask{Issue: key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Build and test the widget.",
			State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}}
		steps := []record.PlanStep{
			{Issue: key, Generation: 1, Task: "a", Position: 1, Role: string(claim.RoleImplementer), Type: "implementation", Agent: agent},
			{Issue: key, Generation: 1, Task: "a", Position: 2, Role: string(claim.RoleTester), Type: "testing", Agent: agent},
		}
		seedRecord(t, pool, func(tx pgx.Tx) error {
			return record.NewStore().PutPlan(t.Context(), tx, v, []record.PlanTask{task}, steps)
		})
		seedPhase(t, pool, record.PhaseRow{Issue: key, Role: claim.RoleTester, Claim: worker, StepTask: "a", StepPlace: 2})
		seedRunAt(t, pool, key, 1, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 2}, worker,
			record.RunEntry{Entry: seededEntry, Task: work}, seededRaisedAt, true)
		standAsRows(t, pool, key)
	}
	seedStopped := func(t *testing.T, pool *pgxpool.Pool, token claim.Token, role claim.Role, given int64) {
		t.Helper()
		if _, err := pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
			state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, suspended_by, given_entry, role_entries)
			values ($1, 'legion', $2, $2, $3, 1, $4, '/sessions/ses.jsonl', 'suspended', 0, 0, 0, 0, 'project_release', $5,
			jsonb_build_object('tester', jsonb_build_object('given', $5::bigint, 'served', 0)))`,
			string(token), key, string(role), "ses-"+string(token), given); err != nil {
			t.Fatalf("seed stopped claim %s: %v", token, err)
		}
	}

	t.Run("a keyed agent working a step of another role starts behind that step's entry", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		worker, err := claim.AgentToken("legion", key, claim.Agent("worker-a"))
		if err != nil {
			t.Fatal(err)
		}
		seedKeyedPlan(t, pool, worker, claim.Agent("worker-a"))
		seedStopped(t, pool, worker, claim.RoleImplementer, seededEntry-1)
		engine := testEngine(config.DesignGateRootIssues, nil)

		if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "daemon", "boot:LEGION:1", intake.DaemonBooted{Boot: 1}, engine, admissionStub{}); err != nil {
			t.Fatalf("apply the boot: %v", err)
		}
		starts := roleStartsOf(t, pool, key, claim.RoleTester)
		if len(starts) != 1 {
			t.Fatalf("the boot left the tester step the starts %+v (implementer starts: %+v), want one start on the step it works",
				starts, roleStartsOf(t, pool, key, claim.RoleImplementer))
		}
		if start := starts[0]; start.Claim != worker || start.Phase != phase.Testing || start.Entry != seededEntry || start.Task != work || !start.RuleResume || start.ResumeTask {
			t.Fatalf("the boot's start = %+v, want claim %s on entry %d's work %q in testing, marked ruleResume", start, worker, seededEntry, work)
		}
		if implStarts := roleStartsOf(t, pool, key, claim.RoleImplementer); len(implStarts) != 0 {
			t.Fatalf("the boot also wrote member starts %+v for the earlier role, want none", implStarts)
		}
	})

	t.Run("a keyed agent working a step of another role starts level with that step's entry", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		worker, err := claim.AgentToken("legion", key, claim.Agent("worker-a"))
		if err != nil {
			t.Fatal(err)
		}
		seedKeyedPlan(t, pool, worker, claim.Agent("worker-a"))
		seedStopped(t, pool, worker, claim.RoleImplementer, seededEntry)
		engine := testEngine(config.DesignGateRootIssues, nil)

		if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "daemon", "boot:LEGION:1", intake.DaemonBooted{Boot: 1}, engine, admissionStub{}); err != nil {
			t.Fatalf("apply the boot: %v", err)
		}
		starts := roleStartsOf(t, pool, key, claim.RoleTester)
		if len(starts) != 1 {
			t.Fatalf("the boot left the tester step the starts %+v, want one resume start on the step it works", starts)
		}
		if start := starts[0]; start.Claim != worker || start.Phase != phase.Testing || start.Entry != seededEntry || !start.ResendEntry || !start.RuleResume || !start.ResumeTask || start.NeedsSlot {
			t.Fatalf("the boot's start = %+v, want claim %s in testing with resumeTask, ruleResume, a level resume of entry %d and no slot", start, worker, seededEntry)
		}
	})

	t.Run("a keyed agent working a step of another role starts beside a queued start of that role's own token", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		worker, err := claim.AgentToken("legion", key, claim.Agent("worker-a"))
		if err != nil {
			t.Fatal(err)
		}
		seedKeyedPlan(t, pool, worker, claim.Agent("worker-a"))
		seedStopped(t, pool, worker, claim.RoleImplementer, seededEntry)
		seedRecord(t, pool, func(tx pgx.Tx) error {
			row, err := record.NewOutboxRow(key, record.SuperviseRequest{Op: "start", Tree: key, Role: claim.RoleTester,
				Generation: 1, Phase: phase.Testing, Task: work, Entry: seededEntry}, stepClock)
			if err != nil {
				return err
			}
			return record.NewStore().Enqueue(t.Context(), tx, row)
		})
		engine := testEngine(config.DesignGateRootIssues, nil)

		if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "daemon", "boot:LEGION:1", intake.DaemonBooted{Boot: 1}, engine, admissionStub{}); err != nil {
			t.Fatalf("apply the boot: %v", err)
		}
		var own, ofWorker []record.SuperviseRequest
		for _, start := range roleStartsOf(t, pool, key, claim.RoleTester) {
			switch start.Claim {
			case "":
				own = append(own, start)
			case worker:
				ofWorker = append(ofWorker, start)
			default:
				t.Fatalf("the boot left a tester start naming %s, want only the tester's own and %s", start.Claim, worker)
			}
		}
		if len(own) != 1 {
			t.Errorf("the tester's own token has the starts %+v, want only the one queued before the boot", own)
		}
		if len(ofWorker) != 1 {
			t.Fatalf("the keyed agent %s has the tester starts %+v, want one: the start of the tester's own token does not cover it", worker, ofWorker)
		}
		if start := ofWorker[0]; start.Phase != phase.Testing || start.Entry != seededEntry || !start.ResendEntry || !start.RuleResume || !start.ResumeTask || start.NeedsSlot {
			t.Fatalf("the boot's start of %s = %+v, want one in testing with resumeTask, ruleResume, a level resume of entry %d and no slot", worker, start, seededEntry)
		}
	})

	t.Run("a claim that works no open step starts as a member", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		worker, err := claim.AgentToken("legion", key, claim.Agent("worker-a"))
		if err != nil {
			t.Fatal(err)
		}
		other, err := claim.AgentToken("legion", key, claim.Agent("tester-2"))
		if err != nil {
			t.Fatal(err)
		}
		seedKeyedPlan(t, pool, worker, claim.Agent("worker-a"))
		seedStopped(t, pool, other, claim.RoleTester, seededEntry-1)
		engine := testEngine(config.DesignGateRootIssues, nil)

		if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "daemon", "boot:LEGION:1", intake.DaemonBooted{Boot: 1}, engine, admissionStub{}); err != nil {
			t.Fatalf("apply the boot: %v", err)
		}
		starts := roleStartsOf(t, pool, key, claim.RoleTester)
		if len(starts) != 1 {
			t.Fatalf("the boot left tester-2 the starts %+v, want one member start", starts)
		}
		if start := starts[0]; start.Claim != other || start.Phase != "" || start.Task != "" || start.Entry != 0 || !start.RuleResume || start.NeedsSlot {
			t.Fatalf("the boot's start of a claim working no open step = %+v, want claim %s as a member start with no phase, no task, no entry, ruleResume and no slot", start, other)
		}
	})
}

func TestTheBootStartsAKeyedAgentTheProjectReleaseStoppedBesideAQueuedStartOfItsRolesOwnClaim(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ctx := t.Context()
	root := "LEGION-208"
	seedIssue(t, pool, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root,
		Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", HandedOver: true})
	seedSlot(t, pool, record.Slot{Issue: root, Index: 0})
	seedReleaseStopped(t, pool, root, claim.RoleTester, 0)
	keyed, err := claim.AgentToken("legion", root, claim.Agent("tester-2"))
	if err != nil {
		t.Fatal(err)
	}
	seedReleaseStoppedToken(t, pool, root, root, keyed, claim.RoleTester, 0)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		row, err := record.NewOutboxRow(root, record.ReleaseStoppedStart(root, claim.RoleTester, "", 1), time.Now())
		if err != nil {
			return err
		}
		return record.NewStore().Enqueue(ctx, tx, row)
	})

	if _, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "daemon", "boot:LEGION:1", intake.DaemonBooted{Boot: 1},
		testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
		t.Fatalf("apply the boot: %v", err)
	}
	var own, ofKeyed []record.SuperviseRequest
	for _, start := range roleStartsOf(t, pool, root, claim.RoleTester) {
		switch start.Claim {
		case "":
			own = append(own, start)
		case keyed:
			ofKeyed = append(ofKeyed, start)
		default:
			t.Fatalf("the boot left a tester start naming %s, want only the tester's own and %s", start.Claim, keyed)
		}
	}
	if len(own) != 1 {
		t.Errorf("the tester's own claim has the starts %+v, want only the one queued before the boot, which covers it", own)
	}
	if len(ofKeyed) != 1 {
		t.Fatalf("the keyed agent %s has the starts %+v, want one: the start of the tester's own token does not cover it", keyed, ofKeyed)
	}
	if start := ofKeyed[0]; start.Phase != "" || start.Task != "" || start.Entry != 0 || !start.RuleResume || start.NeedsSlot {
		t.Fatalf("the boot's start of %s = %+v, want a member start with no phase, no task, no entry, ruleResume and no slot", keyed, start)
	}
}

func TestTheBootLeavesAClaimTheProjectReleaseStoppedOnAStoppedTasksStepToTheTasksRestart(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		engine func() *Engine
		stop   bool
		lose   bool
	}{
		{name: "a task its architect stopped", engine: returnEngine, stop: true},
		{name: "a task the boot stops for a role whose model the deployment no longer lists", engine: lostChecker, lose: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := tc.engine()
			root := checkerAtStep2(t, pool)
			if tc.lose {
				loseCheckersModel(t, pool, root.Key)
			}
			seedReleaseStopped(t, pool, root.Key, deploymentChecker, seededEntry)
			seedReleaseStopped(t, pool, root.Key, claim.RoleImplementer, seededEntry)
			if tc.stop {
				mustTake(t, "the architect's stop of task a", applyFacts(t, pool, engine)("stop", ownersStop(t, root, "a")))
			}

			applyRefusingNothing(t, pool, engine, intake.DaemonBooted{Boot: 1})

			if issue := issueOf(t, pool, engine, root.Key); !record.HeldFor(issue, record.HoldTaskStopped) || issue.Hold.From != phase.Step {
				t.Fatalf("the premise: %s after the boot stands in %s with hold %+v, want it held from step for its stopped task", root.Key, issue.Phase, issue.Hold)
			}
			if stops := superviseRequests(t, pool, "step_stop"); stops[root.Key+"/"+string(deploymentChecker)] != 1 {
				t.Fatalf("the premise: step_stop rows %v, want one of the checker, the stopped step's role", stops)
			}
			if starts := roleStartsOf(t, pool, root.Key, deploymentChecker); len(starts) != 0 {
				t.Fatalf("the boot started the checker %+v, want no start: the restart of its stopped task starts it", starts)
			}
			starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer)
			if len(starts) != 1 || starts[0].Phase != "" || starts[0].Task != "" || !starts[0].RuleResume {
				t.Fatalf("the boot's starts of the implementer = %+v, want one member start with no phase and no task, marked ruleResume", starts)
			}
		})
	}
}
