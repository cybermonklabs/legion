package workflow

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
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
)

// clockReads sets engine's clock to at for every fact it applies from here on. The test engine's
// clock reads one moment (testEngine), where each fact of a live tree comes at a moment of its own,
// and an entry is raised at the moment its start reads (record.Run.StartedAt, the run the start
// opens from this clock). The review rule compares no such moment: a review moves the commit the
// reviewer read by the entry its footer names.
func clockReads(engine *Engine, at time.Time) {
	engine.cfg.Clock = func() time.Time { return at }
}

// readmitsTheTree is the re-admission of LEGION-208's root LEGION-207 at at: the engine's clock
// reads at from here on, and the tree's generation is cleared (Engine.ClearTreeGeneration), as
// admission's re-admission clears it.
func readmitsTheTree(t *testing.T, pool *pgxpool.Pool, engine *Engine, at time.Time) {
	t.Helper()
	clockReads(engine, at)
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		return engine.ClearTreeGeneration(ctx, tx, "LEGION-207", 1, at)
	})
}

// promotesTheReviewer is the promotion's start of LEGION-208's reviewer, mid-phase, at at
// (StartPromotedWorker), which raises the reviewer's entry at that moment.
func promotesTheReviewer(t *testing.T, pool *pgxpool.Pool, engine *Engine, at time.Time) {
	t.Helper()
	clockReads(engine, at)
	member := issueRecord(t, pool, "LEGION-208")
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		return engine.startPromotedOn(ctx, tx, *member, claim.RoleReviewer)
	})
}

// mergeStateUnknown records GitHub's answer `unknown` for headOne, LEGION-208's head, which GitHub
// gives while it computes the merge state: an approval of that head waits on GitHub's next answer
// rather than ending its round (classify.RoundWaitsOnMergeState), so the issue stays in reviewing.
// A re-admission keeps it, as it keeps the pull request's mergeability beside it
// (record.Store.ClearTreeGeneration).
func mergeStateUnknown(t *testing.T, apply func(string, intake.Fact) intake.Result) {
	t.Helper()
	apply("merge-state-unknown", intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, Base: "main", HeadSHA: headOne,
		Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateUnknown})
}

// A review the reviewer's own session submitted before its tree's re-admission is a review of the
// round the re-admission ended, however late it is applied, and it moves no commit
// (record.PhaseRow.ReviewedHead): only a review of the round that stands does, so the first review
// of the new generation reads the whole change. Here round 2's reviewer approves the pull
// request's head, the re-admission clears the tree before the approval is applied, and the
// approval is applied after the clear and before the promotion starts the reviewer, while the
// reviewer's run holds no entry's task (record.Store.ClearTreeGeneration). The approval names the
// session on the reviewer's claim and the head the pull request still stands at, and GitHub is
// still computing the merge state of that head, as in the review's finding: the approval waits on
// GitHub's answer and keeps the issue in reviewing, so the promotion starts the reviewer on the
// resume task of that phase, and that task names no commit.
func TestAReviewFromBeforeAReadmissionAppliedBeforeThePromotionMovesNoCommit(t *testing.T) {
	t.Parallel()
	pool, engine, apply := reviewedChild(t)
	mergeStateUnknown(t, apply)
	entered := engine.now()
	readmitsTheTree(t, pool, engine, entered.Add(2*time.Hour))
	apply("late-approval", reviewAt(t, pool, 2, "approved", headOne, entered.Add(time.Hour)))
	if got := issuePhase(t, pool); got != phase.Reviewing {
		t.Fatalf("after the late approval the issue is in %s, want reviewing: the approval waits on GitHub's merge state", got)
	}
	if row := reviewerRow(t, pool); row.Decision == nil || row.Decision.State != "approved" || row.Decision.Head != headOne {
		t.Fatalf("after the late approval the reviewer's row holds the decision %+v, want the approval at %s: the review reached the write", row.Decision, headOne)
	}
	if got := reviewerRow(t, pool).ReviewedHead; got != "" {
		t.Fatalf("after the late approval the reviewer's row reads the reviewed commit %q, want none: the approval was submitted before the re-admission cleared the generation", got)
	}
	promotesTheReviewer(t, pool, engine, entered.Add(3*time.Hour))
	promoted := reviewerEntry(t, pool)
	if task := promoted.Entry.Task; !endsNamingNoCommit(task, promoted.Entry.Entry) {
		t.Fatalf("the promoted reviewer's first task = %q, want it to end naming no reviewed commit, then entry %d: the first review of the new generation reads the whole change",
			task, promoted.Entry.Entry)
	}
}

// The same review applied after the promotion started the reviewer moves no commit either: the
// daemon recorded it at the entry the re-admission ended (record.SubmittedReview.Entry), and the
// promotion raised the next one, so the review is of the round before it. A review the reviewer's
// claim submitted at the promoted entry is a review of the round that stands and records its head,
// though GitHub gives it the very moment the daemon raised that entry at: no time is compared, so a
// review the daemon's clock would put at or before its entry still moves the commit. A person's
// request for changes then ends the promoted round (it decides the round and moves no commit), and
// the next round's task names the commit the row holds: none after the late review, the head
// after the control.
func TestAReviewFromBeforeAReadmissionAppliedAfterThePromotionMovesNoCommit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// promoted is whether the review was submitted at the promoted entry rather than the one before.
		promoted  bool
		submitted time.Duration
		want      string
	}{
		{name: "a review of the entry before the re-admission", submitted: time.Hour, want: ""},
		{name: "a review of the promoted entry at that entry's own moment", promoted: true, submitted: 3 * time.Hour, want: headOne},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, engine, apply := reviewedChild(t)
			mergeStateUnknown(t, apply)
			entered := engine.now()
			entry := reviewerEntry(t, pool).Entry.Entry
			readmitsTheTree(t, pool, engine, entered.Add(2*time.Hour))
			promotesTheReviewer(t, pool, engine, entered.Add(3*time.Hour))
			promoted := reviewerEntry(t, pool)
			if promoted.Entry.Entry != entry+1 || !promoted.StartedAt.Equal(entered.Add(3*time.Hour)) {
				t.Fatalf("the promoted reviewer is on entry %d raised at %s, want entry %d raised at %s", promoted.Entry.Entry, promoted.StartedAt, entry+1, entered.Add(3*time.Hour))
			}
			if tc.promoted {
				entry = promoted.Entry.Entry
			}
			approval := reviewAt(t, pool, 2, "approved", headOne, entered.Add(tc.submitted))
			approval.Submitted = submittedAt(reviewClaim, headOne, entry)
			apply("approval", approval)
			if got := issuePhase(t, pool); got != phase.Reviewing {
				t.Fatalf("after the approval the issue is in %s, want reviewing: the approval waits on GitHub's merge state", got)
			}
			if got := reviewerRow(t, pool).ReviewedHead; got != tc.want {
				t.Fatalf("after the approval of entry %d the reviewer's row on entry %d reads the reviewed commit %q, want %q", entry, promoted.Entry.Entry, got, tc.want)
			}
			apply("person-requests-changes", intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 3, State: "changes_requested", CommitID: headOne,
				Author: "a-writer", AuthorCanWrite: true, Body: "rename it", SubmittedAt: entered.Add(5 * time.Hour)})
			if got := issuePhase(t, pool); got != phase.Implementing {
				t.Fatalf("after the person's request for changes the issue is in %s, want implementing", got)
			}
			backToReviewing(t, pool, engine, 3)
			next := reviewerEntry(t, pool)
			task := next.Entry.Task
			readsReviewingTask(t, "the next round", task, 3)
			if tc.want == "" && !endsNamingNoCommit(task, next.Entry.Entry) {
				t.Fatalf("the next round's task = %q, want it to end naming no reviewed commit, `none`: no review of the new generation's reviewer decided", task)
			}
			if tc.want != "" && !strings.Contains(task, reviewedPartOf(tc.want)) {
				t.Fatalf("the next round's task = %q, want it to name %s, the head the promoted reviewer's own review read", task, tc.want)
			}
		})
	}
}

// A review the reviewer's claim submitted in the round a re-admission ended is recorded at that
// round's entry (record.SubmittedReview.Entry), and it moves no commit however late it is applied
// and whatever time GitHub gives it: here GitHub's clock is ahead of the daemon's, so the review's
// submission time sorts after the entry the promotion raised, though the review was submitted
// before the re-admission. Only the recorded entry tells the two rounds apart; no time is
// compared. The re-admission clears the reviewed commit and the task, the promotion raises the
// next entry with a task that names no commit, and the old review, applied after the promotion at
// the head the pull request still stands at, leaves the commit cleared, so the next round's task
// names none.
func TestAReviewOfTheRoundBeforeAReadmissionMovesNoCommitWhateverTimeGitHubGivesIt(t *testing.T) {
	t.Parallel()
	pool, engine, apply := reviewedChild(t)
	mergeStateUnknown(t, apply)
	entered := engine.now()
	old, oldEntry := reviewerRow(t, pool), reviewerEntry(t, pool)
	if old.ReviewedHead != headOne || oldEntry.Entry.Task == "" {
		t.Fatalf("round 2's reviewer row reads the reviewed commit %q and its run the task %q, want %s and a task: the clear would prove nothing",
			old.ReviewedHead, oldEntry.Entry.Task, headOne)
	}
	readmitsTheTree(t, pool, engine, entered.Add(2*time.Hour))
	if cleared, clearedEntry := reviewerRow(t, pool), reviewerEntry(t, pool); cleared.ReviewedHead != "" || clearedEntry.Entry.Task != "" {
		t.Fatalf("after the re-admission the reviewer's row reads the reviewed commit %q and its run the task %q, want neither: the re-admission clears the generation",
			cleared.ReviewedHead, clearedEntry.Entry.Task)
	}
	promotesTheReviewer(t, pool, engine, entered.Add(3*time.Hour))
	promoted := reviewerEntry(t, pool)
	if promoted.Entry.Entry != oldEntry.Entry.Entry+1 || !endsNamingNoCommit(promoted.Entry.Task, promoted.Entry.Entry) {
		t.Fatalf("the promoted reviewer is on entry %d with the task %q, want entry %d and a task naming no reviewed commit, `none`",
			promoted.Entry.Entry, promoted.Entry.Task, oldEntry.Entry.Entry+1)
	}
	late := reviewAt(t, pool, 2, "approved", headOne, entered.Add(4*time.Hour))
	late.Submitted = submittedAt(reviewClaim, headOne, oldEntry.Entry.Entry)
	apply("late-approval", late)
	if got := issuePhase(t, pool); got != phase.Reviewing {
		t.Fatalf("after the late approval the issue is in %s, want reviewing: the approval waits on GitHub's merge state", got)
	}
	if got := reviewerRow(t, pool).ReviewedHead; got != "" {
		t.Fatalf("after the late approval of entry %d the reviewer's row on entry %d reads the reviewed commit %q, want none: the approval is of the round the re-admission ended",
			oldEntry.Entry.Entry, promoted.Entry.Entry, got)
	}
	apply("person-requests-changes", intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 3, State: "changes_requested", CommitID: headOne,
		Author: "a-writer", AuthorCanWrite: true, Body: "rename it", SubmittedAt: entered.Add(5 * time.Hour)})
	if got := issuePhase(t, pool); got != phase.Implementing {
		t.Fatalf("after the person's request for changes the issue is in %s, want implementing", got)
	}
	backToReviewing(t, pool, engine, 3)
	next := reviewerEntry(t, pool)
	task := next.Entry.Task
	readsReviewingTask(t, "the next round", task, 3)
	if !endsNamingNoCommit(task, next.Entry.Entry) {
		t.Fatalf("the next round's task = %q, want it to end naming no reviewed commit, `none`: no review of the new generation's reviewer decided", task)
	}
}

// A review with no submission time moves the commit when it was submitted at the entry that
// stands: no time is compared, so nothing about it holds the commit back. It still decides the
// round, as an untimed review always has. The same untimed review recorded at no entry decides
// the round and moves nothing, which is the control.
func TestAReviewWithNoSubmissionTimeMovesTheCommitWhenItNamesItsEntry(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// namesEntry is whether the review's record names the entry the row holds.
		namesEntry bool
		want       string
	}{
		{name: "no submission time, the entry that stands", namesEntry: true, want: headOne},
		{name: "no submission time, no entry", want: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, _, apply := reviewRoundOne(t)
			review := reviewAt(t, pool, 1, "changes_requested", headOne, time.Time{})
			if !tc.namesEntry {
				review.Submitted = reviewerSubmitted(headOne)
			}
			apply("request-changes", review)
			if got := issuePhase(t, pool); got != phase.Implementing {
				t.Fatalf("after the request for changes the issue is in %s, want implementing: it decides the round", got)
			}
			if got := reviewerRow(t, pool).ReviewedHead; got != tc.want {
				t.Fatalf("after the untimed request for changes the reviewer's row reads the reviewed commit %q, want %q", got, tc.want)
			}
		})
	}
}

// A carried hand-over keeps its rows (admit's readmit returns before the clear), and its
// promotion raises the reviewer's entry in the middle of the round that stands. A review
// submitted at the entry before the promotion moves no commit, whatever time GitHub gives it: the
// commit stays where the round before left it, and the next round reads more, which is the safe
// side. A review submitted at the promotion's entry records its head, though GitHub times it
// before the daemon raised that entry. Two promotions in a row write the same task text but for
// the request each names, its own run's, and a review of the first, applied after the second,
// moves nothing: only the recorded entry tells the two entries apart. Round 2 here stands at
// headTwo, and the commit round 1 read is headOne.
func TestACarriedReviewersReviewMovesTheCommitOnlyWhenItNamesThePromotionsEntry(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// names is the entry the review's record names: "before" the promotion, the "promoted"
		// one, or the "first" of two promotions.
		names     string
		submitted time.Duration
		want      string
	}{
		{name: "a review of the entry before the promotion, timed after it", names: "before", submitted: 4 * time.Hour, want: headOne},
		{name: "a review of the promotion's entry, timed before it", names: "promoted", submitted: 2 * time.Hour, want: headTwo},
		{name: "a review of the first of two promotions whose task text is the same but for its request", names: "first", submitted: 5 * time.Hour, want: headOne},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, engine, apply := reviewRoundOne(t)
			entered := engine.now()
			apply("request-changes-1", reviewAt(t, pool, 1, "changes_requested", headOne, reviewTestedAt))
			mergesForward(t, pool, engine, headOne, headTwo, reviewTestedAt.Add(time.Hour))
			backToReviewing(t, pool, engine, 2)
			before, beforeEntry := reviewerRow(t, pool), reviewerEntry(t, pool)
			if before.ReviewedHead != headOne {
				t.Fatalf("round 2's reviewer row reads the reviewed commit %q, want %s", before.ReviewedHead, headOne)
			}
			// The carried orphan's re-admission raises its generation and keeps its phase and its
			// rows, as the subtest "a carried hand-over's promotion" of
			// TestTheReviewedCommitSurvivesEachWayBackIntoReviewing stands it in, round 2's start
			// delivered to the reviewer before it (deliveredToCore).
			deliveredToCore(t, pool, engine, "LEGION-208")
			carried := issueRecord(t, pool, "LEGION-208")
			carried.Generation++
			seedAt(t, pool, *carried, phase.Reviewing)
			promotesTheReviewer(t, pool, engine, entered.Add(3*time.Hour))
			first := reviewerEntry(t, pool)
			entry := map[string]int64{"before": beforeEntry.Entry.Entry, "promoted": first.Entry.Entry, "first": first.Entry.Entry}[tc.names]
			if tc.names == "first" {
				// The first promotion's start reached the reviewer before the second promotion.
				deliveredToCore(t, pool, engine, "LEGION-208")
				promotesTheReviewer(t, pool, engine, entered.Add(4*time.Hour))
				second := reviewerEntry(t, pool)
				if first.Entry.Task != strings.Replace(second.Entry.Task, runRequest(second.Ref), runRequest(first.Ref), 1) || second.Entry.Entry != first.Entry.Entry+1 {
					t.Fatalf("the two promotions wrote the tasks %q at entry %d and %q at entry %d, want one text but for the request of each run, at consecutive entries",
						first.Entry.Task, first.Entry.Entry, second.Entry.Task, second.Entry.Entry)
				}
			}
			review := reviewAt(t, pool, 2, "changes_requested", headTwo, entered.Add(tc.submitted))
			review.Submitted = submittedAt(reviewClaim, headTwo, entry)
			apply("request-changes-2", review)
			if got := issuePhase(t, pool); got != phase.Implementing {
				t.Fatalf("after the carried reviewer's request for changes the issue is in %s, want implementing: the review decides the round", got)
			}
			if got := reviewerRow(t, pool).ReviewedHead; got != tc.want {
				t.Fatalf("after the review of entry %d the reviewer's row reads the reviewed commit %q, want %q", entry, got, tc.want)
			}
		})
	}
}

// Only the reviewer's own deciding review submitted at the entry that stands moves the commit, in
// either deciding state, and each review of the reviewer's own that decides the round and moves
// nothing says why in one log line: the run holds no entry's task, its claim served no entry when
// it submitted it, or it was submitted at another entry than the run's. Round 2 here stands at
// headTwo, the commit round 1 read is headOne, and each review is at headTwo. Round 1's entry is
// an older entry of the same issue generation. A review-App review another claim submitted at the
// entry that stands decides nothing and moves nothing, and logs no such line, since it is not the
// reviewer's. Each review is the review App's as production delivers it: the daemon never reads
// write access for the review App's login (daemon's reviewerCanWrite), so AuthorCanWrite is false.
func TestOnlyAReviewOfTheEntryThatStandsMovesTheCommit(t *testing.T) {
	t.Parallel()
	const why = "workflow: the reviewer's own review moves no reviewed commit: "
	for _, tc := range []struct {
		name  string
		state string
		// other is whether another claim than the reviewer's submitted the review; entry is the
		// entry its record names: "standing", "first", or "none".
		other bool
		entry string
		// taskless takes the entry's task off the reviewer's run before the review.
		taskless bool
		// decides is whether the review decides round 2.
		decides bool
		want    string
		logged  func(first, standing int64) string
	}{
		{name: "an approval of the entry that stands", state: "approved", entry: "standing", decides: true, want: headTwo},
		{name: "a request for changes of the entry that stands", state: "changes_requested", entry: "standing", decides: true, want: headTwo},
		{name: "a record that names no entry", state: "changes_requested", entry: "none", decides: true, want: headOne,
			logged: func(int64, int64) string { return why + "its claim served no entry when it submitted it" }},
		{name: "an older entry of the same generation", state: "changes_requested", entry: "first", decides: true, want: headOne,
			logged: func(first, standing int64) string {
				return fmt.Sprintf(why+"it was submitted at entry %d and the reviewer's run stands at entry %d", first, standing)
			}},
		{name: "a row that holds no entry's task", state: "changes_requested", entry: "standing", taskless: true, decides: true, want: headOne,
			logged: func(int64, int64) string { return why + "the reviewer's run holds no entry's task" }},
		{name: "another claim's review of the entry that stands", state: "changes_requested", other: true, entry: "standing", want: headOne},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedReviewOf(t, pool, headOne, "green")
			standsIn(t, pool, phase.Testing, "testing")
			var logs bytes.Buffer
			engine := testEngine(config.DesignGateRootIssues, slog.New(slog.NewTextHandler(&logs, nil)))
			apply := applyFacts(t, pool, engine)
			if result := complete(t, pool, engine, "round-one-tester", intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleTester, Claim: wakeTokenOf(t, "LEGION-208", claim.RoleTester),
				Summary: "tested", Verdict: "pass", HandoffRecord: "test-1", HandoffVersion: 1}); result.Refusal != nil {
				t.Fatalf("round 1's tester was refused: %+v", result.Refusal)
			}
			assertPhase(t, pool, phase.Reviewing)
			first := reviewerEntry(t, pool).Entry.Entry
			apply("request-changes-1", reviewAt(t, pool, 1, "changes_requested", headOne, reviewTestedAt))
			mergesForward(t, pool, engine, headOne, headTwo, reviewTestedAt.Add(time.Hour))
			backToReviewing(t, pool, engine, 2)
			standing, standingEntry := reviewerRow(t, pool), reviewerEntry(t, pool)
			if standing.ReviewedHead != headOne || standingEntry.Entry.Entry <= first {
				t.Fatalf("round 2's reviewer row reads the reviewed commit %q on entry %d, want %s on an entry above round 1's %d",
					standing.ReviewedHead, standingEntry.Entry.Entry, headOne, first)
			}
			if tc.taskless {
				if _, err := pool.Exec(context.Background(), "update step_starts set entry_task = '' where issue = 'LEGION-208' and role = 'reviewer' and entry = $1",
					standingEntry.Entry.Entry); err != nil {
					t.Fatalf("take the task off the reviewer's run: %v", err)
				}
			}
			by := reviewClaim
			if tc.other {
				by = wakeTokenOf(t, "LEGION-208", claim.RoleTester)
			}
			submitted := roundSubmitted(t, pool, by, headTwo)
			switch tc.entry {
			case "none":
				submitted = submittedAt(by, headTwo, 0)
			case "first":
				submitted = submittedAt(by, headTwo, first)
			}
			logs.Reset()
			apply("review-2", intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 2, State: tc.state, CommitID: headTwo,
				Author: testReviewApp, Body: "the review", Submitted: submitted, SubmittedAt: reviewTestedAt.Add(2 * time.Hour)})
			row := reviewerRow(t, pool)
			switch {
			case tc.decides && (row.Decision == nil || row.Decision.State != tc.state || row.Decision.Head != headTwo):
				t.Fatalf("round 2's decision = %+v, want the review's %s at %s: the entry it names does not change who decides the round", row.Decision, tc.state, headTwo)
			case !tc.decides && (row.Decision != nil || issuePhase(t, pool) != phase.Reviewing):
				t.Fatalf("round 2's decision = %+v in %s, want none in reviewing: a review-App review another claim submitted decides nothing", row.Decision, issuePhase(t, pool))
			}
			if got := reviewerRow(t, pool).ReviewedHead; got != tc.want {
				t.Fatalf("the reviewer's row reads the reviewed commit %q, want %q", got, tc.want)
			}
			lines := strings.Count(logs.String(), why)
			if tc.logged == nil {
				if lines != 0 {
					t.Fatalf("logs = %s, want no line that the review moves no reviewed commit", logs.String())
				}
				return
			}
			if want := tc.logged(first, standingEntry.Entry.Entry); lines != 1 || !strings.Contains(logs.String(), want) {
				t.Fatalf("logs = %s, want the one line %q", logs.String(), want)
			}
		})
	}
}
