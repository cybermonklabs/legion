package workflowcore_test

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	engine "github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// carriedMergeStartTrace records whether Engine.giveStarts called the real Events.Start and what it
// returned.
type carriedMergeStartTrace struct {
	engine.CoreEvents
	calls  int
	answer record.StartAnswer
	err    error
}

func (d *carriedMergeStartTrace) Start(ctx context.Context, tx pgx.Tx, issue, key, task string, place record.TaskPlace,
	movedBack bool, reason string, begun record.WaitedStart,
) (record.StartAnswer, error) {
	d.calls++
	d.answer, d.err = d.CoreEvents.Start(ctx, tx, issue, key, task, place, movedBack, reason, begun)
	return d.answer, d.err
}

// A merger's start that waited for its agent before a readmission, its task already at its merge,
// is handed to the core when the new generation carries the wait (StartCarriedAgentWaits). Where
// GitHub merged the task's own pull request meanwhile, the core takes that merge, so the task
// stands in verifying or done, even where an old, undelivered owe of the same merger start is still
// open with no run (the copy's Progress.Stalls.beforeMergeReadmit). The old owe comes from the real
// engine; its coexistence with the wait and no open run is a fixture, not a claim that a writer
// makes it. Its controls: the open pull request, whose start is owed again by the normal route,
// and the merged pull request with no old owe.
func TestACarriedMergerWaitTakesAMergeAlreadyMadeAtReadmission(t *testing.T) {
	for _, tc := range []struct {
		name string
		pull record.PullRequestState
		owed bool
	}{
		{"open pull request takes the normal start route", record.PullRequestOpen, false},
		{"merged pull request without old owe", record.PullRequestMerged, false},
		{"merged pull request with old undelivered owe", record.PullRequestMerged, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, phase.Merging, nil)
			records := record.NewStore()
			var trace carriedMergeStartTrace
			flow := engine.New(records, engine.Config{Project: "LEGION", Clock: r.clock.Now}, slog.New(slog.DiscardHandler),
				func(st record.Store, e *engine.Engine) engine.CoreEvents {
					trace.CoreEvents = workflowtest.Core(st, e)
					return &trace
				})
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				if err := putContractPlan(ctx, tx, true, contractTask{id: "default", roles: []string{"implementer", "reviewer"}}); err != nil {
					return err
				}
				return standTask(ctx, tx, "default", contractMerge, record.TaskRunning)
			})
			pr := record.PullRequest{State: record.PullRequestOpen, HeadSHA: "h4", Base: "main"}
			r.seedPullRequest(pr)
			loadEvent := workflow.Event{Kind: workflow.EventAwaitAgent}
			seed := r.load(loadEvent)
			if len(seed.Tasks) != 1 || seed.Tasks[0].At < 1 || seed.Tasks[0].At > int64(len(seed.Tasks[0].Line)) {
				t.Fatalf("seed merge: tasks = %+v", seed.Tasks)
			}
			a := seed.Tasks[0]
			step := a.Line[a.At-1]
			if a.ID != "default" || step.Role != workflow.Merger || step.Phase != workflow.Merging || a.PullState != workflow.PullRequestOpen {
				t.Fatalf("seed merge: task = %+v, step = %+v", a, step)
			}
			if tc.owed {
				r.transact(func(ctx context.Context, tx pgx.Tx) error {
					ctx = flow.OpenFact(ctx)
					row, err := records.Issue(ctx, tx, issueKey)
					if err != nil || row == nil {
						return fmt.Errorf("seed old owe: issue %v: %v", row, err)
					}
					started, err := flow.StartStep(ctx, tx, *row, a.ID, claim.RoleMerger, record.PhaseRow{},
						phase.Merging, false, "", record.ObligationRef{}, 0, time.Time{}, false)
					if err != nil || !started {
						return fmt.Errorf("seed old owe: StartStep accepted=%t: %v", started, err)
					}
					if err := flow.SettleFact(ctx, tx); err != nil {
						return fmt.Errorf("seed old owe: SettleFact: %w", err)
					}
					return nil
				})
				if trace.calls != 1 || trace.answer != record.StartOwed {
					t.Fatalf("seed old owe: Events.Start calls=%d answer=%v err=%v; want an undelivered start", trace.calls, trace.answer, trace.err)
				}
				trace.calls, trace.err = 0, nil
			}

			// End the run in the fixture without delivering the old step obligation. A real busy
			// AwaitAgent would moot the matching owe, so seed the old wait and open its start
			// obligation separately. No scripted handler runs at or after readmission.
			const episode = 100
			r.transact(func(ctx context.Context, tx pgx.Tx) error {
				runs, err := records.OpenRuns(ctx, tx, []string{issueKey})
				if err != nil {
					return err
				}
				for _, run := range runs {
					if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
						return err
					}
				}
				since := epoch.Add(-time.Minute)
				if err := records.SetStepWait(ctx, tx, issueKey, 7, a.ID, record.StepWaitAgent, &since); err != nil {
					return err
				}
				if err := records.KeepWaitedStart(ctx, tx, issueKey, 7, a.ID, record.WaitedStart{StepWaitFrom: "merging", AgentWaitEffect: episode,
					StartTask: "Merge the task.", StartPull: record.PullRequestSnapshot{Known: true, Repo: "sjawhar/legion", Number: 42}}); err != nil {
					return err
				}
				open := waitOpens(workflow.Owe{Task: a.ID, Place: a.At, Role: step.Role})
				open.Open.Episode = episode
				_, err = r.scripted(nil, open).ApplyIn(flow.OpenFact(ctx), tx, issueKey, "seed-carried-merge-wait", workflowcore.Event(issueKey, workflow.Event{}))
				return err
			})
			if tc.pull == record.PullRequestMerged {
				pr.State = record.PullRequestMerged
				r.seedPullRequest(pr)
			}
			matchesOwe := func(o workflow.Owed) bool {
				return o.Task == a.ID && o.Place == a.At && o.Role == step.Role && o.Claim == step.Claim
			}
			before := r.load(loadEvent)
			if len(before.Tasks) != 1 || before.Tasks[0].Wait != workflow.WaitAgent || before.Tasks[0].PullState != string(tc.pull) ||
				before.Tasks[0].PullMergedIntoIssueBase || before.CloseHeld || len(before.AgentWaiters) != 1 ||
				before.AgentWaiters[0].Episode != episode || before.AgentWaiters[0].Generation != 7 || len(before.OpenRuns) != 0 ||
				slices.ContainsFunc(before.Owed, matchesOwe) != tc.owed {
				t.Fatalf("before readmission: tasks=%+v closeHeld=%t waits=%+v openRuns=%+v owed=%+v; want old wait and the specified own pull/owe", before.Tasks, before.CloseHeld, before.AgentWaiters, before.OpenRuns, before.Owed)
			}

			if err := store.TransactScoped(t.Context(), r.facts, "the readmission", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
				ctx = flow.OpenFact(ctx)
				old, err := records.Issue(ctx, tx, issueKey)
				if err != nil || old == nil {
					return fmt.Errorf("read old issue: %v: %v", old, err)
				}
				if err := records.CarryPlan(ctx, tx, issueKey, 7, 8, true); err != nil {
					return fmt.Errorf("CarryPlan: %w", err)
				}
				next := *old
				next.Generation, next.TreeGeneration, next.MergerCompletionOwed = 8, 8, false
				if err := flow.WriteIssue(ctx, tx, next); err != nil {
					return fmt.Errorf("write readmission: %w", err)
				}
				// Admission copies the run's settings as well as its plan. The retro beside
				// the merge must not turn into a separate place in the new generation.
				if err := records.CarryRunRetro(ctx, tx, issueKey, 7, 8, next.Tree); err != nil {
					return fmt.Errorf("CarryRunRetro: %w", err)
				}
				now, err := records.Issue(ctx, tx, issueKey)
				if err != nil || now == nil {
					return fmt.Errorf("read new issue: %v: %v", now, err)
				}
				kept, err := keptOf(ctx, tx)
				if err != nil {
					return err
				}
				carried, err := workflowcore.New(records, flow).Load(ctx, tx, issueKey, loadEvent, kept)
				if err != nil {
					return fmt.Errorf("load carried generation: %w", err)
				}
				if carried.Generation != 8 || len(carried.Tasks) != 1 || carried.Tasks[0].At != a.At ||
					carried.Tasks[0].State != workflow.TaskRunning || carried.Tasks[0].Wait != "" || carried.CloseHeld ||
					carried.Tasks[0].PullState != string(tc.pull) || len(carried.OpenRuns) != 0 ||
					len(carried.AgentWaiters) != 1 || carried.AgentWaiters[0].Generation != 7 ||
					slices.ContainsFunc(carried.Owed, matchesOwe) != tc.owed {
					return fmt.Errorf("carried state before StartCarriedAgentWaits: gen=%d tasks=%+v closeHeld=%t waiters=%+v owed=%+v openRuns=%+v",
						carried.Generation, carried.Tasks, carried.CloseHeld, carried.AgentWaiters, carried.Owed, carried.OpenRuns)
				}
				line := carried.Tasks[0].Line
				if a.At > int64(len(line)) || line[a.At-1].Role != step.Role ||
					line[a.At-1].Phase != step.Phase || line[a.At-1].Claim != step.Claim ||
					carried.AgentWaiters[0].Place != a.At {
					return fmt.Errorf("old merge place %d (%+v) does not name the carried merge: line=%+v wait=%+v", a.At, step, line, carried.AgentWaiters[0])
				}
				t.Logf("merge carries at place %d, role %s, claim %s, matching old owe=%t", a.At, step.Role, step.Claim, tc.owed)
				if err := flow.StartCarriedAgentWaits(ctx, tx, *now, 7); err != nil {
					return fmt.Errorf("StartCarriedAgentWaits: %w", err)
				}
				return flow.SettleFact(ctx, tx)
			}); err != nil {
				t.Fatalf("readmission fact returned %v; Events.Start calls=%d answer=%v err=%v", err, trace.calls, trace.answer, trace.err)
			}
			if trace.calls != 1 {
				t.Fatalf("readmission fact made %d Events.Start calls, want one carried start handed to the real core", trace.calls)
			}
			t.Logf("readmission fact: Events.Start answer=%v err=%v", trace.answer, trace.err)
			// Give the real runner another settle and agent-available, still without a delivery.
			r.apply("after-carried-merge", workflow.NewSettle(ms(epoch)))
			r.apply("after-carried-merge-agent", workflow.NewAgentAvailable(ms(epoch), 8))
			after := r.load(loadEvent)
			if tc.pull == record.PullRequestOpen {
				started := slices.ContainsFunc(r.starts(), func(s record.SuperviseRequest) bool {
					return s.Role == claim.RoleMerger && s.Generation == 8 && s.PlanTask == a.ID && s.OwedEffect > 0
				})
				if trace.answer != record.StartOwed || !started || !slices.ContainsFunc(after.Owed, matchesOwe) {
					t.Fatalf("open pull control: Events.Start=%v new merger start=%t owed=%+v; want one owed, not delivered", trace.answer, started, after.Owed)
				}
				return
			}
			if len(after.Tasks) != 1 || after.Tasks[0].State != workflow.TaskVerifying && after.Tasks[0].State != workflow.TaskDone {
				t.Fatalf("merged pull did not progress: Events.Start=%v tasks=%+v waiters=%+v owed=%+v openRuns=%+v; want verifying or done", trace.answer, after.Tasks, after.AgentWaiters, after.Owed, after.OpenRuns)
			}
		})
	}
}
