package workflow

import (
	"reflect"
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

// stepRunOf is the newest run of step position of key's task a as the record holds it (record.
// Store.LatestRun), the run whose claim works that step: a step's agent is the claim its run was
// started under, which the phases rows do not hold.
func stepRunOf(t *testing.T, pool *pgxpool.Pool, key string, position int) record.Run {
	t.Helper()
	var run record.Run
	var ran bool
	seedRecord(t, pool, func(tx pgx.Tx) (err error) {
		run, ran, err = record.NewStore().LatestRun(t.Context(), tx, key, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: position})
		return err
	})
	if !ran {
		t.Fatalf("%s holds no run of step %d of task a", key, position)
	}
	return run
}

// askedAtReview is LEGION-208 at the ordinary reviewer's step 2 of words, the steps of task a, each
// role of defined with the type it gives it (seedStepsPlanDefining), walked there from its gate, with
// the merge forward of its pull request #42 asked in reviewing through path R's first half
// (reviewedAtTheConflict) of the claim the run of step 1 was started under, the agent that did step
// 1 (record.MergeForward.Agent), and not landed. The owner's report ends its step 1; a step of a
// role the plan defines runs as step and ends by its verdict (Engine's handoff at phase.Step), so
// the owner reports that step's pass.
func askedAtReview(t *testing.T, defined map[string]plan.Type, words ...string) (*pgxpool.Pool, *Engine, record.Issue, record.PullRequest) {
	t.Helper()
	pool, engine, root := walkedToStepTwo(t, phase.Reviewing, defined, words...)
	agent := stepRunOf(t, pool, root.Key, 1).Claim
	reviewedAtTheConflict(t, pool, engine, root.Key, 2)
	pr := recordedPR(t, pool, root.Key)
	if asked := pr.MergeForward; asked.Agent != agent {
		t.Fatalf("%s's merge forward %+v was asked of %q, want the agent of step 1 %s: this case proves nothing", root.Key, asked, asked.Agent, agent)
	}
	return pool, engine, issueOf(t, pool, engine, root.Key), pr
}

// walkedToStepTwo is a root on the plan words, each role of defined with the type it gives it
// (seedStepsPlanDefining), walked from its gate to step 2, where it stands in at. Step 1 ends by
// the owner's report where the owner does it, with a pass where the plan defines its role, and by
// the implementer's readiness otherwise.
func walkedToStepTwo(t *testing.T, at phase.Phase, defined map[string]plan.Type, words ...string) (*pgxpool.Pool, *Engine, record.Issue) {
	t.Helper()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlanDefining(t, pool, root.Key, root.Generation, defined, words...)
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	if role, key, _ := strings.Cut(words[0], ":"); key == "owner" {
		owner := subArchitect(t, root.Key)
		report := ownerReportAt(t, pool, engine, root.Key, owner, claim.Role(role), 1, "implement-"+root.Key)
		if _, ok := defined[role]; ok {
			report.Verdict = "pass"
		}
		mustTake(t, "the owner's report of step 1", applyFacts(t, pool, engine)("owner-step-1", report))
	} else {
		move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
	}
	assertWalksAt(t, pool, engine, root.Key, at, stepPlace(2))
	return pool, engine, root
}

// Every end of a merge forward asked of the owner writes the owner's slot back to its own App, so
// no path leaves the slot on the implement App the ask gave it. One predicate says whether the ask
// is open (record.OwnerActsForMerge); the workflow asks it before and after each write of the
// pull request (ownerMergeWritten) and of the issue (ownerMergeIssueWritten), and a write after
// which it no longer holds is an end. On `implementer:owner reviewer` at the reviewer's step, with
// the ask open (askedAtReview), each end this test drives queues one supervise slot_credential of the
// owner's claim: the merge forward's landing; the move back into implementing, which clears the ask;
// the close of the pull request; its merge; the owner's stop of the task; the hold that a failed
// reviewer's claim leaves; and the issue's leave of the workflow. A new generation
// (Engine.ClearGeneration) is an end too, which TestAChildSetBackToTodoGivesItsOwnersSlotItsOwnAppBack
// drives. The linger of the tree and the daemon's delete of a pull request record whose name another
// issue holds (a rename collision) write nothing: every role of a tree that lingers is suspended,
// the rename pass deletes no record of an issue whose pod may still run, and the owner's next launch
// writes the App the record gives.
//
// The controls: on `implementer reviewer` the ask reached the implementer's own claim, so its
// landing and the close of the pull request queue no write of the owner's slot. Each case first
// checks that the ask is open, and that it is the owner's exactly where the first step is the
// owner's; after the end it checks that the ask it started with is no longer open. So a control
// that queues nothing shows an end that wrote nothing, not an end that did not happen.
func TestEveryEndOfAMergeForwardAskedOfTheOwnerGivesItsSlotItsOwnApp(t *testing.T) {
	t.Parallel()
	landing := func(t *testing.T, pool *pgxpool.Pool, engine *Engine, issue record.Issue) {
		pr := recordedPR(t, pool, issue.Key)
		applyRefusingNothing(t, pool, engine, intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", Base: "main",
			HeadSHA: "head-forward", Before: pr.HeadSHA, Sender: "legion-implementer[bot]"})
	}
	moveBack := func(t *testing.T, pool *pgxpool.Pool, engine *Engine, issue record.Issue) {
		move(t, pool, engine, issue.Key, TriggerReviewRejected, record.TaskPlace{}, record.PhaseRow{})
	}
	closed := func(t *testing.T, pool *pgxpool.Pool, engine *Engine, issue record.Issue) {
		applyRefusingNothing(t, pool, engine, intake.PullRequestClosed{Repo: "sjawhar/legion", Number: 42})
	}
	merged := func(t *testing.T, pool *pgxpool.Pool, engine *Engine, issue record.Issue) {
		applyRefusingNothing(t, pool, engine, intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge"})
	}
	stopped := func(t *testing.T, pool *pgxpool.Pool, engine *Engine, issue record.Issue) {
		if result := applyFacts(t, pool, engine)("stop", ownersStop(t, issue, "a")); result.Refusal != nil {
			t.Fatalf("the owner's stop was refused: %+v", result.Refusal)
		}
	}
	held := func(t *testing.T, pool *pgxpool.Pool, engine *Engine, issue record.Issue) {
		applyRefusingNothing(t, pool, engine, intake.ClaimFailed{Issue: issue.Key, Role: claim.RoleReviewer})
	}
	left := func(t *testing.T, pool *pgxpool.Pool, engine *Engine, issue record.Issue) {
		applyRefusingNothing(t, pool, engine, intake.DispatchIssue{Key: issue.Key, ResolvedRepo: "sjawhar/legion", Seq: 2, Type: "issue.updated",
			Status: "backlog", Title: "root", Rank: "U"})
	}
	for _, tc := range []struct {
		name   string
		steps  []string
		end    func(t *testing.T, pool *pgxpool.Pool, engine *Engine, issue record.Issue)
		queued int
	}{
		{name: "the landing", steps: []string{"implementer:owner", "reviewer"}, end: landing, queued: 1},
		{name: "a move back into implementing", steps: []string{"implementer:owner", "reviewer"}, end: moveBack, queued: 1},
		{name: "the pull request's close", steps: []string{"implementer:owner", "reviewer"}, end: closed, queued: 1},
		{name: "the pull request's merge", steps: []string{"implementer:owner", "reviewer"}, end: merged, queued: 1},
		{name: "the owner's stop of the task", steps: []string{"implementer:owner", "reviewer"}, end: stopped, queued: 1},
		{name: "a hold", steps: []string{"implementer:owner", "reviewer"}, end: held, queued: 1},
		{name: "the issue's leave", steps: []string{"implementer:owner", "reviewer"}, end: left, queued: 1},
		{name: "control: the landing of an ask of a fresh implementer", steps: []string{"implementer", "reviewer"}, end: landing},
		{name: "control: the close of an ask of a fresh implementer", steps: []string{"implementer", "reviewer"}, end: closed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, engine, issue, pr := askedAtReview(t, nil, tc.steps...)
			owner, err := record.OwnerClaim(issue)
			if err != nil {
				t.Fatal(err)
			}
			before := superviseRowsOf(t, pool, issue.Key, "slot_credential")
			if !issue.ActiveInWorkflow() || !pr.MergeForwardOpen() {
				t.Fatalf("%s before %s stands in %s with the pull request %+v, want an open ask: this case proves nothing", issue.Key, tc.name, issue.Phase, pr)
			}
			if owners := tc.steps[0] == "implementer:owner"; record.OwnerActsForMerge(issue, &pr, owner) != owners {
				t.Fatalf("%s before %s: the ask %+v is the owner's: %t, want %t: this case proves nothing", issue.Key, tc.name, pr.MergeForward, !owners, owners)
			}
			asked := *pr.MergeForward
			tc.end(t, pool, engine, issue)
			after, afterPR := issueOf(t, pool, engine, issue.Key), recordedPR(t, pool, issue.Key)
			if after.ActiveInWorkflow() && afterPR.MergeForwardOpen() && afterPR.MergeForward.Agent == asked.Agent && afterPR.MergeForward.Head == asked.Head {
				t.Fatalf("%s left the ask %+v open, want it ended: this case proves nothing", tc.name, afterPR.MergeForward)
			}
			rows := superviseRowsOf(t, pool, issue.Key, "slot_credential")
			if len(rows) != len(before)+tc.queued {
				t.Fatalf("%s queued the slot_credential rows %+v over %+v, want %d more", tc.name, rows, before, tc.queued)
			}
			assertOwnersSlotCredentials(t, rows[len(before):], issue)
		})
	}
}

// A hold ends a merge forward asked of the owner and writes the owner's slot back to its own App,
// but the pull request still holds the ask, so the hold's retry opens it again
// (record.OwnerActsForMerge): the owner's slot acts as the implementer once more, though the ask
// reached the owner before the hold (record.MergeForward.Told). On `implementer:owner reviewer` at
// the reviewer's step, with the ask open (askedAtReview) and its first messages delivered, the hold
// a failed reviewer's claim leaves and the architect's retry of it queue one merge-forward ask of
// the owner's claim at the head of the record's ask (askOwnerAgain). That ask's delivery has the
// runtime write the slot for the implement App and tells the owner only once the slot holds it (the
// daemon's ownerSlotActs); without it nothing writes the slot until its next refresh or launch.
//
// The controls: on `implementer reviewer` the ask went to the implementer's own claim, whose slot no
// hold writes, so the retry asks nothing again; the owner's first ask still queued at the retry is
// the one that writes the slot and tells the owner, so none is queued behind it; and a retry that
// asks nothing again of an ask that reached the owner fails the first row.
//
// The retry also starts the reviewer again, whose step the open ask holds, so in every case it
// queues exactly one hold of the reviewer's claim (holdStartedWorker, the rule of every start of a
// held phase's worker, the architect's retry among them). That hold is no ask of the owner's, and
// the test reads it apart from the asks. A row names no claim where the claim is its role's own
// (record.SuperviseClaimNamed), so the hold's claim is read as its reader reads it (claimReached).
//
// The ask asked again is the ask the record holds, built by the one builder every ask again uses
// (queueAsk, mergeForwardMessageOf): its role is the role the record's ask names
// (record.MergeForward.Role), the role of the task's implementation step, so on `coder:owner
// reviewer`, whose plan defines coder as a role of the type implementation, the ask is asked again
// as `coder`. The message holds a list of checks, so it is compared whole by reflect.DeepEqual.
func TestARetriedHoldAsksTheOwnerAgainForTheMergeForwardItsPullRequestHolds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		steps   []string
		defined map[string]plan.Type
		role    claim.Role
		told    bool
		queued  bool
		asked   int
	}{
		{name: "the owner's ask, told before the hold", steps: []string{"implementer:owner", "reviewer"}, told: true, asked: 1},
		{name: "the owner's ask, made of the role coder", steps: []string{"coder:owner", "reviewer"},
			defined: map[string]plan.Type{"coder": plan.TypeImplementation}, role: "coder", asked: 1},
		{name: "control: the ask of a fresh implementer", steps: []string{"implementer", "reviewer"}},
		{name: "control: the owner's ask still queued at the retry", steps: []string{"implementer:owner", "reviewer"}, queued: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, engine, issue, pr := askedAtReview(t, tc.defined, tc.steps...)
			owner := subArchitect(t, issue.Key)
			asked := *pr.MergeForward
			want := record.MergeForwardMessage{Role: claim.RoleImplementer, Claim: owner, Step: record.MergeForwardAsk, Head: asked.Head, Base: asked.Base,
				Phase: asked.Phase, Repo: pr.Repo, PullRequest: pr.Number, Why: asked.Why, Checks: asked.Checks}
			if tc.role != "" {
				want.Role = tc.role
			}
			if asked.Asked() != want.Role {
				t.Fatalf("the ask of %s names the role %s, want %s: this case proves nothing", issue.Key, asked.Asked(), want.Role)
			}
			if tc.queued {
				mergeForwardDelivered(t, pool, issue.Key, record.MergeForwardAsk)
			} else {
				mergeForwardDelivered(t, pool, issue.Key, "")
			}
			if tc.told {
				seedRecord(t, pool, func(tx pgx.Tx) error {
					return record.NewStore().MarkMergeForwardTold(t.Context(), tx, issue.Key, asked.Head, asked.Agent, record.OwnerTold{Launch: 1, Session: "ses"})
				})
				if told := recordedPR(t, pool, issue.Key).MergeForward; told == nil || told.Told == (record.OwnerTold{}) {
					t.Fatalf("the ask of %s after its mark = %+v, want it told: this case proves nothing", issue.Key, told)
				}
			}
			applyRefusingNothing(t, pool, engine, intake.ClaimFailed{Issue: issue.Key, Role: claim.RoleReviewer})
			if held := issueOf(t, pool, engine, issue.Key); held.Hold == nil {
				t.Fatalf("%s stands in %s after its reviewer's claim failed, want it held: this case proves nothing", issue.Key, held.Phase)
			}
			before := mergeForwardMessages(t, pool)
			applyRefusingNothing(t, pool, engine, intake.RetryOrEscalate{Issue: issue.Key, Decision: intake.RetryDecision, Reason: "try again"})
			retried := issueOf(t, pool, engine, issue.Key)
			if retried.Hold != nil || !record.InWorkflow(retried) {
				t.Fatalf("%s stands in %s after the retry, want it released from its hold: this case proves nothing", issue.Key, retried.Phase)
			}
			reopened := recordedPR(t, pool, issue.Key)
			if owns := record.OwnerActsForMerge(retried, &reopened, owner); owns != strings.HasSuffix(tc.steps[0], ":owner") {
				t.Fatalf("after the retry the owner's merge forward is open: %t, with the pull request's %+v: this case proves nothing", owns, reopened.MergeForward)
			}
			messages := mergeForwardMessages(t, pool)
			var asks, holds []record.MergeForwardMessage
			for _, message := range messages[len(before):] {
				if message.Step == record.MergeForwardHold {
					holds = append(holds, message)
				} else {
					asks = append(asks, message)
				}
			}
			if len(asks) != tc.asked {
				t.Fatalf("the retry queued the merge-forward messages %+v over %+v, want %d asks", asks, before, tc.asked)
			}
			for _, message := range asks {
				if !reflect.DeepEqual(message, want) {
					t.Fatalf("the retry queued the merge-forward message %+v, want the owner's ask %+v", message, want)
				}
			}
			reviewer := claim.Token(treeRoleToken(t, issue.Key, claim.RoleReviewer))
			if len(holds) != 1 || holds[0].Role != claim.RoleReviewer || claimReached(t, holds[0].Role, holds[0].Claim) != reviewer || holds[0].Head != asked.Head {
				t.Fatalf("the retry queued the holds %+v, want one of the restarted reviewer %s at %s", holds, reviewer, asked.Head)
			}
		})
	}
}
