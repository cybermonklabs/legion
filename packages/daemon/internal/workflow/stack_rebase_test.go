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
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A stack rebase is new work, not a forward merge of main.
func TestAStackRebasePastTheReviewSendsNothingBack(t *testing.T) {
	t.Parallel()
	rebase := intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208",
		Before: "head", Sender: "web-flow", HeadSHA: "rebased", Base: "main"}
	for _, tc := range []struct {
		name  string
		facts []intake.Fact
	}{
		{"the synchronize alone", []intake.Fact{rebase}},
		{"the push, then the synchronize", []intake.Fact{pushedFromTo("head", "rebased"), rebase}},
		{"the synchronize, then the push", []intake.Fact{rebase, pushedFromTo("head", "rebased")}},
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
				seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: seededClaim(t, claim.RoleReviewer),
					HandoffCommit: "head", HandoffRecord: "review-1", HandoffVersion: 1, CompletedAt: reviewTestedAt, Verdict: "pass",
					Decision: &record.ReviewDecision{State: "approved", Head: "head", Entry: 1}})
				engine := mergingEngine()
				var reads []PullRequestKey
				engine.cfg.ReadMergeState = func(pr PullRequestKey) { reads = append(reads, pr) }
				applyRefusingNothing(t, pool, engine, tc.facts...)
				if !slices.Contains(reads, PullRequestKey{Repo: "sjawhar/legion", Number: 42}) {
					t.Fatalf("after the rebase the daemon asked a merge-state read of %v, want sjawhar/legion#42", reads)
				}
				applyRefusingNothing(t, pool, engine, intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, Base: "main",
					HeadSHA: "rebased", Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean})

				pr = recordedPR(t, pool, "LEGION-208")
				if got := pr; got.HeadSHA != "rebased" || got.Base != "main" || got.MergeForward != nil {
					t.Fatalf("after the rebase the pull request is at %q on %q with merge forward %+v, want rebased on main and no merge-forward ask", got.HeadSHA, got.Base, got.MergeForward)
				}
				if read := pr.ForwardRead; read != nil {
					t.Fatalf("after the rebase in %s the forward read is %+v, want none", at.phase, read)
				}
				if got := issuePhase(t, pool); got != at.phase {
					t.Fatalf("after the rebase the issue is in %s, want it left in %s", got, at.phase)
				}
				if got := returnCountsOf(t, pool, "LEGION-208"); got.Pass != 0 || len(got.BackwardMoves) != 0 {
					t.Fatalf("after the rebase the task counts %d passes and moves %v, want none",
						got.Pass, got.BackwardMoves)
				}
				// Before merging there is no merger to hold, and no stale step can run yet.
				var wantKinds []string
				if at.phase == phase.Merging {
					wantKinds = []string{"core_point", "core_point", "core_point", "step_record", "supervise", "role_message"}
					told := roleMessagesOf(t, pool, "LEGION-208")
					if len(told) != 1 || told[0].Role != roleToken(t, claim.RoleMerger) ||
						!strings.Contains(told[0].Body, "sjawhar/legion#42") || pr.Approval == nil || pr.Approval.MergerTold != "hold@rebased" {
						t.Fatalf("after the rebase in merging the role messages are %+v and approval %+v, want one hold of #42 at rebased sent to the merger", told, pr.Approval)
					}
				}
				if got := outboxKinds(t, pool); !slices.Equal(got, wantKinds) {
					t.Fatalf("after the rebase the outbox holds %v, want %v", got, wantKinds)
				}
				if at.phase != phase.Merging {
					return
				}
				places := todaysPlaces()
				stale := []int64{int64(places[claim.RoleTester]), int64(places[claim.RoleReviewer]), int64(places["acceptance"])}
				const why = newWorkWhy
				if task := taskOf(t, pool, engine, "LEGION-208"); !slices.Equal(task.Reruns, stale) || task.RerunWhy != why {
					t.Fatalf("after the rebase in merging the task owes %v for %q, want %v for %q", task.Reruns, task.RerunWhy, stale, why)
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

				deliverStart(t, pool, "LEGION-208", plan.DefaultTask, claim.RoleTester)
				mustTake(t, "the tester's pass of its rerun at the merged head", complete(t, pool, engine, "rerun-test", intake.HandoffComplete{Generation: 1,
					Issue: "LEGION-208", Role: claim.RoleTester, Claim: seededClaim(t, claim.RoleTester), Summary: "tested again", Verdict: "pass",
					Commit: "rebased", HandoffRecord: "test-2", HandoffVersion: 1}))
				if got, reruns := issuePhase(t, pool), taskOf(t, pool, engine, "LEGION-208").Reruns; got != phase.Merging || !slices.Equal(reruns, stale[1:]) {
					t.Fatalf("after the tester's pass of its rerun the issue is in %s with reruns %v, want merging with %v: the review's rerun has still to pass",
						got, reruns, stale[1:])
				}
				mustTake(t, "a GitHub review-request refresh at the merged head", applyFacts(t, pool, engine)("review-requests", intake.PullRequestReviewRequests{
					Repo: "sjawhar/legion", Number: 42, HeadSHA: "rebased"}))
				if got, reruns := issuePhase(t, pool), taskOf(t, pool, engine, "LEGION-208").Reruns; got != phase.Merging || !slices.Equal(reruns, stale[1:]) {
					t.Fatalf("after the review-request refresh the issue is in %s with reruns %v, want merging with %v until the reviewer completes", got, reruns, stale[1:])
				}
				report := mergeRerunCompletion(t, pool, engine, "LEGION-208", plan.DefaultTask, 42, "rebased")
				mustTake(t, "the reviewer's completion at the merged head", complete(t, pool, engine, "rerun-review", report))
				if got, reruns := issuePhase(t, pool), taskOf(t, pool, engine, "LEGION-208").Reruns; got != phase.Merging || !slices.Equal(reruns, stale[2:]) {
					t.Fatalf("after the reviewer's pass the issue is in %s with reruns %v, want merging with only the owner's acceptance %v", got, reruns, stale[2:])
				}
				signOff := rootsSignOff(t, pool, engine, "LEGION-208")
				signOff.Task = plan.DefaultTask
				mustTake(t, "the owner's new sign-off", applyFacts(t, pool, engine)("rerun-sign-off", signOff))
				if got, reruns := issuePhase(t, pool), taskOf(t, pool, engine, "LEGION-208").Reruns; got != phase.Verifying || len(reruns) != 0 {
					t.Fatalf("after the new sign-off the issue is in %s with reruns %v, want verifying with none: the sign-off takes the merge made at the rebased head",
						got, reruns)
				}
				if got := len(startsIn(t, pool, "LEGION-208", claim.RoleMerger, phase.Merging)); got != mergers {
					t.Fatalf("taking the merge made at the rebased head left %d merger starts, want %d: the merge was made, and no merger starts again", got, mergers)
				}
			})
		}
	}
}

// A later forward merge of main does not clear reruns owed for earlier new work.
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
				Base: "main", UpdatedAt: r.engine.Now(), Commits: &intake.HeadCommits{From: headOne, To: headTwo, NewWork: true}}))
			if got, task := recordedPR(t, r.pool, key).Approval, taskOf(t, r.pool, r.engine, key); got == nil || got.Yes || len(task.Reruns) != 0 ||
				issueAt(t, r.pool, key) != from {
				t.Fatalf("after the new commit in %s the approval is %+v, reruns %v, the issue in %s; want the approval no, no rerun and the issue left in %s",
					from, got, task.Reruns, issueAt(t, r.pool, key), from)
			}

			r.at(2 * time.Hour)
			r.walkTo(t, key, phase.Merging)
			entered := taskOf(t, r.pool, r.engine, key)
			places := todaysPlaces()
			stale := []int64{int64(places[claim.RoleTester]), int64(places[claim.RoleReviewer])}
			if from == phase.Retro {
				stale = append(stale, int64(places["acceptance"]))
			}
			if !slices.Equal(entered.Reruns, stale) {
				t.Fatalf("the task entered its merge owing reruns %v, want %v", entered.Reruns, stale)
			}
			if got := startsIn(t, r.pool, key, claim.RoleTester, phase.Testing); len(got) == 0 ||
				!strings.Contains(got[len(got)-1].Task, "Task "+plan.DefaultTask+" waits at its merge") {
				t.Fatalf("the tester's newest start after the entry = %+v, want one told the task waits at its merge and its step runs again", got)
			}
			if got := recordedPR(t, r.pool, key).Approval; got == nil || got.Yes || got.MergerTold != "hold@"+headTwo {
				t.Fatalf("the approval after the entry = %+v, want no and the merger told to hold at %s", got, headTwo)
			}

			r.at(3 * time.Hour)
			mustSpend(t, "the merger's forward merge of main", r.apply("forward-merge", intake.PullRequestSynchronized{Repo: repo, Number: 42, Before: headTwo,
				HeadSHA: headThree, Base: "main", UpdatedAt: r.engine.Now(), Commits: &intake.HeadCommits{From: headTwo, To: headThree, NewWork: false}}))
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
				t.Fatalf("after the tester's pass the task owes %v, want %v", task.Reruns, entered.Reruns[1:])
			}
			mustSpend(t, "GitHub's clean read of the merged head", r.apply("clean-head", intake.PullRequestMergeability{Repo: repo, Number: 42, Base: "main",
				HeadSHA: headThree, Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean, HeadChecks: record.HeadChecksConcluded,
				ReadAt: r.engine.Now()}))
			report := mergeRerunCompletion(t, r.pool, r.engine, key, plan.DefaultTask, 42, headThree)
			mustTake(t, "the reviewer's approval of the merged head", r.apply("rerun-approval", report))
			issueStandsIn(t, r.pool, key, phase.Merging)
			if from == phase.Retro {
				if got, task := recordedPR(t, r.pool, key).Approval, taskOf(t, r.pool, r.engine, key); got == nil || !got.Yes || got.Head != headThree ||
					got.MergerTold != "hold@"+headThree || !slices.Equal(task.Reruns, stale[2:]) {
					t.Fatalf("after the review's pass the approval is %+v with reruns %v, want yes at %s but the merger held for the owner's acceptance %v",
						got, task.Reruns, headThree, stale[2:])
				}
				signOff := rootsSignOff(t, r.pool, r.engine, key)
				signOff.Task = plan.DefaultTask
				mustTake(t, "the owner's new sign-off", r.apply("rerun-sign-off", signOff))
				issueStandsIn(t, r.pool, key, phase.Merging)
			}
			if got, task := recordedPR(t, r.pool, key).Approval, taskOf(t, r.pool, r.engine, key); got == nil || !got.Yes || got.Head != headThree ||
				got.MergerTold != "merge@"+headThree || len(task.Reruns) != 0 {
				t.Fatalf("after the stale steps passed the approval is %+v with reruns %v, want yes at %s, the merger told to merge it, and none owed",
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
