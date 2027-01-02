package activityopen

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/activity"
)

const (
	pullRepo  = "Example/Widgets"
	otherRepo = "example/gadgets"
	headOne   = "1111111111111111111111111111111111111111"
	headTwo   = "2222222222222222222222222222222222222222"
)

var cut = time.Now().UTC().Truncate(time.Second).Add(time.Hour)

func before(hours float64) time.Time {
	return cut.Add(-time.Duration(hours * float64(time.Hour)))
}

type pullSeed struct {
	Repo       string
	Number     int
	Issue      string
	State      string
	Head       string
	Before     string
	Title      string
	URL        string
	Author     string
	EventAt    *time.Time
	CheckedAt  *time.Time
	Incomplete bool
}

func (s seeded) pull(seed pullSeed) pullSeed {
	s.t.Helper()
	if seed.Repo == "" {
		seed.Repo = pullRepo
	}
	if seed.State == "" {
		seed.State = "open"
	}
	if seed.Head == "" {
		seed.Head = headOne
	}
	if seed.EventAt == nil {
		at := before(30)
		seed.EventAt = &at
	}
	if seed.CheckedAt == nil {
		at := before(1)
		seed.CheckedAt = &at
	}
	s.exec(fmt.Sprintf("the pull request %s#%d", seed.Repo, seed.Number), `
		insert into pull_request_heads (repo, number, head_sha, head_before_sha, state, issue_key, title, url,
			pull_request_author, event_at, checked_at, attribution_complete)
		values ($1, $2, $3, nullif($4, ''), $5, $6, $7, $8, nullif($9, ''), $10, $11, $12)`,
		seed.Repo, seed.Number, seed.Head, seed.Before, seed.State, seed.Issue, seed.Title, seed.URL,
		seed.Author, seed.EventAt, seed.CheckedAt, !seed.Incomplete)
	return seed
}

func (s seeded) formerHead(repo string, number int, sha string, at time.Time) {
	s.t.Helper()
	s.exec("the former head of the pull request", `
		insert into pull_request_former_heads (repo, number, head_sha, event_at) values ($1, $2, $3, $4)`,
		repo, number, sha, at)
}

func (s seeded) review(repo string, number int, reviewer, state, commit string, at time.Time, id int64) {
	s.t.Helper()
	s.exec("the review by "+reviewer, `
		insert into pull_request_reviews (repo, number, reviewer, review_id, state, commit_sha, submitted_at)
		values ($1, $2, $3, $4, $5, $6, $7)
		on conflict (repo, number, reviewer) do update set review_id = excluded.review_id, state = excluded.state,
			commit_sha = excluded.commit_sha, submitted_at = excluded.submitted_at`,
		repo, number, reviewer, id, state, commit, at)
}

type checkSeed struct {
	ID          int64
	Repo        string
	Head        string
	Name        string
	Status      string
	Conclusion  string
	StartedAt   *time.Time
	CompletedAt *time.Time
	SuiteID     int64
	Attempt     int
	RunID       int64
	StoredAt    *time.Time
}

func (s seeded) check(seed checkSeed) {
	s.t.Helper()
	if seed.Repo == "" {
		seed.Repo = pullRepo
	}
	if seed.Head == "" {
		seed.Head = headOne
	}
	if seed.Status == "" {
		seed.Status = "completed"
	}
	stored := before(20)
	if seed.StoredAt != nil {
		stored = *seed.StoredAt
	}
	s.exec(fmt.Sprintf("the check run %d", seed.ID), `
		insert into ci_check_runs (check_run_id, repository_id, repo, head_sha, name, app_id, app_slug,
			check_suite_id, status, conclusion, started_at, completed_at, html_url, first_stored_at,
			last_message_at, stream_seq, stream_epoch, delivery)
		values ($1, $12, $2, $3, $4, 9001, 'github-actions', $5, $6, $7, $8, $9,
			$11, $10, $10, $1, 1, 'seed')`,
		seed.ID, seed.Repo, seed.Head, seed.Name, nullif(seed.SuiteID), seed.Status, seed.Conclusion,
		seed.StartedAt, seed.CompletedAt, stored, checkURL(seed), repositoryID(seed.Repo))
	if seed.SuiteID == 0 {
		return
	}
	s.exec(fmt.Sprintf("the check suite %d", seed.SuiteID), `
		insert into ci_check_suites (check_suite_id, repository_id, repo, head_sha, app_id, app_slug, status,
			conclusion, lists_pull_request, updated_at, latest_check_runs_count, first_stored_at, last_message_at,
			stream_seq, stream_epoch, delivery)
		values ($1, $5, $2, $3, 9001, 'github-actions', 'completed', 'failure', true, $4, 1, $4, $4, $1, 1, 'seed')
		on conflict (check_suite_id) do nothing`, seed.SuiteID, seed.Repo, seed.Head, stored, repositoryID(seed.Repo))
	if seed.Attempt == 0 {
		return
	}
	s.exec(fmt.Sprintf("the workflow run %d attempt %d", seed.RunID, seed.Attempt), `
		insert into ci_workflow_runs (run_id, run_attempt, check_suite_id, repo, head_sha, status, conclusion,
			path, event, updated_at, run_started_at, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery)
		values ($1, $2, $3, $4, $5, 'completed', 'failure', '.github/workflows/ci.yaml', 'pull_request', $6, $6,
			$6, $6, $1, 1, 'seed')
		on conflict (run_id, run_attempt) do nothing`,
		seed.RunID, seed.Attempt, seed.SuiteID, seed.Repo, seed.Head, stored)
	s.exec(fmt.Sprintf("the workflow job of check run %d", seed.ID), `
		insert into ci_workflow_jobs (job_id, repo, head_sha, run_id, run_attempt, status, conclusion,
			started_at, completed_at, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $10, $1, 1, 'seed')`,
		seed.ID, seed.Repo, seed.Head, seed.RunID, seed.Attempt, seed.Status, seed.Conclusion,
		seed.StartedAt, seed.CompletedAt, stored)
}

func repositoryID(repo string) int64 {
	if strings.EqualFold(repo, otherRepo) {
		return 4002
	}
	return 4001
}

func checkURL(seed checkSeed) string {
	return fmt.Sprintf("https://github.com/%s/runs/%d", seed.Repo, seed.ID)
}

func nullif(id int64) any {
	if id == 0 {
		return nil
	}
	return id
}

func (s seeded) windowRepo(repo string) {
	s.t.Helper()
	s.exec("the merge window's read of "+repo, `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values (lower($1), 'main', $2, '{}', now()) on conflict do nothing`, repo, strings.Repeat("0", 40))
}

func (s seeded) windowFacts(repo string, number int, head string, draft *bool, queued bool, queueHead string, unread []string) {
	s.t.Helper()
	if unread == nil {
		unread = []string{}
	}
	s.exec("the window facts of the pull request", `
		insert into pull_request_window_facts (repo, number, head_sha, draft, queued, queue_head, unread)
		values (lower($1), $2, $3, $4, $5, $6, $7)
		on conflict (repo, number) do update set head_sha = excluded.head_sha, draft = excluded.draft,
			queued = excluded.queued, queue_head = excluded.queue_head, unread = excluded.unread`,
		repo, number, head, draft, queued, queueHead, unread)
}

func (s seeded) queueEvent(repo string, number int, head, kind string, at time.Time) {
	s.t.Helper()
	s.exec("the queue record "+kind, `
		insert into merge_window_events (repo, number, head, kind, source, source_id, event_at)
		values (lower($1), $2, $3, $4, 'github', $3 || $4, $5)`, repo, number, head, kind, at)
}

func (s seeded) decision(repo string, number int, head, verdict string) {
	s.t.Helper()
	s.exec("the window's verdict", `
		insert into merge_window_decisions (repo, number, head, verdict) values (lower($1), $2, $3, $4)
		on conflict (repo, number) do update set head = excluded.head, verdict = excluded.verdict`,
		repo, number, head, verdict)
}

func (s seeded) readiness(repo string, number int, at time.Time) {
	s.t.Helper()
	s.exec("the merge bot's first readiness", `
		insert into merge_bot_first_readiness (repo, number, first_ready_at) values (lower($1), $2, $3)`,
		repo, number, at)
}

func (s seeded) staging(repo string, number int, at time.Time) {
	s.t.Helper()
	s.exec("the merge bot's staging", `
		insert into merge_bot_stagings (repo, id, group_id, base_sha, members, commits, started_at)
		values (lower($1), $2, $2, 'base', jsonb_build_array(jsonb_build_object('number', $3::int, 'head', $4::text)),
			'[]'::jsonb, $5)`, repo, uuid.NewString(), number, headOne, at)
}

func (s seeded) holds(keys ...string) (PullReads, *pageFacts) {
	s.t.Helper()
	facts := &pageFacts{}
	answer, err := readPulls(context.Background(), s.read("PUL", keys, cut), cut, facts)
	if err != nil {
		s.t.Fatalf("read the open pull requests: %v", err)
	}
	return answer, facts
}

func (s seeded) one(answer PullReads, key string) pullHold {
	s.t.Helper()
	open := answer.Open[key]
	if len(open) != 1 {
		s.t.Fatalf("%s has %d open pull requests, want 1: %+v", key, len(open), open)
	}
	return open[0]
}

func (s seeded) scope(key string) string {
	s.t.Helper()
	s.project("PUL")
	return s.issue("PUL", key, "in_progress")
}

func when(value *time.Time) string {
	if value == nil {
		return "<none>"
	}
	return value.UTC().Format(time.RFC3339)
}

func requireHold(t *testing.T, held hold, kind string) {
	t.Helper()
	if held.Kind != kind {
		t.Fatalf("the hold is %s, want %s", held.Kind, kind)
	}
}

func requireSince(t *testing.T, held hold, want time.Time) {
	t.Helper()
	if held.At == nil || !held.At.Equal(want) {
		t.Fatalf("the hold began %s, want %s", when(held.At), want.Format(time.RFC3339))
	}
}

// TestAnOpenPullRequestGivesItsHoldAndMovesItsIssue: a credited open pull request gives the hold on
// it, and its newest dated record moves the issue it is credited to, also a record a moment before
// the cut.
func TestAnOpenPullRequestGivesItsHoldAndMovesItsIssue(t *testing.T) {
	seed := openSeeded(t)
	key := seed.scope("PUL-1")
	seed.windowRepo(pullRepo)
	seed.pull(pullSeed{Number: 12, Issue: key, Title: "Widen the reader", URL: "https://github.com/Example/Widgets/pull/12"})
	seed.review(pullRepo, 12, "sample-reviewer", "APPROVED", headTwo, before(3), 29)

	answer, _ := seed.holds(key)
	pull := seed.one(answer, key)
	if pull.Repo != pullRepo || pull.Number != 12 {
		t.Fatalf("the open pull request is %s#%d", pull.Repo, pull.Number)
	}
	requireHold(t, pull.Hold, holdReview)
	move, seen := answer.Moves[key]
	if !seen || !move.At.Equal(before(3)) || move.What != "review on #12" {
		t.Fatalf("the issue's pull request move is %+v", move)
	}

	seed.review(pullRepo, 12, "sample-reviewer", "APPROVED", headTwo, cut.Add(-time.Millisecond), 30)
	moved, _ := seed.holds(key)
	seed.one(moved, key)
	if held := moved.Moves[key]; !held.At.Equal(cut.Add(-time.Millisecond)) {
		t.Fatalf("the issue's move is %s, want the newer review", when(&held.At))
	}
}

// TestAMergedOrClosedPullRequestHoldsNothingAndStillMovesItsIssue is the control of the one rule
// about state: only an open pull request holds its issue, and a merged or closed one still counts
// as movement of the issue it is credited to.
func TestAMergedOrClosedPullRequestHoldsNothingAndStillMovesItsIssue(t *testing.T) {
	seed := openSeeded(t)
	key := seed.scope("PUL-3")
	seed.pull(pullSeed{Number: 20, Issue: key, State: "merged"})
	seed.pull(pullSeed{Number: 21, Issue: key, State: "closed"})
	seed.exec("date the merge", `update pull_request_heads set merged_at = $1 where number = 20`, before(10))
	seed.review(pullRepo, 20, "sample-reviewer", "APPROVED", headOne, before(4), 20)
	seed.review(pullRepo, 21, "sample-reviewer", "APPROVED", headOne, before(5), 21)

	answer, _ := seed.holds(key)
	if len(answer.Open[key]) != 0 {
		t.Fatalf("a merged or closed pull request holds its issue: %+v", answer.Open[key])
	}
	move := answer.Moves[key]
	if !move.At.Equal(before(4)) || move.What != "review on #20" {
		t.Fatalf("the merged pull request does not move its issue: %+v", move)
	}

	seed.pull(pullSeed{Number: 22, Issue: key})
	open, _ := seed.holds(key)
	if pull := seed.one(open, key); pull.Number != 22 {
		t.Fatalf("the open pull request is not the one read: %+v", pull)
	}
}

// TestOpeningOrEndingAPullRequestMovesItsIssue holds the opening and the end of a pull request
// to movement of its issue, and an end after the cut to no movement.
func TestOpeningOrEndingAPullRequestMovesItsIssue(t *testing.T) {
	seed := openSeeded(t)
	opened := seed.scope("PUL-40")
	merged := seed.scope("PUL-41")
	seed.pull(pullSeed{Number: 40, Issue: opened})
	seed.exec("date the opening", `update pull_request_heads set opened_at = $1 where number = 40`, before(2))
	seed.pull(pullSeed{Number: 41, Issue: merged, State: "merged"})
	seed.exec("date the opening and the merge", `update pull_request_heads set opened_at = $1, merged_at = $2 where number = 41`,
		before(20), before(1))

	answer, _ := seed.holds(opened, merged)
	if move := answer.Moves[opened]; !move.At.Equal(before(2)) || move.What != "#40 opened" {
		t.Errorf("the opening of #40 moves its issue as %+v", move)
	}
	if move := answer.Moves[merged]; !move.At.Equal(before(1)) || move.What != "#41 merged" {
		t.Errorf("the merge of #41 moves its issue as %+v", move)
	}

	seed.exec("merge after the cut", `update pull_request_heads set merged_at = $1 where number = 41`, cut.Add(time.Minute))
	later, _ := seed.holds(merged)
	if move := later.Moves[merged]; !move.At.Equal(before(20)) || move.What != "#41 opened" {
		t.Errorf("a merge after the cut moves its issue as %+v, want the opening", move)
	}
}

// TestAPullRequestCreditedToAnIssueOutsideTheScopeIsNotRead is the control of the scope: the reads
// take the issue keys of the scope and nothing else.
func TestAPullRequestCreditedToAnIssueOutsideTheScopeIsNotRead(t *testing.T) {
	seed := openSeeded(t)
	inside := seed.scope("PUL-4")
	outside := seed.issue("PUL", "PUL-5", "in_progress")
	seed.pull(pullSeed{Number: 30, Issue: inside})
	seed.pull(pullSeed{Number: 31, Issue: outside})

	answer, _ := seed.holds(inside)
	if pull := seed.one(answer, inside); pull.Number != 30 {
		t.Fatalf("the scope reads %+v", pull)
	}
	if _, moved := answer.Moves[outside]; len(answer.Open[outside]) != 0 || moved {
		t.Fatalf("an issue outside the scope has pull requests %+v and the move %+v", answer.Open[outside], answer.Moves[outside])
	}

	both, _ := seed.holds(inside, outside)
	if pull := seed.one(both, outside); pull.Number != 31 {
		t.Fatalf("the wider scope reads %+v for %s", pull, outside)
	}
}

// TestAFailingCheckOnTheCurrentHeadHoldsThePullRequest: the failing check holds it from the
// check's start and dates the movement. The controls are a failing check on an older head and a
// check that passed, neither of which holds it.
func TestAFailingCheckOnTheCurrentHeadHoldsThePullRequest(t *testing.T) {
	seed := openSeeded(t)
	key := seed.scope("PUL-6")
	seed.windowRepo(pullRepo)
	seed.pull(pullSeed{Number: 40, Issue: key, Author: "author@example.test"})
	failed := before(4)
	seed.check(checkSeed{ID: 4001, Name: "unit tests", Conclusion: "failure", StartedAt: &failed, CompletedAt: &failed, SuiteID: 7001})

	answer, _ := seed.holds(key)
	pull := seed.one(answer, key)
	requireHold(t, pull.Hold, holdCheck)
	requireSince(t, pull.Hold, failed)
	if move := answer.Moves[key]; move.What != "check on #40" || !move.At.Equal(failed) {
		t.Fatalf("the check does not date the movement: %+v", move)
	}

	seed.exec("move the failing check to an older head", `update ci_check_runs set head_sha = $1 where check_run_id = 4001`, headTwo)
	older, _ := seed.holds(key)
	requireHold(t, seed.one(older, key).Hold, holdReview)

	seed.exec("put the check back and pass it", `
		update ci_check_runs set head_sha = $1, conclusion = 'success' where check_run_id = 4001`, headOne)
	passed, _ := seed.holds(key)
	requireHold(t, seed.one(passed, key).Hold, holdReview)
}

// TestALaterAttemptOfARunHidesTheFailureOfAnEarlierOne is the prototype's supersession rule: a
// failure placed in an attempt of a workflow run stops counting once a later attempt of that run
// has started, before any job of the later attempt is recorded. The control is the same failure
// while its attempt is the newest.
func TestALaterAttemptOfARunHidesTheFailureOfAnEarlierOne(t *testing.T) {
	seed := openSeeded(t)
	key := seed.scope("PUL-7")
	seed.pull(pullSeed{Number: 50, Issue: key})
	failed := before(6)
	seed.check(checkSeed{ID: 5001, Name: "flaky", Conclusion: "failure", StartedAt: &failed, CompletedAt: &failed,
		SuiteID: 7002, RunID: 8002, Attempt: 1})

	first, _ := seed.holds(key)
	requireHold(t, seed.one(first, key).Hold, holdCheck)
	seed.exec("start a second attempt of the workflow run", `
		insert into ci_workflow_runs (run_id, run_attempt, check_suite_id, repo, head_sha, status, conclusion,
			path, event, updated_at, run_started_at, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery)
		values (8002, 2, 7002, $1, $2, 'in_progress', '', '.github/workflows/ci.yaml', 'pull_request', $3, $3, $3, $3,
			8003, 1, 'seed')`, pullRepo, headOne, before(5))
	again, _ := seed.holds(key)
	requireHold(t, seed.one(again, key).Hold, holdReview)
}

// TestOnlyTheNewestRunOfACheckNameHoldsThePullRequest is the prototype's rule that GitHub judges
// a head by the newest run of each check name: a run that a newer run of the same name replaced
// does not hold it. The control is the reverse order, where the newer run is the failing one.
func TestOnlyTheNewestRunOfACheckNameHoldsThePullRequest(t *testing.T) {
	seed := openSeeded(t)
	key := seed.scope("PUL-8")
	held := seed.issue("PUL", "PUL-9", "in_progress")
	seed.pull(pullSeed{Number: 60, Issue: key})
	seed.pull(pullSeed{Number: 61, Issue: held})
	older, newer := before(6), before(5)
	seed.check(checkSeed{ID: 6001, Name: "build", Conclusion: "cancelled", StartedAt: &older, CompletedAt: &older, SuiteID: 7003})
	seed.check(checkSeed{ID: 6002, Name: "build", Conclusion: "success", StartedAt: &newer, CompletedAt: &newer, SuiteID: 7004})
	seed.check(checkSeed{ID: 6003, Repo: otherRepo, Name: "build", Conclusion: "success", StartedAt: &older,
		CompletedAt: &older, SuiteID: 7005})
	seed.check(checkSeed{ID: 6004, Repo: otherRepo, Name: "build", Conclusion: "failure", StartedAt: &newer,
		CompletedAt: &newer, SuiteID: 7006})
	seed.exec("credit the second pull request to the other repository", `
		update pull_request_heads set repo = $1 where number = 61`, otherRepo)

	answer, _ := seed.holds(key, held)
	requireHold(t, seed.one(answer, key).Hold, holdReview)
	requireHold(t, seed.one(answer, held).Hold, holdCheck)
}

// TestOnlyAFailureIsAFailedCheck holds the check hold to the outcome failure: the newest run of a
// check name that was cancelled, timed out, failed to start, waits for an action or went stale
// does not hold the pull request, and a failed one is the control.
func TestOnlyAFailureIsAFailedCheck(t *testing.T) {
	for _, conclusion := range []string{"cancelled", "timed_out", "startup_failure", "action_required", "stale"} {
		t.Run(conclusion, func(t *testing.T) {
			seed := openSeeded(t)
			key := seed.scope("PUL-30")
			held := seed.issue("PUL", "PUL-31", "in_progress")
			seed.pull(pullSeed{Number: 62, Issue: key})
			seed.pull(pullSeed{Number: 63, Issue: held})
			at := before(5)
			seed.check(checkSeed{ID: 6011, Name: "build", Conclusion: conclusion, StartedAt: &at, CompletedAt: &at, SuiteID: 7013})
			seed.check(checkSeed{ID: 6012, Repo: otherRepo, Name: "build", Conclusion: "failure", StartedAt: &at, CompletedAt: &at, SuiteID: 7014})
			seed.exec("credit the second pull request to the other repository", `
				update pull_request_heads set repo = $1 where number = 63`, otherRepo)

			answer, _ := seed.holds(key, held)
			requireHold(t, seed.one(answer, key).Hold, holdReview)
			requireHold(t, seed.one(answer, held).Hold, holdCheck)
		})
	}
}

// TestAFailingCheckHoldsFromWhenItFailed: a failing check holds from its completion, the moment it
// failed, not from its start; one with no completion time has no time of its own, is ordered by its
// receipt, and moves nothing.
func TestAFailingCheckHoldsFromWhenItFailed(t *testing.T) {
	seed := openSeeded(t)
	key := seed.scope("PUL-10")
	timed := seed.scope("PUL-15")
	seed.pull(pullSeed{Number: 70, Issue: key})
	seed.pull(pullSeed{Number: 71, Issue: timed, Head: headTwo})
	stored := before(6)
	seed.check(checkSeed{ID: 7001, Name: "lint", Conclusion: "failure", SuiteID: 7007, StoredAt: &stored})
	started, failed := before(9), before(7)
	seed.check(checkSeed{ID: 7002, Head: headTwo, Name: "test", Conclusion: "failure", SuiteID: 7008,
		StartedAt: &started, CompletedAt: &failed})

	answer, _ := seed.holds(key, timed)
	pull := seed.one(answer, key)
	requireHold(t, pull.Hold, holdCheck)
	if pull.Hold.At != nil || pull.Hold.Received == nil || !pull.Hold.Received.Equal(stored) {
		t.Fatalf("an undated failing check holds from %s, received %s; want no time of its own and its receipt %s",
			when(pull.Hold.At), when(pull.Hold.Received), stored.Format(time.RFC3339))
	}
	if move, moved := answer.Moves[key]; moved {
		t.Fatalf("an undated check moves the issue: %+v", move)
	}
	requireSince(t, seed.one(answer, timed).Hold, failed)
}

// TestAChangeRequestHoldsThePullRequestUntilItIsCancelled: Dispatch keeps one row of each
// reviewer, so a dismissal or a later approval of that reviewer rewrites the row and the hold goes.
func TestAChangeRequestHoldsThePullRequestUntilItIsCancelled(t *testing.T) {
	seed := openSeeded(t)
	key := seed.scope("PUL-11")
	seed.windowRepo(pullRepo)
	seed.pull(pullSeed{Number: 80, Issue: key, Author: "author@example.test"})
	requested := before(4)
	seed.review(pullRepo, 80, "sample-reviewer", "CHANGES_REQUESTED", headOne, requested, 80)

	answer, _ := seed.holds(key)
	pull := seed.one(answer, key)
	requireHold(t, pull.Hold, holdChanges)
	requireSince(t, pull.Hold, requested)

	seed.review(pullRepo, 80, "sample-reviewer", "DISMISSED", headOne, requested, 80)
	dismissed, _ := seed.holds(key)
	requireHold(t, seed.one(dismissed, key).Hold, holdReview)
}

// TestAnApprovalHoldsForAMergeOnlyWhileItNamesTheCurrentHead: an approval of the current head waits
// on a merge, and one of an older commit and one that names no commit wait on review from when the
// current head was pushed.
func TestAnApprovalHoldsForAMergeOnlyWhileItNamesTheCurrentHead(t *testing.T) {
	seed := openSeeded(t)
	key := seed.scope("PUL-12")
	seed.windowRepo(pullRepo)
	seed.pull(pullSeed{Number: 90, Issue: key, Author: "author@example.test"})
	approved := before(5)
	seed.review(pullRepo, 90, "sample-reviewer", "APPROVED", headOne, approved, 90)

	answer, _ := seed.holds(key)
	pull := seed.one(answer, key)
	requireHold(t, pull.Hold, holdMerge)
	requireSince(t, pull.Hold, approved)

	moved := before(3)
	seed.exec("push a new head", `update pull_request_heads set head_sha = $1, head_before_sha = $2 where number = 90`,
		headTwo, headOne)
	seed.formerHead(pullRepo, 90, headOne, moved)
	older, _ := seed.holds(key)
	pull = seed.one(older, key)
	requireHold(t, pull.Hold, holdReview)
	requireSince(t, pull.Hold, moved)
	if move := older.Moves[key]; move.What != "commit on #90" || !move.At.Equal(moved) {
		t.Fatalf("the push does not date the movement: %+v", move)
	}

	seed.review(pullRepo, 90, "sample-reviewer", "APPROVED", "", before(2.5), 91)
	unnamed, _ := seed.holds(key)
	pull = seed.one(unnamed, key)
	requireHold(t, pull.Hold, holdReview)
	requireSince(t, pull.Hold, moved)
}

// TestAReviewReplacedAfterTheCutIsNotReadAsTheStateAtTheCut: the review table keeps each
// reviewer's newest review alone, so a review submitted or dismissed after the cut hides what that
// reviewer's review was at the cut. The page reads no state from it and says that reviews before
// the cut are not kept; a review the cut already held is the control.
func TestAReviewReplacedAfterTheCutIsNotReadAsTheStateAtTheCut(t *testing.T) {
	seed := openSeeded(t)
	key := seed.scope("PUL-13")
	seed.windowRepo(pullRepo)
	seed.pull(pullSeed{Number: 91, Issue: key, Author: "author@example.test"})
	seed.review(pullRepo, 91, "sample-reviewer", "APPROVED", headOne, before(5), 95)
	answer, facts := seed.holds(key)
	requireHold(t, seed.one(answer, key).Hold, holdMerge)
	if slices.Contains(facts.notes(), reviewsReplaced) {
		t.Fatalf("the page notes %q with no review after the cut", reviewsReplaced)
	}

	seed.review(pullRepo, 91, "sample-reviewer", "CHANGES_REQUESTED", headOne, cut.Add(time.Hour), 96)
	answer, facts = seed.holds(key)
	requireHold(t, seed.one(answer, key).Hold, holdReview)
	if !slices.Contains(facts.notes(), reviewsReplaced) {
		t.Fatalf("a change request after the cut leaves the notes %v, want %q", facts.notes(), reviewsReplaced)
	}

	seed.review(pullRepo, 91, "sample-reviewer", "DISMISSED", headOne, before(5), 97)
	seed.exec("the dismissal after the cut", `
		insert into merge_window_events (repo, number, head, kind, source, source_id, event_at, recorded_at)
		values ($1, 91, $2, 'review_dismissed', 'github', '97', $3, $3)`, pullRepo, headOne, cut.Add(time.Hour))
	answer, facts = seed.holds(key)
	requireHold(t, seed.one(answer, key).Hold, holdReview)
	if !slices.Contains(facts.notes(), reviewsReplaced) {
		t.Fatalf("a dismissal after the cut leaves the notes %v, want %q", facts.notes(), reviewsReplaced)
	}
}

// TestAPullRequestWithNoSavedHeadMovementHoldsForReviewFromNoKnownTime: no record gives when the
// current head commit first appeared, so the review hold has no start.
func TestAPullRequestWithNoSavedHeadMovementHoldsForReviewFromNoKnownTime(t *testing.T) {
	seed := openSeeded(t)
	key := seed.scope("PUL-13")
	seed.windowRepo(pullRepo)
	seed.pull(pullSeed{Number: 100, Issue: key})

	answer, _ := seed.holds(key)
	pull := seed.one(answer, key)
	requireHold(t, pull.Hold, holdReview)
	if pull.Hold.At != nil {
		t.Fatalf("the hold names a start: %s", when(pull.Hold.At))
	}
}

// TestGitHubsMergeQueueHoldsThePullRequest: the control is a removal from the queue, after which
// the approval holds it for a merge.
func TestGitHubsMergeQueueHoldsThePullRequest(t *testing.T) {
	seed := openSeeded(t)
	key := seed.scope("PUL-14")
	seed.windowRepo(pullRepo)
	seed.pull(pullSeed{Number: 110, Issue: key, Author: "author@example.test"})
	seed.review(pullRepo, 110, "sample-reviewer", "APPROVED", headOne, before(6), 110)
	queued := before(2.5)
	seed.windowFacts(pullRepo, 110, headOne, nil, true, headOne, nil)
	seed.queueEvent(pullRepo, 110, headOne, "added_to_merge_queue", queued)

	answer, _ := seed.holds(key)
	pull := seed.one(answer, key)
	requireHold(t, pull.Hold, holdQueue)
	requireSince(t, pull.Hold, queued)

	seed.windowFacts(pullRepo, 110, headOne, nil, false, "", nil)
	seed.queueEvent(pullRepo, 110, headOne, "removed_from_merge_queue", before(2.4))
	left, _ := seed.holds(key)
	requireHold(t, seed.one(left, key).Hold, holdMerge)
}

// TestDispatchsOwnMergeBotHoldsThePullRequest: the merge bot's staging, and a pull request the
// window freed that the bot has not staged, each hold it in the queue.
func TestDispatchsOwnMergeBotHoldsThePullRequest(t *testing.T) {
	seed := openSeeded(t)
	key := seed.scope("PUL-15")
	seed.windowRepo(pullRepo)
	seed.pull(pullSeed{Number: 120, Issue: key})
	seed.review(pullRepo, 120, "sample-reviewer", "APPROVED", headOne, before(6), 120)
	ready := before(4)
	seed.decision(pullRepo, 120, headOne, "free")
	seed.readiness(pullRepo, 120, ready)

	answer, _ := seed.holds(key)
	pull := seed.one(answer, key)
	requireHold(t, pull.Hold, holdQueue)
	requireSince(t, pull.Hold, ready)

	staged := before(3)
	seed.staging(pullRepo, 120, staged)
	held, _ := seed.holds(key)
	pull = seed.one(held, key)
	requireHold(t, pull.Hold, holdQueue)
	requireSince(t, pull.Hold, staged)

	seed.exec("end the staging", `update merge_bot_stagings set ended_at = now(), verdict = 'passed'`)
	seed.decision(pullRepo, 120, headOne, "held")
	ended, _ := seed.holds(key)
	requireHold(t, seed.one(ended, key).Hold, holdMerge)
}

// TestTheNewestHoldDecides: the newest record holds, whichever kind it is. The control runs the
// same two records in each order.
func TestTheNewestHoldDecides(t *testing.T) {
	seed := openSeeded(t)
	key := seed.scope("PUL-16")
	seed.windowRepo(pullRepo)
	seed.pull(pullSeed{Number: 130, Issue: key})
	failed := before(6)
	seed.check(checkSeed{ID: 13001, Name: "unit tests", Conclusion: "failure", StartedAt: &failed,
		CompletedAt: &failed, SuiteID: 7013})
	seed.review(pullRepo, 130, "sample-reviewer", "CHANGES_REQUESTED", headOne, before(4), 130)

	answer, _ := seed.holds(key)
	requireHold(t, seed.one(answer, key).Hold, holdChanges)

	seed.review(pullRepo, 130, "sample-reviewer", "CHANGES_REQUESTED", headOne, before(8), 130)
	older, _ := seed.holds(key)
	requireHold(t, seed.one(older, key).Hold, holdCheck)
}

// TestADraftIsHeldByItsAuthorOnlyAtTheHeadTheWindowRead: a draft state read at another head says
// nothing about the current one.
func TestADraftIsHeldByItsAuthorOnlyAtTheHeadTheWindowRead(t *testing.T) {
	seed := openSeeded(t)
	key := seed.scope("PUL-17")
	seed.windowRepo(pullRepo)
	seed.pull(pullSeed{Number: 140, Issue: key, Author: "author@example.test"})
	draft := true
	seed.windowFacts(pullRepo, 140, headOne, &draft, false, "", nil)

	answer, _ := seed.holds(key)
	requireHold(t, seed.one(answer, key).Hold, holdDraft)

	seed.windowFacts(pullRepo, 140, headTwo, &draft, false, "", nil)
	other, _ := seed.holds(key)
	requireHold(t, seed.one(other, key).Hold, holdReview)
}

// TestAPullRequestDispatchHasNotReadSaysSo: a row with no read time is one GitHub may have moved
// since, and the page says that some pull requests are not read. The control is the same row once
// a read stamps it.
func TestAPullRequestDispatchHasNotReadSaysSo(t *testing.T) {
	seed := openSeeded(t)
	key := seed.scope("PUL-18")
	seed.pull(pullSeed{Number: 150, Issue: key})
	seed.exec("leave the pull request unread", `update pull_request_heads set checked_at = null where number = 150`)

	answer, facts := seed.holds(key)
	seed.one(answer, key)
	if !slices.Contains(facts.notes(), "pull requests not read from GitHub") {
		t.Fatalf("the page does not say a pull request is not read: %v", facts.notes())
	}

	seed.exec("read the pull request", `update pull_request_heads set checked_at = $1 where number = 150`, before(1))
	_, readFacts := seed.holds(key)
	if len(readFacts.notes()) != 0 {
		t.Fatalf("the page still notes %v", readFacts.notes())
	}
}

// TestARecordAfterTheCutIsNoPartOfTheAnswer keeps the cut as the only clock for the records of a
// pull request: a check, a review and a push after it neither move it nor hold it, and the head at
// the cut is the one the later push replaced, so an approval of that head holds it for a merge.
// The control approves the head the later push brought instead, which was not the head at the cut,
// so the pull request waits on review.
func TestARecordAfterTheCutIsNoPartOfTheAnswer(t *testing.T) {
	seed := openSeeded(t)
	key := seed.scope("PUL-23")
	seed.windowRepo(pullRepo)
	seed.pull(pullSeed{Number: 200, Issue: key, Before: headTwo})
	seed.review(pullRepo, 200, "sample-reviewer", "APPROVED", headTwo, before(5), 200)
	later := cut.Add(time.Hour)
	seed.check(checkSeed{ID: 20001, Head: headTwo, Name: "unit tests", Conclusion: "failure", StartedAt: &later,
		CompletedAt: &later, SuiteID: 7020, StoredAt: &later})
	seed.formerHead(pullRepo, 200, headTwo, later)
	seed.review(pullRepo, 200, "later-reviewer", "CHANGES_REQUESTED", headOne, later, 201)

	answer, _ := seed.holds(key)
	requireHold(t, seed.one(answer, key).Hold, holdMerge)
	if move := answer.Moves[key]; !move.At.Equal(before(5)) || move.What != "review on #200" {
		t.Fatalf("a record after the cut moves the issue: %+v", move)
	}

	seed.review(pullRepo, 200, "sample-reviewer", "APPROVED", headOne, before(5), 200)
	current, _ := seed.holds(key)
	requireHold(t, seed.one(current, key).Hold, holdReview)
}

// TestThePullRequestsOfAnIssueComeOldestHoldFirst is the order their words take the first of.
func TestThePullRequestsOfAnIssueComeOldestHoldFirst(t *testing.T) {
	seed := openSeeded(t)
	key := seed.scope("PUL-24")
	seed.windowRepo(pullRepo)
	seed.pull(pullSeed{Number: 210, Issue: key})
	seed.pull(pullSeed{Number: 211, Issue: key})
	seed.review(pullRepo, 210, "sample-reviewer", "CHANGES_REQUESTED", headOne, before(4), 210)
	seed.review(pullRepo, 211, "sample-reviewer", "CHANGES_REQUESTED", headOne, before(9), 211)

	answer, _ := seed.holds(key)
	open := answer.Open[key]
	if len(open) != 2 || open[0].Number != 211 || open[1].Number != 210 {
		t.Fatalf("the pull requests come in the order %+v", open)
	}
}

// TestAReaderThatCannotReadTheCIRecordSaysSo is the control of the check read: a querier that is
// not the store's own reads no check, and the page says that rather than reading a head as green.
func TestAReaderThatCannotReadTheCIRecordSaysSo(t *testing.T) {
	seed := openSeeded(t)
	key := seed.scope("PUL-25")
	seed.pull(pullSeed{Number: 220, Issue: key})
	failed := before(4)
	seed.check(checkSeed{ID: 22001, Name: "unit tests", Conclusion: "failure", StartedAt: &failed,
		CompletedAt: &failed, SuiteID: 7022})

	answer, _ := seed.holds(key)
	requireHold(t, seed.one(answer, key).Hold, holdCheck)

	read := seed.read("PUL", []string{key}, cut)
	read.DB = queriesOnly{read.DB}
	facts := &pageFacts{}
	held, err := readPulls(context.Background(), read, cut, facts)
	if err != nil {
		t.Fatalf("read the open pull requests: %v", err)
	}
	requireHold(t, seed.one(held, key).Hold, holdReview)
	if !slices.Contains(facts.notes(), "checks not read") {
		t.Fatalf("the page does not say the CI record was not read: %v", facts.notes())
	}
}

type queriesOnly struct{ activity.Querier }

// TestAPullRequestsHoldBecomesItsIssuesWords holds the words a pull request gives its issue: a
// failed check on an issue that stands still, red, with how many more failed; an approval that waits
// on a merge in place of the close-to-done words; and a failed check after what moved an issue
// that is moving now.
func TestAPullRequestsHoldBecomesItsIssuesWords(t *testing.T) {
	t.Parallel()
	w := newIssueWorld(t)
	old := w.now.Add(-5 * 24 * anHour)
	at := func(hours float64) *time.Time { return new(w.now.Add(-time.Duration(hours * float64(time.Hour)))) }
	still := w.open("STK-1", "in_progress", old, nil)
	w.claimed(still, "in_progress", "user", "dana@example.test", old)
	w.pull(pullSeed{Number: 40, Issue: still, EventAt: at(30), CheckedAt: at(1)})
	w.pull(pullSeed{Number: 41, Issue: still, EventAt: at(30), CheckedAt: at(1), Head: headTwo})
	w.check(checkSeed{ID: 4001, Name: "unit tests", Conclusion: "failure", StartedAt: at(10), CompletedAt: at(10), SuiteID: 7001, StoredAt: at(10)})
	w.check(checkSeed{ID: 4002, Head: headTwo, Name: "unit tests", Conclusion: "failure", StartedAt: at(4), CompletedAt: at(4), SuiteID: 7002, StoredAt: at(4)})
	w.windowRepo(otherRepo)
	review := w.open("STK-2", "needs_review", old, nil)
	w.pull(pullSeed{Repo: otherRepo, Number: 50, Issue: review, EventAt: at(30), CheckedAt: at(1)})
	w.review(otherRepo, 50, "sample-reviewer", "APPROVED", headOne, *at(30), 50)
	moving := w.open("STK-3", "in_progress", old, nil)
	w.moved(moving, "in_progress", w.now.Add(-time.Minute), nil)
	w.pull(pullSeed{Repo: otherRepo, Number: 60, Issue: moving, EventAt: at(30), CheckedAt: at(1), Head: headTwo})
	w.check(checkSeed{ID: 6001, Repo: otherRepo, Head: headTwo, Name: "build", Conclusion: "failure", StartedAt: at(10), CompletedAt: at(10), SuiteID: 7006, StoredAt: at(10)})

	page := w.board([]string{still, review, moving})
	row := requireRow(t, page, still, activity.GroupStill, "check failed on #40 +1 · 10 h")
	if row.Tone != activity.ToneBad {
		t.Errorf("the failed check's row has tone %q, want bad", row.Tone)
	}
	requireRow(t, page, review, activity.GroupClose, "approved, not merged · 30 h · quiet 30 h")
	row = requireRow(t, page, moving, activity.GroupMoving, "status 1 min ago · check failed on #60 · 10 h")
	if row.Tone != activity.ToneWork {
		t.Errorf("the moving row has tone %q, want work", row.Tone)
	}
	requirePlainWords(t, page)
}

var unshownWords = []string{"lower bound", "recorded", "read model", "credited to", "could not verify",
	"selection", "coverage", "unknown", "active effort", "classified waiting", "min old", "next actor", "wait started"}

func requirePlainWords(t *testing.T, page activity.Page[activity.IssueRow]) {
	t.Helper()
	shown := slices.Clone(page.Open.Notes)
	for _, row := range page.Items {
		shown = append(shown, row.Open.Words)
	}
	for _, text := range shown {
		for _, word := range unshownWords {
			if strings.Contains(strings.ToLower(text), word) {
				t.Errorf("%q uses %q, which the page does not show", text, word)
			}
		}
	}
}
