package workflow

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestEntryMergeForwardUsesStoredRunsBeforeAskingAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		endedRun bool
	}{
		{name: "ended_joined_run", endedRun: true},
		{name: "no_stored_run"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Admitted)
			key, generation := root.Key, root.Generation
			const task = "a"
			const builder, coder = "builder", "coder"
			const buildAgent, codeAgent = "build-worker", "code-worker"

			// Seed the joined steps directly: public plan registration does not admit this join.
			seedPlanSteps(t, pool, key, generation, []record.PlanStep{
				{Issue: key, Generation: generation, Task: task, Position: 1, Role: builder, Type: plan.TypeImplementation, Agent: buildAgent},
				{Issue: key, Generation: generation, Task: task, Position: 2, Role: coder, Type: plan.TypeImplementation, Agent: codeAgent, Together: true},
			}, record.PlanRole{Issue: key, Generation: generation, PlanVersion: 2, Role: builder, Type: plan.TypeImplementation},
				record.PlanRole{Issue: key, Generation: generation, PlanVersion: 2, Role: coder, Type: plan.TypeImplementation})
			records := engine.store
			// #42 stands on the branch the task's first start gives it (record.Store.AssignTaskBranch),
			// so the entry reads it as the task's own pull request (scopePullRequest).
			var branch string
			seedRecord(t, pool, func(tx pgx.Tx) error {
				ctx := t.Context()
				id := storedTaskID(t, tx, records, key, generation, task)
				var err error
				if branch, err = records.AssignTaskBranch(ctx, tx, id); err != nil {
					return err
				}
				if err := records.MoveTask(ctx, tx, id, stepPlace(1), record.TaskRunning); err != nil {
					return err
				}
				return records.HoldTask(ctx, tx, id, record.HoldEscalated)
			})
			seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: root.GitHubRepo, Number: 42,
				Branch: branch, Base: "main", HeadSHA: conflictHead, ConflictingHead: conflictHead, Failing: []string{},
				MergeForward: &record.MergeForward{Head: conflictHead, Base: "main", Role: coder, Phase: phase.Step,
					Own: true, Why: record.ConflictCheckNotGreen, Checks: []string{"ci"}, AskedAt: firstConflictRead}})
			if tc.endedRun {
				seedRunAt(t, pool, key, generation, stepPlace(2).StepPlace(task), agentClaim(t, key, codeAgent),
					record.RunEntry{Entry: 1}, stepClock, false)
			}
			standAsRows(t, pool, key)

			// Use the fact transaction without the boot pass: the presence of the joined run
			// is the test input, not something the boot repair should change.
			factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				issue, err := records.Issue(ctx, tx, key)
				if err != nil {
					return err
				}
				if issue == nil {
					t.Fatalf("the fixture holds no issue %s", key)
				}
				s, err := engine.scopeOf(ctx, tx, *issue, task)
				if err != nil {
					return err
				}
				at, hold := s.standing()
				if at != phase.Held || hold == nil || hold.From != phase.Step {
					t.Fatalf("the fixture stands in %s with hold %+v, want held from step", at, hold)
				}
				runs, err := records.Runs(ctx, tx, []string{key})
				if err != nil {
					return err
				}
				want := claim.Role(builder)
				if tc.endedRun {
					if len(runs) != 1 || runs[0].Mark != record.RunEnded || runs[0].Ref.Place() != stepPlace(2).StepPlace(task) {
						t.Fatalf("the fixture has runs %+v, want only the ended run at the joined step", runs)
					}
					want = coder
				} else if len(runs) != 0 {
					t.Fatalf("the fixture has runs %+v, want no stored run", runs)
				}
				if plain, withRuns := issue.RunWorkerAt(nil, task, phase.Step), issue.RunWorkerAt(runs, task, phase.Step); plain != builder || withRuns != want {
					t.Fatalf("the running steps name %s without runs and %s with runs, want %s and %s", plain, withRuns, builder, want)
				}
				return engine.raiseEntry(ctx, tx, s, coreworkflow.EntryMove)
			})

			want := toldOf(builder, record.MergeForwardAsk, phase.Step, record.ConflictRulesUnread)
			want.Claim = agentClaim(t, key, buildAgent)
			if tc.endedRun {
				// The stored run prevents a fresh ask. The later withdrawal still uses the
				// running steps without run overrides, so it withdraws the coder's ask.
				want = toldOf(coder, record.MergeForwardWithdrawn, phase.Step, record.ConflictCheckNotGreen)
				want.Claim = agentClaim(t, key, codeAgent)
			}
			mergeForwardQueued(t, pool, "after the held entry", []record.MergeForwardMessage{want})
			if ask := recordedPRNumbered(t, pool, key, 42).MergeForward; ask == nil || ask.Asked() != want.Role ||
				ask.Head != conflictHead || ask.Phase != phase.Step || !ask.Own || ask.Why != want.Why || ask.Withdrawn != tc.endedRun {
				t.Fatalf("the pull request holds %+v, want %s's own ask at step for %s (withdrawn: %t)", ask, want.Role, want.Why, tc.endedRun)
			}
		})
	}
}

func TestEntryReasksTheMergersClaimRunPullRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		state     record.PullRequestState
		head      string
		withdrawn bool
		wantAsk   bool
	}{
		{name: "claim_run_ask_owed", state: record.PullRequestOpen, head: forwardHead, wantAsk: true},
		{name: "claim_run_ask_withdrawn", state: record.PullRequestOpen, head: forwardHead, withdrawn: true},
		{name: "claim_run_pull_closed", state: record.PullRequestClosed, head: forwardHead},
		{name: "claim_run_pull_has_new_head", state: record.PullRequestOpen, head: "later-head"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const key, task, generation = "LEGION-208", "a", 1
			entryAsk := record.MergeForward{Head: conflictHead, Base: "main", Role: claim.RoleMerger,
				Phase: phase.Merging, Why: record.ConflictMergeNext, AskedAt: firstConflictRead, SentLaunch: 1}
			pool := plannedConflictIssue(t, phase.Merging, record.PullRequest{MergeForward: &entryAsk}, "implementer", "checker")
			engine, logged := loggingEngine()
			mergerClaimAt(t, pool, 2, supervise.StateReady)
			token := seededClaim(t, claim.RoleMerger)
			mergePlace := record.StepPlace{Task: task, Kind: record.PlaceMerge}
			seedRunAt(t, pool, key, generation, mergePlace, token, record.RunEntry{Entry: 2}, stepClock, false)

			// The claim's later ended run names a different pull request from the run at
			// the task's merge place. Neither read should rank the branch again.
			claimAsk := record.MergeForward{Head: forwardHead, Base: "topic", Role: claim.RoleMerger,
				Phase: phase.Merging, Why: record.ConflictCheckNotGreen, Checks: []string{"ci"},
				AskedAt: firstConflictRead, SentLaunch: 1, Withdrawn: tc.withdrawn}
			claimPull := record.PullRequest{State: tc.state, Issue: key, Repo: "sjawhar/legion", Number: 43,
				Branch: claim.IssueBranch(key), Base: "topic", HeadSHA: tc.head, Failing: []string{}, MergeForward: &claimAsk}
			seedPR(t, pool, claimPull)
			records := engine.store
			seedRecord(t, pool, func(tx pgx.Tx) error {
				ctx := t.Context()
				id := storedTaskID(t, tx, records, key, generation, task)
				started := firstConflictRead.Add(time.Second)
				place := stepPlace(2)
				run, err := records.StartRun(ctx, tx, id, place, record.RunStart{
					Claim: token, StartedAt: started, PullRequestRead: true, PullRequest: &claimPull,
					Record: func(ref record.StepRef) record.StepRecord {
						return record.StepRecord{ID: StepID(key, generation, place.StepPlace(task), ref.Starts()), Task: task,
							Step: place.Position, Kind: place.Kind, Agent: string(token), Generation: generation, StartedAt: &started}
					},
				})
				if err != nil {
					return err
				}
				_, _, err = records.EndRun(ctx, tx, run.Ref, "")
				return err
			})
			factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				issue, err := records.Issue(ctx, tx, key)
				if err != nil {
					return err
				}
				if issue == nil {
					t.Fatalf("the fixture holds no issue %s", key)
				}
				s, err := engine.scopeOf(ctx, tx, *issue, task)
				if err != nil {
					return err
				}
				pr, err := engine.scopePullRequest(ctx, tx, s)
				if err != nil {
					return err
				}
				if pr == nil || pr.Number != 42 || s.standsAt() != phase.Merging {
					t.Fatalf("the entry from the fixture stands at %s on %+v, want merging on #42", s.standsAt(), pr)
				}
				run, found, err := records.RunOfClaim(ctx, tx, key, generation, token)
				if err != nil {
					return err
				}
				if !found || run.Mark != record.RunEnded || run.PullRequest == nil || run.PullRequest.Number != 43 {
					t.Fatalf("the merger claim's run = %+v (found %t), want an ended run naming #43", run, found)
				}
				selected, err := records.PullRequestRowOfRun(ctx, tx, run.Ref)
				if err != nil {
					return err
				}
				if selected == nil || selected.State != tc.state || selected.HeadSHA != tc.head ||
					selected.MergeForward == nil || selected.MergeForward.Head != forwardHead {
					t.Fatalf("the merger claim's row = %+v, want %s at %s with the stored ask at %s", selected, tc.state, tc.head, forwardHead)
				}
				return engine.raiseEntry(ctx, tx, s, coreworkflow.EntryMove)
			})

			want := []record.MergeForwardMessage{}
			if tc.wantAsk {
				ask := record.MergeForwardMessage{Role: claim.RoleMerger, Step: record.MergeForwardAsk,
					Head: forwardHead, Base: "topic", Phase: phase.Merging, Repo: "sjawhar/legion", PullRequest: 43,
					Why: record.ConflictCheckNotGreen, Checks: []string{"ci"}, SentLaunch: 2}
				want = append(want, ask)
			}
			if got := mergeForwardMessages(t, pool); !reflect.DeepEqual(got, want) {
				t.Errorf("the retained merger ask entry queued %+v, want %+v", got, want)
			}
			type entryLog struct {
				Msg         string
				Issue       string
				Head        string
				Phase       phase.Phase
				AskedIn     phase.Phase
				PullRequest int
				Launch      uint64
				SentLaunch  uint64
			}
			const message = "workflow: a merge forward still owed is asked again at the move into merging"
			count := 0
			for line := range strings.SplitSeq(logged.String(), "\n") {
				if line == "" {
					continue
				}
				var got entryLog
				if err := json.Unmarshal([]byte(line), &got); err != nil {
					t.Fatalf("decode the journal: %v", err)
				}
				if got.Msg != message {
					continue
				}
				count++
				if want := (entryLog{Msg: message, Issue: key, Head: forwardHead, Phase: phase.Merging, AskedIn: phase.Merging,
					PullRequest: 43, Launch: 2, SentLaunch: 1}); got != want {
					t.Errorf("the re-ask journal = %+v, want %+v", got, want)
				}
			}
			if count != len(want) {
				t.Errorf("the journal has %d successful merger re-asks, want %d", count, len(want))
			}
		})
	}
}

func TestEntryDoesNotDropABranchAskWhenItsRunNamesNoPullRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		wantKept bool
	}{
		{name: "run names the branch pull request"},
		{name: "run names none", wantKept: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const key, task = "LEGION-208", "a"
			ask := record.MergeForward{Head: conflictHead, Base: "main", Role: claim.RoleImplementer,
				Phase: phase.Implementing, Own: true, Why: record.ConflictRulesUnread, AskedAt: firstConflictRead}
			pool := plannedConflictIssue(t, phase.Implementing, record.PullRequest{MergeForward: &ask}, "implementer")
			engine := readsAfter(time.Minute)
			if tc.wantKept {
				changed, err := pool.Exec(t.Context(), `update step_starts set pr_repo = null, pr_number = null
					where issue = $1 and generation = 1 and task = $2 and kind = 'step' and place = 1 and pr_number = 42`,
					key, task)
				if err != nil || changed.RowsAffected() != 1 {
					t.Fatalf("clear exactly one run's pull request selection: changed %d, error %v", changed.RowsAffected(), err)
				}
			}
			factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				issue, err := engine.store.Issue(ctx, tx, key)
				if err != nil {
					return err
				}
				if issue == nil {
					t.Fatalf("the fixture holds no issue %s", key)
				}
				s, err := engine.scopeOf(ctx, tx, *issue, task)
				if err != nil {
					return err
				}
				return engine.raiseEntry(ctx, tx, s, coreworkflow.EntryMove)
			})
			pr := recordedPR(t, pool, key)
			if pr.Number != 42 || (pr.MergeForward != nil) != tc.wantKept {
				t.Fatalf("branch pull request after entry = #%d, ask %+v, want #42 with ask kept: %t", pr.Number, pr.MergeForward, tc.wantKept)
			}
		})
	}
}
