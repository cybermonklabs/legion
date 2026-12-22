package admit

import (
	"cmp"
	"slices"
	"strings"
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

// TestEntrySweepJudgesATechnicalReviewBeforeResending starts from the held reviewer an earlier
// release wrote (its technical handoff taken on entry 7, its claim failed with entry 7 given and
// served, no start queued) as the obsolete-holds migration leaves it: the task back in reviewing,
// one bare open step debt on the same entry. The review round, not the sweep, decides what that
// debt comes to: a round stuck on the reviewer resends that entry once with the reason it is stuck
// for; a round its decision ends moves and finishes the debt; an approval that waits on GitHub
// alone finishes it in place. A completion of an earlier round is no answer of this run's. A round
// that waits on what its reviewer does not give keeps the debt, which opens the entry sweep's gate
// until a sweep has judged it, and not after (OwesEntryWork): each later sweep would judge it again
// and send nothing.
func TestEntrySweepJudgesATechnicalReviewBeforeResending(t *testing.T) {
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
		// asked of the implementer. Either is a wait of the undecided round on another than its
		// reviewer (the engine's undecidedRoundWaits), which keeps the debt and sends nothing.
		deferredRead, mergeForward bool
		wantPhase                  phase.Phase
		// wantReason is the part of the round's stuck reason the resent entry names, "" where the
		// sweep sends the reviewer nothing.
		wantReason string
		// wantOpen is whether the reviewer's debt is still live after the sweep.
		wantOpen bool
	}{
		{name: "missing-verdict", wantPhase: phase.Reviewing, wantReason: "acme/widgets#42 with no review that decides it", wantOpen: true},
		{name: "approved-current-head", decision: "approved", person: true, wantPhase: phase.Accepting},
		{name: "changes-requested", decision: "changes_requested", wantPhase: phase.Implementing},
		{name: "approved-stale-head", decision: "approved", decided: earlier, completed: earlier, wantPhase: phase.Reviewing,
			wantReason: "which does not approve head " + head, wantOpen: true},
		{name: "person-approved-unread-head", decision: "approved", person: true, completed: earlier, wantPhase: phase.Reviewing,
			wantReason: "so it has not read the approved code", wantOpen: true},
		{name: "approved-awaits-mergeability", decision: "approved", person: true, waitingRead: true, wantPhase: phase.Reviewing},
		{name: "earlier-round-handoff", earlierRound: true, wantPhase: phase.Reviewing, wantOpen: true},
		{name: "undecided-awaits-deferred-read", deferredRead: true, wantPhase: phase.Reviewing, wantOpen: true},
		{name: "undecided-awaits-merge-forward", mergeForward: true, wantPhase: phase.Reviewing, wantOpen: true},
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
			// The handoff the reviewer gave is its work of this entry; no answer of the round
			// takes it back or rewrites it.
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
			gate := entrySweepGateOpens(t, pool, admission)
			applyUnsettled(t, pool, "entry-sweep", "technical-review-owe", intake.EntrySweep{}, engine, admission)
			if got := issue(t, pool, key); got.Phase != tc.wantPhase {
				t.Fatalf("the sweep left the review in %s (gate %t); want %s for verdict %q", got.Phase, gate, tc.wantPhase, tc.decision)
			}
			if open := liveDebt(); open != tc.wantOpen {
				t.Fatalf("after the sweep the reviewer's debt is live %t; want %t", open, tc.wantOpen)
			}
			if told := gateNotices(t, pool, key, "review-stuck"); len(told) != 0 {
				t.Fatalf("judging the owed entry told the architect of the round again: %+v", told)
			}
			starts := convergeStarts(t, pool, key)
			rows := slices.DeleteFunc(slices.Clone(starts), func(start convergeStart) bool { return start.role != role })
			if tc.wantReason == "" {
				if len(rows) != 0 {
					t.Fatalf("the sweep queued a reviewer start though the round needs no reviewer: %+v", rows)
				}
			} else {
				if !gate || len(rows) != 1 {
					t.Fatalf("the sweep queued %d reviewer starts for a round stuck on its reviewer (gate %t); want one", len(rows), gate)
				}
				var start record.SuperviseRequest
				if err := pool.QueryRow(ctx, `select payload from outbox where id = $1`, rows[0].id).Scan(&start); err != nil {
					t.Fatal(err)
				}
				gotClaim, err := start.ClaimOf("legion", key)
				want := record.ObligationRef{Kind: "step", Subject: subject, Episode: episode}
				if err != nil || gotClaim != token || start.Generation != generation || start.PlanTask != task || start.Role != role ||
					start.Entry != entry || !strings.Contains(start.Task, work) || !start.ResendEntry || start.OwedEffect != episode ||
					start.ObligationGeneration != generation || start.Obligation == nil || *start.Obligation != want {
					t.Fatalf("the sweep queued %+v on %s (%v); want the same review entry carrying %+v", start, gotClaim, err, want)
				}
				if !strings.Contains(start.Task, tc.wantReason) {
					t.Fatalf("the resent entry does not tell the reviewer why its round is stuck: task %q, want %q in it", start.Task, tc.wantReason)
				}
			}
			applyUnsettled(t, pool, "entry-sweep", "technical-review-owe-again", intake.EntrySweep{}, engine, admission)
			if got := convergeStarts(t, pool, key); !slices.Equal(got, starts) {
				t.Fatalf("another sweep changed the queued starts: before %+v, after %+v", starts, got)
			}
			if told := gateNotices(t, pool, key, "review-stuck"); len(told) != 0 {
				t.Fatalf("another sweep told the architect of the round: %+v", told)
			}
			if got, open := issue(t, pool, key), liveDebt(); got.Phase != tc.wantPhase || open != tc.wantOpen {
				t.Fatalf("another sweep moved the review to %s with its debt live %t; want %s and %t", got.Phase, open, tc.wantPhase, tc.wantOpen)
			}
			if got := handoff(); got != saved {
				t.Fatalf("the judgement changed the reviewer's handoff: before %s, after %s", saved, got)
			}
			if tc.wantPhase == phase.Reviewing {
				if after := entryRun(t, pool, key, role); after.Ref != run.Ref || after.Entry != run.Entry || after.Mark != record.RunOpen {
					t.Fatalf("the repair changed the original review run: before %+v, after %+v", run, after)
				}
				if tc.wantReason == "" {
					// The round that still stands owes the sweep nothing more: its debt was
					// finished, is no debt the round judges, or waits on what its reviewer does not
					// give, which the next pass judges again. A gate that counted the waiting debt
					// would apply a sweep a minute for as long as the round waits, each judging it
					// again and sending nothing. Before any pass judged it, the waiting debt opened
					// the gate.
					if waits := tc.deferredRead || tc.mergeForward; waits && !gate {
						t.Fatalf("before the first sweep the gate stood shut for the reviewer's debt no pass had judged; want it open")
					}
					if entrySweepGateOpens(t, pool, admission) {
						t.Fatalf("after the sweeps judged the round, the entry sweep's gate still opens with the reviewer's debt live %t; want it shut until a pass finds the round changed", tc.wantOpen)
					}
				}
			}
		})
	}
}
