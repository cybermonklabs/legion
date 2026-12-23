package admit

import (
	"cmp"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// TestEntrySweepSendsNothingForAReviewerWhoseCompletionStandsOnItsRun starts from the held
// reviewer an earlier release wrote (its technical handoff taken on entry 7, its claim failed with
// entry 7 given and served, no start queued) as the obsolete-holds migration leaves it: the task
// back in reviewing, one bare open step debt on the same entry. The reviewer's own completion
// stands on that run, so the debt has nothing to resend (workflowcore.StepEntryRepair's
// NoLegacySend): the entry sweep's gate does not open for it, and the sweep sends the reviewer
// nothing, judges no review round, moves no phase and finishes no debt, whatever the reviewer's
// row decides and whatever the round waits on. The review round is settled by the facts that
// change it, as on main.
func TestEntrySweepSendsNothingForAReviewerWhoseCompletionStandsOnItsRun(t *testing.T) {
	t.Parallel()
	const head, earlier = "review-head", "earlier-head"
	for _, tc := range []struct {
		name string
		// decision is the verdict the reviewer's row holds, "" for none; decided is the head it
		// decides and completed the head the reviewer completed at, the pull request's head
		// where "".
		decision, decided, completed string
		person                       bool
		// waitingRead leaves GitHub's answer whether the head merges unread.
		waitingRead bool
		// earlierRound has the reviewer's completion stand from before this run was raised.
		earlierRound bool
		// deferredRead has the reviewer's completion defer the round's notice to a read of GitHub
		// at the pull request's head; mergeForward has the head conflict, with its merge forward
		// asked of the implementer.
		deferredRead, mergeForward bool
	}{
		{name: "missing-verdict"},
		{name: "approved-current-head", decision: "approved", person: true},
		{name: "changes-requested", decision: "changes_requested"},
		{name: "approved-stale-head", decision: "approved", decided: earlier, completed: earlier},
		{name: "person-approved-unread-head", decision: "approved", person: true, completed: earlier},
		{name: "approved-awaits-mergeability", decision: "approved", person: true, waitingRead: true},
		{name: "earlier-round-handoff", earlierRound: true},
		{name: "undecided-awaits-deferred-read", deferredRead: true},
		{name: "undecided-awaits-merge-forward", mergeForward: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool := migratedPool(t)
			const key, task = "LEGION-886", "default"
			const generation, place, entry, episode = 1, 4, 7, 19
			const subject = key + "/default/4/reviewer/7"
			const role = claim.RoleReviewer
			const work = "Review this task's recorded head."
			records := record.NewStore()
			seedSlottedInPhase(t, pool, testProject, key, "U", phase.Reviewing, nil)
			requested := 0
			pr := record.PullRequest{Issue: key, Repo: "acme/widgets", Number: 42, Branch: claim.IssueBranch(key),
				HeadSHA: head, CheckedHead: head, State: record.PullRequestOpen, Base: "main", Generation: generation,
				Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateClean,
				ReviewsRequested: &requested, HeadChecks: record.HeadChecksConcluded, StateReadAt: fixedNow, EvidenceReadAt: fixedNow}
			if tc.waitingRead {
				pr.Mergeability, pr.MergeState = record.MergeabilityUnknown, ""
			}
			if tc.mergeForward {
				pr.ConflictingHead = head
				pr.MergeForward = &record.MergeForward{Head: head, Base: "main", Role: claim.RoleImplementer, Phase: phase.Reviewing,
					Why: record.ConflictMergeNext, AskedAt: fixedNow}
			}
			inTx(t, pool, func(tx pgx.Tx) {
				if err := records.PutPullRequest(ctx, tx, pr); err != nil {
					t.Fatal(err)
				}
			})
			token := putWorkerClaim(t, pool, key, key, role, generation, supervise.StateFailed, "")
			execSweepFixture(t, pool, `update claims set given_entry = $2, served_entry = $2 where token = $1`, token, int64(entry))
			raised, completedAt := fixedNow.Add(-time.Minute), fixedNow
			if tc.earlierRound {
				completedAt = raised.Add(-time.Minute)
			}
			row := record.PhaseRow{Issue: key, Role: role, Claim: token, StepTask: task, StepPlace: place,
				HandoffCommit: cmp.Or(tc.completed, head), HandoffRecord: "technical-review", HandoffVersion: 1,
				HandoffSession: "ses_worker", CompletedAt: completedAt}
			if tc.decision != "" {
				decided := cmp.Or(tc.decided, head)
				row.Decision = &record.ReviewDecision{State: tc.decision, Head: decided, Person: tc.person}
				row.ReviewedHead = decided
			}
			if tc.deferredRead {
				row.Decision = &record.ReviewDecision{DeferredStuck: &record.DeferredReviewStuck{Repo: pr.Repo, Number: pr.Number,
					Head: head, HandoffRecord: row.HandoffRecord, HandoffVersion: row.HandoffVersion}}
			}
			seedStandingEntry(t, pool, row, entry, work, raised)
			run := entryRun(t, pool, key, role)
			if run.Ref.Position() != place || run.Ref.Task().String() != task || run.Ref.Generation() != generation ||
				run.Claim != token || run.Entry.Entry != entry || run.Mark != record.RunOpen || !run.PullRequest.Names(pr.Repo, pr.Number) {
				t.Fatalf("precondition: have %+v, want the current open reviewer entry %d of %s at its exact pull request", run, entry, task)
			}
			seedOpenStepObligation(t, pool, run, subject, episode)
			if got := convergeStarts(t, pool, key); len(got) != 0 {
				t.Fatalf("precondition: no start is pending, got %+v", got)
			}
			liveDebt := func() bool {
				t.Helper()
				var open bool
				if err := pool.QueryRow(ctx, `select exists(select 1 from core_live_obligations
					where core='workflow' and project=$1 and issue=$2 and subject=$3 and episode=$4)`,
					testProject, key, subject, int64(episode)).Scan(&open); err != nil {
					t.Fatal(err)
				}
				return open
			}
			// The handoff the reviewer gave is its work of this entry; no sweep takes it back or
			// rewrites it.
			handoff := func() string {
				t.Helper()
				var got string
				if err := pool.QueryRow(ctx, `select concat_ws('|', handoff_commit, handoff_record, handoff_version,
						handoff_session, completed_at)
					from phases where (issue, step_task, step_place, role, claim) = ($1, $2, $3, $4, $5)`,
					key, task, place, role, token).Scan(&got); err != nil {
					t.Fatalf("read the reviewer's handoff: %v", err)
				}
				return got
			}
			saved := handoff()

			engine := workflow.New(records, workflow.Config{Project: testProject, Repositories: testRepositories,
				Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
			admission := New(records, engine, 1, testProject, nil)
			if entrySweepGateOpens(t, pool, admission) {
				t.Fatalf("before the sweep the entry sweep's gate opens for the reviewer's debt; want it shut: the debt has nothing to resend")
			}
			for _, sweep := range []string{"technical-review-owe", "technical-review-owe-again"} {
				applyUnsettled(t, pool, "entry-sweep", sweep, intake.EntrySweep{}, engine, admission)
				if got := issue(t, pool, key); got.Phase != phase.Reviewing {
					t.Fatalf("%s moved the review to %s for verdict %q; want it left in reviewing", sweep, got.Phase, tc.decision)
				}
				if !liveDebt() {
					t.Fatalf("%s finished the reviewer's debt; want it left live", sweep)
				}
				reviewerStarts := slices.DeleteFunc(convergeStarts(t, pool, key), func(start convergeStart) bool { return start.role != role })
				if len(reviewerStarts) != 0 {
					t.Fatalf("%s queued %+v; want no reviewer start for a reviewer whose completion stands on its run", sweep, reviewerStarts)
				}
				if told := gateNotices(t, pool, key, "review-stuck"); len(told) != 0 {
					t.Fatalf("%s told the architect of the round: %+v", sweep, told)
				}
				if got := handoff(); got != saved {
					t.Fatalf("%s changed the reviewer's handoff: before %s, after %s", sweep, saved, got)
				}
				if after := entryRun(t, pool, key, role); after.Ref != run.Ref || after.Entry != run.Entry || after.Mark != record.RunOpen {
					t.Fatalf("%s changed the original review run: before %+v, after %+v", sweep, run, after)
				}
			}
			if entrySweepGateOpens(t, pool, admission) {
				t.Fatalf("after the sweeps the entry sweep's gate opens for the reviewer's debt; want it shut")
			}
		})
	}
}
