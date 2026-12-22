package workflow

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A move decided on an older run entry cannot send the task's newer work back. The same fence
// applies to the built-in tester and to a deployment role running as phase.Step.
func TestAMoveBackOfAnEntryRaisedSinceMovesNothing(t *testing.T) {
	t.Parallel()
	type entryCase struct {
		name  string
		entry func(first, second int64) int64
		moves bool
	}
	for _, roleCase := range []struct {
		name     string
		engine   func() *Engine
		role     claim.Role
		phase    phase.Phase
		stepType string
		cases    []entryCase
	}{
		{
			name:   "built-in role",
			engine: returnEngine,
			role:   claim.RoleTester,
			phase:  phase.Testing,
			cases: []entryCase{
				{"the tester's move of the entry the earlier move back left", func(first, _ int64) int64 { return first }, false},
				{"the control: the tester's move of the entry that stands", func(_, second int64) int64 { return second }, true},
				{"the control: a move that names no entry", func(int64, int64) int64 { return 0 }, true},
			},
		},
		{
			name:     "deployment role",
			engine:   deploymentEngine,
			role:     "checker",
			phase:    phase.Step,
			stepType: "testing",
			cases: []entryCase{
				{"the checker's move of the entry the earlier move back left", func(first, _ int64) int64 { return first }, false},
				{"the control: the checker's move of the entry that stands", func(_, second int64) int64 { return second }, true},
			},
		},
	} {
		t.Run(roleCase.name, func(t *testing.T) {
			t.Parallel()
			for _, tc := range roleCase.cases {
				t.Run(tc.name, func(t *testing.T) {
					pool := migratedPool(t)
					engine := roleCase.engine()
					root := stepRoot(t, pool, phase.Admitted)
					seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", string(roleCase.role))
					if roleCase.stepType != "" {
						if _, err := pool.Exec(t.Context(), "update plan_steps set type = $2 where issue = $1 and task = 'a' and position = 2", root.Key, roleCase.stepType); err != nil {
							t.Fatalf("store the type of %s: %v", roleCase.role, err)
						}
					}
					move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
					stepReports(t, pool, engine, root.Key, claim.RoleImplementer, "built", "impl-1")
					assertWalksAt(t, pool, engine, root.Key, roleCase.phase, stepPlace(2))
					first := roleEntryOf(t, pool, engine, root.Key, roleCase.role).Entry.Entry

					move(t, pool, engine, root.Key, TriggerBackward, stepPlace(1), record.PhaseRow{})
					stepReports(t, pool, engine, root.Key, claim.RoleImplementer, "rebased", "impl-2")
					assertWalksAt(t, pool, engine, root.Key, roleCase.phase, stepPlace(2))
					second := roleEntryOf(t, pool, engine, root.Key, roleCase.role)
					if second.Entry.Entry <= first {
						t.Fatalf("the %s stands on entry %d after the re-entry, want one above %d", roleCase.role, second.Entry.Entry, first)
					}

					entry := tc.entry(first, second.Entry.Entry)
					result := applyFacts(t, pool, engine)(string(roleCase.role)+"-back", intake.BackwardMove{Issue: root.Key, Requester: roleCase.role, To: phase.Implementing,
						Reason: "the build is broken", PhaseEntry: entry})
					if tc.moves {
						if result.Refusal != nil {
							t.Fatalf("the %s's move back of entry %d, with entry %d standing, was refused: %+v", roleCase.role, entry, second.Entry.Entry, result.Refusal)
						}
						assertWalksAt(t, pool, engine, root.Key, phase.Implementing, stepPlace(1))
						return
					}
					if refusalCode(result) != "BACKWARD_REFUSED" {
						t.Fatalf("the %s's move back of entry %d, with entry %d standing: refusal %+v; want BACKWARD_REFUSED",
							roleCase.role, entry, second.Entry.Entry, result.Refusal)
					}
					assertWalksAt(t, pool, engine, root.Key, roleCase.phase, stepPlace(2))
					if after := roleEntryOf(t, pool, engine, root.Key, roleCase.role); after.Entry.Entry != second.Entry.Entry || after.Entry.Task != second.Entry.Task {
						t.Fatalf("the refused move left the %s's run on entry %d with the task %q, want entry %d with %q",
							roleCase.role, after.Entry.Entry, after.Entry.Task, second.Entry.Entry, second.Entry.Task)
					}
				})
			}
		})
	}
}

// Two claims of one issue can hold the tester's role: key a's agent, `…-implementer`, which the
// tester's open run names on step 2, and the tester's own claim. A move back is the step's
// worker's decision (intake.BackwardMove.By on a phase worker's move): the tester's own claim
// asking one is refused BACKWARD_REFUSED, unspent, and the task stays at step 2. Key a's agent's
// move, and a move that names no claim (from a route before the claim was carried), send the
// task back to implementing.
func TestOnlyTheStepsWorkerMovesItsIssueBack(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		by    func(keyed, own claim.Token) claim.Token
		moves bool
	}{
		{"the tester's own claim, which works no step", func(_, own claim.Token) claim.Token { return own }, false},
		{"key a's agent, the step's worker", func(keyed, _ claim.Token) claim.Token { return keyed }, true},
		{"a move that names no claim", func(claim.Token, claim.Token) claim.Token { return "" }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Admitted)
			seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "tester")
			move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
			stepReports(t, pool, engine, root.Key, claim.RoleImplementer, "built", "impl-1")
			assertWalksAt(t, pool, engine, root.Key, phase.Testing, stepPlace(2))
			keyed := wakeTokenOf(t, root.Key, claim.RoleImplementer)
			own := wakeTokenOf(t, root.Key, claim.RoleTester)
			nameClaimOnRoleRuns(t, pool, root.Key, claim.RoleTester, string(keyed))

			by := tc.by(keyed, own)
			result := applyFacts(t, pool, engine)("tester-back", intake.BackwardMove{Issue: root.Key, Requester: claim.RoleTester, To: phase.Implementing,
				Reason: "the build is broken", By: by})
			if tc.moves {
				if result.Refusal != nil {
					t.Fatalf("the move back by %q was refused: %+v", by, result.Refusal)
				}
				assertWalksAt(t, pool, engine, root.Key, phase.Implementing, stepPlace(1))
				return
			}
			if refusalCode(result) != "BACKWARD_REFUSED" || !result.Unspent {
				t.Fatalf("the move back by %s: refusal %+v, unspent %t; want BACKWARD_REFUSED, unspent", by, result.Refusal, result.Unspent)
			}
			assertWalksAt(t, pool, engine, root.Key, phase.Testing, stepPlace(2))
		})
	}
}

func TestMergerBackwardMoveRequiresCurrentAttester(t *testing.T) {
	t.Parallel()
	const integration = "integration"
	const reason = "The merge queue found a defect in the joined work."
	for _, tc := range []struct {
		name       string
		change     string
		noAttester bool
		wantReturn bool
	}{
		{name: "current attester and head", wantReturn: true},
		{name: "no pull request", change: "missing"},
		{name: "closed pull request", change: "closed"},
		{name: "no attesting step", noAttester: true},
		{name: "merger is on a former pull request", change: "former"},
		{name: "merger is on a former pull request at the same head", change: "former-at-same-head"},
		{name: "merger entry has ended", change: "entry"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			task := planTask{id: integration, steps: []string{"tester"}, agents: []claim.Agent{"tester"},
				needs: []string{"source"}, state: record.TaskRunning, place: record.TaskPlace{Kind: record.PlaceMerge}}
			if tc.noAttester {
				task.steps, task.agents = []string{"acceptance:owner"}, []claim.Agent{"architect"}
			}
			f := newAttestationFixture(t, planTask{id: "source", steps: []string{"implementer", "reviewer"},
				agents: []claim.Agent{"source-impl", "source-review"}, state: record.TaskDone, place: stepPlace(2)}, task)
			seedAt(t, f.pool, f.issue, phase.Merging)
			key, pr := f.issue.Key, f.pulls[integration]
			merger := taskRoleRun(t, f.pool, f.engine, key, integration, claim.RoleMerger)
			if merger.Mark != record.RunOpen || merger.Entry.Entry <= 0 || merger.Claim == "" {
				t.Fatalf("the fixture needs an open merger entry, got %+v", merger)
			}
			switch tc.change {
			case "missing":
				seedRecord(t, f.pool, func(tx pgx.Tx) error {
					return f.engine.store.DeletePullRequest(t.Context(), tx, pr.Repo, pr.Number)
				})
			case "closed":
				pr.State = record.PullRequestClosed
				seedPR(t, f.pool, pr)
			case "entry":
				// A promoted run can start without raising a worker entry. The request
				// still carries the entry that the old run served.
				replacement := seedRunAt(t, f.pool, key, merger.Ref.Generation(), merger.Ref.Place(), merger.Claim,
					record.RunEntry{}, stepClock, true)
				if replacement.Mark != record.RunOpen || replacement.Ref == merger.Ref || replacement.Entry.Entry != 0 {
					t.Fatalf("the fixture needs a replacement run without an entry, got %+v", replacement)
				}
			case "former", "former-at-same-head":
				// Changing the default branch changes which pull request belongs to the task.
				// The open merger run still names the pull request that it started on.
				current := record.PullRequest{Issue: key, Repo: pr.Repo, Number: pr.Number + 1,
					Branch: pr.Branch, Base: "new-default", HeadSHA: "new-integration-head", State: record.PullRequestOpen}
				if tc.change == "former-at-same-head" {
					current.HeadSHA = pr.HeadSHA
				}
				seedPR(t, f.pool, current)
				if _, err := f.pool.Exec(t.Context(), `update issues set default_branch = $2 where key = $1`, key, current.Base); err != nil {
					t.Fatal(err)
				}
				onTask(t, f.pool, f.engine, key, integration, func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
					runPull, err := f.engine.scopePullRequestRow(ctx, tx, s)
					if err != nil {
						return err
					}
					taskPull, err := f.engine.store.PullRequestRowOfTask(ctx, tx, s.taskID)
					if err == nil && (runPull == nil || runPull.Number != pr.Number || runPull.HeadSHA != pr.HeadSHA ||
						taskPull == nil || taskPull.Number != current.Number || taskPull.HeadSHA != current.HeadSHA) {
						t.Fatalf("the merger must name the former pull request while the task names the current one: run %+v, task %+v", runPull, taskPull)
					}
					return err
				})
			}

			apply := applyFactsRaw(t, f.pool, f.engine)
			sourceBefore := tasksOf(t, f.pool, f.engine, key)["source"]
			result := apply("phase/backward", intake.BackwardMove{Issue: key, Task: integration, Requester: claim.RoleMerger,
				By: merger.Claim, PhaseEntry: merger.Entry.Entry, To: phase.Implementing, Reason: reason})
			starts := startsOfTask(t, f.pool, key, claim.RoleTester, integration)
			tasks := tasksOf(t, f.pool, f.engine, key)
			if source := tasks["source"]; source.State != sourceBefore.State || source.Place != sourceBefore.Place || source.Counts.Pass != sourceBefore.Counts.Pass {
				t.Fatalf("the merger changed an input before the attester named it: before %+v, after %+v", sourceBefore, source)
			}
			got := tasks[integration]
			if !tc.wantReturn {
				refusedWith(t, result, "BACKWARD_REFUSED")
				if got.State != record.TaskRunning || got.Place != task.place || len(starts) != 0 {
					t.Fatalf("the refused move changed the integration task or started its tester: task %+v, starts %+v", got, starts)
				}
				return
			}
			mustTake(t, "the current merger's move back", result)
			if got.State != record.TaskRunning || got.Place != stepPlace(1) || len(starts) != 1 {
				t.Fatalf("the accepted move did not return the integration task to its tester: task %+v, starts %+v", got, starts)
			}
			for _, notice := range attestationMessages(t, f.pool, key) {
				if notice.Claim == agentClaim(t, key, "tester") && strings.Contains(notice.Body, pr.HeadSHA) && strings.Contains(notice.Body, reason) {
					return
				}
			}
			t.Fatalf("the tester did not receive the rejected head %s and the merger's reason", pr.HeadSHA)
		})
	}
}
