package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// deploymentChecker is a role the deployment defines: no phase of Legion's is its, so a step of
// it runs as the phase step, and the plan rows name it as the role of the issue's running step
// (record.Issue.Running).
const deploymentChecker claim.Role = "checker"

// standAtStep writes issue standing at the phase step, or held from it (a failed claim's hold,
// which keeps the phase it left), with the plan `implementer checker` of task a, placed at step 2
// over that plan (seedAt), so the running role read with the issue is the checker. It answers the
// issue as the store reads it.
func standAtStep(t *testing.T, pool *pgxpool.Pool, issue record.Issue, held bool) record.Issue {
	t.Helper()
	issue.Phase, issue.Hold = phase.Step, nil
	if held {
		issue.Phase, issue.Hold = phase.Held, &record.Hold{From: phase.Step}
	}
	seedIssue(t, pool, issue)
	seedStepsPlan(t, pool, issue.Key, issue.Generation, "implementer", string(deploymentChecker))
	seedAt(t, pool, issue, issue.Phase)
	issue.Running = checkerRunning(issue)
	return issue
}

// checkerRunning is the running steps of issue, standing at step or held from it, as the store
// reads them from the plan rows standAtStep writes (record.RunningOf): the checker's step 2 of
// task a.
func checkerRunning(issue record.Issue) []record.RunningStep {
	return record.RunningOf(record.PhaseCopy{Phase: issue.Phase, Hold: issue.Hold}, true,
		[]pods.RunningRow{{Task: "a", Kind: record.PlaceStep, Position: 2, Role: string(deploymentChecker), At: 2}})
}

// An issue whose running step is of a role the deployment defines stands at step, which no role
// of Legion's works, so each path that brings a worker back to its work reads the role of the
// running step with the issue (OpenStepsOf, Issue.Running): the ready of a claim
// (readyWorkerTask), the boot's resume by rule (booted, through queuedPhaseOwners) and the
// silence repair (workerSilent, through phaseWorkerRecord and unpromptedPhaseWorker) each give the
// checker its work, under a deployment that defines it. Held from step, the issue stands in held,
// which no role works, so none of them gives the checker anything.
func TestTheResumePathsGiveTheRunningDeploymentRoleItsWork(t *testing.T) {
	t.Parallel()
	for _, held := range []bool{false, true} {
		name := "at step"
		if held {
			name = "held from step"
		}
		t.Run(name, func(t *testing.T) {
			t.Run("the ready of a claim", func(t *testing.T) {
				pool := migratedPool(t)
				const key = "LEGION-209"
				standAtStep(t, pool, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
					Tree: key, Project: "LEGION", Title: "a root", Generation: 1, Status: "in_progress", Rank: "U", HandedOver: true}, held)
				seedSlot(t, pool, record.Slot{Issue: key, Index: 0})
				seedPhaseWorker(t, pool, key, deploymentChecker, "")

				if _, err := intake.ApplyFact(t.Context(), countedFixturePool(pool), "supervise", "supervise:ready", intake.ClaimReady{Issue: key, Role: deploymentChecker, Launch: 2},
					withDeployment(testEngine(config.DesignGateRootIssues, nil)), admissionStub{}); err != nil {
					t.Fatalf("apply the ready: %v", err)
				}
				want := map[string]int{key + "/" + string(deploymentChecker): 1}
				if held {
					want = map[string]int{}
				}
				if got := superviseRequests(t, pool, "start"); !sameCounts(got, want) || !sameCounts(want, got) {
					t.Fatalf("the ready of the checker queued starts %v, want %v", got, want)
				}
			})

			t.Run("the boot's resume by rule", func(t *testing.T) {
				pool := migratedPool(t)
				project, err := claim.ProjectToken("LEGION")
				if err != nil {
					t.Fatal(err)
				}
				const key = "LEGION-212"
				standAtStep(t, pool, record.Issue{Key: key, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
					Tree: key, Project: "LEGION", Title: "a root", Generation: 1, Status: "in_progress", Rank: "U"}, held)
				seedTreeLifecycle(t, pool, key)
				seedRuleSuspendedOwner(t, pool, project, key, deploymentChecker)
				engine := withDeployment(testEngine(config.DesignGateRootIssues, nil))

				if _, err := intake.ApplyFact(t.Context(), countedFixturePool(pool), "daemon", "boot:LEGION:1", intake.DaemonBooted{Boot: 1}, engine, admissionStub{}); err != nil {
					t.Fatalf("apply the boot: %v", err)
				}
				rows := oneStartRowsOf(t, pool, key, engine.now())
				if held && len(rows) != 0 {
					t.Fatalf("the start rows of %s after the boot = %+v, want none", key, rows)
				}
				if !held && (len(rows) != 1 || rows[0].role != deploymentChecker || rows[0].task == "") {
					t.Fatalf("the start rows of %s after the boot = %+v, want the one resume of its checker carrying its task", key, rows)
				}
			})

			t.Run("the silence repair", func(t *testing.T) {
				pool := migratedPool(t)
				issue := standAtStep(t, pool, record.Issue{Key: silenceIssue, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
					Tree: silenceIssue, Project: "LEGION", Title: "a worker that stopped taking turns", Generation: 1, Status: "in_progress", Rank: "U"}, held)
				seedSilentWorker(t, pool, issue, deploymentChecker)

				if err := applySilence(t, pool, withDeployment(testEngine(config.DesignGateRootIssues, nil)), aSilenceOf(deploymentChecker, 1)); err != nil {
					t.Fatalf("apply the silence: %v", err)
				}
				rows, notices := silenceSuperviseRows(t, pool), noticesOfKind(t, pool, silenceIssue, workerSilentNotice)
				if held && (len(rows) != 0 || len(notices) != 0) {
					t.Fatalf("after the silence of its checker, %s has supervise rows %+v and %d %s notices, want none", silenceIssue, rows, len(notices), workerSilentNotice)
				}
				if !held && (len(rows) != 1 || rows[0].op != "start" || rows[0].role != deploymentChecker || rows[0].task == "" || len(notices) != 1) {
					t.Fatalf("after the silence of its checker, %s has supervise rows %+v and %d %s notices, want its one start carrying its task and the one notice",
						silenceIssue, rows, len(notices), workerSilentNotice)
				}
			})
		})
	}
}

// A worker already at work on a step whose role the deployment no longer defines is sent nothing
// again by any door that brings a worker back to its work, and its failed claim holds nothing
// (design row 3; handLostStart): the step's start is handed to the workflow core, whose door
// refuses it (StartHandedStep, refuseLostStart). After each path below, under a deployment that no
// longer defines the checker, no checker start is queued, task a runs at step 2 with its start
// owed, the issue is not held, the refusal is recorded once against that owed start and the
// controller is told once; the same path a second time records and tells nothing more. The paths
// are the ready of the checker's claim (readyWorkerTask), admission's send of an owed entry
// (SendOwedEntry), the silence repair (repairSilence), whose architect is still told of the
// silence, the boot's start of a queued owner its own relaunch takes up (startQueuedOwners under
// Config.BootRelaunches), and the failure of the checker's claim (claimFailed), whose worker-died
// says nothing is held.
//
// The faults it catches are each of those doors without its hand-off: the ready's and the silence
// repair's start the checker; admission's send logs its refusal and records none; the boot's
// passes the claim to its relaunch, which cannot launch a role nobody defines, and records
// nothing; and the failure holds the task. The controls, each path under a deployment that defines
// the checker, are TestTheResumePathsGiveTheRunningDeploymentRoleItsWork and
// TestAHeldStepOfTheDeploymentNamesItsRole; the boot's control here is the same claim with the
// role kept, which the boot leaves to its relaunch and starts nothing for.
func TestADoorThatSendsAStepsWorkAgainHandsALostRolesStartToTheCoresRefusal(t *testing.T) {
	t.Parallel()
	project, err := claim.ProjectToken("LEGION")
	if err != nil {
		t.Fatal(err)
	}
	// lost is an engine whose deployment holds Legion's own roles and no checker (testEngine's).
	lost := func() *Engine { return testEngine(config.DesignGateRootIssues, nil) }
	// assertRefusedOnce fails the test unless key's checker at step 2 of task a was refused once,
	// as after its door handed the start to the core: no checker start, task a running at step 2,
	// key not held, one start error and one controller notice of the refusal, naming the step's
	// obligation.
	assertRefusedOnce := func(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, after string) {
		t.Helper()
		if starts := roleStartsOf(t, pool, key, deploymentChecker); len(starts) != 0 {
			t.Fatalf("the checker's starts of %s %s = %+v, want none: the deployment no longer defines it", key, after, starts)
		}
		if task := taskOf(t, pool, engine, key); task.State != record.TaskRunning || task.Place != stepPlace(2) {
			t.Fatalf("task a of %s %s = %s at %+v, want it running at step 2", key, after, task.State, task.Place)
		}
		if issue := issueOf(t, pool, engine, key); issue.Phase == phase.Held || issue.Hold != nil {
			t.Fatalf("%s %s stands in %s with hold %+v, want it not held: a lost role holds nothing", key, after, issue.Phase, issue.Hold)
		}
		if errors := startErrorsOf(t, pool, key); !slices.Equal(errors, []string{checkerRefused}) {
			t.Fatalf("the start errors of %s %s = %q, want the one refusal %q", key, after, errors, checkerRefused)
		}
		notices := coreObligationControllerNotices(t, pool, key)
		if len(notices) != 1 || notices[0].Reason != checkerRefused || notices[0].Obligation == nil || notices[0].Obligation.Kind != obligationStepKind {
			t.Fatalf("the controller notices of %s %s = %+v, want exactly one, of the refusal, naming the step's obligation", key, after, notices)
		}
	}

	t.Run("the ready of a claim", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		const key = "LEGION-209"
		standAtStep(t, pool, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Tree: key, Project: "LEGION", Title: "a root", Generation: 1, Status: "in_progress", Rank: "U", HandedOver: true}, false)
		seedSlot(t, pool, record.Slot{Issue: key, Index: 0})
		seedPhaseWorker(t, pool, key, deploymentChecker, "")
		engine := lost()
		for launch, after := range []string{"after its ready", "after a second ready"} {
			if _, err := intake.ApplyFact(t.Context(), countedFixturePool(pool), "supervise", "supervise:ready:"+after,
				intake.ClaimReady{Issue: key, Role: deploymentChecker, Launch: uint64(launch + 2)}, engine, admissionStub{}); err != nil {
				t.Fatalf("apply the ready: %v", err)
			}
			assertRefusedOnce(t, pool, engine, key, after)
		}
	})

	t.Run("admission's send of an owed entry", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		const key = "LEGION-209"
		standAtStep(t, pool, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Tree: key, Project: "LEGION", Title: "a root", Generation: 1, Status: "in_progress", Rank: "U", HandedOver: true}, false)
		seedSlot(t, pool, record.Slot{Issue: key, Index: 0})
		seedPhaseWorker(t, pool, key, deploymentChecker, "")
		engine := lost()
		for _, after := range []string{"after admission's send", "after a second send"} {
			applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				issue, err := engine.store.Issue(ctx, tx, key)
				if err != nil {
					return err
				}
				s, err := engine.PromotedScope(ctx, tx, *issue, deploymentChecker)
				if err != nil {
					return err
				}
				entry, err := engine.entryRunOn(ctx, tx, s.issue, s.walk, deploymentChecker)
				if err != nil {
					return err
				}
				return engine.SendOwedEntry(ctx, tx, s, deploymentChecker, entry)
			})
			assertRefusedOnce(t, pool, engine, key, after)
		}
	})

	t.Run("the silence repair", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		issue := standAtStep(t, pool, record.Issue{Key: silenceIssue, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
			Tree: silenceIssue, Project: "LEGION", Title: "a worker that stopped taking turns", Generation: 1, Status: "in_progress", Rank: "U"}, false)
		seedSilentWorker(t, pool, issue, deploymentChecker)
		engine := lost()
		silence := aSilenceOf(deploymentChecker, 1)
		if err := applySilence(t, pool, engine, silence); err != nil {
			t.Fatalf("apply the silence: %v", err)
		}
		assertRefusedOnce(t, pool, engine, silenceIssue, "after the silence")
		notices := noticesOfKind(t, pool, silenceIssue, workerSilentNotice)
		if len(notices) != 1 || !strings.Contains(notices[0].Reason, workerSilentLostDid) {
			t.Fatalf("the %s notices of %s = %+v, want one, saying %q", workerSilentNotice, silenceIssue, notices, workerSilentLostDid)
		}
		silence.LastStep = silence.LastStep.Add(time.Minute)
		if err := applySilence(t, pool, engine, silence); err != nil {
			t.Fatalf("apply the second silence: %v", err)
		}
		assertRefusedOnce(t, pool, engine, silenceIssue, "after a second silence")
	})

	for _, kept := range []bool{false, true} {
		name := "the boot's start of a queued owner its relaunch takes up"
		if kept {
			name += ", the role kept"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			const key = "LEGION-212"
			standAtStep(t, pool, record.Issue{Key: key, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
				Tree: key, Project: "LEGION", Title: "a root", Generation: 1, Status: "in_progress", Rank: "U"}, false)
			seedTreeLifecycle(t, pool, key)
			seedRuleSuspendedOwner(t, pool, project, key, deploymentChecker)
			owner, err := claim.NewToken(project, key, deploymentChecker)
			if err != nil {
				t.Fatal(err)
			}
			engine := lost()
			if kept {
				engine = withDeployment(engine)
			}
			engine.cfg.BootRelaunches = func(token claim.Token) bool { return token == owner }
			for boot, after := range []string{"after the boot", "after a second boot"} {
				if _, err := intake.ApplyFact(t.Context(), countedFixturePool(pool), "daemon", fmt.Sprintf("boot:LEGION:%d", boot+1),
					intake.DaemonBooted{Boot: int64(boot + 1)}, engine, admissionStub{}); err != nil {
					t.Fatalf("apply the boot: %v", err)
				}
				if !kept {
					assertRefusedOnce(t, pool, engine, key, after)
					continue
				}
				if rows := oneStartRowsOf(t, pool, key, engine.now()); len(rows) != 0 {
					t.Fatalf("the start rows of %s %s = %+v, want none: the boot's relaunch takes the claim up", key, after, rows)
				}
				if errors := startErrorsOf(t, pool, key); len(errors) != 0 {
					t.Fatalf("the start errors of %s %s = %q, want none: the deployment defines the checker", key, after, errors)
				}
			}
		})
	}

	t.Run("the failure of the claim", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := lostChecker()
		root := checkerAtStep2(t, pool)
		for i, after := range []string{"after its claim failed", "after its claim failed again"} {
			mustTake(t, "the failure of the checker's claim", applyFacts(t, pool, engine)(fmt.Sprintf("checker-failed-%d", i),
				intake.ClaimFailed{Issue: root.Key, Role: deploymentChecker, Reason: "the pane died"}))
			assertRefusedOnce(t, pool, engine, root.Key, after)
		}
		reasons := noticeKindReasons(t, pool, root.Key)
		if _, held := reasons["held"]; held {
			t.Fatalf("the notices of %s after the checker's failed claim hold a held notice %q, want none: a lost role holds nothing", root.Key, reasons["held"])
		}
		if died := reasons["worker-died"]; !strings.Contains(died, claimFailedLost) {
			t.Fatalf("the worker-died of %s's checker says %q, want it to say %q", root.Key, died, claimFailedLost)
		}
	})
}

// Each other reader of the workflow that names the worker of an issue's phase reads the role
// of the running step (OpenStepsOf, the stored run), so at step it names the role of that step:
// the silence rule's unprompted phase worker (unpromptedPhaseWorker), the members a design gate's
// move tells (tellGateMoved), the roles a CI settlement tells beside the architect and the
// implementer (tellChecks), and the closing sentence of the architect's task for a root carried
// at step, whose worker the daemon starts itself (writeCarriedPhase).
func TestTheWorkflowsOtherReadersNameTheRunningDeploymentRole(t *testing.T) {
	t.Parallel()
	t.Run("the unprompted phase worker", func(t *testing.T) {
		s := aSilentImplementer()
		s.issue.Phase, s.role = phase.Step, deploymentChecker
		s.issue.Running = checkerRunning(s.issue)
		if !unpromptedPhaseWorker(s.issue, s.root, s.gate, s.role, phase.Step, s.run) || !s.answer() {
			t.Fatalf("the checker of an issue at step, up between turns with no task and silent past its bound, is not named its unprompted phase worker")
		}
	})

	t.Run("a design gate's move", func(t *testing.T) {
		pool := migratedPool(t)
		seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
			Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Planning, Generation: 4, Status: "in_progress", Rank: "U"}, phase.Planning)
		standAtStep(t, pool, record.Issue{Key: "LEGION-209", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
			Tree: "LEGION-208", Project: "LEGION", Title: "a child at its checker's step", Parent: new("LEGION-208"),
			Generation: 4, Status: "in_progress", Rank: "V"}, false)
		seedGate(t, pool, record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 3, ApprovedVersion: new(3)})
		seedSlot(t, pool, record.Slot{Issue: "LEGION-208", Index: 0, AdmittedAt: time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)})

		applyMirrored(t, pool, testEngine(config.DesignGateRootIssues, nil), "version-4", intake.DispatchArtifact{
			Key: "LEGION-208", ArtifactID: "artifact-208", Kind: intake.DispatchArtifactVersion, Version: 4})

		closed := gateMovedBody(record.DesignStepSpec, "artifact-208", 4, false)
		assertRoleMessages(t, pool, "LEGION-208", []record.RoleMessage{
			{Role: treeRoleToken(t, "LEGION-208", claim.RolePlanner), Body: closed},
			{Role: treeRoleToken(t, "LEGION-208", claim.RoleArchitect), Body: closed},
		})
		assertRoleMessages(t, pool, "LEGION-209", []record.RoleMessage{
			{Role: treeRoleToken(t, "LEGION-209", deploymentChecker), Body: closed},
		})
	})

	t.Run("a CI settlement", func(t *testing.T) {
		pool := migratedPool(t)
		standAtStep(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208",
			Project: "LEGION", Title: "root", Generation: 1, Status: "in_progress", Rank: "U"}, false)
		seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion",
			Number: 42, Branch: "legion/LEGION-208", HeadSHA: "head"})
		seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: "implement-claim"})
		seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: deploymentChecker, Claim: "checker-claim"})

		applyRefusingNothing(t, pool, mergingEngine(), settledAt("head", 1, "unit"))

		body := toldBody("CI settled at head: \"build\" succeeded, \"unit\" failed")
		assertRoleMessages(t, pool, "LEGION-208", []record.RoleMessage{
			{Role: roleToken(t, claim.RoleArchitect), Body: body},
			{Role: roleToken(t, deploymentChecker), Body: body},
			{Role: roleToken(t, claim.RoleImplementer), Body: body},
		})
	})

	t.Run("the architect's start of a root carried at step", func(t *testing.T) {
		ctx := t.Context()
		pool := migratedPool(t)
		root := architectEntryRoot()
		root.Generation = 2
		root = standAtStep(t, pool, root, false)
		seedRecord(t, pool, func(tx pgx.Tx) error {
			return record.NewStore().PutHandedOverRoot(ctx, tx, record.HandedOverRoot{Issue: root.Key, Generation: root.Generation, GateCarried: true})
		})
		var start ArchitectStart
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			var err error
			start, err = ArchitectStartOf(ctx, tx, record.NewStore(), ghrepo.Renames{}, specGated, root)
			return err
		}); err != nil {
			t.Fatalf("read what the architect's first task is derived from: %v", err)
		}
		const says = " The daemon starts that phase's own worker itself."
		if task := ArchitectStartTask(start); !start.Carried || !strings.Contains(task, says) {
			t.Fatalf("the architect's start task of a root carried at its checker's step (carried %t) = %q, want it to say %q", start.Carried, task, says)
		}
	})
}

// The architect's catch-up names the role that runs a member at step, beside its phase: step alone
// does not say which role of the deployment works it. A member at a phase of Legion's names none.
func TestTheCatchUpNamesTheRunningDeploymentRole(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root := seedAdmittedTree(t, pool, 1)
	root.Phase = phase.Implementing
	seedIssue(t, pool, root)
	parent := root.Key
	standAtStep(t, pool, record.Issue{Key: "LEGION-2", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root.Key,
		Project: "LEGION", Title: "Child", Parent: &parent, Generation: 1, Status: "in_progress", Rank: "V"}, false)

	claimReady(t, pool, testEngine(config.DesignGateRootIssues, nil), root.Key, claim.RoleArchitect, 1)

	var listed string
	if err := pool.QueryRow(t.Context(), `select (payload->'catch_up'->'issues')::text from outbox
		where kind = 'notice' and payload->>'kind' = 'catch-up' order by id limit 1`).Scan(&listed); err != nil {
		t.Fatalf("read the catch-up's issues: %v", err)
	}
	var issues []map[string]any
	if err := json.Unmarshal([]byte(listed), &issues); err != nil {
		t.Fatalf("decode the catch-up's issues %s: %v", listed, err)
	}
	roles := map[string]any{}
	for _, issue := range issues {
		roles[issue["key"].(string)] = issue["stepRole"]
	}
	if want := map[string]any{"LEGION-1": nil, "LEGION-2": "checker"}; !reflect.DeepEqual(roles, want) {
		t.Fatalf("the catch-up's running roles = %v (issues %s), want %v", roles, listed, want)
	}
}
