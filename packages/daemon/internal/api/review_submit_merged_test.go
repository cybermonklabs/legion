package api

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// ownMergeSHA is the merge commit of LEGION-208's own pull request #42 when a person merges it
// to main under its review.
const ownMergeSHA = "e0e0000000000000000000000000000000000042"

// ownTask is the one task of LEGION-208's plan, the default task: it works the issue's own branch
// legion/LEGION-208, where #42 is (plan.TaskBranchInPlan). A task of another id works the branch of
// its id, on which #42 would be no task's.
const ownTask = plan.DefaultTask

// ownPullUnderReview drives LEGION-208, a root whose owner's plan is one task, ownTask, `implementer
// reviewer`, until the task's reviewer works its round on the task's own pull request #42 at
// headSHA: the plan is given, its first step starts, #42 opens on legion/LEGION-208 at headSHA, the
// implementer completes there, which moves the task to its reviewer's step, and the reviewer takes
// that start. It answers the harness, its engine, GitHub's stand-in and the reviewer.
func ownPullUnderReview(t *testing.T) (*harness, *workflow.Engine, *reviewGitHub, liveClaim) {
	t.Helper()
	const root = "LEGION-208"
	h, engine, github := newReviewHarness(t)
	seedIssueAt(t, h, root, phase.Admitted)
	h.handoffs.documents = map[string]string{planDoc: root}
	h.handoffs.approvals = map[string]dispatch.Approval{planDoc: {State: "none", LatestVersion: 1}}
	h.handoffs.plans = map[string]dispatch.DocumentVersion{}
	h.handoffs.givePlan(planDoc, 1, taskBlock(ownTask, "implementer reviewer"))
	architect := newLiveClaim(t, h, root, claim.RoleArchitect)
	if given := registerPlan(h, architect.grant(t), root, planDoc, 1); given.Code != http.StatusOK {
		t.Fatalf("the owner's plan = %d %s, want 200", given.Code, given.Body)
	}
	if err := store.TransactScoped(context.Background(), h.store.Pool(), "the test's fact", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		ctx = engine.OpenFact(ctx)
		issue, err := record.NewStore().Issue(ctx, tx, root)
		if err != nil {
			return err
		}
		if err := engine.StartFirstPhase(ctx, tx, *issue, nil); err != nil {
			return err
		}
		return engine.SettleFact(ctx, tx)
	}); err != nil {
		t.Fatalf("start the first step of %s: %v", root, err)
	}
	assertIssuePhase(t, h, phase.Implementing)
	implementer := newLiveClaim(t, h, root, claim.RoleImplementer)
	takeStart(t, h, implementer.token, root, claim.RoleImplementer)
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: root, Repo: "acme/widgets",
			Number: 42, Branch: "legion/" + root, Base: "main", HeadSHA: headSHA, CheckedHead: headSHA, Failing: []string{}})
	}); err != nil {
		t.Fatalf("record the pull request: %v", err)
	}
	completion(t, h.complete(completionOf(t, implementer, "implement", headSHA, 1)))
	assertIssuePhase(t, h, phase.Reviewing)
	reviewer := newLiveClaim(t, h, root, claim.RoleReviewer)
	takeStart(t, h, reviewer.token, root, claim.RoleReviewer)
	assertStands(t, plannedTasks(t, h, root), ownTask, record.TaskRunning, 2)
	return h, engine, github, reviewer
}

// mergeOwnPull is a person's merge of #42 to main at headSHA, applied while the task's review is
// open: the round stays open (needs_review), its step at the reviewer's.
func mergeOwnPull(t *testing.T, h *harness, engine *workflow.Engine) {
	t.Helper()
	applyEntryFact(t, h, engine, "merged-42", intake.PullRequestMerged{Repo: "acme/widgets", Number: 42, MergeSHA: ownMergeSHA,
		HeadSHA: headSHA, Base: "main", MergedAt: time.Now().UTC().Truncate(time.Second)})
	assertIssuePhase(t, h, phase.Reviewing)
	assertStands(t, plannedTasks(t, h, "LEGION-208"), ownTask, record.TaskRunning, 2)
}

// mergerStarts is how many starts of the merger the outbox holds for LEGION-208.
func mergerStarts(t *testing.T, h *harness) int {
	t.Helper()
	var starts int
	if err := h.store.Pool().QueryRow(context.Background(), `select count(*) from outbox
		where kind = 'supervise' and issue = 'LEGION-208' and payload->>'op' = 'start' and payload->>'role' = $1`,
		string(claim.RoleMerger)).Scan(&starts); err != nil {
		t.Fatalf("count the merger's starts on LEGION-208: %v", err)
	}
	return starts
}

// The stall INFRA-3570's S5 run found, decided: the task's own pull request #42 merges to main at
// headSHA while the task's review round is open, and the reviewer's approval at headSHA, the
// merged head, decides the round. The daemon posts it as the review App at that head, the approval
// moves the task to its merge step, and there the workflow core takes the person's merge as the
// task's own: the task stands done at its merge with #42 kept as its taken merge, the issue enters
// verifying, and no merger is started.
//
// The fault it catches is the stall at main: submit_review refuses the approval 409
// REVIEW_NO_PULL_REQUEST ("only an open pull request at a full head takes a review"), nothing
// decides the round, and the task stays at its reviewer's step with the issue in reviewing.
func TestAnApprovalAtTheMergedHeadOfItsOwnPullRequestMovesItsTaskToTheMergeItTakes(t *testing.T) {
	h, engine, github, reviewer := ownPullUnderReview(t)
	mergeOwnPull(t, h, engine)

	recorder := submitReview(h, map[string]any{"grantId": reviewer.grant(t), "event": "approve", "body": "Ship it.", "head": headSHA})
	if recorder.Code != http.StatusOK {
		t.Fatalf("the reviewer's approval at %s, the merged head of its own pull request #42 = %d %s, want 200: the round stalls with the task at its reviewer's step",
			headSHA, recorder.Code, recorder.Body)
	}
	if answer := submitted(t, recorder); answer.Head != headSHA || answer.ReviewID == 0 {
		t.Fatalf("the submission answered %+v, want a review id and head %s", answer, headSHA)
	}
	if creates := github.creates(); len(creates) != 1 || creates[0]["pull"] != "42" || creates[0]["commit_id"] != headSHA || creates[0]["event"] != "APPROVE" {
		t.Fatalf("GitHub was asked to create %+v, want one APPROVE of #42 at %s", creates, headSHA)
	}
	assertTookTheMerge(t, h)
}

// assertTookTheMerge holds the task of LEGION-208 done at its merge, the workflow core having taken
// the person's merge of #42 there as the task's own: the issue in verifying, no merger started, and
// #42 kept as the task's taken merge.
func assertTookTheMerge(t *testing.T, h *harness) {
	t.Helper()
	tasks := plannedTasks(t, h, "LEGION-208")
	if task := tasks[ownTask]; task.State != record.TaskDone || task.Place.Kind != record.PlaceMerge {
		t.Fatalf("the task is %s at %+v, want done at its merge, its merge taken", task.State, task.Place)
	}
	assertIssuePhase(t, h, phase.Verifying)
	if starts := mergerStarts(t, h); starts != 0 {
		t.Fatalf("the outbox holds %d starts of the merger, want none: the core takes the merge GitHub already made", starts)
	}
	var taken record.TakenMerge
	var held bool
	if err := store.TransactWith(context.Background(), h.store.Pool(), pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		taken, held, err = record.TakenMergeOf(ctx, tx, "LEGION-208", 1, ownTask)
		return err
	}); err != nil {
		t.Fatalf("read the taken merge of the task: %v", err)
	}
	if !held || !strings.EqualFold(taken.Repo, "acme/widgets") || taken.Number != 42 {
		t.Fatalf("the task's taken merge = %+v (held %v), want acme/widgets#42", taken, held)
	}
}

// mainFailureTells is how many times the workflow told reviewer, the claim of LEGION-208's
// reviewer, that the failure a review requested of its task's merged work is main's (the engine's
// tellOwnWorkOnMain).
func mainFailureTells(t *testing.T, h *harness, reviewer claim.Token) int {
	t.Helper()
	rows, err := h.store.Pool().Query(context.Background(), `select id, payload from outbox where issue = 'LEGION-208' and kind = $1 order by id`,
		string(record.OutboxKindCapPrompt))
	if err != nil {
		t.Fatalf("read the role messages of LEGION-208: %v", err)
	}
	defer rows.Close()
	told := 0
	for rows.Next() {
		var id int64
		var payload []byte
		if err := rows.Scan(&id, &payload); err != nil {
			t.Fatalf("read a role message of LEGION-208: %v", err)
		}
		decoded, err := record.DecodeOutboxPayload(record.OutboxRow{ID: id, Kind: record.OutboxKindCapPrompt, Issue: "LEGION-208", Payload: payload})
		if err != nil {
			t.Fatalf("decode role message %d of LEGION-208: %v", id, err)
		}
		if message := decoded.(record.CapPrompt); message.Claim == reviewer && strings.Contains(message.Body, "failure is main's") {
			told++
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the role messages of LEGION-208: %v", err)
	}
	return told
}

// A request for changes at the merged head of the task's own pull request reaches the workflow as
// any review does: the daemon posts it as the review App at that head and records it. The
// workflow then refuses it as it refuses every failure of work on main (LEGION 2026-12-17): merged
// work never returns, so the task's pass is unchanged and the task stays at its reviewer's step,
// and the reviewer is told once that the failure is main's, and to approve the pull request and
// pass the step. The reviewer's approval at the merged head then decides the round: the task moves
// to its merge, where the workflow core takes the person's merge as the task's own, with no merger.
//
// The fault it catches is the stall for a rejecting reviewer: submit_review refuses the request
// 409 REVIEW_NO_PULL_REQUEST, so the workflow never refuses it and never tells the reviewer what
// ends the round.
func TestARequestForChangesAtTheMergedHeadOfItsOwnPullRequestIsMainsFailureAndTheApprovalAfterItTakesTheMerge(t *testing.T) {
	h, engine, github, reviewer := ownPullUnderReview(t)
	mergeOwnPull(t, h, engine)
	pass := plannedTasks(t, h, "LEGION-208")[ownTask].Counts.Pass

	recorder := submitReview(h, map[string]any{"grantId": reviewer.grant(t), "event": "request_changes", "body": "The empty list is not covered.",
		"head": headSHA})
	if recorder.Code != http.StatusOK {
		t.Fatalf("the reviewer's request for changes at %s, the merged head of its own pull request #42 = %d %s, want 200: the workflow refuses it, not the route",
			headSHA, recorder.Code, recorder.Body)
	}
	answer := submitted(t, recorder)
	if creates := github.creates(); len(creates) != 1 || creates[0]["pull"] != "42" || creates[0]["commit_id"] != headSHA || creates[0]["event"] != "REQUEST_CHANGES" {
		t.Fatalf("GitHub was asked to create %+v, want one REQUEST_CHANGES of #42 at %s", creates, headSHA)
	}
	var recorded map[string][]record.SubmittedReview
	if err := store.TransactWith(context.Background(), h.store.Pool(), pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		recorded, err = record.NewStore().SubmittedReviewsOf(ctx, tx, []string{"LEGION-208"})
		return err
	}); err != nil {
		t.Fatalf("read the submitted reviews: %v", err)
	}
	if got := recorded["LEGION-208"]; len(got) != 1 || got[0].ReviewID != answer.ReviewID || got[0].Event != record.ReviewRequestChanges ||
		got[0].Head != headSHA || got[0].Claim != reviewer.token {
		t.Fatalf("the daemon recorded %+v, want review %d, the reviewer's request for changes at %s", got, answer.ReviewID, headSHA)
	}
	if told := mainFailureTells(t, h, reviewer.token); told != 1 {
		t.Fatalf("the reviewer was told %d times that the failure is main's, want once", told)
	}
	assertIssuePhase(t, h, phase.Reviewing)
	tasks := plannedTasks(t, h, "LEGION-208")
	assertStands(t, tasks, ownTask, record.TaskRunning, 2)
	if got := tasks[ownTask].Counts.Pass; got != pass {
		t.Fatalf("the task's pass = %d after the request for changes of its merged work, want %d: merged work never returns", got, pass)
	}

	submitted(t, submitReview(h, map[string]any{"grantId": reviewer.grant(t), "event": "approve", "body": "Main carries it.", "head": headSHA}))
	if creates := github.creates(); len(creates) != 2 || creates[1]["event"] != "APPROVE" || creates[1]["commit_id"] != headSHA {
		t.Fatalf("GitHub was asked to create %+v, want the APPROVE of #42 at %s after the request for changes", creates, headSHA)
	}
	if got := plannedTasks(t, h, "LEGION-208")[ownTask].Counts.Pass; got != pass {
		t.Fatalf("the task's pass = %d after the approval, want %d", got, pass)
	}
	assertTookTheMerge(t, h)
}

// Only the reviewer's approval or request for changes of its task's own pull request merged to
// main, at the merged head, takes a review of a pull request that is not open. Each other review
// of the task's own pull request is refused 409 REVIEW_NO_PULL_REQUEST as before, and nothing is
// posted: an approval of #42 closed unmerged, an approval that names a head other than the merged
// one, and a comment on the merged pull request.
func TestTheOtherReviewsOfAnOwnPullRequestThatIsNotOpenAreStillRefused(t *testing.T) {
	for _, tc := range []struct {
		name string
		end  func(t *testing.T, h *harness, engine *workflow.Engine)
		req  map[string]any
	}{
		{
			name: "an approval of the pull request closed unmerged",
			end: func(t *testing.T, h *harness, engine *workflow.Engine) {
				at := time.Now().UTC().Truncate(time.Second)
				applyEntryFact(t, h, engine, "closed-42", intake.PullRequestClosed{Repo: "acme/widgets", Number: 42, HeadSHA: headSHA, UpdatedAt: at, ClosedAt: at})
			},
			req: map[string]any{"event": "approve", "body": "Ship it.", "head": headSHA},
		},
		{
			name: "an approval naming a head other than the merged head",
			end:  mergeOwnPull,
			req:  map[string]any{"event": "approve", "body": "Ship it.", "head": otherHeadSHA},
		},
		{
			name: "a comment on the merged pull request",
			end:  mergeOwnPull,
			req:  map[string]any{"event": "comment", "body": "Noted.", "head": headSHA},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, engine, github, reviewer := ownPullUnderReview(t)
			tc.end(t, h, engine)
			tc.req["grantId"] = reviewer.grant(t)

			refused(t, submitReview(h, tc.req), http.StatusConflict, "REVIEW_NO_PULL_REQUEST")

			if creates := github.creates(); len(creates) != 0 {
				t.Fatalf("GitHub was asked to create %+v, want nothing posted", creates)
			}
		})
	}
}
