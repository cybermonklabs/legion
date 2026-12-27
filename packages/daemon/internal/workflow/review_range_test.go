package workflow

import (
	"context"
	"reflect"
	"strconv"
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

func reviewerRow(t *testing.T, pool *pgxpool.Pool) record.PhaseRow {
	t.Helper()
	return roleRow(t, pool, claim.RoleReviewer)
}

func roleRow(t *testing.T, pool *pgxpool.Pool, role claim.Role) record.PhaseRow {
	t.Helper()
	row := phaseRowOf(t, pool, role)
	if row.Role != role {
		t.Fatalf("LEGION-208 holds no %s's row", role)
	}
	return row
}

func reviewerEntry(t *testing.T, pool *pgxpool.Pool) record.Run {
	t.Helper()
	return entryOf(t, pool, "LEGION-208", claim.RoleReviewer)
}

var reviewTestedAt = time.Date(2026, 9, 23, 0, 0, 5, 0, time.UTC)

func reviewAt(t *testing.T, pool *pgxpool.Pool, id int64, state, head string, at time.Time) intake.PullRequestReview {
	t.Helper()
	return intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: id, State: state, CommitID: head,
		Author: testReviewApp, Body: "the review", Submitted: roundSubmitted(t, pool, reviewClaim, head), SubmittedAt: at}
}

func backToReviewing(t *testing.T, pool *pgxpool.Pool, engine *Engine, round int) {
	t.Helper()
	n := strconv.Itoa(round)
	complete(t, pool, engine, "implementer-"+n, intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: wakeTokenOf(t, "LEGION-208", claim.RoleImplementer),
		Summary: "fixed", Commit: "round-" + n, HandoffRecord: "implement-" + n, HandoffVersion: round})
	complete(t, pool, engine, "tester-"+n, intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleTester, Claim: wakeTokenOf(t, "LEGION-208", claim.RoleTester),
		Summary: "tested", Verdict: "pass", HandoffRecord: "test-" + n, HandoffVersion: round})
}

func anEarlierReviewRead(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	row := reviewerRow(t, pool)
	row.ReviewedHead = headEarlier
	seedPhase(t, pool, row)
}

func decidedAtHeadOne(t *testing.T, pool *pgxpool.Pool, engine *Engine, state string) {
	t.Helper()
	if got := reviewerRow(t, pool).ReviewedHead; got != headOne {
		t.Fatalf("the reviewer's row reads the reviewed commit %q, want %s, the head its %s review's record names", got, headOne, state)
	}
	if state != "changes_requested" {
		return
	}
	backToReviewing(t, pool, engine, 2)
	task := reviewerEntry(t, pool).Entry.Task
	readsReviewingTask(t, "round 2", task, 2)
	if !strings.Contains(task, reviewedPartOf(headOne)) || strings.Contains(task, headEarlier) {
		t.Fatalf("round 2's task = %q, want it to name %s, the commit round 1's review read, and not %s", task, headOne, headEarlier)
	}
}

type undecidingReview struct {
	name             string
	state            string
	recordedHead     string
	outsideReviewing bool
}

func reviewsThatDecideNothing(head string) []undecidingReview {
	return []undecidingReview{
		{name: "a comment", state: "commented", recordedHead: head},
		{name: "a review its recorded head refuses", state: "changes_requested", recordedHead: headEarlier},
		{name: "a review outside reviewing", state: "approved", recordedHead: head, outsideReviewing: true},
	}
}

func (u undecidingReview) review(t *testing.T, pool *pgxpool.Pool, id int64, head string, at time.Time) intake.PullRequestReview {
	t.Helper()
	review := reviewAt(t, pool, id, u.state, head, at)
	review.Submitted = roundSubmitted(t, pool, reviewClaim, u.recordedHead)
	return review
}

func TestAReviewThatDecidesNothingRecordsNoCommit(t *testing.T) {
	t.Parallel()
	for _, tc := range reviewsThatDecideNothing(headOne) {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedReviewOf(t, pool, headOne, "green")
			if tc.outsideReviewing {
				standsIn(t, pool, phase.Testing, "testing")
			}
			apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))
			apply("review", tc.review(t, pool, 1, headOne, reviewTestedAt))
			row := reviewerRow(t, pool)
			if row.Decision != nil && row.Decision.State != "" {
				t.Fatalf("the reviewer's row holds the decision %+v, want none: the review decides nothing", row.Decision)
			}
			if row.ReviewedHead != "" {
				t.Fatalf("the reviewer's row reads the reviewed commit %q, want none: the review decided nothing", row.ReviewedHead)
			}
		})
	}
}

func TestAReviewThatDecidesNothingKeepsTheCommitAnEarlierReviewRecorded(t *testing.T) {
	t.Parallel()
	for _, tc := range reviewsThatDecideNothing(headTwo) {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedReviewOf(t, pool, headOne, "green")
			engine := testEngine(config.DesignGateRootIssues, nil)
			apply := applyFacts(t, pool, engine)
			observeAndContinueReview(t, pool, engine, "request-changes", reviewAt(t, pool, 1, "changes_requested", headOne, reviewTestedAt))
			mergesForward(t, pool, engine, headOne, headTwo, reviewTestedAt.Add(time.Hour))
			backToReviewing(t, pool, engine, 2)
			if got := issuePhase(t, pool); got != phase.Reviewing {
				t.Fatalf("after the tester passed round 2 the issue is in %s, want reviewing", got)
			}
			if got := reviewerRow(t, pool).ReviewedHead; got != headOne {
				t.Fatalf("round 2's reviewer row reads the reviewed commit %q, want %s, the head round 1's review read", got, headOne)
			}
			if tc.outsideReviewing {
				standsIn(t, pool, phase.Testing, "testing")
			}
			apply("review", tc.review(t, pool, 2, headTwo, reviewTestedAt.Add(2*time.Hour)))
			row := reviewerRow(t, pool)
			if row.Decision != nil && row.Decision.State != "" {
				t.Fatalf("the reviewer's row holds the decision %+v, want none: the review decides nothing", row.Decision)
			}
			if row.ReviewedHead != headOne {
				t.Fatalf("the reviewer's row reads the reviewed commit %q, want %s, the one round 1's review recorded: the review decided nothing",
					row.ReviewedHead, headOne)
			}
		})
	}
}

func TestAPersonsReviewDoesNotMoveTheReviewersCommit(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedReviewOf(t, pool, headOne, "green")
	engine := testEngine(config.DesignGateRootIssues, nil)
	observeAndContinueReview(t, pool, engine, "reviewer-requests-changes", reviewAt(t, pool, 1, "changes_requested", headOne, reviewTestedAt))
	backToReviewing(t, pool, engine, 2)
	if got := issuePhase(t, pool); got != phase.Reviewing {
		t.Fatalf("after the tester passed round 2 the issue is in %s, want reviewing", got)
	}

	person := intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 2, State: "changes_requested", CommitID: headTwo,
		Author: "a-writer", AuthorCanWrite: true, Body: "rename it", SubmittedAt: time.Date(2026, 9, 23, 1, 0, 0, 0, time.UTC)}
	observeReviewWithoutMoving(t, pool, engine, "person-requests-changes", person)
	retained := reviewerRow(t, pool)
	retained.Decision = &record.ReviewDecision{State: person.State, Head: person.CommitID, Body: person.Body, ReviewID: person.ID, Person: true}
	seedPhase(t, pool, retained)
	move(t, pool, engine, "LEGION-208", TriggerReviewRejected, record.TaskPlace{}, retained)
	if got := issuePhase(t, pool); got != phase.Implementing {
		t.Fatalf("after the person's request for changes the issue is in %s, want implementing", got)
	}
	row := reviewerRow(t, pool)
	if row.Decision == nil || row.Decision.State != "changes_requested" || row.Decision.Head != headTwo || row.Decision.Body != "rename it" {
		t.Fatalf("round 2's decision = %+v, want the person's request for changes at %s", row.Decision, headTwo)
	}
	if row.ReviewedHead != headOne {
		t.Fatalf("the reviewer's row reads the reviewed commit %q, want %s: the person's review is no review the reviewer read", row.ReviewedHead, headOne)
	}

	backToReviewing(t, pool, engine, 3)
	if got := issuePhase(t, pool); got != phase.Reviewing {
		t.Fatalf("after the tester passed round 3 the issue is in %s, want reviewing", got)
	}
	third := reviewerEntry(t, pool)
	readsReviewingTask(t, "round 3", third.Entry.Task, 3)
	if !strings.Contains(third.Entry.Task, reviewedPartOf(headOne)) {
		t.Fatalf("round 3's task = %q, want it to name %s, the commit the reviewer's own last review read, and not the person's %s",
			third.Entry.Task, headOne, headTwo)
	}
}

func reviewedPartOf(head string) string {
	return " " + reviewround.CommitLabel + ": " + head + "."
}

func handoffPartOf(t *testing.T, issue, word string, version int) string {
	t.Helper()
	var writer claim.Role
	for _, p := range phase.All {
		if written, role, ok := phase.Handoff(p); ok && written == word {
			writer = role
		}
	}
	if writer == "" {
		t.Fatalf("no phase ends with a %s handoff", word)
	}
	lines, _, ok := strings.Cut(handoffSentence(t), "{report}")
	if !ok {
		t.Fatalf("%s names no {report}", handoffLineExtract)
	}
	filled := strings.NewReplacer("{word}", word, "{version}", strconv.Itoa(version), "{issue}", issue, "{role}", string(writer), "{session}", "")
	return " " + filled.Replace(lines)
}

func endsNamingNoCommit(task string, entry int64) bool {
	return strings.HasSuffix(task, reviewedPartOf("none")) && strings.Count(task, reviewround.CommitLabel) == 1
}

func readsReviewingTask(t *testing.T, round, task string, version int) {
	t.Helper()
	if !strings.Contains(task, " Phase: reviewing.") || !strings.Contains(task, handoffPartOf(t, "LEGION-208", "test", version)) {
		t.Fatalf("%s's task = %q, want the reviewing task the tester's handoff version %d started", round, task, version)
	}
}

func reviewRoundOne(t *testing.T) (*pgxpool.Pool, *Engine, func(string, intake.Fact) intake.Result) {
	t.Helper()
	pool := migratedPool(t)
	seedReviewOf(t, pool, headOne, "green")
	standsIn(t, pool, phase.Testing, "testing")
	engine, apply := entersRoundOne(t, pool)
	return pool, engine, apply
}

func entersRoundOne(t *testing.T, pool *pgxpool.Pool) (*Engine, func(string, intake.Fact) intake.Result) {
	t.Helper()
	engine := testEngine(config.DesignGateRootIssues, nil)
	apply := applyFacts(t, pool, engine)
	complete(t, pool, engine, "round-one-tester", intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleTester, Claim: wakeTokenOf(t, "LEGION-208", claim.RoleTester),
		Summary: "tested", Verdict: "pass", HandoffRecord: "test-1", HandoffVersion: 1})
	if got := issuePhase(t, pool); got != phase.Reviewing {
		t.Fatalf("after the tester passed round 1 the issue is in %s, want reviewing", got)
	}
	return engine, apply
}

func observeAndContinueReview(t *testing.T, pool *pgxpool.Pool, engine *Engine, id string, fact intake.PullRequestReview) {
	t.Helper()
	observeReviewWithoutMoving(t, pool, engine, id, fact)
	continueWithRetainedReview(t, pool, engine, record.ReviewDecision{
		State: fact.State, Head: fact.CommitID, Body: fact.Body, ReviewID: fact.ID,
	})
}

func observeReviewWithoutMoving(t *testing.T, pool *pgxpool.Pool, engine *Engine, id string, fact intake.PullRequestReview) {
	t.Helper()
	before := reviewerRow(t, pool)
	mustTake(t, "the GitHub review observation", applyFacts(t, pool, engine)(id, fact))
	pr := storedPullRequest(t, pool, fact.Repo, fact.Number)
	if pr == nil || pr.ReviewSeen.ID != fact.ID {
		t.Fatalf("review %d was not recorded: %+v", fact.ID, pr)
	}
	if row := reviewerRow(t, pool); !reflect.DeepEqual(row, before) || issuePhase(t, pool) != phase.Reviewing {
		t.Fatalf("review %d changed the pending round without a retained decision: %+v", fact.ID, row)
	}
}

func reviewedTwice(t *testing.T, pool *pgxpool.Pool, engine *Engine) {
	t.Helper()
	observeAndContinueReview(t, pool, engine, "request-changes", reviewAt(t, pool, 1, "changes_requested", headOne, reviewTestedAt))
	backToReviewing(t, pool, engine, 2)
	if got := issuePhase(t, pool); got != phase.Reviewing {
		t.Fatalf("after the tester passed round 2 the issue is in %s, want reviewing", got)
	}
	if got := reviewerRow(t, pool).ReviewedHead; got != headOne {
		t.Fatalf("round 2's reviewer row reads the reviewed commit %q, want %s", got, headOne)
	}
}

func reviewRoundTwo(t *testing.T) (*pgxpool.Pool, *Engine, func(string, intake.Fact) intake.Result) {
	t.Helper()
	pool, engine, apply := reviewRoundOne(t)
	reviewedTwice(t, pool, engine)
	return pool, engine, apply
}

func outboxRan(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), "delete from outbox where kind = 'supervise'"); err != nil {
		t.Fatalf("run the outbox's supervise rows: %v", err)
	}
}

func onlyReviewerStart(t *testing.T, pool *pgxpool.Pool) record.SuperviseRequest {
	t.Helper()
	var starts []record.SuperviseRequest
	for _, start := range superviseRowsOf(t, pool, "LEGION-208", "start") {
		if start.Role == claim.RoleReviewer {
			starts = append(starts, start)
		}
	}
	if len(starts) != 1 {
		t.Fatalf("the outbox holds the reviewer starts %+v, want one", starts)
	}
	return starts[0]
}

func TestALaterReviewRoundIsToldTheCommitTheReviewBeforeItRead(t *testing.T) {
	t.Parallel()
	pool, engine, _ := reviewRoundOne(t)
	first := reviewerEntry(t, pool)
	readsReviewingTask(t, "round 1", first.Entry.Task, 1)
	if !endsNamingNoCommit(first.Entry.Task, first.Entry.Entry) {
		t.Fatalf("round 1's task = %q, want it to end naming no reviewed commit, `none`, then its entry: no review came before it", first.Entry.Task)
	}

	reviewedTwice(t, pool, engine)
	second := reviewerEntry(t, pool)
	if second.Entry.Entry <= first.Entry.Entry {
		t.Fatalf("round 2's reviewer run is on entry %d, want one above round 1's %d: round 2 started", second.Entry.Entry, first.Entry.Entry)
	}
	readsReviewingTask(t, "round 2", second.Entry.Task, 2)
	if want := reviewedPartOf(headOne); !strings.HasSuffix(second.Entry.Task, want) {
		t.Fatalf("round 2's task = %q, want it to end with %q", second.Entry.Task, want)
	}

	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
		run := entryOf(t, pool, "LEGION-208", role)
		if run.Entry.Task == "" || !strings.Contains(run.Entry.Task, " Phase: ") {
			t.Fatalf("the %s's run holds the task %q, want the task round 2 started it with", role, run.Entry.Task)
		}
		if strings.Contains(run.Entry.Task, reviewround.CommitLabel) {
			t.Fatalf("the %s's task = %q, want no reviewed commit: of Legion's roles only the reviewer is told one", role, run.Entry.Task)
		}
	}
	for _, start := range superviseRowsOf(t, pool, "LEGION-208", "start") {
		if start.Role != claim.RoleReviewer && strings.Contains(start.Task, reviewround.CommitLabel) {
			t.Fatalf("the %s's start carries %q, want no reviewed commit", start.Role, start.Task)
		}
	}
}

func TestALaterRoundNamesTheCommitOfTheReviewersNewestDecidingReview(t *testing.T) {
	t.Parallel()
	pool, engine, _ := reviewRoundOne(t)
	observeAndContinueReview(t, pool, engine, "request-changes-1", reviewAt(t, pool, 1, "changes_requested", headOne, reviewTestedAt))
	if got := issuePhase(t, pool); got != phase.Implementing {
		t.Fatalf("after round 1's request for changes the issue is in %s, want implementing", got)
	}
	mergesForward(t, pool, engine, headOne, headTwo, reviewTestedAt.Add(time.Hour))
	if got := recordedHead(t, pool); got != headTwo {
		t.Fatalf("after the implementer's push the record holds the head %s, want %s", got, headTwo)
	}
	backToReviewing(t, pool, engine, 2)
	second := reviewerEntry(t, pool).Entry.Task
	readsReviewingTask(t, "round 2", second, 2)
	if !strings.Contains(second, reviewedPartOf(headOne)) {
		t.Fatalf("round 2's task = %q, want it to name %s, the commit round 1's review read", second, headOne)
	}

	observeAndContinueReview(t, pool, engine, "request-changes-2", reviewAt(t, pool, 2, "changes_requested", headTwo, reviewTestedAt.Add(2*time.Hour)))
	if got := issuePhase(t, pool); got != phase.Implementing {
		t.Fatalf("after round 2's request for changes the issue is in %s, want implementing", got)
	}
	if got := reviewerRow(t, pool).ReviewedHead; got != headTwo {
		t.Fatalf("after round 2's review the reviewer's row reads the reviewed commit %q, want %s, the head that newer review read", got, headTwo)
	}
	backToReviewing(t, pool, engine, 3)
	third := reviewerEntry(t, pool).Entry.Task
	readsReviewingTask(t, "round 3", third, 3)
	if !strings.Contains(third, reviewedPartOf(headTwo)) || strings.Contains(third, headOne) {
		t.Fatalf("round 3's task = %q, want it to name %s, the commit round 2's review read, and not round 1's %s", third, headTwo, headOne)
	}
}

func TestALaterRoundNamesTheHeadTheReviewsFooterNamesAndNotItsCommitID(t *testing.T) {
	t.Parallel()
	pool, engine, _ := reviewRoundOne(t)
	review := reviewAt(t, pool, 1, "changes_requested", headOne, reviewTestedAt)
	review.CommitID = headTwo
	observeReviewWithoutMoving(t, pool, engine, "request-changes", review)
	if recorded := submission(review).Head; recorded != headOne {
		t.Fatalf("the imported review provenance records %s, want the submitted head %s", recorded, headOne)
	}
	continueWithRetainedReview(t, pool, engine, record.ReviewDecision{
		State: review.State, Head: headOne, Body: review.Body, ReviewID: review.ID,
	})
	if got := issuePhase(t, pool); got != phase.Implementing {
		t.Fatalf("after round 1's request for changes the issue is in %s, want implementing", got)
	}
	backToReviewing(t, pool, engine, 2)
	second := reviewerEntry(t, pool).Entry.Task
	readsReviewingTask(t, "round 2", second, 2)
	if !strings.Contains(second, reviewedPartOf(headOne)) || strings.Contains(second, headTwo) {
		t.Fatalf("round 2's task = %q, want it to name %s, the head round 1's footer names, and not %s, its commit_id", second, headOne, headTwo)
	}
}

// If this test fails because it is brittle, delete it.
func TestTheReviewedCommitSurvivesEachWayBackIntoReviewing(t *testing.T) {
	t.Parallel()
	t.Run("the architect's move back after an approval", func(t *testing.T) {
		pool, engine, apply := reviewRoundOne(t)
		observeAndContinueReview(t, pool, engine, "approve", reviewAt(t, pool, 1, "approved", headOne, reviewTestedAt))
		if got := issuePhase(t, pool); got != phase.Accepting {
			t.Fatalf("after the approval the issue is in %s, want accepting", got)
		}
		if result := apply("move-back", rootsMoveBack(t, pool, engine, "LEGION-208", phase.Implementing, "the API needs another shape")); result.Refusal != nil {
			t.Fatalf("the architect's move back was refused: %+v", result.Refusal)
		}
		backToReviewing(t, pool, engine, 2)
		task := reviewerEntry(t, pool).Entry.Task
		readsReviewingTask(t, "round 2", task, 2)
		if !strings.Contains(task, reviewedPartOf(headOne)) {
			t.Fatalf("round 2's task = %q, want it to name %s, the commit the approval read", task, headOne)
		}
	})
	t.Run("the reviewer's own move back from a round that decided nothing", func(t *testing.T) {
		pool, engine, apply := reviewRoundTwo(t)
		if result := apply("move-back", intake.BackwardMove{Issue: "LEGION-208", Requester: claim.RoleReviewer, To: phase.Implementing,
			Reason: "the change needs the migration first"}); result.Refusal != nil {
			t.Fatalf("the reviewer's move back was refused: %+v", result.Refusal)
		}
		if got := issuePhase(t, pool); got != phase.Implementing {
			t.Fatalf("after the reviewer's move back the issue is in %s, want implementing", got)
		}
		mergesForward(t, pool, engine, headOne, headTwo, reviewTestedAt.Add(2*time.Hour))
		backToReviewing(t, pool, engine, 3)
		task := reviewerEntry(t, pool).Entry.Task
		readsReviewingTask(t, "round 3", task, 3)
		if !strings.Contains(task, reviewedPartOf(headOne)) {
			t.Fatalf("round 3's task = %q, want it to name %s: round 2 decided nothing, so round 1's review is the last", task, headOne)
		}
	})
	t.Run("the operator's retry of the current review entry", func(t *testing.T) {
		pool, _, apply := reviewRoundTwo(t)
		run := reviewerEntry(t, pool)
		outboxRan(t, pool)
		mustTake(t, "the current reviewer's retry", apply("retry", intake.RestartPhase{
			Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: run.Claim,
		}))
		task := deliveredTask(t, pool, "operator retry")
		readsReviewingTask(t, "operator retry", task, 2)
		want := reviewedPartOf(headOne) + reviewOperatorRetrySuffix
		if start := onlyReviewerStart(t, pool); !strings.HasSuffix(task, want) ||
			!start.ResendEntry || start.Entry != run.Entry.Entry || reviewerEntry(t, pool).Ref != run.Ref {
			t.Fatalf("the retry queued %+v; want its original review entry %d with text ending %q", start, run.Entry.Entry, want)
		}
	})
	t.Run("a ready worker's catch-up", func(t *testing.T) {
		pool, engine, _ := reviewRoundTwo(t)
		entry := reviewerEntry(t, pool)
		outboxRan(t, pool)
		token := seedPhaseWorker(t, pool, "LEGION-208", claim.RoleReviewer, "")
		if _, err := pool.Exec(context.Background(), "update claims set given_entry = $1 where token = $2", entry.Entry.Entry, string(token)); err != nil {
			t.Fatalf("give the reviewer's claim its entry: %v", err)
		}
		if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "supervise", "supervise:reviewer:2:ready",
			intake.ClaimReady{Issue: "LEGION-208", Role: claim.RoleReviewer, Launch: 2}, engine, admissionStub{}); err != nil {
			t.Fatalf("apply the ready: %v", err)
		}
		if task, want := onlyReviewerStart(t, pool).Task, reviewedPartOf(headOne); !strings.HasSuffix(task, want) {
			t.Fatalf("the catch-up's task = %q, want it to end with %q", task, want)
		}
	})
	t.Run("the boot's resume", func(t *testing.T) {
		pool, engine, _ := reviewRoundTwo(t)
		bootResumesTheReviewer(t, pool, engine)
		if task, want := onlyReviewerStart(t, pool).Task, reviewedPartOf(headOne); !strings.HasSuffix(task, want) {
			t.Fatalf("the resume's task = %q, want it to end with %q", task, want)
		}
	})
	t.Run("a carried hand-over's promotion", func(t *testing.T) {
		pool, engine, _ := reviewRoundTwo(t)
		before := reviewerEntry(t, pool)
		deliveredToCore(t, pool, engine, "LEGION-208")
		carried := issueRecord(t, pool, "LEGION-208")
		carried.Generation++
		seedAt(t, pool, *carried, phase.Reviewing)
		promotesTheReviewer(t, pool, engine, engine.now())
		after := reviewerEntry(t, pool)
		if want := reviewedPartOf(headOne); after.Entry.Entry != before.Entry.Entry+1 || !strings.HasSuffix(after.Entry.Task, want) {
			t.Fatalf("the promoted reviewer is on entry %d with the task %q, want entry %d ending with %q", after.Entry.Entry, after.Entry.Task, before.Entry.Entry+1, want)
		}
	})
}

func liveRootOf(t *testing.T, pool *pgxpool.Pool, key string, index int) record.Issue {
	t.Helper()
	root := record.Issue{Key: key, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: key, Project: "LEGION",
		Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "T", LastDispatchSeq: 1}
	seedAt(t, pool, root, phase.Implementing)
	seedSlot(t, pool, record.Slot{Issue: key, Index: index})
	return root
}

func reviewedChild(t *testing.T) (*pgxpool.Pool, *Engine, func(string, intake.Fact) intake.Result) {
	t.Helper()
	pool := migratedPool(t)
	seedReviewOf(t, pool, headOne, "green")
	liveRootOf(t, pool, "LEGION-207", 0)
	parent := "LEGION-207"
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: parent,
		Parent: &parent, Project: "LEGION", Title: "child", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U", LastDispatchSeq: 1}, phase.Testing)
	engine, apply := entersRoundOne(t, pool)
	reviewedTwice(t, pool, engine)
	return pool, engine, apply
}

func testsIntoReviewing(t *testing.T, pool *pgxpool.Pool, engine *Engine) {
	t.Helper()
	issue := issueRecord(t, pool, "LEGION-208")
	if issue.Generation != 2 || issue.Phase != phase.Admitted {
		t.Fatalf("LEGION-208 is at generation %d in %s, want admitted at generation 2", issue.Generation, issue.Phase)
	}
	issue.Status = "testing"
	seedAt(t, pool, *issue, phase.Testing)
	tester := wakeTokenOf(t, "LEGION-208", claim.RoleTester)
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleTester, Claim: tester})
	mustTake(t, "the generation 2 tester's pass", complete(t, pool, engine, "generation-2-tester", intake.HandoffComplete{Generation: 2, Issue: "LEGION-208",
		Role: claim.RoleTester, Claim: tester, Summary: "tested", Verdict: "pass", HandoffRecord: "test-9", HandoffVersion: 9}))
	if got := issuePhase(t, pool); got != phase.Reviewing {
		t.Fatalf("after the tester passed generation 2 the issue is in %s, want reviewing", got)
	}
}

func TestAGenerationThatClearsItsRowsNamesNoCommit(t *testing.T) {
	t.Parallel()
	t.Run("the re-admission of the root", func(t *testing.T) {
		pool, engine, _ := reviewedChild(t)
		before := reviewerEntry(t, pool)
		applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
			return engine.ClearTreeGeneration(ctx, tx, "LEGION-207", 1, engine.now())
		})
		member := issueRecord(t, pool, "LEGION-208")
		applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
			return engine.startPromotedOn(ctx, tx, *member, claim.RoleReviewer)
		})
		after := reviewerEntry(t, pool)
		if after.Entry.Entry != before.Entry.Entry+1 || !endsNamingNoCommit(after.Entry.Task, after.Entry.Entry) {
			t.Fatalf("the promoted reviewer is on entry %d with the task %q, want entry %d naming no reviewed commit", after.Entry.Entry, after.Entry.Task, before.Entry.Entry+1)
		}
	})
	t.Run("the rerun of the child", func(t *testing.T) {
		pool, engine, _ := reviewedChild(t)
		before := reviewerEntry(t, pool)
		child := issueRecord(t, pool, "LEGION-208")
		fact := RecordedFact(*child)
		fact.Status = "todo"
		applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
			return engine.ReenterChild(ctx, tx, *child, fact)
		})
		testsIntoReviewing(t, pool, engine)
		after := reviewerEntry(t, pool)
		if after.Entry.Entry <= before.Entry.Entry {
			t.Fatalf("the rerun's reviewer is on entry %d, want one above %d: its first round started", after.Entry.Entry, before.Entry.Entry)
		}
		readsReviewingTask(t, "the rerun's first round", after.Entry.Task, 9)
		if !endsNamingNoCommit(after.Entry.Task, after.Entry.Entry) {
			t.Fatalf("the rerun's first review task = %q, want it to end naming no reviewed commit, `none`: the rerun cleared the generation", after.Entry.Task)
		}
	})
	t.Run("an adoption into another tree", func(t *testing.T) {
		pool, engine, _ := reviewedChild(t)
		before := reviewerEntry(t, pool)
		root := liveRootOf(t, pool, "LEGION-300", 1)
		member := issueRecord(t, pool, "LEGION-208")
		member.Status = "todo"
		applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
			return engine.AdoptMember(ctx, tx, *member, root, intake.AdoptedChild{Issue: "LEGION-208", Parent: "LEGION-300", Status: "todo"})
		})
		if got := issueRecord(t, pool, "LEGION-208").Tree; got != "LEGION-300" {
			t.Fatalf("the adopted issue stands in tree %s, want LEGION-300", got)
		}
		testsIntoReviewing(t, pool, engine)
		after := reviewerEntry(t, pool)
		if after.Entry.Entry <= before.Entry.Entry {
			t.Fatalf("the adopted reviewer is on entry %d, want one above %d: its first round started", after.Entry.Entry, before.Entry.Entry)
		}
		readsReviewingTask(t, "the adoption's first round", after.Entry.Task, 9)
		if !endsNamingNoCommit(after.Entry.Task, after.Entry.Entry) {
			t.Fatalf("the adoption's first review task = %q, want it to end naming no reviewed commit, `none`: the adoption cleared the generation", after.Entry.Task)
		}
	})
}
