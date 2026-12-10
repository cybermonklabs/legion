package workflow

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// featureRun is the latest stored run of position of task on key, read through the engine's store
// in its fact transaction. A missing run is a fixture error: reports below name a run a start
// actually wrote, never a fabricated task/place/attempt.
func featureRun(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, task string, position int) record.Run {
	t.Helper()
	var run record.Run
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		var found bool
		var err error
		run, found, err = engine.store.LatestRun(ctx, tx, key, record.ReportedPlace(position).StepPlace(task))
		if err == nil && !found {
			return fmt.Errorf("no real run of %s/%s/%d", key, task, position)
		}
		return err
	})
	return run
}

// featureReport applies the completion of that run's work role with verdict and commit, under the
// run's recorded worker and at its recorded entry (featureRun). It names the role's handoff where
// its phase writes one, binds an owner's report to OwnerRun, and gives a retro its rating and no
// verdict or commit, as complete_step or handoff_complete builds the fact.
func featureReport(t *testing.T, pool *pgxpool.Pool, engine *Engine, id, key, task string, role claim.Role, position int, verdict, commit string) intake.Result {
	t.Helper()
	run := featureRun(t, pool, engine, key, task, position)
	fact := intake.HandoffComplete{Issue: key, Task: task, Generation: run.Ref.Generation(), Role: role, Claim: run.Claim, Entry: run.Entry.Entry, Summary: id, Verdict: verdict, Commit: commit, MustRate: true}
	if word, writer, writes := phase.Handoff(plan.RunsAs(string(role))); position != 0 && writes && writer == role {
		fact.HandoffRecord = fmt.Sprintf("%s-%s-%d", word, id, run.Ref.Starts())
		fact.HandoffVersion = 1
	}
	if _, agent, named := run.Claim.Cut(); named && agent == claim.Agent(claim.RoleArchitect) {
		fact.OwnerRun = run.Ref
	}
	if position == 0 {
		fact.PlanRating = &record.PlanRating{Rating: 4, Reason: "The task's steps fit its work."}
		fact.Commit = ""
		fact.Verdict = ""
	}
	return applyFacts(t, pool, engine)(id, fact)
}

// removeFeaturePR removes key's pull request record, as a rename collision does.
func removeFeaturePR(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), "delete from pull_requests where issue=$1", key); err != nil {
		t.Fatal(err)
	}
}

// featureNoPRTask starts root LEGION-208 on words through admission's first-step path with no
// pull request record, and answers its pool, engine and issue.
func featureNoPRTask(t *testing.T, words ...string) (*pgxpool.Pool, *Engine, record.Issue) {
	t.Helper()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	removeFeaturePR(t, pool, root.Key)
	seedStepsPlan(t, pool, root.Key, root.Generation, words...)
	firstStep(t, pool, engine, root.Key)
	return pool, engine, root
}

// The merge is decided by the pull request record the issue has when its task's last step passes
// (storeMergeDecision), and the retro's end reads that decision (retroDecision), not the record at
// that moment. A task with no pull request then has no merge: its retro's end makes it done, with
// its task done, no merger started, Dispatch's status done queued once and no production check,
// also where a record, a merged one among them, is put during its retro. A task with a pull
// request record then moves to its merge, beside its retro on this release's line, also where the
// record is gone during the retro; on the line whose retro comes before its merge, after the
// merger's move back out of merging, and for a parent whose pass entered the hold before its
// retro. Each table row asserts the decision the last step stored (record.Store.LastStepPassed).
// The controls are these mutations: the row from retro to done taken out (the first row waits at
// merging), the decision read from the record at the move (the rows whose record changes during
// the retro), a writer at every move into the retro (the merger's move back), a writer on the
// arrival in the retro alone (the held parent), and a close that opens a check from the record at
// the close (the merged record, where testEngine's deployment checks in production).
func TestATaskWithNoPullRequestIsDoneWhenItsRetroEnds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		before, after record.PullRequestState
	}{
		{"absent at pass and retro", "", ""},
		{"opened during retro", "", record.PullRequestOpen},
		{"record removed after pass", record.PullRequestOpen, ""},
		{"present at pass and retro", record.PullRequestOpen, record.PullRequestOpen},
		{"merged record appears during retro", "", record.PullRequestMerged},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, engine, root := featureNoPRTask(t, "tester")
			if tc.before != "" {
				seedPR(t, pool, record.PullRequest{Issue: root.Key, Repo: root.GitHubRepo, Branch: claim.IssueBranch(root.Key), Number: 42, State: tc.before, HeadSHA: stepHead})
			}
			mustTake(t, "tester pass", featureReport(t, pool, engine, "tested", root.Key, "a", claim.RoleTester, 1, "pass", stepHead))
			if tc.before == "" {
				assertWalksAt(t, pool, engine, root.Key, phase.Retro, record.ReportedPlace(0))
			} else {
				assertWalksAt(t, pool, engine, root.Key, phase.Merging, record.TaskPlace{Kind: record.PlaceMerge})
			}
			removeFeaturePR(t, pool, root.Key)
			if tc.after != "" {
				seedPR(t, pool, record.PullRequest{Issue: root.Key, Repo: root.GitHubRepo, Branch: claim.IssueBranch(root.Key), Number: 42, State: tc.after, HeadSHA: stepHead, MergeSHA: "merge-42"})
			}
			if tc.before == "" {
				mustTake(t, "rated owner retro", featureReport(t, pool, engine, "retro", root.Key, "a", claim.RoleImplementer, 0, "", ""))
				if got := issueOf(t, pool, engine, root.Key); got.Phase != phase.Done {
					t.Fatalf("no-PR retro ended at %+v", got)
				}
				if task := planStandingOf(t, pool, engine, root.Key, root.Generation).task(t); task.State != record.TaskDone {
					t.Fatalf("no-PR task = %+v", task)
				}
				if starts := roleStartsOf(t, pool, root.Key, claim.RoleMerger); len(starts) != 0 {
					t.Fatalf("no-PR task started merger: %+v", starts)
				}
				var checks int
				if err := pool.QueryRow(t.Context(), "select count(*) from production_checks where issue=$1", root.Key).Scan(&checks); err != nil {
					t.Fatal(err)
				}
				if checks != 0 {
					t.Fatalf("no-PR task opened %d production checks", checks)
				}
				done := 0
				for _, write := range statusWrites(t, pool, root.Key) {
					if write.Status == "done" {
						done++
					}
				}
				if done != 1 {
					t.Fatalf("queued %d writes of done, want one", done)
				}
			} else {
				owner, _ := record.OwnerClaim(root)
				mustTake(t, "parallel rated retro", applyFacts(t, pool, engine)("retro", intake.RetroReport{Issue: root.Key, Claim: owner, Generation: root.Generation, PlanRating: record.PlanRating{Rating: 4, Reason: "The steps fit the work."}}))
				assertWalksAt(t, pool, engine, root.Key, phase.Merging, record.TaskPlace{Kind: record.PlaceMerge})
				if starts := roleStartsOf(t, pool, root.Key, claim.RoleMerger); len(starts) != 1 {
					t.Fatalf("PR-present task started %+v", starts)
				}
			}
			last := featureRun(t, pool, engine, root.Key, "a", 1)
			applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				present, err := engine.store.LastStepPassed(ctx, tx, last.Ref)
				if err == nil && (present == nil || *present != (tc.before != "")) {
					t.Fatalf("last pass decision = %v", present)
				}
				return err
			})
		})
	}

	// The merger's move back out of merging and a parent held before its retro move the task into
	// its retro again or later, so they run on the line whose retro comes before its merge
	// (walksTodaysLine), where a move into the retro and a release into it are moves of the issue.
	// Each reads the decision its last step stored, not the record at that move.
	t.Run("the merger's move back out of merging, its record gone: merging again", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		root := rootWithNoPullRequest(t, pool, "tester")
		putPullRequest(t, pool, root.Key, record.PullRequestOpen)
		testerPassesIntoRetro(t, pool, engine, root)
		dropPullRequest(t, pool, root.Key)
		endsRetro(t, pool, engine, root.Key)
		assertMerging(t, pool, engine, root.Key, 1)
		if result := applyFacts(t, pool, engine)("merger-moves-back", intake.BackwardMove{Issue: root.Key, Requester: claim.RoleMerger, To: phase.Retro,
			Reason: "the retro missed a finding"}); result.Refusal != nil {
			t.Fatalf("the merger's move back was refused: %+v", result.Refusal)
		}
		endsRetro(t, pool, engine, root.Key)
		// The merger the first merge started is still the merge's; the move goes to its merge again.
		assertWalksAt(t, pool, engine, root.Key, phase.Merging, record.TaskPlace{Kind: record.PlaceMerge})
	})

	t.Run("a parent held before its retro, its record removed, its child's leave: merging", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		root := rootWithNoPullRequest(t, pool, "tester")
		putPullRequest(t, pool, root.Key, record.PullRequestOpen)
		stepChild(t, pool, heldParentChild, phase.Implementing, nil)
		testerPassesIntoRetro(t, pool, engine, root)
		if held := issueOf(t, pool, engine, root.Key); !record.HeldForChildren(held) || held.Hold.From != phase.Retro {
			t.Fatalf("%s after its last step stands in %s with hold %+v, want held from retro for its children", root.Key, held.Phase, held.Hold)
		}
		dropPullRequest(t, pool, root.Key)
		childLeavesDone(t, pool, engine)
		endsRetro(t, pool, engine, root.Key)
		assertMerging(t, pool, engine, root.Key, 1)
	})
}

// rootWithNoPullRequest is the root LEGION-208 at admitted, generation 1, whose plan names words,
// with no pull request record.
func rootWithNoPullRequest(t *testing.T, pool *pgxpool.Pool, words ...string) record.Issue {
	t.Helper()
	root := stepRoot(t, pool, phase.Admitted)
	dropPullRequest(t, pool, root.Key)
	seedStepsPlan(t, pool, root.Key, root.Generation, words...)
	return root
}

// testerPassesIntoRetro opens root's gate, marks the run its start wrote as one of the line whose
// retro comes before its merge (walksTodaysLine), and passes the tester's step, the last step of its
// plan `tester`, into its retro.
func testerPassesIntoRetro(t *testing.T, pool *pgxpool.Pool, engine *Engine, root record.Issue) {
	t.Helper()
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	walksTodaysLine(t, pool, root.Key, root.Generation)
	move(t, pool, engine, root.Key, TriggerTesterPassed, record.TaskPlace{}, record.PhaseRow{})
}

// putPullRequest records key's pull request sjawhar/legion#42 in state.
func putPullRequest(t *testing.T, pool *pgxpool.Pool, key string, state record.PullRequestState) {
	t.Helper()
	pr := record.PullRequest{State: state, Issue: key, Repo: "sjawhar/legion", Number: 42, Branch: "legion/" + key, HeadSHA: "head-42", Failing: []string{}}
	if state == record.PullRequestMerged {
		pr.MergeSHA = "merge-42"
	}
	seedPR(t, pool, pr)
}

// dropPullRequest removes key's pull request record, as a rename collision does.
func dropPullRequest(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), "delete from pull_requests where issue = $1", key); err != nil {
		t.Fatalf("delete the pull request of %s: %v", key, err)
	}
}

// endsRetro completes key's retro, which stands as its run's.
func endsRetro(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) {
	t.Helper()
	assertWalksAt(t, pool, engine, key, phase.Retro, record.TaskPlace{Kind: record.PlaceRetro})
	move(t, pool, engine, key, TriggerRetroCompleted, record.TaskPlace{}, record.PhaseRow{})
}

// assertMerging fails t unless key stands in merging at its merge's place, with merges merger
// starts written.
func assertMerging(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, merges int) {
	t.Helper()
	assertWalksAt(t, pool, engine, key, phase.Merging, record.TaskPlace{Kind: record.PlaceMerge})
	if starts := roleStartsOf(t, pool, key, claim.RoleMerger); len(starts) != merges {
		t.Fatalf("%s's retro wrote %d starts of the merger, want %d", key, len(starts), merges)
	}
}

// The retro of a task with no implementation step is the owner's: on the plan tester, the tester's
// pass tells the root's own architect one owner-step of the retro, step 0, on its actual stored
// run, and starts no claim for that retro. With a pull request, the daemon starts the merger beside
// that retro; without one, the task runs its retro and becomes done when it ends. The owner's rated
// report ends that retro and writes its exact rating under the owner's claim exactly once.
// Selecting the implementer instead starts its claim and queues no owner-step.
func TestTheOwnersRetroIsToldAndReportedWithItsRating(t *testing.T) {
	t.Parallel()
	for _, hasPR := range []bool{false, true} {
		t.Run(fmt.Sprint("pull request present: ", hasPR), func(t *testing.T) {
			t.Parallel()
			pool, engine := migratedPool(t), returnEngine()
			root := stepRoot(t, pool, phase.Admitted)
			if !hasPR {
				removeFeaturePR(t, pool, root.Key)
			}
			seedStepsPlan(t, pool, root.Key, root.Generation, "tester")
			firstStep(t, pool, engine, root.Key)
			startsBeforePass := len(superviseRowsOf(t, pool, root.Key, "start"))
			mustTake(t, "tested", featureReport(t, pool, engine, "tested", root.Key, "a", claim.RoleTester, 1, "pass", stepHead))
			if hasPR {
				assertWalksAt(t, pool, engine, root.Key, phase.Merging, record.TaskPlace{Kind: record.PlaceMerge})
			} else {
				assertWalksAt(t, pool, engine, root.Key, phase.Retro, record.TaskPlace{Kind: record.PlaceRetro})
			}
			owner, err := record.OwnerClaim(root)
			if err != nil {
				t.Fatal(err)
			}
			run := featureRun(t, pool, engine, root.Key, "a", 0)
			if run.Claim != owner || run.Role != claim.RoleArchitect || run.Ref.Position() != 0 || !hasPR && run.Entry.Entry == 0 {
				t.Fatalf("retro run = %+v, want the owner's retro at place 0 with its phase entry where it has one", run)
			}
			notices := ownerSteps(t, pool, root.Key)
			if len(notices) != 1 || notices[0].Phase != phase.Retro || notices[0].OwnerStep == nil ||
				notices[0].OwnerStep.Task != "a" || notices[0].OwnerStep.Kind != record.PlaceRetro ||
				notices[0].OwnerStep.Place != 0 || notices[0].OwnerStep.Starts != run.Ref.Starts() {
				t.Fatalf("retro notices = %+v, want one owner-step of task a's retro at its stored run", notices)
			}
			starts := superviseRowsOf(t, pool, root.Key, "start")[startsBeforePass:]
			if !hasPR && len(starts) != 0 || hasPR && (len(starts) != 1 || starts[0].Role != claim.RoleMerger) {
				t.Fatalf("the pass queued starts %+v, want no claim for the owner's retro and only the merger where there is a pull request", starts)
			}
			rating := record.PlanRating{Rating: 4, Reason: "The steps fit the work."}
			if hasPR {
				mustTake(t, "rated no-phase retro", applyFacts(t, pool, engine)("rated", intake.RetroReport{
					Issue: root.Key, Claim: owner, Generation: run.Ref.Generation(), PlanRating: rating}))
				assertWalksAt(t, pool, engine, root.Key, phase.Merging, record.TaskPlace{Kind: record.PlaceMerge})
			} else {
				mustTake(t, "rated phase retro", applyFacts(t, pool, engine)("rated", intake.HandoffComplete{
					Issue: root.Key, Task: "a", Claim: owner, Role: claim.RoleImplementer, Generation: run.Ref.Generation(),
					Entry: run.Entry.Entry, OwnerRun: run.Ref, Summary: "retro done", PlanRating: &rating, MustRate: true}))
				if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Done {
					t.Fatalf("the no-PR retro ended at %+v, want done", issue)
				}
			}
			ratings := 0
			for _, write := range stepWrites(t, pool, root.Key) {
				if write.PlanRating != nil {
					ratings++
					if write.Agent != string(owner) || write.Kind != record.PlaceRetro || *write.PlanRating != rating {
						t.Fatalf("rating = %+v, want the owner's retro rating %+v", write, rating)
					}
				}
			}
			if ratings != 1 {
				t.Fatalf("got %d rating records, want one", ratings)
			}
		})
	}
}

// A review step the owner does ends by the owner's own report, with or without a review on
// GitHub: its fail returns the work to the implementation step, whose agent is told the owner's
// summary, and its pass starts the merge beside the retro. Neither a request for
// changes nor an approval from an account with write access decides the owner's step: each
// records its decision but moves nothing and queues nothing.
//
// Sending every completion to the GitHub round settlement leaves the owner's verdict at
// reviewing; omitting the owner's case from round selection lets the person's GitHub review
// decide it; omitting the returned report's summary fails the fail row.
func TestAnOwnersReviewStepEndsByItsReport(t *testing.T) {
	t.Parallel()
	for _, verdict := range []string{"pass", "fail"} {
		t.Run(verdict, func(t *testing.T) {
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Admitted)
			seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer:owner")
			firstStep(t, pool, engine, root.Key)
			mustTake(t, "implementation", featureReport(t, pool, engine, "implemented", root.Key, "a", claim.RoleImplementer, 1, "", stepHead))
			for i, state := range []string{"changes_requested", "approved"} {
				before := outboxRowsOf(t, pool, root.Key)
				mustTake(t, "GitHub review", applyFacts(t, pool, engine)(fmt.Sprintf("github-review-%d", i), intake.PullRequestReview{Repo: root.GitHubRepo, Number: 42, ID: int64(i + 1), State: state, CommitID: stepHead, HeadSHA: stepHead, Author: "a-writer", AuthorCanWrite: true}))
				assertWalksAt(t, pool, engine, root.Key, phase.Reviewing, record.ReportedPlace(2))
				row := roleRowOf(t, pool, engine, root.Key, claim.RoleReviewer)
				if row.Decision == nil || row.Decision.State != state || row.Decision.Head != stepHead {
					t.Fatalf("review did not record its decision: %+v", row)
				}
				if after := outboxRowsOf(t, pool, root.Key); after != before {
					t.Fatalf("GitHub review queued %d rows", after-before)
				}
			}
			mustTake(t, "owner verdict", featureReport(t, pool, engine, "the rollback path is unnamed", root.Key, "a", claim.RoleReviewer, 2, verdict, stepHead))
			if verdict == "fail" {
				assertWalksAt(t, pool, engine, root.Key, phase.Implementing, record.ReportedPlace(1))
				if start := lastStartOf(t, pool, root.Key, claim.RoleImplementer); !strings.Contains(start.Task, "the rollback path is unnamed") {
					t.Fatalf("returned work lost owner's summary: %+v", start)
				}
			} else {
				assertWalksAt(t, pool, engine, root.Key, phase.Merging, record.TaskPlace{Kind: record.PlaceMerge})
			}
		})
	}
}

// At a review step the owner does, an approval on GitHub from an account with write access still
// writes its decision on the reviewer's row, but no round waits on GitHub's merge state there:
// the step ends by the owner's report. The approval requests no merge-state read, and the
// daemon's independent mergeStateOwed reader agrees, so no read is queued that a round could
// never settle.
func TestAnApprovalOnGitHubAtTheOwnersReviewStepAsksForNoMergeStateRead(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := ownerAtReviewStep(t, pool, engine)
	pr := recordedPR(t, pool, root.Key)
	pr.MergeState = record.MergeStateBlocked
	seedPR(t, pool, pr)
	asked := 0
	engine.cfg.ReadMergeState = func(PullRequestKey) { asked++ }
	mustTake(t, "approval", applyFacts(t, pool, engine)("approval", intake.PullRequestReview{Repo: root.GitHubRepo, Number: 42, ID: 3,
		State: "approved", CommitID: stepHead, HeadSHA: stepHead, Author: "writer", AuthorCanWrite: true, Body: "ship it"}))
	if row := roleRowOf(t, pool, engine, root.Key, claim.RoleReviewer); row.Decision == nil || row.Decision.State != "approved" || row.Decision.Head != stepHead {
		t.Fatalf("the reviewer's row after the approval holds %+v, want the approval of %s: this case proves nothing without it", row.Decision, stepHead)
	}
	if asked != 0 {
		t.Fatalf("owner review requested %d merge-state reads", asked)
	}
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		pr, err := engine.store.PullRequestRowOnBranch(ctx, tx, root.Key, claim.IssueBranch(root.Key))
		if err != nil {
			return err
		}
		owed, _, err := engine.mergeStateOwed(ctx, tx, pr, causeOther)
		if owed {
			t.Fatal("owner approval requested a merge-state read")
		}
		return err
	})
	assertWalksAt(t, pool, engine, root.Key, phase.Reviewing, stepPlace(2))
}

// A failed review step of the owner counts no review round: the owner reviewed nothing another
// agent wrote, so its fail is no round review_round_cap bounds. This holds for reviewer:owner
// and a plan-defined review role critic:owner. A registered reviewer's request for changes on
// GitHub counts one round; counting every failed review step makes the owner's rows fail.
func TestAFailedReviewStepOfTheOwnerCountsNoRound(t *testing.T) {
	t.Parallel()
	for _, custom := range []bool{false, true} {
		t.Run(fmt.Sprint("custom role: ", custom), func(t *testing.T) {
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Admitted)
			role := claim.RoleReviewer
			if custom {
				role = "critic"
				seedStepsPlanDefining(t, pool, root.Key, root.Generation, map[string]plan.Type{"critic": plan.TypeReview}, "implementer", "critic:owner")
			} else {
				seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer:owner")
			}
			firstStep(t, pool, engine, root.Key)
			mustTake(t, "implementation", featureReport(t, pool, engine, "implemented", root.Key, "a", claim.RoleImplementer, 1, "", stepHead))
			before := planStandingOf(t, pool, engine, root.Key, root.Generation).task(t).Counts.Rounds
			mustTake(t, "owner fail", featureReport(t, pool, engine, "owner-fail", root.Key, "a", role, 2, "fail", stepHead))
			if task := planStandingOf(t, pool, engine, root.Key, root.Generation).task(t); task.Counts.Rounds != before || task.Place.Position != 1 {
				t.Fatalf("owner fail charged a round or returned wrongly: %+v", task)
			}
		})
	}
	t.Run("registered reviewer rejection counts a round", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Implementing)
		seedStepsAt(t, pool, root.Key, root.Generation, 1, nil, "implementer", "reviewer")
		move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
		applyFacts(t, pool, engine)("changes", intake.PullRequestReview{Repo: root.GitHubRepo, Number: 42, ID: 3, State: "changes_requested", CommitID: "head", HeadSHA: "head", Author: "writer", AuthorCanWrite: true})
		if rounds := taskCounts(t, pool, engine, root.Key, root.Generation).Rounds; rounds != 1 {
			t.Fatalf("registered reviewer rejection counted %d rounds", rounds)
		}
	})
}
