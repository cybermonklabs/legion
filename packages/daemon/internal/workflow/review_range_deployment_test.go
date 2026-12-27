package workflow

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

const (
	// stepCommitW is the commit a round of the generation before a reset read, and the commit the
	// implementer's first run pushes in the tests of a role of the plan.
	stepCommitW = "1111111111111111111111111111111111111111"
	// stepCommitX is the commit the critic's first round reads, and the pull request's head.
	stepCommitX = "2222222222222222222222222222222222222222"
	// stepCommitY is the commit the implementer pushes after the critic's fail.
	stepCommitY = "3333333333333333333333333333333333333333"
	// resetEntry is the entry the critic's row stands on before the reset.
	resetEntry int64 = 4
)

// reportsAtEntry applies role's completion of key at generation with verdict and commit, carrying
// entry as the route carries the entry the claim serves, under id, from the claim its stored run
// names, else role's own claim, and fails the test on a refusal. An implementer's completion
// names the handoff record id.
func reportsAtEntry(t *testing.T, pool *pgxpool.Pool, engine *Engine, id, key string, generation uint64, role claim.Role, verdict, commit string, entry int64) {
	t.Helper()
	worker := wakeTokenOf(t, key, role)
	if run := roleEntryOf(t, pool, engine, key, role); run.Claim != "" {
		worker = run.Claim
	}
	fact := intake.HandoffComplete{Generation: generation, Issue: key, Role: role, Claim: worker, Summary: "reported",
		Commit: commit, Verdict: verdict, Entry: entry}
	if role == claim.RoleImplementer {
		fact.HandoffRecord, fact.HandoffVersion = id, 1
	}
	if result := complete(t, pool, engine, id, fact); result.Refusal != nil {
		t.Fatalf("the %s's completion %s of %s was refused: %+v", role, id, key, result.Refusal)
	}
}

// stepReviewedHead reads the reviewed commit of role's row of step 2 of task a. A generation clear
// detaches that row from its step until a promotion assigns it again, so only a read while that
// detachment stands (detached) takes the role's row of no step in its place.
func stepReviewedHead(t *testing.T, pool *pgxpool.Pool, key string, role claim.Role, detached bool) string {
	t.Helper()
	var rows map[string][]record.PhaseRow
	if err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
		var err error
		rows, err = record.NewStore().PhasesOf(t.Context(), tx, []string{key})
		return err
	}); err != nil {
		t.Fatalf("read the phases rows of %s: %v", key, err)
	}
	row, found := record.StepRowOf(rows[key], role, "a", 2)
	if found != record.RowOfTheStep && !(detached && found == record.RowOfNoStep) {
		t.Fatalf("%s holds no row of the %s's step 2 of task a (found %v)", key, role, found)
	}
	return row.ReviewedHead
}

<<<<<<< HEAD
// A deployment role's next review range comes from its stored review head, not from a test
// report or the pull request's new head.
func TestAReviewStepOfADeploymentRoleGetsTheCommitItsRunBeforeRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		role    claim.Role
		typ     string
		cleared bool
		names   bool
	}{
		{"the critic, of the type review", "critic", "review", false, true},
		{"the checker, of the type testing", "checker", "testing", false, false},
		{"the control: the critic with its step's commit cleared between the rounds", "critic", "review", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := deploymentEngine()
			root := stepRoot(t, pool, phase.Admitted)
			pr := record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: root.Repo, Number: 42,
				Branch: claim.IssueBranch(root.Key), HeadSHA: stepCommitX, Failing: []string{}}
			seedPR(t, pool, pr)
			seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", string(tc.role))
			if _, err := pool.Exec(t.Context(), "update plan_steps set type = $2 where issue = $1 and task = 'a' and position = 2", root.Key, tc.typ); err != nil {
				t.Fatalf("store the type of %s: %v", tc.role, err)
			}
			move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
			reportsAtEntry(t, pool, engine, "impl-1", root.Key, root.Generation, claim.RoleImplementer, "", stepCommitX, 0)
			first := taskRoleRun(t, pool, engine, root.Key, "a", tc.role)
			mustTake(t, "the deployment role's first report", complete(t, pool, engine, "fail-1",
				reviewCompletionOfRun(root.Key, first, stepCommitX, "fail")))
			if tc.cleared {
				if _, err := pool.Exec(t.Context(), "update phases set reviewed_head = '' where issue = $1 and role = $2", root.Key, string(tc.role)); err != nil {
					t.Fatalf("clear the step's commit: %v", err)
				}
			}
			pr.HeadSHA = stepCommitY
			seedPR(t, pool, pr)
			reportsAtEntry(t, pool, engine, "impl-2", root.Key, root.Generation, claim.RoleImplementer, "", stepCommitY, 0)

			second := roleEntryOf(t, pool, engine, root.Key, tc.role)
			if second.Entry.Entry <= first.Entry.Entry {
				t.Fatalf("the %s stands on entry %d after the implementer's second completion, want one above %d", tc.role, second.Entry.Entry, first.Entry.Entry)
			}
			if strings.Contains(first.Entry.Task, reviewround.CommitLabel) {
				t.Fatalf("the %s's first task = %q, want no %s", tc.role, first.Entry.Task, reviewround.CommitLabel)
			}
			says := reviewedPartOf(stepCommitX)
			if got := strings.Contains(second.Entry.Task, says); got != tc.names {
				t.Fatalf("the %s's second task = %q; saying %q is %t, want %t", tc.role, second.Entry.Task, says, got, tc.names)
			}
			if !tc.names && strings.Contains(second.Entry.Task, reviewround.CommitLabel) {
				t.Fatalf("the %s's second task = %q, want no %s", tc.role, second.Entry.Task, reviewround.CommitLabel)
			}
		})
	}
}

// Keep the critic's actual run from before the clear so the test can deliver that run's report
// after the reset, without reconstructing its identity from the promoted worker.
func resetCritic(t *testing.T) (*pgxpool.Pool, *Engine, record.Issue, record.Run) {
||||||| merged common ancestors
// A step of the type review whose role the deployment defines gets the commit its run before read,
// as the reviewer does (v-review-range for this role): the critic fails at X, its completion
// carrying the entry its row stands on, the implementer pushes Y, and the critic's second task
// names X; its first names none. The checker, of the type testing, in the same plan form, is told
// no commit. The control, which stays in the suite: with the commit the critic's phases row holds
// cleared between the rounds, the critic's second task names none, so the commit comes from that
// row alone.
func TestAReviewStepOfADeploymentRoleGetsTheCommitItsRunBeforeRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		role    claim.Role
		typ     string
		cleared bool
		names   bool
	}{
		{"the critic, of the type review", "critic", "review", false, true},
		{"the checker, of the type testing", "checker", "testing", false, false},
		{"the control: the critic with its step's commit cleared between the rounds", "critic", "review", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := deploymentEngine()
			root := stepRoot(t, pool, phase.Admitted)
			seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", string(tc.role))
			if _, err := pool.Exec(t.Context(), "update plan_steps set type = $2 where issue = $1 and task = 'a' and position = 2", root.Key, tc.typ); err != nil {
				t.Fatalf("store the type of %s: %v", tc.role, err)
			}
			move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
			reportsAtEntry(t, pool, engine, "impl-1", root.Key, root.Generation, claim.RoleImplementer, "", stepCommitW, 0)
			first := roleEntryOf(t, pool, engine, root.Key, tc.role)
			reportsAtEntry(t, pool, engine, "fail-1", root.Key, root.Generation, tc.role, "fail", stepCommitX, first.Entry.Entry)
			if tc.cleared {
				if _, err := pool.Exec(t.Context(), "update phases set reviewed_head = '' where issue = $1 and role = $2", root.Key, string(tc.role)); err != nil {
					t.Fatalf("clear the step's commit: %v", err)
				}
			}
			reportsAtEntry(t, pool, engine, "impl-2", root.Key, root.Generation, claim.RoleImplementer, "", stepCommitY, 0)

			second := roleEntryOf(t, pool, engine, root.Key, tc.role)
			if second.Entry.Entry <= first.Entry.Entry {
				t.Fatalf("the %s stands on entry %d after the implementer's second completion, want one above %d", tc.role, second.Entry.Entry, first.Entry.Entry)
			}
			if strings.Contains(first.Entry.Task, reviewround.CommitLabel) {
				t.Fatalf("the %s's first task = %q, want no %s", tc.role, first.Entry.Task, reviewround.CommitLabel)
			}
			says := reviewedPartOf(stepCommitX)
			if got := strings.Contains(second.Entry.Task, says); got != tc.names {
				t.Fatalf("the %s's second task = %q; saying %q is %t, want %t", tc.role, second.Entry.Task, says, got, tc.names)
			}
			if !tc.names && strings.Contains(second.Entry.Task, reviewround.CommitLabel) {
				t.Fatalf("the %s's second task = %q, want no %s", tc.role, second.Entry.Task, reviewround.CommitLabel)
			}
		})
	}
}

// resetCritic seeds the root LEGION-207, whose tree runs, and its child LEGION-208 at step 2 of
// `implementer critic`, the critic (review) running on entry resetEntry with its task on its open
// run and the reviewed commit W on its step's report row (a round of the generation before read
// it), and the pull request at head X; then clears the root's tree's generation
// (record.Store.ClearTreeGeneration), and fails unless the critic's row holds no commit right after.
func resetCritic(t *testing.T) (*pgxpool.Pool, *Engine, record.Issue) {
=======
// resetCritic seeds the root LEGION-207, whose tree runs, and its child LEGION-208 at step 2 of
// `implementer critic`, the critic (review) running on entry resetEntry with its task on its open
// run and the reviewed commit W on its step's report row (a round of the generation before read
// it), and the pull request at head X; then clears the root's tree's generation
// (record.Store.ClearTreeGeneration), and fails unless the critic's row holds no commit right after.
func resetCritic(t *testing.T) (*pgxpool.Pool, *Engine, record.Issue) {
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
	t.Helper()
	pool := migratedPool(t)
	liveRootOf(t, pool, "LEGION-207", 0)
	parent := "LEGION-207"
	seedIssue(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: parent,
		Parent: &parent, Project: "LEGION", Title: "child", Phase: phase.Step, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 1})
	seedStepsAt(t, pool, "LEGION-208", 1, 2, map[string]string{"critic": "review"}, "implementer", "critic")
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 43,
		Branch: "legion/LEGION-208", HeadSHA: stepCommitX})
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: "critic", Claim: wakeTokenOf(t, "LEGION-208", "critic"),
		StepTask: "a", StepPlace: 2, ReviewedHead: stepCommitW})
	before := seedStandingEntry(t, pool, "LEGION-208", "critic",
		record.RunEntry{Entry: resetEntry, Task: "Continue child. Issue: LEGION-208. Phase: step."}, stepClock)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return returnEngine().ClearTreeGeneration(t.Context(), tx, "LEGION-207", 1, time.Now().UTC())
	})
	if head := stepReviewedHead(t, pool, "LEGION-208", "critic", true); head != "" {
		t.Fatalf("the critic's row holds the commit %q right after the clear of its tree's generation, want none", head)
	}
<<<<<<< HEAD
	return pool, deploymentEngine(), *issueRecord(t, pool, "LEGION-208"), before
||||||| merged common ancestors
	return pool, deploymentEngine(), *issueRecord(t, pool, "LEGION-208")
=======
	return pool, returnEngine(), *issueRecord(t, pool, "LEGION-208")
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
}

// A matching head alone cannot restore review history cleared by readmission.
func TestACompletionOfTheEntryBeforeAResetMovesNoStepCommit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		promoted bool
		entry    int64
		refusal  string
		want     string
	}{
		{"the entry before the reset, after the promotion", true, resetEntry, "HANDOFF_STALE_ENTRY", ""},
		{"no entry, after the promotion", true, 0, "HANDOFF_STALE_ENTRY", ""},
		{"the control: the promoted entry", true, resetEntry + 1, "", stepCommitX},
		{"the entry before the reset, with no promotion", false, resetEntry, "VERDICT_CALLER_FORBIDDEN", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, engine, child, before := resetCritic(t)
			report := reviewCompletionOfRun(child.Key, before, stepCommitX, "fail")
			if tc.promoted {
				applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
					return engine.startPromotedOn(ctx, tx, child, "critic")
				})
				run := taskRoleRun(t, pool, engine, child.Key, "a", "critic")
				if run.Entry.Entry != resetEntry+1 || strings.Contains(run.Entry.Task, reviewround.CommitLabel) {
					t.Fatalf("the promoted critic is on entry %d with the task %q, want entry %d naming no %s", run.Entry.Entry, run.Entry.Task, resetEntry+1, reviewround.CommitLabel)
				}
				if tc.entry != before.Entry.Entry {
					report = reviewCompletionOfRun(child.Key, run, stepCommitX, "fail")
					report.Entry = tc.entry
				}
			}

			result := complete(t, pool, engine, "critic-fail", report)
			if tc.refusal == "" {
				mustTake(t, "completion of the promoted review", result)
			} else {
				if refusalCode(result) != tc.refusal || !result.Unspent {
					t.Fatalf("completion of entry %d = %+v, want %s, unspent", report.Entry, result, tc.refusal)
				}
				assertWalksAt(t, pool, engine, child.Key, phase.Step, stepPlace(2))
				if row := taskRoleRow(t, pool, engine, child.Key, "a", "critic"); row.Completed() || row.Decision != nil {
					t.Fatalf("the refused completion wrote a review decision or a completion: %+v", row)
				}
			}

			if head := stepReviewedHead(t, pool, child.Key, "critic", !tc.promoted); head != tc.want {
				t.Fatalf("the critic's step holds the commit %q after its completion of entry %d, want %q", head, tc.entry, tc.want)
			}
<<<<<<< HEAD
			if tc.refusal != "" {
				// Re-enter independently of the refused verdict, to check the next task's range.
				move(t, pool, engine, child.Key, TriggerBackward, stepPlace(1), record.PhaseRow{})
			}
			assertWalksAt(t, pool, engine, child.Key, phase.Implementing, stepPlace(1))
			seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: child.Key, Repo: child.Repo, Number: 43,
				Branch: claim.IssueBranch(child.Key), HeadSHA: stepCommitY, Failing: []string{}})
||||||| merged common ancestors
=======
			// The implementer pushes Y after the critic's fail: its pull request reaches Y before its
			// completion at Y, as an implementation moves on only at its pull request's head.
			applyRefusingNothing(t, pool, engine, intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 43, Branch: "legion/LEGION-208",
				Before: stepCommitX, HeadSHA: stepCommitY, UpdatedAt: stepClock})
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
			reportsAtEntry(t, pool, engine, "impl-after", child.Key, child.Generation, claim.RoleImplementer, "", stepCommitY, 0)
			next := taskRoleRun(t, pool, engine, child.Key, "a", "critic")
			if tc.want == "" && strings.Contains(next.Entry.Task, reviewround.CommitLabel) ||
				tc.want != "" && !strings.Contains(next.Entry.Task, reviewedPartOf(tc.want)) {
				t.Fatalf("the critic's next task = %q, want reviewed commit %q", next.Entry.Task, tc.want)
			}
		})
	}
}

// A review step of a role of the plan that is resumed, not started by a move, is told the commit
// its agent last reviewed, as a resumed reviewer is (namingReviewRun reads the review history of
// the role's phases row, record.PhaseRow.Reviews): the ready of the critic's claim at step 2 of
// `implementer critic`, whose row's history holds X for that claim, sends a resume task naming X;
// the same ready with the history holding no head or a non-head spelling names no commit. The
// control: a row that holds X as its reviewed commit with no history of the claim's names none,
// so the commit comes from the agent's own history alone. The critic's claim works the open run of
// its step, started as the daemon's start writes it (startStep), with the type review, which
// namingReviewRun reads from the run.
func TestAResumedReviewStepIsToldTheCommitItsAgentReviewed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		head    string
		history bool
	}{
		{"the history holds X", stepCommitX, true},
		{"the history holds no head", "", true},
		{"the history holds a non-head spelling", "not-a-head", true},
		{"the control: the row holds X with no history", stepCommitX, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			const key = "LEGION-209"
			seedIssue(t, pool, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: key,
				Project: "LEGION", Title: "a root", Phase: phase.Step, Generation: 1, Status: "in_progress", Rank: "U", HandedOver: true})
			seedStepsAt(t, pool, key, 1, 2, map[string]string{"critic": "review"}, "implementer", "critic")
			project, err := claim.ProjectToken("LEGION")
			if err != nil {
				t.Fatal(err)
			}
			critic, err := claim.NewToken(project, key, "critic")
			if err != nil {
				t.Fatal(err)
			}
			row := record.PhaseRow{Issue: key, Role: "critic", StepTask: "a", StepPlace: 2, ReviewedHead: tc.head}
			if tc.history {
				row.Reviews = map[claim.Token]record.ReviewRead{critic: {Head: tc.head, Entry: 1}}
			}
			seedPhase(t, pool, row)
			seedSlot(t, pool, record.Slot{Issue: key, Index: 0})
			if token := seedPhaseWorker(t, pool, key, "critic", ""); token != critic {
				t.Fatalf("the critic's claim is %s, want %s, the claim its row's history names", token, critic)
			}
			token := critic
			seedRecord(t, pool, func(tx pgx.Tx) error {
				records := record.NewStore()
				place, started := record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 2}, stepClock
				_, err := records.StartRun(t.Context(), tx, storedTaskID(t, tx, records, key, 1, "a"), stepPlace(2), record.RunStart{Claim: token,
					StartedAt: started, Entry: record.RunEntry{Entry: 1}, Record: func(ref record.StepRef) record.StepRecord {
						return record.StepRecord{ID: StepID(key, 1, place, ref.Starts()), Task: "a", Step: 2, Kind: record.PlaceStep,
							Role: "critic", Type: "review", Agent: string(token), Generation: 1, StartedAt: &started}
					}})
				return err
			})
			engine := testEngine(config.DesignGateRootIssues, nil)
			bootBefore(t, pool, engine)

			if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "supervise", "supervise:ready", intake.ClaimReady{Issue: key, Role: "critic", Launch: 2},
				engine, admissionStub{}); err != nil {
				t.Fatalf("apply the ready: %v", err)
			}
			starts := superviseRowsOf(t, pool, key, "start")
			if len(starts) != 1 {
				t.Fatalf("the ready queued starts %+v, want the critic's one", starts)
			}
			says := reviewedPartOf(stepCommitX)
			wantNamed := tc.history && tc.head == stepCommitX
			if named := strings.Contains(starts[0].Task, says); named != wantNamed {
				t.Fatalf("the critic's resume task = %q; saying %q is %t, want %t", starts[0].Task, says, named, wantNamed)
			}
			if !wantNamed && strings.Contains(starts[0].Task, reviewround.CommitLabel) {
				t.Fatalf("the critic's resume task = %q; want no %s", starts[0].Task, reviewround.CommitLabel)
			}
		})
	}
}
