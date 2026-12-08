package admit

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// twoStepsRoot and twoStepsKey are the tree and the member twoReviewerSteps seeds.
const twoStepsRoot, twoStepsKey = "LEGION-760", "LEGION-761"

// twoReviewerSteps seeds a running tree's member, LEGION-761, in reviewing and holding a slot,
// whose plan holds tasks a and b, `implementer reviewer` each, both at their reviewer's step, a's
// agent the reviewer and b's reviewer-2 (record.PlaceAgents: b's step runs on reviewer-2's own
// numbered claim), and c, which needs both and merges, waiting. The plan of two running tasks is
// stored directly, past the validator (plan.Supported), before the member's seed, which leaves it
// as it stands and writes no runs for it (seedPut). b's reviewer step has an open run on
// reviewer-2 whose start raised entry 5, "Review b.", an hour ago, and a's an open run on the
// reviewer's own claim whose start raised entry 3, "Review a.", two hours ago, so the role's newest
// entry (record.RoleEntryRun) is b's run's, while the role's first open step (workflow.OpenStepsOf,
// in task id order) is a's. Where uncounted, a's step has no run in the store, a run the release
// before this one started (workflow.Engine.OpenUncountedRuns). The reviewer's own claim, in own,
// was given entry 3; reviewer-2's, in second and suspended by by, was given nothing. It answers the
// two tokens.
func twoReviewerSteps(t *testing.T, pool *pgxpool.Pool, second supervise.ClaimState, by supervise.SuspendSource, uncounted bool) (claim.Token, claim.Token) {
	t.Helper()
	project, err := claim.ProjectToken(testProject)
	if err != nil {
		t.Fatal(err)
	}
	architect, err := claim.NewToken(project, twoStepsKey, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	own, numbered := agentToken(t, twoStepsKey, "reviewer"), agentToken(t, twoStepsKey, "reviewer-2")
	at := record.TaskPlace{Kind: record.PlaceStep, Position: 2}
	inTx(t, pool, func(tx pgx.Tx) {
		ctx, records := context.Background(), record.NewStore()
		v := record.PlanVersion{Issue: twoStepsKey, Generation: 1, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
			GivenBy: architect, GivenAt: fixedNow}
		tasks := []record.PlanTask{
			{Issue: twoStepsKey, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Do a.", State: record.TaskRunning, Place: at},
			{Issue: twoStepsKey, Generation: 1, Task: "b", PlanVersion: 1, BlockText: "Do b.", State: record.TaskRunning, Place: at},
			{Issue: twoStepsKey, Generation: 1, Task: "c", PlanVersion: 1, BlockText: "Do c.", State: record.TaskWaiting, Needs: []string{"a", "b"},
				Merges: true},
		}
		step := func(task string, position int, role string, agent claim.Agent) record.PlanStep {
			return record.PlanStep{Issue: twoStepsKey, Generation: 1, Task: task, Position: position, Role: role,
				Type: plan.BuiltinRoles()[role].Type, Agent: agent}
		}
		steps := []record.PlanStep{
			step("a", 1, "implementer", "implementer"), step("a", 2, "reviewer", "reviewer"),
			step("b", 1, "implementer", "implementer-2"), step("b", 2, "reviewer", "reviewer-2"),
			step("c", 1, "implementer", "implementer-3"),
		}
		if err := records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
			t.Fatalf("seed the plan of %s: %v", twoStepsKey, err)
		}
	})
	seedTreeAndMember(t, pool, twoStepsRoot, twoStepsKey, phase.Reviewing, 1, false)
	takeSlot(t, pool, twoStepsKey)
	inTx(t, pool, func(tx pgx.Tx) {
		ctx, records := context.Background(), record.NewStore()
		for _, task := range []string{"a", "b"} {
			if _, err := records.AssignTaskBranch(ctx, tx, twoStepsKey, 1, task); err != nil {
				t.Fatalf("give task %s of %s its branch: %v", task, twoStepsKey, err)
			}
		}
		// The open run of each reviewer step, under the claim its start ran it on, with the entry
		// that start raised at the moment it started.
		for _, run := range []struct {
			task    string
			token   claim.Token
			entry   record.RunEntry
			started time.Time
		}{
			{"a", own, record.RunEntry{Entry: 3, Task: "Review a."}, fixedNow.Add(-2 * time.Hour)},
			{"b", numbered, record.RunEntry{Entry: 5, Task: "Review b."}, fixedNow.Add(-time.Hour)},
		} {
			if run.task == "a" && uncounted {
				continue
			}
			started := run.started
			if _, err := records.StartRun(ctx, tx, storedTaskID(t, tx, records, twoStepsKey, 1, run.task), at, record.RunStart{Claim: run.token,
				StartedAt: started, Entry: run.entry,
				Record: func(record.StepRef) record.StepRecord {
					return record.StepRecord{Task: run.task, Step: at.Position, Kind: at.Kind, Agent: string(run.token), Generation: 1, StartedAt: &started}
				}}); err != nil {
				t.Fatalf("start the reviewer's run of task %s of %s: %v", run.task, twoStepsKey, err)
			}
		}
	})
	putWorkerClaimAs(t, pool, project, twoStepsRoot, twoStepsKey, own, claim.RoleReviewer, 1, supervise.StateIdle, "")
	markGivenEntry(t, pool, own, 3)
	putWorkerClaimAs(t, pool, project, twoStepsRoot, twoStepsKey, numbered, claim.RoleReviewer, 1, second, by)
	return own, numbered
}

// twoStepsEngine is the workflow engine of these repairs, of the test project.
func twoStepsEngine() *workflow.Engine {
	return workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Clock: func() time.Time { return fixedNow }}, nil)
}

// reviewerStartsOf is each start of the reviewer of twoStepsKey the outbox holds, as its task, the
// claim it starts (record.SuperviseRequest.ClaimOf), its entry and its text.
func reviewerStartsOf(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	var named []string
	for _, start := range roleStarts(t, pool, twoStepsKey, claim.RoleReviewer) {
		token, err := start.ClaimOf("legion", twoStepsKey)
		if err != nil {
			t.Fatalf("the claim a start of %s names: %v", twoStepsKey, err)
		}
		named = append(named, fmt.Sprintf("task %s, claim %s, entry %d, %q", start.PlanTask, token, start.Entry, start.Task))
	}
	return named
}

// wantsTheSecondStepsStart fails unless the outbox holds one start of the reviewer of twoStepsKey:
// task b's, on reviewer-2's claim, at b's entry 5 with the work b's run's start raised.
func wantsTheSecondStepsStart(t *testing.T, pool *pgxpool.Pool, numbered claim.Token, repair string) {
	t.Helper()
	starts := reviewerStartsOf(t, pool)
	if len(starts) != 1 || !strings.HasPrefix(starts[0], fmt.Sprintf("task b, claim %s, entry 5, ", numbered)) || !strings.Contains(starts[0], "Review b.") {
		t.Fatalf("%s queued the reviewer starts %q, want one: task b's, on %s, at entry 5 with b's run's work", repair, starts, numbered)
	}
}

// Each repair that starts or weighs a phase worker takes the claim of the step it starts, the
// claim of that step's open run (workflow.StepWorker over record.RunOfStep, on that step's scope),
// reads the entry from that run, and builds the start on it: admission's owed-entry repair, which
// keeps one owner for each open step (admit's phaseWorkersOf, resumeSlottedWorkers); the boot's
// resume of a suspended claim (workflow's suspendedPhaseOwners); the silence repair of a claim
// (workflow's phaseWorkerRecord); and the open of a run no start counted (workflow's upgradedStart),
// which names the claim the step's start runs on (record.StepRunClaim). The stored state is
// twoReviewerSteps': the reviewer's newest entry is b's run's, on reviewer-2, and the role's first
// open step is task a's, on the reviewer's own claim. The first three repairs reach reviewer-2,
// behind b's entry, and each sends it b's start: task b, reviewer-2, b's entry 5 and the work b's
// run's start raised. The fourth, where a's step has no run in the store, opens a's run on the
// reviewer's own claim, while b's open run is reviewer-2's.
//
// The fault each row catches is that repair read on the role's newest entry with the scope of the
// role's first open step (its control, one for each row: phaseWorkersOf naming each step's worker
// and entry by the role's run, record.RunOfRole or record.RoleEntryRun, on the first open step of
// its role; suspendedPhaseOwners the same; phaseWorkerRecord taking the role's first open step and
// its newest entry; upgradedStart naming the claim of the role's open run), under which that row's
// start is built on a's scope, on the reviewer's own claim, or a's run names reviewer-2, and only
// that row fails.
func TestEachRepairStartsTheStepOfItsOwnClaimAndRow(t *testing.T) {
	t.Parallel()
	silent := fixedNow.Add(-2 * time.Hour)
	for _, tc := range []struct {
		name      string
		second    supervise.ClaimState
		by        supervise.SuspendSource
		uncounted bool
		repair    func(t *testing.T, pool *pgxpool.Pool, own, numbered claim.Token)
	}{
		{name: "admission's owed-entry repair", second: supervise.StateIdle,
			repair: func(t *testing.T, pool *pgxpool.Pool, _, numbered claim.Token) {
				tick(t, pool, quiet(t, 2), "converge-two-steps")
				wantsTheSecondStepsStart(t, pool, numbered, "admission's owed-entry repair")
			}},
		{name: "the boot's resume of a suspended claim", second: supervise.StateSuspended, by: supervise.SuspendedByDaemon,
			repair: func(t *testing.T, pool *pgxpool.Pool, _, numbered claim.Token) {
				if _, err := intake.ApplyFact(context.Background(), pool, "daemon", "boot:LEGION:1", intake.DaemonBooted{Boot: 1}, twoStepsEngine()); err != nil {
					t.Fatalf("apply the boot: %v", err)
				}
				wantsTheSecondStepsStart(t, pool, numbered, "the boot's resume")
			}},
		{name: "the silence repair of a claim", second: supervise.StateReady,
			repair: func(t *testing.T, pool *pgxpool.Pool, _, numbered claim.Token) {
				steppedAt(t, pool, numbered, silent)
				fact := intake.WorkerSilent{Issue: twoStepsKey, Role: claim.RoleReviewer, Claim: numbered, Generation: 1, LastStep: silent, Bound: silenceBound}
				if _, err := intake.ApplyFact(context.Background(), pool, "supervise", "worker-silent-two-steps", fact, twoStepsEngine()); err != nil {
					t.Fatalf("apply the silence of %s: %v", numbered, err)
				}
				wantsTheSecondStepsStart(t, pool, numbered, "the silence repair")
			}},
		{name: "the open of a run no start counted", second: supervise.StateIdle, uncounted: true,
			repair: func(t *testing.T, pool *pgxpool.Pool, own, _ claim.Token) {
				var opened []claim.Token
				if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
					if _, err := twoStepsEngine().OpenUncountedRuns(ctx, tx); err != nil {
						return err
					}
					open, err := record.NewStore().OpenRuns(ctx, tx, []string{twoStepsKey})
					for _, run := range open {
						if run.Ref.Place() == (record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 2}) {
							opened = append(opened, run.Claim)
						}
					}
					return err
				}); err != nil {
					t.Fatalf("open the uncounted runs: %v", err)
				}
				if len(opened) != 1 || opened[0] != own {
					t.Fatalf("the open runs of task a's reviewer step name %v, want one on %s, the claim of that step", opened, own)
				}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			own, numbered := twoReviewerSteps(t, pool, tc.second, tc.by, tc.uncounted)
			tc.repair(t, pool, own, numbered)
		})
	}
}

// mixedPhaseSteps moves a's actual task and run from twoReviewerSteps back to its implementer.
// WriteIssue derives implementing from those rows while b keeps its reviewing step and run.
// The implementer holds its own pending task but is idle, so only b's ready claim can keep the
// tree at work. a's delivery must neither cover b's missing work nor change which phase b works.
func mixedPhaseSteps(t *testing.T, pool *pgxpool.Pool) claim.Token {
	t.Helper()
	_, reviewer := twoReviewerSteps(t, pool, supervise.StateReady, "", false)
	implementer := putWorkerClaim(t, pool, twoStepsRoot, twoStepsKey, claim.RoleImplementer, 1, supervise.StateIdle, "")
	inTx(t, pool, func(tx pgx.Tx) {
		ctx, records := context.Background(), record.NewStore()
		runs, err := records.OpenRuns(ctx, tx, []string{twoStepsKey})
		if err != nil {
			t.Fatal(err)
		}
		for _, run := range runs {
			if run.Ref.Place().Task == "a" {
				if _, _, err := records.EndRun(ctx, tx, run.Ref); err != nil {
					t.Fatal(err)
				}
			}
		}
		task := storedTaskID(t, tx, records, twoStepsKey, 1, "a")
		at := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
		if err := records.MoveTask(ctx, tx, task, at, record.TaskRunning); err != nil {
			t.Fatal(err)
		}
		started := fixedNow.Add(-2 * time.Hour)
		if _, err := records.StartRun(ctx, tx, task, at, record.RunStart{Claim: implementer, StartedAt: started,
			Entry: record.RunEntry{Entry: 3, Task: "Implement a."}, Record: func(record.StepRef) record.StepRecord {
				return record.StepRecord{Task: "a", Step: at.Position, Kind: at.Kind, Agent: string(implementer), Generation: 1, StartedAt: &started}
			}}); err != nil {
			t.Fatal(err)
		}
		issue, err := records.Issue(ctx, tx, twoStepsKey)
		if err != nil || issue == nil {
			t.Fatalf("read the mixed-phase member: %v, recorded %t", err, issue != nil)
		}
		if err := twoStepsEngine().WriteIssue(ctx, tx, *issue); err != nil {
			t.Fatal(err)
		}
	})
	markGivenEntry(t, pool, implementer, 3)
	putWorkerTask(t, pool, implementer, 1, phase.Implementing, false)
	steppedAt(t, pool, reviewer, fixedNow.Add(-6*time.Hour))
	return reviewer
}

// Pending and queued work are judged at the selected task's phase, never the issue's aggregate
// phase. The store holds task a implementing and task b reviewing, so its issue reads implementing.
// Admission, the silence handler, the tick list and the stalled-tree measure must agree about b.
// Own reviewing work covers b; another phase, generation or claim does not. A's pending task covers
// none of b's missing work. Background stalls only notify, and a level silent worker gets its resume.
//
// Negative control: in workflow's unpromptedPhaseWorker, assign current = issue.Phase immediately
// before Pending.StillWorked. The own-pending case then fails the silent-list assertion below.
func TestAWorkersPendingTaskKeepsItsOwnPhaseWhileAnotherTaskRuns(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		pending    bool
		queued     bool
		at         phase.Phase
		generation uint64
		confirmed  bool
		otherClaim bool
		background bool
		level      bool
		covered    bool
	}{
		{name: "its own pending reviewing task", pending: true, at: phase.Reviewing, generation: 1, covered: true},
		{name: "its own queued reviewing start", queued: true, at: phase.Reviewing, generation: 1, covered: true},
		{name: "a pending task of the other phase", pending: true, at: phase.Implementing, generation: 1},
		{name: "a pending task of an earlier generation", pending: true, at: phase.Reviewing},
		{name: "a pending task whose turn already ended", pending: true, at: phase.Reviewing, generation: 1, confirmed: true},
		{name: "a queued start of the other phase", queued: true, at: phase.Implementing, generation: 1},
		{name: "a queued start of an earlier generation", queued: true, at: phase.Reviewing},
		{name: "a queued start of another claim", queued: true, at: phase.Reviewing, generation: 1, otherClaim: true},
		{name: "no work despite the other tasks pending delivery"},
		{name: "a level worker with no work", level: true},
		{name: "background work with its own pending task", pending: true, at: phase.Reviewing, generation: 1, background: true, covered: true},
		{name: "background work with its own queued start", queued: true, at: phase.Reviewing, generation: 1, background: true, covered: true},
		{name: "background work with a different-phase task", pending: true, at: phase.Implementing, generation: 1, background: true},
		{name: "background work with no task", background: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, repair := range []string{"admission", "silence"} {
				t.Run(repair, func(t *testing.T) {
					pool := migratedPool(t)
					token := mixedPhaseSteps(t, pool)
					if tc.level || tc.background {
						markGivenEntry(t, pool, token, 5)
					}
					if tc.pending {
						putWorkerTask(t, pool, token, tc.generation, tc.at, tc.confirmed)
					}
					if tc.queued {
						inTx(t, pool, func(tx pgx.Tx) {
							named := token
							if tc.otherClaim {
								named = ""
							}
							entry := int64(5)
							if tc.at != phase.Reviewing {
								entry = 0
							}
							if err := workflow.StartOrOwe(context.Background(), tx, record.NewStore(), twoStepsKey, record.SuperviseRequest{
								Op: "start", Tree: twoStepsRoot, Role: claim.RoleReviewer, Claim: named, PlanTask: "b",
								Generation: tc.generation, Phase: tc.at, Entry: entry, Task: "Review b.", RoundNamed: true}, fixedNow); err != nil {
								t.Fatal(err)
							}
						})
					}
					reported := fixedNow.Add(-5 * time.Hour)
					if tc.background {
						reportedBackground(t, pool, twoStepsKey, reported)
					}
					admission := quiet(t, 2)
					admission.UseWorkerSilence(silenceBound, backgroundBound)
					inTx(t, pool, func(tx pgx.Tx) {
						ctx, records := context.Background(), record.NewStore()
						issues, err := records.LiveIssues(ctx, tx, testProject)
						if err != nil {
							t.Fatal(err)
						}
						issue, err := records.Issue(ctx, tx, twoStepsKey)
						if err != nil || issue == nil {
							t.Fatalf("read the mixed-phase member: %v, recorded %t", err, issue != nil)
						}
						if issue.Phase != phase.Implementing || len(issue.Running) != 2 ||
							issue.Running[0].Task != "a" || issue.Running[0].Phase != phase.Implementing ||
							issue.Running[1].Task != "b" || issue.Running[1].Phase != phase.Reviewing {
							t.Fatalf("premise: the member reads phase %s with steps %+v, want a implementing beside b reviewing", issue.Phase, issue.Running)
						}
						facts, err := record.ReadLineFacts(ctx, tx, records, testProject, issues, admission.engine.GatedSteps())
						if err != nil {
							t.Fatal(err)
						}
						silent, err := admission.silentWorkers(ctx, tx, issues, facts)
						if err != nil {
							t.Fatal(err)
						}
						if tc.covered && len(silent) != 0 || !tc.covered && (len(silent) != 1 || silent[0].Issue != twoStepsKey || silent[0].Role != claim.RoleReviewer) {
							t.Fatalf("the silent list names %+v with b covered %t; want b's reviewer only when its own reviewing work is missing", silent, tc.covered)
						}
						wantReport := time.Time{}
						if tc.background {
							wantReport = reported
						}
						if !tc.covered && !silent[0].BackgroundSince.Equal(wantReport) {
							t.Fatalf("the silent list records background report %s, want %s", silent[0].BackgroundSince, wantReport)
						}
						_, claims, err := admission.quietTrees(ctx, tx, issues, fixedNow)
						if err != nil {
							t.Fatal(err)
						}
						working, err := admission.workingTrees(ctx, tx, issues, facts, claims, fixedNow)
						if err != nil {
							t.Fatal(err)
						}
						if _, atWork := working[twoStepsRoot]; atWork != (tc.covered || tc.background) {
							t.Fatalf("the tree is at work %t, want %t: only b's ready claim can keep it working", atWork, tc.covered || tc.background)
						}
					})
					before := roleStarts(t, pool, twoStepsKey, claim.RoleReviewer)
					if repair == "admission" {
						tick(t, pool, admission, "mixed-phase-tick")
					} else {
						fact := intake.WorkerSilent{Issue: twoStepsKey, Role: claim.RoleReviewer, Claim: token, Generation: 1,
							LastStep: fixedNow.Add(-6 * time.Hour), Bound: silenceBound}
						result, err := intake.ApplyFact(context.Background(), pool, "supervise", "mixed-phase-silence", fact, twoStepsEngine())
						if err != nil || result.Unspent != (tc.background && !tc.covered) {
							t.Fatalf("apply the silence: %v, unspent %t; want unspent %t", err, result.Unspent, tc.background && !tc.covered)
						}
						background := intake.WorkerBackgroundStalled{Issue: twoStepsKey, Role: claim.RoleReviewer, Claim: token, Generation: 1,
							ReportedAt: reported, Kinds: []string{"async-job"}, Bound: backgroundBound}
						if _, err := intake.ApplyFact(context.Background(), pool, "supervise", "mixed-phase-background", background, twoStepsEngine()); err != nil {
							t.Fatal(err)
						}
						for _, kind := range []record.NoticeKind{"worker-silent", record.WorkerBackgroundStalledNotice} {
							notices := gateNotices(t, pool, twoStepsKey, kind)
							want := !tc.covered && !tc.background
							if kind == record.WorkerBackgroundStalledNotice {
								want = !tc.covered && tc.background
							}
							if want && (len(notices) != 1 || notices[0].Phase != phase.Reviewing || !strings.Contains(notices[0].Reason, "reviewing")) ||
								!want && len(notices) != 0 {
								t.Fatalf("the %s notices are %+v, want one at b's reviewing phase %t", kind, notices, want)
							}
						}
					}
					starts := roleStarts(t, pool, twoStepsKey, claim.RoleReviewer)
					wantRepair := !tc.covered && !tc.background && (repair == "silence" || !tc.level)
					if !wantRepair && !reflect.DeepEqual(starts, before) {
						t.Fatalf("%s changed the reviewer starts from %+v to %+v while b needs no repair", repair, before, starts)
					}
					if wantRepair {
						// EnqueueStart may replace a stale start of this same task instead of
						// adding a row. The surviving start must carry b's own current work.
						if len(starts) != 1 {
							t.Fatalf("%s left reviewer starts %+v, want b's one current start", repair, starts)
						}
						start := starts[0]
						worker, err := start.ClaimOf("legion", twoStepsKey)
						entry := int64(5)
						if tc.level {
							entry = 0
						}
						if err != nil || worker != token || start.PlanTask != "b" || start.Phase != phase.Reviewing ||
							start.Entry != entry || start.ResumeTask != tc.level || !tc.level && !strings.Contains(start.Task, "Review b.") {
							t.Fatalf("%s queued %+v on %s (%v), want b's reviewing work on %s at entry %d", repair, start, worker, err, token, entry)
						}
					}
				})
			}
		})
	}
}

// The actual controller tick must keep b's current queued start, not finish and recreate it
// because a keeps the issue in implementing. Stale task/run/generation identities are finished;
// a replacement run is repaired on its actual claim and entry, and a held task is not restarted.
func TestATickKeepsOnlyTheQueuedStartOfTheSelectedTaskAndOpenRun(t *testing.T) {
	t.Parallel()
	for _, tc := range []string{"current", "another task", "an ended run", "an earlier generation", "a held task"} {
		t.Run(tc, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			original := mixedPhaseSteps(t, pool)
			worker, entry := original, int64(5)
			if tc == "an ended run" {
				worker, entry = agentToken(t, twoStepsKey, "reviewer-3"), 6
				project, err := claim.ProjectToken(testProject)
				if err != nil {
					t.Fatal(err)
				}
				putWorkerClaimAs(t, pool, project, twoStepsRoot, twoStepsKey, worker, claim.RoleReviewer, 1, supervise.StateReady, "")
			}
			var queued record.OwedStart
			inTx(t, pool, func(tx pgx.Tx) {
				ctx, records := context.Background(), record.NewStore()
				task := storedTaskID(t, tx, records, twoStepsKey, 1, "b")
				if tc == "an ended run" {
					run, found, err := records.LatestRun(ctx, tx, twoStepsKey, record.StepPlace{Task: "b", Kind: record.PlaceStep, Place: 2})
					if err != nil || !found {
						t.Fatalf("read b's old run: %v, found %t", err, found)
					}
					if _, _, err := records.EndRun(ctx, tx, run.Ref); err != nil {
						t.Fatal(err)
					}
					at := fixedNow.Add(-time.Hour)
					replacement, err := records.StartRun(ctx, tx, task, record.TaskPlace{Kind: record.PlaceStep, Position: 2},
						record.RunStart{Claim: worker, StartedAt: at, Entry: record.RunEntry{Entry: entry, Task: "Review b again."},
							Record: func(record.StepRef) record.StepRecord {
								return record.StepRecord{Task: "b", Step: 2, Kind: record.PlaceStep, Agent: string(worker), Generation: 1, StartedAt: &at}
							}})
					if err != nil || replacement.Ref.Starts() <= run.Ref.Starts() {
						t.Fatalf("replace b's ended run: %+v, %v; want a later attempt", replacement, err)
					}
				}
				if tc == "a held task" {
					if err := records.HoldTask(ctx, tx, task, record.HoldEscalated); err != nil {
						t.Fatal(err)
					}
				}
				start := record.SuperviseRequest{Op: "start", Tree: twoStepsRoot, Role: claim.RoleReviewer, Claim: original,
					Generation: 1, Phase: phase.Reviewing, PlanTask: "b", Task: "Review b.", Entry: 5, RoundNamed: true}
				if tc == "another task" {
					start.PlanTask = "a"
				}
				if tc == "an earlier generation" {
					start.Generation = 0
				}
				if err := workflow.StartOrOwe(ctx, tx, records, twoStepsKey, start, fixedNow); err != nil {
					t.Fatal(err)
				}
				owed, err := records.OwedStarts(ctx, tx, testProject)
				if err != nil || len(owed) != 1 {
					t.Fatalf("read the queued start: %+v, %v; want its one row", owed, err)
				}
				queued = owed[0]
				if queued.Stands != (tc == "current") || queued.Claim != original {
					t.Fatalf("the queued start projects %+v, want its actual claim %s and a standing run only for current", queued, original)
				}
			})
			tick(t, pool, quiet(t, 2), "tick-with-queued-task-start")
			var kept bool
			if err := pool.QueryRow(context.Background(), `select exists (select 1 from outbox where id = $1)`, queued.ID).Scan(&kept); err != nil {
				t.Fatal(err)
			}
			if kept != (tc == "current") {
				t.Fatalf("the tick kept original queued row %d = %t, want %t: task/run identity, not aggregate phase, decides", queued.ID, kept, tc == "current")
			}
			starts := roleStarts(t, pool, twoStepsKey, claim.RoleReviewer)
			if tc == "a held task" {
				if len(starts) != 0 {
					t.Fatalf("the tick restarted held task b: %+v", starts)
				}
				return
			}
			if len(starts) != 1 {
				t.Fatalf("the tick left starts %+v, want b's one current start", starts)
			}
			got, err := starts[0].ClaimOf("legion", twoStepsKey)
			if err != nil || got != worker || starts[0].PlanTask != "b" || starts[0].Phase != phase.Reviewing || starts[0].Entry != entry {
				t.Fatalf("the tick left %+v on %s (%v), want b's reviewing start on %s at entry %d", starts[0], got, err, worker, entry)
			}
		})
	}
}
