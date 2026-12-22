package workflow

import (
	"bytes"
	"context"
	"log/slog"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// personsTodo is a person's move of key to todo in the Dispatch dashboard: the event after the
// one the record took last (stepRoot's sequence 1).
func personsTodo(key string) intake.DispatchIssue {
	return intake.DispatchIssue{Key: key, ResolvedRepo: "sjawhar/legion", Seq: 2, Type: "issue.updated", Status: "todo", Title: "root", Rank: "U"}
}

// loggedEngine is returnEngine logging into a buffer the test reads.
func loggedEngine() (*Engine, *bytes.Buffer) {
	engine := returnEngine()
	logged := &bytes.Buffer{}
	engine.log = slog.New(slog.NewTextHandler(logged, nil))
	return engine, logged
}

func TestATodoPreservesAChildWaitAndReleasesAFailedClaimHold(t *testing.T) {
	t.Parallel()
	t.Run("a todo on a root held for its children leaves the hold and says why", func(t *testing.T) {
		pool := migratedPool(t)
		engine, logged := loggedEngine()
		root := stepRoot(t, pool, phase.Retro)
		heldWork{from: phase.Retro, reason: record.HoldForChildren}.stand(t, pool, root)
		task, outbox, statuses := taskOf(t, pool, engine, root.Key), outboxRowsOf(t, pool, root.Key), len(statusWrites(t, pool, root.Key))

		if result := applyFacts(t, pool, engine)("todo", personsTodo(root.Key)); result.Refusal != nil {
			t.Fatalf("the todo was refused: %+v", result.Refusal)
		}

		issue := issueOf(t, pool, engine, root.Key)
		if issue.Phase != phase.Held || issue.Hold == nil || *issue.Hold != (record.Hold{From: phase.Retro, Reason: record.HoldForChildren}) {
			t.Fatalf("%s after the todo stands in %s with hold %+v, want held from retro for its children still", root.Key, issue.Phase, issue.Hold)
		}
		if issue.Status != "in_progress" || issue.DispatchStatus != "todo" || issue.LastDispatchSeq != 2 {
			t.Fatalf("%s after the todo has status %q, Dispatch at %q and sequence %d, want in_progress kept, todo and 2 recorded", root.Key, issue.Status, issue.DispatchStatus, issue.LastDispatchSeq)
		}
		if after := taskOf(t, pool, engine, root.Key); !reflect.DeepEqual(after, task) {
			t.Fatalf("task a after the todo = %+v, want %+v as it stood", after, task)
		}
		// The write carries why the hold stands, written for the person who set the todo and read
		// beside the board's move: the issues the retro waits for. The architect's rules for
		// ending a child stay in the architect's retro-held notice, which this text is not.
		why := root.Key + " waits before its retro while these issues beneath it are still in the workflow: " + heldBeneath + ". " + retroHeldStarts
		if notice := retroHeldNotice(root.Key, acceptanceHold{code: signOffChildInWorkflow, names: heldBeneath}, false, phase.Retro).Reason; !strings.Contains(notice, record.EndChildRule) || !strings.Contains(notice, record.StatusNotTakenYet) {
			t.Fatalf("the architect's retro-held notice = %q, want it carrying the rules for ending a child and the sentence on a status not taken yet", notice)
		}
		if got, writes := outboxRowsOf(t, pool, root.Key), statusWrites(t, pool, root.Key); got != outbox+1 || len(writes) != statuses+1 ||
			writes[len(writes)-1] != record.OrdinaryStatusWrite("in_progress", "todo", why) {
			t.Fatalf("the todo queued %d outbox rows of %s, its status writes now %+v; want one, the status the record keeps, in_progress, written back over the todo with the reason %q for the person, and nothing started",
				got-outbox, root.Key, writes, why)
		}
		if line := logged.String(); strings.Count(line, "workflow: a todo leaves the hold of a root that waits before its retro") != 1 || !strings.Contains(line, heldBeneath) {
			t.Fatalf("the log of the todo = %q, want one line saying the hold stays, naming %s", line, heldBeneath)
		}
	})

	t.Run("the twin: a root on today's plan that a failed claim holds is released as today", func(t *testing.T) {
		pool := migratedPool(t)
		engine, logged := loggedEngine()
		root := stepRoot(t, pool, phase.Held)
		root.Hold = &record.Hold{From: phase.Implementing}
		seedAt(t, pool, root, phase.Held)

		if result := applyFacts(t, pool, engine)("todo", personsTodo(root.Key)); result.Refusal != nil {
			t.Fatalf("the todo was refused: %+v", result.Refusal)
		}

		if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Implementing || issue.Hold != nil {
			t.Fatalf("%s on today's plan after the todo stands in %s with hold %+v, want implementing with no hold", root.Key, issue.Phase, issue.Hold)
		}
		starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer)
		if len(starts) != 1 || starts[0].Phase != phase.Implementing || !strings.Contains(starts[0].Task, "Reason: the issue was set to todo while its phase was held.") {
			t.Fatalf("the implementer's starts = %+v, want one of implementing naming the release", starts)
		}
		if got := statusWrites(t, pool, root.Key); len(got) != 1 || got[0] != record.OrdinaryStatusWrite("in_progress", "todo", "") {
			t.Fatalf("the status writes = %+v, want the one of implementing over the todo", got)
		}
		if line := logged.String(); !strings.Contains(line, "workflow: a held phase is released") || strings.Contains(line, "task_restarted") {
			t.Fatalf("the log of the todo = %q, want the release of a held phase and no restart of a task", line)
		}
	})
}

// Each release out of held puts the issue back in a phase and, after the start of that phase's
// worker, queues the reconcile of the tree's news as a move does (queueMovedNews): a hold owes the
// issue nothing (record.OwedNews names a held issue UntoldHeld), so a version of the design
// approved while it was held would reach the holder of the phase entered with no change set
// recorded, which that start cannot carry. A failed claim is retried at its phase. A parent's
// retro starts once its children no longer have work to do. In each case the worker that already
// took the approved version owes no reconcile.
// The deployment gates the spec of each root, and no reconcile stands queued
// before the release, so the count is the release's own.
func TestEachReleaseOutOfHeldQueuesTheReconcileOfNewsItsHoldOwedNothing(t *testing.T) {
	t.Parallel()
	for _, release := range []struct {
		name string
		// held seeds LEGION-208 held as the release finds it, and answers it.
		held func(t *testing.T, pool *pgxpool.Pool, engine *Engine) record.Issue
		// release takes key out of held and checks where it then stands.
		release func(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string)
	}{
		{
			name: "the retry of a held phase",
			held: func(t *testing.T, pool *pgxpool.Pool, engine *Engine) record.Issue {
				t.Helper()
				root := stepRoot(t, pool, phase.Held)
				root.Hold = &record.Hold{From: phase.Implementing}
				seedAt(t, pool, root, phase.Held)
				return root
			},
			release: func(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) {
				t.Helper()
				if result := applyFacts(t, pool, engine)("todo", personsTodo(key)); result.Refusal != nil {
					t.Fatalf("the todo was refused: %+v", result.Refusal)
				}
				if issue := issueOf(t, pool, engine, key); issue.Phase != phase.Implementing || issue.Hold != nil {
					t.Fatalf("%s after the todo stands in %s with hold %+v, want implementing with no hold", key, issue.Phase, issue.Hold)
				}
			},
		},
		{
			name: "the start of a held retro",
			held: func(t *testing.T, pool *pgxpool.Pool, engine *Engine) record.Issue {
				t.Helper()
				root := stepRoot(t, pool, phase.Admitted)
				seedGate(t, pool, record.DesignGate{Issue: root.Key, ArtifactID: gateDoc, LatestVersion: 3, ApprovedVersion: new(3), EverOpened: true})
				seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer")
				seedAt(t, pool, stepChild(t, pool, heldParentChild, phase.Implementing, nil), phase.Implementing)
				move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
				walksTodaysLine(t, pool, root.Key, root.Generation)
				move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
				approveReview(t, pool, engine)
				held := issueOf(t, pool, engine, root.Key)
				if !record.HeldForChildren(held) {
					t.Fatalf("%s after the approval stands in %s with hold %+v, want held from retro for its children", root.Key, held.Phase, held.Hold)
				}
				return held
			},
			release: func(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) {
				t.Helper()
				childLeavesDone(t, pool, engine)
				assertWalksAt(t, pool, engine, key, phase.Retro, record.TaskPlace{Kind: record.PlaceRetro})
			},
		},
	} {
		for _, tc := range []struct {
			name string
			took int
			want int
		}{
			{name: "a holder that took the version before the approved one", took: 3, want: 1},
			{name: "control: a holder that took the approved version", took: 4, want: 0},
		} {
			t.Run(release.name+", "+tc.name, func(t *testing.T) {
				pool := migratedPool(t)
				engine := gatedStepEngine(config.DesignGateRootIssues, nil)
				root := release.held(t, pool, engine)
				// A person approves version 4 of the spec while the root is held: the hold owes it
				// nothing, so no reconcile stands for it.
				seedGate(t, pool, record.DesignGate{Issue: root.Key, ArtifactID: gateDoc, LatestVersion: 4, ApprovedVersion: new(4), EverOpened: true})
				seedAgentTold(t, pool, root.Key, record.AudienceHolder, claim.Agent(claim.RoleImplementer),
					map[record.DesignStep]int{record.DesignStepSpec: tc.took})
				seedTold(t, pool, root.Key, record.AudienceArchitect, map[record.DesignStep]int{record.DesignStepSpec: 4})
				assertOutboxCount(t, pool, "design_changes", 0)

				release.release(t, pool, engine, root.Key)

				assertOutboxCount(t, pool, "design_changes", tc.want)
			})
		}
	}
}

// latestStepOneRun reads the most recent recorded run of the task's first step.
func latestStepOneRun(t *testing.T, pool *pgxpool.Pool, key, task string) record.Run {
	t.Helper()
	var run record.Run
	var found bool
	seedRecord(t, pool, func(tx pgx.Tx) (err error) {
		run, found, err = record.NewStore().LatestRun(t.Context(), tx, key, record.StepPlace{Task: task, Kind: record.PlaceStep, Place: 1})
		return err
	})
	if !found {
		t.Fatalf("task %s of %s has no stored run of its first step", task, key)
	}
	return run
}

// startRecordsHead fails unless one of the step records root's issue wrote after its first writes
// records is the start of run and names head as its start commit.
func startRecordsHead(t *testing.T, pool *pgxpool.Pool, root record.Issue, run record.Run, writes int, head string) {
	t.Helper()
	for _, write := range stepWrites(t, pool, root.Key)[writes:] {
		if isStart(write) && write.ID == StepID(root.Key, root.Generation, run.Ref.Place(), run.Ref.Starts()) {
			if write.StartCommit == nil || *write.StartCommit != head {
				t.Fatalf("the return's step record = %+v, want start commit %s", write, head)
			}
			return
		}
	}
	t.Fatal("the return wrote no start record for its run")
}

// A task's first start (startReady, firstStartPull) names no own pull request in its text, but it
// resolves its row before it composes its given work, so the given work, its saved selection,
// start commit and run share X. A later child wait keeps X even once Y ranks first. Its control is
// composing the given work before the first start resolves its row: the saved selection is then
// unknown, and the return selects Y.
func TestAFirstStartsGivenWorkKeepsItsResolvedPullRequestThroughChildren(t *testing.T) {
	t.Parallel()
	const (
		repo         = "sjawhar/legion"
		x, y         = 42, 46
		headX, headY = "head-x", "head-y"
	)
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	branch := claim.IssueBranch(root.Key)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: repo, Number: x,
		Branch: branch, Base: "release/a", HeadSHA: headX, Failing: []string{}})
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "tester")
	// A version taken once the work is under way starts the waiting task through startReady with
	// no open child, so the first start runs at once.
	onTask(t, pool, engine, root.Key, "a", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		return engine.startReady(ctx, tx, s.issue, s.plan, "", "the owner gave version 3 of the plan")
	})

	first := latestStepOneRun(t, pool, root.Key, "a")
	want := record.PullRequestSnapshot{Known: true, Repo: repo, Number: x}
	if first.Mark != record.RunOpen || first.StartCommit != headX || !first.PullRequest.Names(repo, x) {
		t.Fatalf("the first run = %+v, want an open run of %s#%d at %s", first, repo, x, headX)
	}
	if first.Entry.Given == "" || strings.Contains(first.Entry.Given, repo+"#") {
		t.Fatalf("the first start's given task = %q, want composed work naming no own pull request", first.Entry.Given)
	}
	if first.Entry.GivenPull != want {
		t.Fatalf("the first start's saved selection = %+v, want its actual selection %+v", first.Entry.GivenPull, want)
	}
	if start := newestStart(t, pool, root.Key, claim.RoleImplementer); start.Task != first.Entry.Task {
		t.Fatalf("the first queued start = %+v, want its run's task %q", start, first.Entry.Task)
	}
	seedMirrorChild(t, pool, cwChild, "todo", root.Key)
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := engine.store.Issue(ctx, tx, root.Key)
		if err != nil {
			return err
		}
		stopped, err := engine.StopForChildren(ctx, tx, *issue, []record.OpenChild{{Key: cwChild, Status: "todo"}}, nil)
		if err == nil && !stopped {
			t.Fatal("the first run was not held on its open child")
		}
		return err
	})
	waiting := storedIssue(t, pool, root.Key)
	if waiting.Phase != phase.AwaitingChildren || waiting.ChildrenWait == nil {
		t.Fatalf("the first run's child wait = %+v, want its work held", waiting)
	}
	if wait := waiting.ChildrenWait; wait.Task != first.Entry.Given || wait.TaskPull != want {
		t.Fatalf("the child wait = %+v, want the first given bytes %q and selection %+v", wait, first.Entry.Given, want)
	}
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: repo, Number: y,
		Branch: branch, Base: "main", HeadSHA: headY, Failing: []string{}})
	if own := ownTaskPullRequest(t, pool, "a"); own.Repo != repo || own.Number != y {
		t.Fatalf("the fresh branch selection = %s#%d, want %s#%d, the premise", own.Repo, own.Number, repo, y)
	}
	writes := len(stepWrites(t, pool, root.Key))

	returnsFromChildren(t, pool, engine, root.Key)

	run := latestStepOneRun(t, pool, root.Key, "a")
	if run.Mark != record.RunOpen || run.Ref.Starts() != first.Ref.Starts()+1 ||
		run.StartCommit != headX || !run.PullRequest.Names(repo, x) || run.Entry.GivenPull != want {
		t.Fatalf("the return's run = %+v, want the next open run naming X at %s with selection %+v", run, headX, want)
	}
	if run.Entry.Given != first.Entry.Given || run.Entry.Task != first.Entry.Given {
		t.Fatalf("the return's given/task = %q / %q, want the first given bytes %q", run.Entry.Given, run.Entry.Task, first.Entry.Given)
	}
	if start := newestStart(t, pool, root.Key, claim.RoleImplementer); start.Entry != run.Entry.Entry || start.Task != first.Entry.Given {
		t.Fatalf("the return's queued start = %+v, want its entry %d with the first given bytes %q", start, run.Entry.Entry, first.Entry.Given)
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		ended, found, err := record.NewStore().Run(t.Context(), tx, first.Ref)
		if err == nil && (!found || ended.Mark != record.RunEnded || !ended.PullRequest.Names(repo, x)) {
			t.Fatalf("the first run after the return = %+v, found %t, want ended still naming X", ended, found)
		}
		return err
	})
	startRecordsHead(t, pool, root, run, writes, headX)
}

// A first start keeps its explicit provenance through a persisted join or agent wait and
// resolves its selection only when it starts. A legacy unknown start with the same admitted
// origin keeps its saved text and unknown snapshot instead of becoming a first start.
func TestADeferredFirstStartKeepsItsProvenanceWithoutReinterpretingLegacyWork(t *testing.T) {
	t.Parallel()
	for _, wait := range []record.StepWait{record.StepWaitJoin, record.StepWaitAgent} {
		t.Run(string(wait), func(t *testing.T) {
			for _, tc := range []struct {
				name  string
				first bool
			}{
				{"a marked first start", true},
				{"legacy unknown work from admitted", false},
			} {
				t.Run(tc.name, func(t *testing.T) {
					const (
						repo         = "sjawhar/legion"
						x, y         = 43, 46
						headX, headY = "head-x", "head-y"
						legacyTask   = "The saved legacy task names sjawhar/legion#43."
					)
					pool := migratedPool(t)
					engine := returnEngine()
					root := stepRoot(t, pool, phase.Admitted)
					seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
					seedKeyed(t, pool, root.Key, root.Generation,
						keyedTask{id: "x", steps: []string{"implementer:k"}, state: record.TaskWaiting},
						keyedTask{id: "y", steps: []string{"implementer:k"}, state: record.TaskWaiting},
						keyedTask{id: "z", steps: []string{"reviewer"}, needs: []string{"x", "y"}, state: record.TaskWaiting})
					firstStepRaw(t, pool, engine, root.Key)
					tasks := tasksOf(t, pool, engine, root.Key)
					assertWaits(t, tasks, "y", stepPlace(1), record.StepWaitJoin)
					if !tasks["y"].StartFirst {
						t.Fatal("the first start's persisted join wait lost its first-start marker")
					}
					branch := tasks["y"].BranchOf(root.Key)
					seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: repo, Number: x,
						Branch: branch, Base: "release/a", HeadSHA: headX, Failing: []string{}})
					if wait == record.StepWaitAgent {
						joinEnds(t, pool, engine, root.Key, "y")
					}
					if !tc.first {
						// This is the row an older release left: an admitted origin and saved work,
						// with neither a selection snapshot nor explicit first-start provenance. It
						// keeps the mark of the workflow core's wait the row holds in the agent case:
						// a wait for an agent and its mark are written together, and a
						// row of no mark is a wait the core does not own, which its loader skips.
						mark := tasksOf(t, pool, engine, root.Key)["y"].AgentWaitEffect
						seedRecord(t, pool, func(tx pgx.Tx) error {
							return record.NewStore().KeepWaitedStart(t.Context(), tx, root.Key, root.Generation, "y",
								record.WaitedStart{StepWaitFrom: phase.Admitted, StartTask: legacyTask, AgentWaitEffect: mark})
						})
					}
					tasks = tasksOf(t, pool, engine, root.Key)
					assertWaits(t, tasks, "y", stepPlace(1), wait)
					kept := tasks["y"].WaitedStart
					if kept.StartFirst != tc.first || kept.StartPull != (record.PullRequestSnapshot{}) || !tc.first && kept.StepWaitFrom != phase.Admitted {
						t.Fatalf("the reloaded waiting start = %+v, want first %t with no saved selection (legacy: from admitted)", kept, tc.first)
					}
					assertNothingStarted(t, pool, root.Key, "y", stepPlace(1))
					seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: repo, Number: y,
						Branch: branch, Base: "main", HeadSHA: headY, Failing: []string{}})
					if own := ownTaskPullRequest(t, pool, "y"); own.Repo != repo || own.Number != y {
						t.Fatalf("the fresh selection = %s#%d, want %s#%d, the premise", own.Repo, own.Number, repo, y)
					}
					// Free k without completing the join for the join case. The agent case already
					// finished that join and now starts in the settle of x's move.
					taskMovesRaw(t, pool, engine, root.Key, "x", TriggerImplementationReady, "")
					if wait == record.StepWaitJoin {
						assertNothingStarted(t, pool, root.Key, "y", stepPlace(1))
						joinEnds(t, pool, engine, root.Key, "y")
					}

					run := latestStepOneRun(t, pool, root.Key, "y")
					if run.Mark != record.RunOpen || run.Ref.Starts() != 1 || run.StartCommit != headY || !run.PullRequest.Names(repo, y) {
						t.Fatalf("the released run = %+v, want its first run open at today's selection %s#%d, head %s", run, repo, y, headY)
					}
					wantPull := record.PullRequestSnapshot{}
					if tc.first {
						wantPull = record.PullRequestSnapshot{Known: true, Repo: repo, Number: y}
						if run.Entry.Given == "" || strings.Contains(run.Entry.Given, repo+"#") {
							t.Fatalf("the delayed first start's given work = %q, want composed work naming no own pull request", run.Entry.Given)
						}
					} else if run.Entry.Given != legacyTask || run.Entry.Task != legacyTask {
						t.Fatalf("the legacy given/task = %q / %q, want unchanged %q", run.Entry.Given, run.Entry.Task, legacyTask)
					}
					if run.Entry.GivenPull != wantPull {
						t.Fatalf("the released run's saved selection = %+v, want %+v", run.Entry.GivenPull, wantPull)
					}
					start := newestStart(t, pool, root.Key, claim.RoleImplementer)
					if start.PlanTask != "y" || start.Entry != run.Entry.Entry || start.Task != run.Entry.Task {
						t.Fatalf("the released start = %+v, want the run's entry %d and task %q", start, run.Entry.Entry, run.Entry.Task)
					}
				})
			}
		})
	}
}

// A carried waiting start keeps the explicit first-start marker with the rest of its work.
// A fresh generation or a move leaves no such provenance behind.
func TestAWaitedFirstStartCopiesAndClearsItsProvenanceWithItsWork(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
	seedKeyed(t, pool, root.Key, root.Generation,
		keyedTask{id: "x", steps: []string{"implementer:k"}, state: record.TaskWaiting},
		keyedTask{id: "y", steps: []string{"implementer:k"}, state: record.TaskWaiting},
		keyedTask{id: "z", steps: []string{"reviewer"}, needs: []string{"x", "y"}, state: record.TaskWaiting})
	firstStepRaw(t, pool, engine, root.Key)
	original := tasksOf(t, pool, engine, root.Key)["y"]
	if original.StepWait != record.StepWaitJoin || !original.StartFirst {
		t.Fatalf("the waiting first start = %+v, want a marked join wait", original)
	}
	readTask := func(t *testing.T, generation uint64) record.PlanTask {
		t.Helper()
		var task record.PlanTask
		seedRecord(t, pool, func(tx pgx.Tx) error {
			stored, err := record.NewStore().Plan(t.Context(), tx, root.Key, generation)
			if err != nil {
				return err
			}
			if stored == nil {
				t.Fatalf("generation %d has no plan", generation)
			}
			var found bool
			task, found = stored.TaskOf("y")
			if !found {
				t.Fatalf("generation %d has no task y", generation)
			}
			return nil
		})
		return task
	}
	for i, tc := range []struct {
		name    string
		carried bool
	}{
		{"a carried wait ends at a move", true},
		{"a fresh generation", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			generation := root.Generation + uint64(i) + 1
			seedRecord(t, pool, func(tx pgx.Tx) error {
				return record.NewStore().CarryPlan(t.Context(), tx, root.Key, root.Generation, generation, tc.carried)
			})
			copied := readTask(t, generation)
			if tc.carried {
				if copied.StepWait != original.StepWait || !reflect.DeepEqual(copied.WaitedStart, original.WaitedStart) {
					t.Fatalf("the carried wait = %+v, want the original start %+v", copied, original.WaitedStart)
				}
				seedRecord(t, pool, func(tx pgx.Tx) error {
					return record.NewStore().MoveTask(t.Context(), tx, copied.ID, stepPlace(1), record.TaskRunning)
				})
			}
			cleared := readTask(t, generation)
			if cleared.StepWait != record.StepWaitNone || !reflect.DeepEqual(cleared.WaitedStart, record.WaitedStart{}) {
				t.Fatalf("the cleared/fresh task = %+v, want no wait or saved-start work", cleared)
			}
			if kept := readTask(t, root.Generation); !reflect.DeepEqual(kept.WaitedStart, original.WaitedStart) {
				t.Fatalf("the original waiting start = %+v, want unchanged %+v", kept.WaitedStart, original.WaitedStart)
			}
		})
	}
}

// A task's first step that comes due while an open Dispatch child holds it (startReady,
// holdFirstStep) resolves its row before it composes the held work: the wait keeps text naming
// no pull request of its own beside known X. Once Y ranks first and the child closes, the return's
// run records X, starts at X's head and sends the kept bytes. Its control is holdFirstStep
// composing on no read and saving an unknown selection: the return then takes the legacy path,
// and its run records Y.
func TestAFirstStepHeldOnChildrenKeepsThePullRequestItResolved(t *testing.T) {
	t.Parallel()
	const (
		repo         = "sjawhar/legion"
		x, y         = 42, 46
		headX, headY = "head-x", "head-y"
	)
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	branch := claim.IssueBranch(root.Key)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: repo, Number: x,
		Branch: branch, Base: "release/a", HeadSHA: headX, Failing: []string{}})
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "tester")
	seedMirrorChild(t, pool, cwChild, "todo", root.Key)
	// A version taken once the work is under way starts the waiting task through startReady,
	// whose guard of open children reaches every start but the gate's opening.
	onTask(t, pool, engine, root.Key, "a", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		return engine.startReady(ctx, tx, s.issue, s.plan, "", "the owner gave version 3 of the plan")
	})

	waiting := storedIssue(t, pool, root.Key)
	if waiting.Phase != phase.AwaitingChildren || waiting.ChildrenWait == nil || waiting.ChildrenWait.Start != phase.Implementing {
		t.Fatalf("the first step after the ready start = %+v, want its start of implementing held on the open child", waiting)
	}
	if starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer); len(starts) != 0 {
		t.Fatalf("the held first step started the implementer: %+v", starts)
	}
	wait := *waiting.ChildrenWait
	if want := (record.PullRequestSnapshot{Known: true, Repo: repo, Number: x}); wait.TaskPull != want {
		t.Fatalf("the held first step's selection = %+v, want %+v", wait.TaskPull, want)
	}
	if wait.Task == "" || strings.Contains(wait.Task, repo+"#") {
		t.Fatalf("the held first step's task = %q, want composed work naming no own pull request", wait.Task)
	}
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: repo, Number: y,
		Branch: branch, Base: "main", HeadSHA: headY, Failing: []string{}})
	if own := ownTaskPullRequest(t, pool, "a"); own.Repo != repo || own.Number != y {
		t.Fatalf("the fresh branch selection = %s#%d, want %s#%d, the premise", own.Repo, own.Number, repo, y)
	}
	writes := len(stepWrites(t, pool, root.Key))

	returnsFromChildren(t, pool, engine, root.Key)

	run := latestStepOneRun(t, pool, root.Key, "a")
	if run.Mark != record.RunOpen || run.Ref.Starts() != 1 || run.StartCommit != headX || !run.PullRequest.Names(repo, x) ||
		run.Entry.GivenPull != wait.TaskPull {
		t.Fatalf("the return's run = %+v, want task a's first run open, naming X at %s with selection %+v", run, headX, wait.TaskPull)
	}
	if run.Entry.Given != wait.Task || run.Entry.Task != wait.Task {
		t.Fatalf("the return's given/task = %q / %q, want the kept bytes %q", run.Entry.Given, run.Entry.Task, wait.Task)
	}
	if start := newestStart(t, pool, root.Key, claim.RoleImplementer); start.Entry != run.Entry.Entry || start.Task != wait.Task {
		t.Fatalf("the return's queued start = %+v, want its entry %d with the kept bytes %q", start, run.Entry.Entry, wait.Task)
	}
	startRecordsHead(t, pool, root, run, writes, headX)
}
