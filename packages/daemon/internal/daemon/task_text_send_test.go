package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// The send of a held task of a plan of two tasks gives it the text of its own task, by the plan task
// its start named. LEGION-208's plan holds task a, which needs b and waits, and task b, whose
// implementer's step runs. The start of b's implementer is queued as the engine writes a start
// (workflow.StartOrOwe), naming the plan task b, with the task its step was composed with, which
// holds the text b started with; the plan in force gives b another text, as a version that changes
// b's text alone while b runs leaves it. The outbox runs the start, the implementer's ready claim
// takes its task with the plan task the start named (supervise.Delivery.PlanTask), and the
// send-time read of that task (taskText, supervise's Deps.TaskText) gives it b's text as the plan
// gives it now, and no text of a.
//
// The fault it catches is a start whose plan task does not reach the claim's pending task: the send
// then reads the task as the plan's one task, which a plan of two does not have, and sends it with
// the text it was composed with (its control: the outbox's start without the plan task on the task
// it hands the claim, supervise.RequestDeliver.PlanTask).
func TestAHeldTaskOfAPlanOfTwoIsSentTheTextOfThePlanTaskItsStartNamed(t *testing.T) {
	t.Parallel()
	const aText, bWas, bNow = "Write the output.", "Read the input first.", "Read the input, then check it."
	const entry int64 = 1
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress"}
	putOutboxIssue(t, pool, records, issue)
	openTree(t, pool, "LEGION", issue.Tree)
	holdSlot(t, pool, issue.Key)
	sup, runtime := newOutboxSupervisor(t, "legion", t.TempDir())
	token := mustClaimToken(t, issue.Key, claim.RoleImplementer)
	clock := time.Now()

	// The task b's step was composed with: the daemon's lines of the step, then the owner's text of
	// b inside a fence after the label ` Task text: `, the part of a task the send rewrites.
	held := "Continue Workflow. Issue: LEGION-208. Phase: implementing. Task text: the text of the task's block, " +
		"which the owner of the issue wrote in its plan, between the two fence lines below.\n```\n" + bWas + "\n```\n"
	if !workflow.HoldsTaskText(held) {
		t.Fatalf("premise: the task of b's step %q holds no owner's text the send rewrites", held)
	}
	version := record.PlanVersion{Issue: issue.Key, Generation: 1, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
		GivenBy: mustClaimToken(t, issue.Key, claim.RoleArchitect), GivenAt: clock.UTC()}
	tasks := []record.PlanTask{
		{Issue: issue.Key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: aText, Needs: []string{"b"}, State: record.TaskWaiting},
		{Issue: issue.Key, Generation: 1, Task: "b", PlanVersion: 1, BlockText: bNow, State: record.TaskRunning,
			Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}},
	}
	steps := []record.PlanStep{
		{Issue: issue.Key, Generation: 1, Task: "a", Position: 1, Role: "reviewer", Type: "review", Agent: "reviewer"},
		{Issue: issue.Key, Generation: 1, Task: "b", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"},
	}
	start := record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleImplementer, Claim: token, Task: held, PlanTask: "b",
		Generation: issue.Generation, Phase: issue.Phase, Entry: entry}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := recordtest.PutPlan(ctx, tx, records, version, tasks, steps); err != nil {
			return err
		}
		// b's implementer's step runs: the run the seed opened on the default plan ends, as a start
		// settles the run before it, and the start of b's step raises the entry on the run it opens,
		// with the task its step was composed with (record.RunStart.Entry, workflow's enter).
		open, err := records.OpenRuns(ctx, tx, []string{issue.Key})
		if err != nil {
			return err
		}
		for _, run := range open {
			if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
				return err
			}
		}
		place := record.StepPlace{Task: "b", Kind: record.PlaceStep, Place: 1}
		if _, err := records.StartRun(ctx, tx, storedTaskID(t, tx, records, issue.Key, issue.Generation, "b"), record.TaskPlace{Kind: place.Kind, Position: place.Place}, record.RunStart{Claim: token, StartedAt: clock,
			Entry: record.RunEntry{Entry: entry, Task: held},
			Record: func(ref record.StepRef) record.StepRecord {
				return record.StepRecord{ID: workflow.StepID(issue.Key, issue.Generation, place, ref.Starts()), Task: "b", Step: 1,
					Kind: record.PlaceStep, Role: string(claim.RoleImplementer), Type: "implementation", Agent: string(token),
					Generation: issue.Generation, StartedAt: &clock}
			}}); err != nil {
			return err
		}
		if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: issue.Key, Role: claim.RoleImplementer, Claim: token,
			StepTask: "b", StepPlace: 1}); err != nil {
			return err
		}
		return workflow.StartOrOwe(ctx, tx, records, issue.Key, start, clock)
	}); err != nil {
		t.Fatalf("write the plan of two tasks and the start of b's implementer: %v", err)
	}
	machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key,
		Role: claim.RoleImplementer, State: supervise.StateReady, Generation: 1, Session: "ses-implementer",
		SessionFile: "/tmp/implementer.jsonl", ServingGeneration: issue.Generation,
	}, "")
	if err != nil {
		t.Fatalf("create the implementer claim: %v", err)
	}

	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup,
		tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), now: func() time.Time { return clock },
		acts: outboxActs{
			provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
				return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
			},
		},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock },
	}
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the start of b's implementer: %v", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)

	got := machine.Claim()
	if got.Pending == nil || got.Pending.Task != held {
		t.Fatalf("the implementer's pending task after the start = %+v, want the task of b's step, %q", got.Pending, held)
	}
	if len(runtime.Calls()) != 0 {
		t.Fatalf("the start made %d runtime calls, want none: the claim was ready and only owed its task", len(runtime.Calls()))
	}
	if got.Pending.PlanTask != "b" {
		t.Errorf("the plan task of the implementer's pending task = %q, want b, the plan task its start named", got.Pending.PlanTask)
	}
	sender := &workflowRuntime{pool: pool, records: records}
	sent, _, err := sender.taskText(ctx, got, *got.Pending)
	if err != nil {
		t.Fatalf("the send-time read of the implementer's pending task: %v", err)
	}
	holdsText(t, "sent implementer of b", sent, bNow, bWas)
	if strings.Contains(sent, aText) {
		t.Fatalf("the task sent to b's implementer = %q, want no text of a, %q", sent, aText)
	}

	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.MarkRunStarted(ctx, tx, issue.Key, issue.Generation, issue.Tree, clock, true); err != nil {
			return err
		}
		if err := records.PutReturnCounts(ctx, tx, issue.Key, issue.Generation, "b", record.ReturnCounts{Pass: 2}); err != nil {
			return err
		}
		if err := records.SetPassedHead(ctx, tx, issue.Key, issue.Generation, "b", "b2"); err != nil {
			return err
		}
		if _, err := records.AddSharedReturnReport(ctx, tx, issue.Key, issue.Generation, "b", "b1", 1, "old-review", 1, "Old return report."); err != nil {
			return err
		}
		_, err := records.AddSharedReturnReport(ctx, tx, issue.Key, issue.Generation, "b", "b2", 1, "new-review", 1, "Check the rework for malformed input.")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	resent, _, err := sender.taskText(ctx, got, *got.Pending)
	if err != nil || !strings.Contains(resent, "Check the rework for malformed input.") || strings.Contains(resent, "Old return report.") {
		t.Fatalf("task text for the current return = %q (%v), want only the new report", resent, err)
	}
	holdsText(t, "resent implementer of b", resent, bNow, bWas)

	t.Run("shared_report_keeps_working_copy_at_send", func(t *testing.T) {
		const opening = "Continue Workflow. Issue: LEGION-208. Phase: implementing."
		const report = "Check the rework for malformed input.\n\n"
		const dottedRoot = "/srv/legion v2. state/workspaces/"
		const earlierDotted = opening + " Working copy: branch legion/LEGION-208, directory " +
			dottedRoot + "acme/widgets/LEGION-208. Resume the existing phase work."
		const earlierDottedMoved = opening + " Working copy: branch legion/LEGION-208, directory " +
			dottedRoot + "zeta/tools/LEGION-208. Resume the existing phase work."
		for _, tc := range []struct{ name, root, repo, kept, want string }{
			{"first_line", dottedRoot, "zeta/tools",
				"Working copy: branch legion/LEGION-208.b, directory " + dottedRoot + "acme/widgets/LEGION-208.b.\n" + held,
				"Working copy: branch legion/LEGION-208.b, directory " + dottedRoot + "zeta/tools/LEGION-208.b.\n" + report + sent},
			{"earlier_inline_copy", "/work/", "zeta/tools",
				opening + " Working copy: branch legion/LEGION-208, directory /work/acme/widgets/LEGION-208." + strings.TrimPrefix(held, opening),
				opening + " Working copy: branch legion/LEGION-208, directory /work/zeta/tools/LEGION-208.\n" + report + strings.TrimPrefix(sent, opening)},
			{"earlier_inline_copy_with_full_stop_changed_repository", dottedRoot, "zeta/tools",
				earlierDotted + strings.TrimPrefix(held, opening),
				earlierDottedMoved + "\n" + report + strings.TrimPrefix(sent, opening)},
			{"earlier_inline_copy_with_full_stop_same_repository", dottedRoot, "acme/widgets",
				earlierDotted + strings.TrimPrefix(held, opening),
				earlierDotted + "\n" + report + strings.TrimPrefix(sent, opening)},
			{"earlier_inline_copy_with_full_stop_and_line_break", dottedRoot, "zeta/tools",
				earlierDotted + "\n" + strings.TrimPrefix(held, opening),
				earlierDottedMoved + "\n" + report + strings.TrimPrefix(sent, opening)},
			{"no_working_copy", "/work/", "zeta/tools", held, report + sent},
		} {
			t.Run(tc.name, func(t *testing.T) {
				sender.engine = workflow.New(records, workflow.Config{WorkspaceDir: func(key string, repo ghrepo.Repository) string {
					return tc.root + repo.String() + "/" + key
				}}, quietLogger(), workflowtest.Core)
				worker := got
				repo := ghrepo.MustParse(tc.repo)
				worker.WorkingRepository = &repo
				d := *got.Pending
				d.Task = tc.kept
				task, _, err := sender.taskText(ctx, worker, d)
				if err != nil {
					t.Fatal(err)
				}
				d.Task = task
				task, _, err = sender.workingCopy(ctx, worker, d)
				if err != nil || task != tc.want {
					t.Fatalf("task sent to %s = %q (%v), want %q", tc.repo, task, err, tc.want)
				}
				d.Task = task
				again, _, err := sender.taskText(ctx, worker, d)
				if err != nil || again != task {
					t.Fatalf("shared report was not kept exactly once: task = %q (%v), want %q", again, err, task)
				}
			})
		}
	})

	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutReturnCounts(ctx, tx, issue.Key, issue.Generation, "b", record.ReturnCounts{Pass: 3})
	}); err != nil {
		t.Fatal(err)
	}
	afterMoveBack, _, err := sender.taskText(ctx, got, *got.Pending)
	if err != nil {
		t.Fatal(err)
	}
	if afterMoveBack != resent {
		t.Fatalf("task text after a move back at the same passed head = %q, want the unchanged text %q", afterMoveBack, resent)
	}
}

func TestTaskTextSkipsReportReadsOutsideTheReworkStep(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Tree: "LEGION-208", Project: "LEGION", Phase: phase.Implementing, Generation: 1,
		Title: "Workflow", Status: "in_progress", Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main"}
	at := time.Now().UTC()
	const taskID = "work"
	const planned = "Continue work. Task text: the owner's plan.\n```\nImplement it.\n```\n"
	const bare = "Continue work."
	if !workflow.HoldsTaskText(planned) || workflow.HoldsTaskText(bare) {
		t.Fatal("the planned task must hold the owner's part and the bare task must not")
	}
	last := record.TaskPlace{Kind: record.PlaceStep, Position: 2}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		version := record.PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1, ArtifactID: "plan-artifact",
			Source: record.PlanSourceOwner, GivenBy: mustClaimToken(t, issue.Key, claim.RoleArchitect), GivenAt: at}
		tasks := []record.PlanTask{{Issue: issue.Key, Generation: issue.Generation, Task: taskID, PlanVersion: 1,
			BlockText: "Implement it.", State: record.TaskRunning, Place: last}}
		steps := []record.PlanStep{
			{Issue: issue.Key, Generation: issue.Generation, Task: taskID, Position: 1, Role: "prepare", Type: "implementation", Agent: "prepare"},
			{Issue: issue.Key, Generation: issue.Generation, Task: taskID, Position: 2, Role: "implementer", Type: "implementation", Agent: "implementer"},
		}
		if err := records.MarkRunStarted(ctx, tx, issue.Key, issue.Generation, issue.Tree, at, true); err != nil {
			return err
		}
		if err := recordtest.PutPlan(ctx, tx, records, version, tasks, steps); err != nil {
			return err
		}
		return records.PassStep(ctx, tx, issue.Key, issue.Generation, taskID, "head-under-rework", true)
	}); err != nil {
		t.Fatal(err)
	}
	// Seed the issue over work's plan, not over a separate default task.
	putOutboxIssue(t, pool, records, issue)
	openTree(t, pool, "LEGION", issue.Tree)
	for i, tc := range []struct {
		name, body  string
		pos, pass   int
		issueReads  int
		reportReads int
	}{
		{name: "first_pass", body: planned, pos: 2, issueReads: 1},
		{name: "earlier_implementation", body: planned, pos: 1, pass: 1, issueReads: 1},
		{name: "without_owners_part", body: bare, pos: 2, pass: 1},
		{name: "rework_at_last_implementation", body: planned, pos: 2, pass: 1, issueReads: 1, reportReads: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entry := int64(i + 1)
			place := record.TaskPlace{Kind: record.PlaceStep, Position: tc.pos}
			role := claim.RoleImplementer
			if tc.pos == 1 {
				role = "prepare"
			}
			token := mustClaimToken(t, issue.Key, role)
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				open, err := records.OpenRuns(ctx, tx, []string{issue.Key})
				if err != nil {
					return err
				}
				for _, run := range open {
					if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
						return err
					}
				}
				task := storedTaskID(t, tx, records, issue.Key, issue.Generation, taskID)
				if err := records.MoveTask(ctx, tx, task, place, record.TaskRunning); err != nil {
					return err
				}
				if err := records.PutReturnCounts(ctx, tx, issue.Key, issue.Generation, taskID, record.ReturnCounts{Pass: tc.pass}); err != nil {
					return err
				}
				_, err = records.StartRun(ctx, tx, task, place, record.RunStart{Claim: token, StartedAt: at,
					Entry: record.RunEntry{Entry: entry, Task: tc.body},
					Record: func(ref record.StepRef) record.StepRecord {
						return record.StepRecord{ID: workflow.StepID(issue.Key, issue.Generation, ref.Place(), ref.Starts()),
							Task: taskID, Step: tc.pos, Kind: record.PlaceStep, Role: string(role), Type: "implementation",
							Agent: string(token), Generation: issue.Generation, StartedAt: &at}
					}})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			counted := &taskTextReads{Store: records}
			sender := &workflowRuntime{pool: pool, records: counted}
			_, _, err := sender.taskText(ctx, supervise.Claim{Issue: issue.Key, Token: token, Role: role},
				supervise.Delivery{Task: tc.body, PlanTask: taskID, Generation: issue.Generation, Entry: entry})
			if err != nil {
				t.Fatal(err)
			}
			if counted.issues != tc.issueReads || counted.runs != tc.reportReads || counted.reports != tc.reportReads {
				t.Fatalf("task send made %d issue, %d entry and %d report reads, want %d, %d and %d",
					counted.issues, counted.runs, counted.reports, tc.issueReads, tc.reportReads, tc.reportReads)
			}
		})
	}
}

type taskTextReads struct {
	record.Store
	issues, runs, reports int
}

func (s *taskTextReads) Issue(ctx context.Context, tx pgx.Tx, key string) (*record.Issue, error) {
	s.issues++
	return s.Store.Issue(ctx, tx, key)
}

func (s *taskTextReads) RunOfEntry(ctx context.Context, tx pgx.Tx, issue string, generation uint64, token claim.Token, role claim.Role, entry int64) (record.Run, bool, error) {
	s.runs++
	return s.Store.RunOfEntry(ctx, tx, issue, generation, token, role, entry)
}

func (s *taskTextReads) SharedReturnReports(ctx context.Context, tx pgx.Tx, run record.StepRef, head string) ([]string, error) {
	s.reports++
	return s.Store.SharedReturnReports(ctx, tx, run, head)
}
