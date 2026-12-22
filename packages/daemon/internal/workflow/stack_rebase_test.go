package workflow

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// GitHub's server-side "Rebase stack", which it also runs by itself when the pull request below
// in a stack merges, replaces the head of each pull request above with new commits and, where
// the bottom one merged, retargets its base; it keeps the approvals when the diff does not change
// (docs.github.com/en/pull-requests/reference/stacked-pull-requests, "Rebasing a stack"). Once
// the issue is past its review, that move sends nothing back: the head is recorded, the phase
// stays, no pass or move back is counted and the architect is told nothing. The move reaches the
// daemon as a synchronize whose push may arrive before it, after it, or never. The daemon then
// reads GitHub's merge state of the new head, as it does for any moved head, and a clean answer
// moves nothing either. Whether the move keeps the approval is Dispatch's answer alone (INFRA-3570
// spec v117, R13): the move asks Dispatch whether only merges of main lead from the approved head to
// the new one, and in merging the merger, told to merge the approved head, is told once to hold
// until the answer (A8). The rebase's commits are new work, no merge of main, so Dispatch answers
// that they do not, and that resets the approval: in merging, where the approval is read, the stale
// steps, the test's and the review's, run again in place at the merge in line order (R24). Before the
// merge the reset queues nothing. In merging, the merge GitHub then reports at the rebased head is
// recorded and waits at the merge while a stale step has still to pass again (LEGION's decision (b)
// of 2026-12-18 16:27Z); the last pass takes it and closes the issue, with no second start of the
// merger.
func TestAStackRebasePastTheReviewSendsNothingBack(t *testing.T) {
	t.Parallel()
	rebase := intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208",
		Before: "head", Sender: "web-flow", HeadSHA: "rebased", Base: "main"}
	for _, tc := range []struct {
		name  string
		facts []intake.Fact
	}{
		{"the synchronize alone", []intake.Fact{rebase}},
		{"the push, then the synchronize", []intake.Fact{pushedFromTo("head", "rebased", "web-flow"), rebase}},
		{"the synchronize, then the push", []intake.Fact{rebase, pushedFromTo("head", "rebased", "web-flow")}},
	} {
		for _, at := range []struct {
			phase  phase.Phase
			status string
		}{{phase.Accepting, "needs_review"}, {phase.Retro, "retro"}, {phase.Merging, "retro"}} {
			t.Run(tc.name+", in "+string(at.phase), func(t *testing.T) {
				pool := migratedPool(t)
				seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
					Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: at.phase, Generation: 1, Status: at.status, Rank: "U"}, at.phase)
				// The pull request stands on the one below it in the stack, whose merge retargets it
				// to main.
				pr := record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion",
					Number: 42, Branch: "legion/LEGION-208", Base: "legion/LEGION-207", HeadSHA: "head",
					CheckedHead: "head", CheckRuns: []record.AttemptRun{{Name: acceptingCheck, ID: 1}}, Failing: []string{},
					Approval: &record.Approval{Yes: true, Head: "head"}}
				if at.phase == phase.Merging {
					// The merger entered the merge with the approval reading yes at head.
					pr.Approval.MergerTold = "merge@head"
				}
				seedPR(t, pool, pr)
				seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: "implement-claim", HandoffCommit: "head"})
				seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: "review-claim", HandoffRecord: "review-1",
					HandoffVersion: 1, Summary: "reviewed", Decision: &record.ReviewDecision{State: "approved", Head: "head"}})
				engine := mergingEngine()
				var reads []PullRequestKey
				engine.cfg.ReadMergeState = func(pr PullRequestKey) { reads = append(reads, pr) }
				applyRefusingNothing(t, pool, engine, tc.facts...)
				if !slices.Contains(reads, PullRequestKey{Repo: "sjawhar/legion", Number: 42}) {
					t.Fatalf("after the rebase the daemon asked a merge-state read of %v, want sjawhar/legion#42", reads)
				}
				applyRefusingNothing(t, pool, engine, intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, Base: "main",
					HeadSHA: "rebased", Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean})

				answerCarry(t, pool, engine, "LEGION-208", false)

				pr = recordedPR(t, pool, "LEGION-208")
				if got := pr; got.HeadSHA != "rebased" || got.Base != "main" || got.MergeForward != nil {
					t.Fatalf("after the rebase the pull request is at %q on %q with merge forward %+v, want rebased on main and no merge-forward ask", got.HeadSHA, got.Base, got.MergeForward)
				}
				// The approval of head reads the move from head to rebased in Dispatch alone, in any
				// phase it reads yes in.
				if read := pr.ForwardRead; read == nil || !read.Carry || read.From != "head" || read.Head != "rebased" || read.Answer == nil {
					t.Fatalf("after the rebase in %s the forward read is %+v, want Dispatch's answer to the read from head to rebased", at.phase, read)
				}
				if got := pr.Approval; got == nil || got.Yes {
					t.Fatalf("after Dispatch refused the rebase in %s the approval is %+v, want no", at.phase, got)
				}
				if got := issuePhase(t, pool); got != at.phase {
					t.Fatalf("after the rebase the issue is in %s, want it left in %s", got, at.phase)
				}
				if got := returnCountsOf(t, pool, "LEGION-208"); got.Pass != 0 || len(got.BackwardMoves) != 0 {
					t.Fatalf("after the rebase the task counts %d passes and moves %v, want none",
						got.Pass, got.BackwardMoves)
				}
				// The move queues Dispatch's read. In merging it tells the merger once to hold until
				// the answer, and the answer's reset runs the stale steps again in place at the merge
				// (the core's obligation points, the first rerun's run and its start); the merger,
				// told to hold at that head already, is told nothing more. Before the merge the reset
				// queues nothing.
				wantKinds := []string{string(record.OutboxKindForwardMergeRead)}
				if at.phase == phase.Merging {
					wantKinds = append(wantKinds, "role_message", "core_point", "core_point", "core_point", "step_record", "supervise")
					told := roleMessagesOf(t, pool, "LEGION-208")
					if len(told) != 1 || told[0].Role != "legion-legion-legion-208-merger" ||
						!strings.Contains(told[0].Body, "Do not merge pull request sjawhar/legion#42 now: its approval of head head reaches head rebased only once Dispatch answers") {
						t.Fatalf("after the rebase in merging the role messages are %+v, want the merger told once to hold #42 until Dispatch answers", told)
					}
				}
				if got := outboxKinds(t, pool); !slices.Equal(got, wantKinds) {
					t.Fatalf("after the rebase the outbox holds %v, want %v", got, wantKinds)
				}
				if at.phase != phase.Merging {
					return
				}
				places := todaysPlaces()
				stale := []int64{int64(places[claim.RoleTester]), int64(places[claim.RoleReviewer])}
				if got := taskOf(t, pool, engine, "LEGION-208").Reruns; !slices.Equal(got, stale) {
					t.Fatalf("after the rebase in merging the task's reruns are %v, want %v: the test's and the review's steps, in line order", got, stale)
				}
				mergers := len(startsIn(t, pool, "LEGION-208", claim.RoleMerger, phase.Merging))

				applyRefusingNothing(t, pool, engine, intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge-42", HeadSHA: "rebased"})
				if got := recordedPR(t, pool, "LEGION-208"); got.State != record.PullRequestMerged || got.MergeSHA != "merge-42" || got.HeadSHA != "rebased" {
					t.Fatalf("after the merge at the rebased head the pull request is %s at %q merged as %q, want it merged at rebased as merge-42",
						got.State, got.HeadSHA, got.MergeSHA)
				}
				if got, reruns := issuePhase(t, pool), taskOf(t, pool, engine, "LEGION-208").Reruns; got != phase.Merging || !slices.Equal(reruns, stale) {
					t.Fatalf("after the merge at the rebased head the issue is in %s with reruns %v, want merging with %v: the merge waits while a stale step has still to pass",
						got, reruns, stale)
				}

				mustTake(t, "the tester's pass of its rerun at the merged head", complete(t, pool, engine, "rerun-test", intake.HandoffComplete{Generation: 1,
					Issue: "LEGION-208", Role: claim.RoleTester, Claim: seededClaim(t, claim.RoleTester), Summary: "tested again", Verdict: "pass",
					Commit: "rebased", HandoffRecord: "test-2", HandoffVersion: 1}))
				if got, reruns := issuePhase(t, pool), taskOf(t, pool, engine, "LEGION-208").Reruns; got != phase.Merging || !slices.Equal(reruns, stale[1:]) {
					t.Fatalf("after the tester's pass of its rerun the issue is in %s with reruns %v, want merging with %v: the review's rerun has still to pass",
						got, reruns, stale[1:])
				}
				mustTake(t, "the reviewer's report of its rerun at the merged head", complete(t, pool, engine, "rerun-review", intake.HandoffComplete{Generation: 1,
					Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: seededClaim(t, claim.RoleReviewer), Summary: "reviewed again",
					Commit: "rebased", HandoffRecord: "review-2", HandoffVersion: 2}))
				if got := issuePhase(t, pool); got != phase.Merging {
					t.Fatalf("after the reviewer's report of its rerun the issue is in %s, want merging: the rerun is owed until its round decides", got)
				}
				mustTake(t, "a writer's approval of the merged head", applyFacts(t, pool, engine)("rerun-approval", intake.PullRequestReview{
					Repo: "sjawhar/legion", Number: 42, ID: 300, State: "approved", CommitID: "rebased",
					Author: "maintainer", AuthorCanWrite: true, SubmittedAt: engine.Now()}))
				if got, reruns := issuePhase(t, pool), taskOf(t, pool, engine, "LEGION-208").Reruns; got != phase.Verifying || len(reruns) != 0 {
					t.Fatalf("after the last rerun's pass the issue is in %s with reruns %v, want verifying with none: the pass takes the merge made at the rebased head",
						got, reruns)
				}
				if got := len(startsIn(t, pool, "LEGION-208", claim.RoleMerger, phase.Merging)); got != mergers {
					t.Fatalf("taking the merge made at the rebased head left %d merger starts, want %d: the merge was made, and no merger starts again", got, mergers)
				}
			})
		}
	}
}

// A new commit that is no merge of main while the issue stands at its acceptance or its retro, as
// the stack rebase above is, resets the approval once Dispatch answers so, and queues nothing before
// the merge; the task then moves on into its merge with its approval no (final review of #11469 at
// 08819779, M1). There its stale steps, the test's and the review's, run again in place (the
// workflow core's afterEntry), the tester's first, and the merger is told to hold. Before the fix
// nothing ran them: the merger, told to hold at the first fact at the merge, its own forward merge
// of main among them, held for good, since no round stood to set the approval yes again. Here the
// merger's forward merge of main, which no approval reads, keeps the reruns owed and the hold; the
// tester's pass of its rerun and the review App's approval of the merged head, naming the
// reviewer's rerun entry, then set the approval yes and tell the merger it may merge that head.
func TestANewCommitBeforeTheMergeRunsItsStaleStepsAgainAtTheMerge(t *testing.T) {
	t.Parallel()
	const key, repo = "LEGION-208", "sjawhar/legion"
	for _, from := range []phase.Phase{phase.Accepting, phase.Retro} {
		t.Run("a new commit in "+string(from), func(t *testing.T) {
			t.Parallel()
			r := newRetroRig(t)
			r.root(t, phase.Admitted)
			seedPR(t, r.pool, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: repo, Number: 42,
				Branch: claim.IssueBranch(key), Base: "main", HeadSHA: headOne, Failing: []string{}})
			r.runTodaysLineTo(t, key, from)
			if got := recordedPR(t, r.pool, key).Approval; got == nil || !got.Yes {
				t.Fatalf("the approval in %s before the new commit = %+v, want yes", from, got)
			}
			r.at(time.Hour)
			mustSpend(t, "the new commit", r.apply("new-commit", intake.PullRequestSynchronized{Repo: repo, Number: 42, Before: headOne, HeadSHA: headTwo,
				Base: "main", UpdatedAt: r.engine.Now()}))
			answerCarry(t, r.pool, r.engine, key, false)
			if got, task := recordedPR(t, r.pool, key).Approval, taskOf(t, r.pool, r.engine, key); got == nil || got.Yes || len(task.Reruns) != 0 ||
				issueAt(t, r.pool, key) != from {
				t.Fatalf("after the new commit in %s the approval is %+v, reruns %v, the issue in %s; want the approval no, no rerun and the issue left in %s",
					from, got, task.Reruns, issueAt(t, r.pool, key), from)
			}

			r.at(2 * time.Hour)
			r.walkTo(t, key, phase.Merging)
			entered := taskOf(t, r.pool, r.engine, key)
			if len(entered.Reruns) != 2 {
				t.Fatalf("task %s entered its merge owing reruns %v, want the test's and the review's steps again", entered.Task, entered.Reruns)
			}
			waits := "Task " + entered.Task + " waits at its merge"
			if got := startsIn(t, r.pool, key, claim.RoleTester, phase.Testing); len(got) == 0 || !strings.Contains(got[len(got)-1].Task, waits) {
				t.Fatalf("the tester's newest start after the entry = %+v, want one told %q and its step runs again", got, waits)
			}
			if got := recordedPR(t, r.pool, key).Approval; got == nil || got.Yes || got.MergerTold != "hold@"+headTwo {
				t.Fatalf("the approval after the entry = %+v, want no and the merger told to hold at %s", got, headTwo)
			}

			r.at(3 * time.Hour)
			mustSpend(t, "the merger's forward merge of main", r.apply("forward-merge", intake.PullRequestSynchronized{Repo: repo, Number: 42, Before: headTwo,
				HeadSHA: headThree, Base: "main", UpdatedAt: r.engine.Now()}))
			if got, task := recordedPR(t, r.pool, key).Approval, taskOf(t, r.pool, r.engine, key); got == nil || got.Yes || got.MergerTold != "hold@"+headThree ||
				!slices.Equal(task.Reruns, entered.Reruns) {
				t.Fatalf("after the forward merge the approval is %+v with reruns %v, want no, the merger told to hold at %s and reruns %v still owed",
					got, task.Reruns, headThree, entered.Reruns)
			}

			r.at(4 * time.Hour)
			tester := entryOf(t, r.pool, key, claim.RoleTester)
			mustTake(t, "the tester's pass of its rerun", complete(t, r.pool, r.engine, "rerun-test", intake.HandoffComplete{Issue: key,
				Generation: tester.Ref.Generation(), Task: tester.Ref.Task().String(), Role: claim.RoleTester, Claim: tester.Claim, Entry: tester.Entry.Entry,
				Summary: "tested again", Verdict: "pass", Commit: headThree, HandoffRecord: "test-rerun", HandoffVersion: 1}))
			if task := taskOf(t, r.pool, r.engine, key); !slices.Equal(task.Reruns, entered.Reruns[1:]) {
				t.Fatalf("after the tester's pass task a owes %v, want %v: the review's rerun", task.Reruns, entered.Reruns[1:])
			}
			reviewer := entryOf(t, r.pool, key, claim.RoleReviewer)
			mustSpend(t, "GitHub's clean read of the merged head", r.apply("clean-head", intake.PullRequestMergeability{Repo: repo, Number: 42, Base: "main",
				HeadSHA: headThree, Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean, HeadChecks: record.HeadChecksConcluded,
				ReadAt: r.engine.Now()}))
			mustSpend(t, "the review App's approval of the merged head", r.apply("rerun-approval", intake.PullRequestReview{Repo: repo, Number: 42,
				ID: approvalReviewID.Add(1), State: "approved", CommitID: headThree, HeadSHA: headThree, Author: testReviewApp, Body: "approved",
				Submitted: submittedAt(reviewer.Claim, headThree, reviewer.Entry.Entry), SubmittedAt: r.engine.Now()}))
			issueStandsIn(t, r.pool, key, phase.Merging)
			if got, task := recordedPR(t, r.pool, key).Approval, taskOf(t, r.pool, r.engine, key); got == nil || !got.Yes || got.Head != headThree ||
				got.MergerTold != "merge@"+headThree || len(task.Reruns) != 0 {
				t.Fatalf("after the review's rerun passed the approval is %+v with reruns %v, want yes at %s, the merger told to merge it, and none owed",
					got, task.Reruns, headThree)
			}
		})
	}
}

// outboxKinds is the kind of every row the outbox holds, in the order queued.
func outboxKinds(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(), "select kind from outbox order by id")
	if err != nil {
		t.Fatalf("read the outbox: %v", err)
	}
	kinds, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the outbox: %v", err)
	}
	return kinds
}
