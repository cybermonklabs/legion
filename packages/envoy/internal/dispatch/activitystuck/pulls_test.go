package activitystuck

import (
	"context"
	"encoding/json"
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

// cut is the clock every test of this file reads at: an hour after the test starts, so a row the
// schema stamps with the database's clock is saved before it. before gives hours before the cut.
var cut = time.Now().UTC().Truncate(time.Second).Add(time.Hour)

func before(hours float64) time.Time {
	return cut.Add(-time.Duration(hours * float64(time.Hour)))
}

// pullSeed is a credited pull request as a test writes it.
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

// pull writes one pull request head credited to an issue, read by Dispatch at the time the seed
// gives, else an hour before the cut.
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

// formerHead writes the head a push replaced, with the time it left.
func (s seeded) formerHead(repo string, number int, sha string, at time.Time) {
	s.t.Helper()
	s.exec("the former head of the pull request", `
		insert into pull_request_former_heads (repo, number, head_sha, event_at) values ($1, $2, $3, $4)`,
		repo, number, sha, at)
}

// review writes one reviewer's newest review, as the merge window keeps it: one row per reviewer,
// which a dismissal or a later review of the same reviewer rewrites.
func (s seeded) review(repo string, number int, reviewer, state, commit string, at time.Time, id int64) {
	s.t.Helper()
	s.exec("the review by "+reviewer, `
		insert into pull_request_reviews (repo, number, reviewer, review_id, state, commit_sha, submitted_at)
		values ($1, $2, $3, $4, $5, $6, $7)
		on conflict (repo, number, reviewer) do update set review_id = excluded.review_id, state = excluded.state,
			commit_sha = excluded.commit_sha, submitted_at = excluded.submitted_at`,
		repo, number, reviewer, id, state, commit, at)
}

// checkSeed is one check run of a head as a test writes it.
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

// check writes one check run of a head, and the workflow run and job that place it in an attempt
// of its suite when the seed names one.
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

// repositoryID is GitHub's id of a seeded repository: the CI record reads a run of a renamed
// repository by that id, so two repositories must not share one.
func repositoryID(repo string) int64 {
	if strings.EqualFold(repo, otherRepo) {
		return 4002
	}
	return 4001
}

// checkURL is the link GitHub gives a check run, as a seeded record holds it.
func checkURL(seed checkSeed) string {
	return fmt.Sprintf("https://github.com/%s/runs/%d", seed.Repo, seed.ID)
}

func nullif(id int64) any {
	if id == 0 {
		return nil
	}
	return id
}

// windowRepo writes the merge window's read of a repository, which is what says that Dispatch
// saves the draft state, the reviews and the merge queue of its pull requests.
func (s seeded) windowRepo(repo string) {
	s.t.Helper()
	s.exec("the merge window's read of "+repo, `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values (lower($1), 'main', $2, '{}', now()) on conflict do nothing`, repo, strings.Repeat("0", 40))
}

// windowFacts writes the merge window's facts of a pull request at a head.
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

// queueEvent writes one merge queue record of GitHub's, as the window journals it.
func (s seeded) queueEvent(repo string, number int, head, kind string, at time.Time) {
	s.t.Helper()
	s.exec("the queue record "+kind, `
		insert into merge_window_events (repo, number, head, kind, source, source_id, event_at)
		values (lower($1), $2, $3, $4, 'github', $3 || $4, $5)`, repo, number, head, kind, at)
}

// decision writes the merge window's verdict on a pull request.
func (s seeded) decision(repo string, number int, head, verdict string) {
	s.t.Helper()
	s.exec("the window's verdict", `
		insert into merge_window_decisions (repo, number, head, verdict) values (lower($1), $2, $3, $4)
		on conflict (repo, number) do update set head = excluded.head, verdict = excluded.verdict`,
		repo, number, head, verdict)
}

// readiness writes when the merge bot first found a pull request ready.
func (s seeded) readiness(repo string, number int, at time.Time) {
	s.t.Helper()
	s.exec("the merge bot's first readiness", `
		insert into merge_bot_first_readiness (repo, number, first_ready_at) values (lower($1), $2, $3)`,
		repo, number, at)
}

// staging writes a staging of the merge bot that holds a pull request and has not ended.
func (s seeded) staging(repo string, number int, at time.Time) {
	s.t.Helper()
	s.exec("the merge bot's staging", `
		insert into merge_bot_stagings (repo, id, group_id, base_sha, members, commits, started_at)
		values (lower($1), $2, $2, 'base', jsonb_build_array(jsonb_build_object('number', $3::int, 'head', $4::text)),
			'[]'::jsonb, $5)`, repo, uuid.NewString(), number, headOne, at)
}

// stuck reads the stuck pull requests of the scope at the cut, with the page's facts, and fails
// the test when a label or a note uses words the page does not show.
func (s seeded) stuck(keys ...string) (PullReads, *pageFacts) {
	s.t.Helper()
	facts := &pageFacts{}
	answer, err := readPulls(context.Background(), s.read("PUL", keys, cut), cut, facts)
	if err != nil {
		s.t.Fatalf("read the stuck pull requests: %v", err)
	}
	requirePlainWords(s.t, answer, facts)
	return answer, facts
}

// unshownWords are words no label of a wait and no note of the page may use; a reason or a basis
// keeps them for the detail page.
var unshownWords = []string{"lower bound", "recorded", "read model", "credited to", "could not verify",
	"selection", "next actor", "wait started"}

// requirePlainWords fails the test when a wait's label or a note of the page uses an unshown word,
// or when a label is not two to five words; a check's label is its name and "failed", and the two
// labels the design keeps longer stand as they are.
func requirePlainWords(t *testing.T, answer PullReads, facts *pageFacts) {
	t.Helper()
	shown := slices.Clone(facts.notes())
	for _, lines := range answer.Lines {
		for _, line := range lines {
			label := line.Line.WaitsOn.Label
			shown = append(shown, label)
			long := line.Line.WaitsOn.Kind == activity.WaitCheck || label == "Approved, not in a merge queue" ||
				strings.HasPrefix(label, "Changes requested by ")
			if words := len(strings.Fields(label)); !long && (words < 2 || words > 5) {
				t.Errorf("the label %q has %d words, want two to five", label, words)
			}
		}
	}
	for _, text := range shown {
		for _, word := range unshownWords {
			if strings.Contains(strings.ToLower(text), word) {
				t.Errorf("%q uses %q, which the page does not show", text, word)
			}
		}
	}
}

// one is the single line of an issue, and fails the test when the issue has no line or more.
func (s seeded) one(answer PullReads, key string) activity.StuckPull {
	s.t.Helper()
	lines := answer.Lines[key]
	if len(lines) != 1 {
		s.t.Fatalf("%s has %d stuck pull requests, want 1: %+v", key, len(lines), lines)
	}
	return lines[0]
}

// scope is a project with one issue, and the pull requests credited to it.
func (s seeded) scope(key string) string {
	s.t.Helper()
	s.project("PUL")
	return s.issue("PUL", key, "in_progress")
}

func text(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func when(value *time.Time) string {
	if value == nil {
		return "<none>"
	}
	return value.UTC().Format(time.RFC3339)
}

func requireWait(t *testing.T, held activity.StuckWait, kind, label string) {
	t.Helper()
	if held.Kind != kind || held.Label != label {
		t.Fatalf("the wait is %s %q, want %s %q (reason %q)", held.Kind, held.Label, kind, label, text(held.Reason))
	}
}

func requireSince(t *testing.T, held activity.StuckWait, want time.Time) {
	t.Helper()
	if held.Since == nil || !held.Since.Equal(want) {
		t.Fatalf("the wait began %s, want %s", when(held.Since), want.Format(time.RFC3339))
	}
	if held.SinceUnknown != nil {
		t.Fatalf("the wait has a start and the reason %q beside it", held.SinceUnknown.Detail)
	}
}

// TestACreditedOpenPullRequestThatNoRecordMovedIsALineOfItsIssue is the prototype's first pull
// case: a credited open pull request whose newest record is older than the inactivity is a line,
// and that record moves the issue it is credited to. The control is the same review inside the
// inactivity, which takes the line away.
func TestACreditedOpenPullRequestThatNoRecordMovedIsALineOfItsIssue(t *testing.T) {
	seed := openSeeded(t)
	key := seed.scope("PUL-1")
	seed.windowRepo(pullRepo)
	seed.pull(pullSeed{Number: 12, Issue: key, Title: "Widen the reader", URL: "https://github.com/Example/Widgets/pull/12"})
	seed.review(pullRepo, 12, "sample-reviewer", "APPROVED", headTwo, before(3), 29)

	answer, _ := seed.stuck(key)
	line := seed.one(answer, key)
	if line.Repo != pullRepo || line.Number != 12 || text(line.Title) != "Widen the reader" {
		t.Fatalf("the line names %s#%d %q", line.Repo, line.Number, text(line.Title))
	}
	if line.URL != "https://github.com/Example/Widgets/pull/12" || len(line.Issues) != 1 || line.Issues[0] != key {
		t.Fatalf("the line links %s and names %v", line.URL, line.Issues)
	}
	if !line.Line.LastMovedAt.Equal(before(3)) || line.Line.LastMovedBy != "Review" {
		t.Fatalf("the line last moved %s by %q, want the review", when(&line.Line.LastMovedAt), line.Line.LastMovedBy)
	}
	move, seen := answer.Moves[key]
	if !seen || !move.At.Equal(before(3)) || move.By != "Review on Example/Widgets#12" {
		t.Fatalf("the issue's pull request move is %+v", move)
	}

	seed.review(pullRepo, 12, "sample-reviewer", "APPROVED", headTwo, before(1), 30)
	moved, _ := seed.stuck(key)
	if len(moved.Lines[key]) != 0 {
		t.Fatalf("a review an hour before the cut leaves the pull request listed: %+v", moved.Lines[key])
	}
	if held := moved.Moves[key]; !held.At.Equal(before(1)) {
		t.Fatalf("the issue's move is %s, want the newer review", when(&held.At))
	}
}

// TestARecordOneMillisecondInsideTheInactivityTakesTheLineAway is the boundary the prototype
// draws for an issue, here for a pull request: a record exactly StuckInactivity before the cut
// still leaves it stuck, and one millisecond later does not.
func TestARecordOneMillisecondInsideTheInactivityTakesTheLineAway(t *testing.T) {
	seed := openSeeded(t)
	key := seed.scope("PUL-2")
	seed.pull(pullSeed{Number: 12, Issue: key})
	boundary := cut.Add(-activity.StuckInactivity)
	seed.review(pullRepo, 12, "sample-reviewer", "APPROVED", headOne, boundary, 1)

	atBoundary, _ := seed.stuck(key)
	if line := seed.one(atBoundary, key); !line.Line.LastMovedAt.Equal(boundary) {
		t.Fatalf("at the boundary the line moved %s", when(&line.Line.LastMovedAt))
	}

	seed.review(pullRepo, 12, "sample-reviewer", "APPROVED", headOne, boundary.Add(time.Millisecond), 1)
	inside, _ := seed.stuck(key)
	if len(inside.Lines[key]) != 0 {
		t.Fatalf("a record one millisecond inside the inactivity leaves the line: %+v", inside.Lines[key])
	}
}

// TestAMergedOrClosedPullRequestIsNoLineAndStillMovesItsIssue is the control of the list's one
// rule about state: only an open pull request is a line, and a merged or closed one still counts
// as movement of the issue it is credited to.
func TestAMergedOrClosedPullRequestIsNoLineAndStillMovesItsIssue(t *testing.T) {
	seed := openSeeded(t)
	key := seed.scope("PUL-3")
	seed.pull(pullSeed{Number: 20, Issue: key, State: "merged"})
	seed.pull(pullSeed{Number: 21, Issue: key, State: "closed"})
	seed.exec("date the merge", `update pull_request_heads set merged_at = $1 where number = 20`, before(10))
	seed.review(pullRepo, 20, "sample-reviewer", "APPROVED", headOne, before(4), 20)
	seed.review(pullRepo, 21, "sample-reviewer", "APPROVED", headOne, before(5), 21)

	answer, _ := seed.stuck(key)
	if len(answer.Lines[key]) != 0 {
		t.Fatalf("a merged or closed pull request is listed: %+v", answer.Lines[key])
	}
	move := answer.Moves[key]
	if !move.At.Equal(before(4)) || move.By != "Review on Example/Widgets#20" {
		t.Fatalf("the merged pull request does not move its issue: %+v", move)
	}

	seed.pull(pullSeed{Number: 22, Issue: key})
	open, _ := seed.stuck(key)
	if line := seed.one(open, key); line.Number != 22 {
		t.Fatalf("the open pull request is not the one listed: %+v", line)
	}
}

// TestAPullRequestCreditedToAnIssueOutsideTheScopeIsNotListed is the control of the selection: the
// list reads the issue keys of the scope and nothing else.
func TestAPullRequestCreditedToAnIssueOutsideTheScopeIsNotListed(t *testing.T) {
	seed := openSeeded(t)
	inside := seed.scope("PUL-4")
	outside := seed.issue("PUL", "PUL-5", "in_progress")
	seed.pull(pullSeed{Number: 30, Issue: inside})
	seed.pull(pullSeed{Number: 31, Issue: outside})

	answer, _ := seed.stuck(inside)
	if line := seed.one(answer, inside); line.Number != 30 {
		t.Fatalf("the scope lists %+v", line)
	}
	if _, moved := answer.Moves[outside]; len(answer.Lines[outside]) != 0 || moved {
		t.Fatalf("an issue outside the scope has lines %+v and the move %+v", answer.Lines[outside], answer.Moves[outside])
	}

	both, _ := seed.stuck(inside, outside)
	if line := seed.one(both, outside); line.Number != 31 {
		t.Fatalf("the wider scope lists %+v for %s", line, outside)
	}
}

// TestAFailingCheckOnTheCurrentHeadHoldsThePullRequest is the prototype's check hold: the failing
// check names the wait, links to itself and dates it at the check's start, and its author acts
// next. The controls are a failing check on an older head and a check that passed, neither of
// which holds it.
func TestAFailingCheckOnTheCurrentHeadHoldsThePullRequest(t *testing.T) {
	seed := openSeeded(t)
	key := seed.scope("PUL-6")
	seed.windowRepo(pullRepo)
	seed.pull(pullSeed{Number: 40, Issue: key, Author: "author@example.test"})
	failed := before(4)
	seed.check(checkSeed{ID: 4001, Name: "unit tests", Conclusion: "failure", StartedAt: &failed, CompletedAt: &failed, SuiteID: 7001})

	answer, _ := seed.stuck(key)
	line := seed.one(answer, key)
	requireWait(t, line.Line.WaitsOn, activity.WaitCheck, "unit tests failed")
	requireSince(t, line.Line.WaitsOn, failed)
	if text(line.Line.WaitsOn.URL) != "https://github.com/Example/Widgets/runs/4001" {
		t.Fatalf("the check wait links %q", text(line.Line.WaitsOn.URL))
	}
	if line.Line.LastMovedBy != "Check" || !line.Line.LastMovedAt.Equal(failed) {
		t.Fatalf("the check does not date the movement: %s by %q", when(&line.Line.LastMovedAt), line.Line.LastMovedBy)
	}
	actor := line.Line.NextActor
	if actor.Kind != activity.ActorPerson || text(actor.Login) != "author@example.test" {
		t.Fatalf("the next actor is %+v, want the author", actor)
	}

	seed.exec("move the failing check to an older head", `update ci_check_runs set head_sha = $1 where check_run_id = 4001`, headTwo)
	older, _ := seed.stuck(key)
	if held := seed.one(older, key).Line.WaitsOn; held.Kind != activity.WaitReview {
		t.Fatalf("a failing check on an older head still holds: %s %q", held.Kind, held.Label)
	}

	seed.exec("put the check back and pass it", `
		update ci_check_runs set head_sha = $1, conclusion = 'success' where check_run_id = 4001`, headOne)
	passed, _ := seed.stuck(key)
	if held := seed.one(passed, key).Line.WaitsOn; held.Kind != activity.WaitReview {
		t.Fatalf("a passing check holds: %s %q", held.Kind, held.Label)
	}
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

	first, _ := seed.stuck(key)
	requireWait(t, seed.one(first, key).Line.WaitsOn, activity.WaitCheck, "flaky failed")

	seed.exec("start a second attempt of the workflow run", `
		insert into ci_workflow_runs (run_id, run_attempt, check_suite_id, repo, head_sha, status, conclusion,
			path, event, updated_at, run_started_at, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery)
		values (8002, 2, 7002, $1, $2, 'in_progress', '', '.github/workflows/ci.yaml', 'pull_request', $3, $3, $3, $3,
			8003, 1, 'seed')`, pullRepo, headOne, before(5))
	again, _ := seed.stuck(key)
	if held := seed.one(again, key).Line.WaitsOn; held.Kind != activity.WaitReview {
		t.Fatalf("the superseded failure still holds: %s %q", held.Kind, held.Label)
	}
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

	answer, _ := seed.stuck(key, held)
	if wait := seed.one(answer, key).Line.WaitsOn; wait.Kind != activity.WaitReview {
		t.Fatalf("a cancelled run that a newer run replaced holds: %s %q", wait.Kind, wait.Label)
	}
	requireWait(t, seed.one(answer, held).Line.WaitsOn, activity.WaitCheck, "build failed")
}

// TestAFailingCheckWithNoStartWaitsFromWhenDispatchSavedIt is the prototype's record start: a
// record with no time of its own dates its wait at its receipt, at or before which it began.
func TestAFailingCheckWithNoStartWaitsFromWhenDispatchSavedIt(t *testing.T) {
	seed := openSeeded(t)
	key := seed.scope("PUL-10")
	seed.pull(pullSeed{Number: 70, Issue: key})
	stored := before(6)
	seed.check(checkSeed{ID: 7001, Name: "lint", Conclusion: "failure", SuiteID: 7007, StoredAt: &stored})

	answer, _ := seed.stuck(key)
	line := seed.one(answer, key)
	requireWait(t, line.Line.WaitsOn, activity.WaitCheck, "lint failed")
	requireSince(t, line.Line.WaitsOn, stored)
	if !strings.Contains(text(line.Line.WaitsOn.SinceBasis), "at or before this") {
		t.Fatalf("the basis does not say the wait began at or before the receipt: %q", text(line.Line.WaitsOn.SinceBasis))
	}
	if line.Line.LastMovedBy != "Saved record of the pull request" {
		t.Fatalf("an undated check dates the movement: %q", line.Line.LastMovedBy)
	}
	if !strings.Contains(text(line.Line.LastMovedReason), "no recorded time") {
		t.Fatalf("the line does not name the undated check: %q", text(line.Line.LastMovedReason))
	}
}

// TestAChangeRequestHoldsThePullRequestUntilItIsCancelled is the prototype's review hold, and its
// control: Dispatch keeps one row of each reviewer, so a dismissal or a later approval of that
// reviewer rewrites the row and the hold goes.
func TestAChangeRequestHoldsThePullRequestUntilItIsCancelled(t *testing.T) {
	seed := openSeeded(t)
	key := seed.scope("PUL-11")
	seed.windowRepo(pullRepo)
	seed.pull(pullSeed{Number: 80, Issue: key, Author: "author@example.test"})
	requested := before(4)
	seed.review(pullRepo, 80, "sample-reviewer", "CHANGES_REQUESTED", headOne, requested, 80)

	answer, _ := seed.stuck(key)
	line := seed.one(answer, key)
	requireWait(t, line.Line.WaitsOn, activity.WaitChangesRequested, "Changes requested by sample-reviewer")
	requireSince(t, line.Line.WaitsOn, requested)
	if text(line.Line.WaitsOn.URL) != "https://github.com/Example/Widgets/pull/80#pullrequestreview-80" {
		t.Fatalf("the change request links %q", text(line.Line.WaitsOn.URL))
	}

	seed.review(pullRepo, 80, "sample-reviewer", "DISMISSED", headOne, requested, 80)
	dismissed, _ := seed.stuck(key)
	held := seed.one(dismissed, key).Line.WaitsOn
	requireWait(t, held, activity.WaitReview, "Not approved")
	if !strings.Contains(text(held.Reason), "A dismissal cancelled each review") {
		t.Fatalf("the wait does not name the dismissal: %q", text(held.Reason))
	}
}

// TestAnApprovalWaitsOnAMergeOnlyWhileItNamesTheCurrentHead is the prototype's approval rule: an
// approval of the current head waits on a merge, one of an older commit and one that names no
// commit wait on review, and each says which.
func TestAnApprovalWaitsOnAMergeOnlyWhileItNamesTheCurrentHead(t *testing.T) {
	seed := openSeeded(t)
	key := seed.scope("PUL-12")
	seed.windowRepo(pullRepo)
	seed.pull(pullSeed{Number: 90, Issue: key, Author: "author@example.test"})
	approved := before(5)
	seed.review(pullRepo, 90, "sample-reviewer", "APPROVED", headOne, approved, 90)

	answer, _ := seed.stuck(key)
	line := seed.one(answer, key)
	requireWait(t, line.Line.WaitsOn, activity.WaitMerge, "Approved, not in a merge queue")
	requireSince(t, line.Line.WaitsOn, approved)
	if text(line.Line.WaitsOn.URL) != "https://github.com/Example/Widgets/pull/90#pullrequestreview-90" {
		t.Fatalf("the merge wait links %q", text(line.Line.WaitsOn.URL))
	}

	moved := before(3)
	seed.exec("push a new head", `update pull_request_heads set head_sha = $1, head_before_sha = $2 where number = 90`,
		headTwo, headOne)
	seed.formerHead(pullRepo, 90, headOne, moved)
	older, _ := seed.stuck(key)
	line = seed.one(older, key)
	requireWait(t, line.Line.WaitsOn, activity.WaitReview, "Approved on an older commit")
	requireSince(t, line.Line.WaitsOn, moved)
	if !strings.Contains(text(line.Line.WaitsOn.Reason), short(headOne)) {
		t.Fatalf("the wait does not name the approved commit: %q", text(line.Line.WaitsOn.Reason))
	}
	if line.Line.LastMovedBy != "New head commit" || !line.Line.LastMovedAt.Equal(moved) {
		t.Fatalf("the push does not date the movement: %s by %q", when(&line.Line.LastMovedAt), line.Line.LastMovedBy)
	}

	seed.review(pullRepo, 90, "sample-reviewer", "APPROVED", "", before(2.5), 91)
	unnamed, _ := seed.stuck(key)
	held := seed.one(unnamed, key).Line.WaitsOn
	requireWait(t, held, activity.WaitReview, "Approval names no commit")
	if held.SinceUnknown != nil {
		t.Fatalf("the wait has no start although the head commit is dated: %q", held.SinceUnknown.Detail)
	}
}

// TestAPullRequestWithNoSavedHeadMovementSaysTheTimeIsNotRecorded is where Dispatch knows less
// than the prototype: no record gives when the current head commit first appeared, so the review
// wait has no start and says why.
func TestAPullRequestWithNoSavedHeadMovementSaysTheTimeIsNotRecorded(t *testing.T) {
	seed := openSeeded(t)
	key := seed.scope("PUL-13")
	seed.windowRepo(pullRepo)
	seed.pull(pullSeed{Number: 100, Issue: key})

	answer, _ := seed.stuck(key)
	line := seed.one(answer, key)
	requireWait(t, line.Line.WaitsOn, activity.WaitReview, "Not approved")
	if line.Line.WaitsOn.Since != nil || line.Line.WaitsOn.SinceUnknown == nil {
		t.Fatalf("the wait names a start: %s", when(line.Line.WaitsOn.Since))
	}
	if line.Line.WaitsOn.SinceUnknown.Reason != activity.ReasonNotRecorded {
		t.Fatalf("the reason is %q", line.Line.WaitsOn.SinceUnknown.Reason)
	}
	if line.Line.LastMovedBy != "Saved record of the pull request" || !line.Line.LastMovedAt.Equal(before(30)) {
		t.Fatalf("the line moved %s by %q", when(&line.Line.LastMovedAt), line.Line.LastMovedBy)
	}
	if !strings.Contains(text(line.Line.LastMovedReason), "newest saved record") {
		t.Fatalf("the line does not say what stands for its movement: %q", text(line.Line.LastMovedReason))
	}
	if actor := line.Line.NextActor; actor.Kind != activity.ActorNone ||
		!strings.Contains(text(actor.Reason), "requested reviewer") {
		t.Fatalf("a wait on review names %+v", actor)
	}
}

// TestGitHubsMergeQueueHoldsThePullRequestAndTheQueueActsNext is the prototype's queue hold, with
// the queue as the next actor. The control is a removal from the queue, after which the queue
// holds nothing.
func TestGitHubsMergeQueueHoldsThePullRequestAndTheQueueActsNext(t *testing.T) {
	seed := openSeeded(t)
	key := seed.scope("PUL-14")
	seed.windowRepo(pullRepo)
	seed.pull(pullSeed{Number: 110, Issue: key, Author: "author@example.test"})
	seed.review(pullRepo, 110, "sample-reviewer", "APPROVED", headOne, before(6), 110)
	queued := before(2.5)
	seed.windowFacts(pullRepo, 110, headOne, nil, true, headOne, nil)
	seed.queueEvent(pullRepo, 110, headOne, "added_to_merge_queue", queued)

	answer, _ := seed.stuck(key)
	line := seed.one(answer, key)
	requireWait(t, line.Line.WaitsOn, activity.WaitQueue, "In GitHub's merge queue")
	requireSince(t, line.Line.WaitsOn, queued)
	actor := line.Line.NextActor
	if actor.Kind != activity.ActorMergeQueue || text(actor.URL) != "https://github.com/Example/Widgets/pull/110" {
		t.Fatalf("the next actor is %+v, want the merge queue", actor)
	}

	seed.windowFacts(pullRepo, 110, headOne, nil, false, "", nil)
	seed.queueEvent(pullRepo, 110, headOne, "removed_from_merge_queue", before(2.4))
	left, _ := seed.stuck(key)
	if held := seed.one(left, key).Line.WaitsOn; held.Kind != activity.WaitMerge {
		t.Fatalf("a pull request out of the queue still waits on it: %s %q", held.Kind, held.Label)
	}
}

// TestDispatchsOwnMergeBotHoldsThePullRequestAndTheLabelSaysWhichQueue is what Dispatch knows and
// the prototype could not see: the merge bot's staging, and a pull request the window freed that
// the bot has not staged.
func TestDispatchsOwnMergeBotHoldsThePullRequestAndTheLabelSaysWhichQueue(t *testing.T) {
	seed := openSeeded(t)
	key := seed.scope("PUL-15")
	seed.windowRepo(pullRepo)
	seed.pull(pullSeed{Number: 120, Issue: key})
	seed.review(pullRepo, 120, "sample-reviewer", "APPROVED", headOne, before(6), 120)
	ready := before(4)
	seed.decision(pullRepo, 120, headOne, "free")
	seed.readiness(pullRepo, 120, ready)

	answer, _ := seed.stuck(key)
	line := seed.one(answer, key)
	requireWait(t, line.Line.WaitsOn, activity.WaitQueue, "Waiting for Dispatch's merge bot")
	requireSince(t, line.Line.WaitsOn, ready)

	staged := before(3)
	seed.staging(pullRepo, 120, staged)
	held, _ := seed.stuck(key)
	line = seed.one(held, key)
	requireWait(t, line.Line.WaitsOn, activity.WaitQueue, "Staged by Dispatch's merge bot")
	requireSince(t, line.Line.WaitsOn, staged)

	seed.exec("end the staging", `update merge_bot_stagings set ended_at = now(), verdict = 'passed'`)
	seed.decision(pullRepo, 120, headOne, "held")
	ended, _ := seed.stuck(key)
	if wait := seed.one(ended, key).Line.WaitsOn; wait.Kind != activity.WaitMerge {
		t.Fatalf("an ended staging still holds: %s %q", wait.Kind, wait.Label)
	}
}

// TestTheNewestHoldDecidesTheWait is the prototype's ranking of the holds (stuck.ts:903-907): the
// newest record holds, whichever kind it is. The control runs the same two records in each order.
func TestTheNewestHoldDecidesTheWait(t *testing.T) {
	seed := openSeeded(t)
	key := seed.scope("PUL-16")
	seed.windowRepo(pullRepo)
	seed.pull(pullSeed{Number: 130, Issue: key})
	failed := before(6)
	seed.check(checkSeed{ID: 13001, Name: "unit tests", Conclusion: "failure", StartedAt: &failed,
		CompletedAt: &failed, SuiteID: 7013})
	seed.review(pullRepo, 130, "sample-reviewer", "CHANGES_REQUESTED", headOne, before(4), 130)

	answer, _ := seed.stuck(key)
	requireWait(t, seed.one(answer, key).Line.WaitsOn, activity.WaitChangesRequested, "Changes requested by sample-reviewer")

	seed.review(pullRepo, 130, "sample-reviewer", "CHANGES_REQUESTED", headOne, before(8), 130)
	older, _ := seed.stuck(key)
	requireWait(t, seed.one(older, key).Line.WaitsOn, activity.WaitCheck, "unit tests failed")
}

// TestADraftWaitsOnItsAuthorAndOnlyAtTheHeadTheWindowRead is the prototype's draft case, with the
// control Dispatch needs: a draft state read at another head says nothing about the current one.
func TestADraftWaitsOnItsAuthorAndOnlyAtTheHeadTheWindowRead(t *testing.T) {
	seed := openSeeded(t)
	key := seed.scope("PUL-17")
	seed.windowRepo(pullRepo)
	seed.pull(pullSeed{Number: 140, Issue: key, Author: "author@example.test"})
	draft := true
	seed.windowFacts(pullRepo, 140, headOne, &draft, false, "", nil)

	answer, _ := seed.stuck(key)
	line := seed.one(answer, key)
	requireWait(t, line.Line.WaitsOn, activity.WaitNone, "Still a draft")
	if !strings.Contains(text(line.Line.WaitsOn.Reason), "mark it ready for review") {
		t.Fatalf("the draft wait says %q", text(line.Line.WaitsOn.Reason))
	}
	if actor := line.Line.NextActor; text(actor.Login) != "author@example.test" {
		t.Fatalf("a draft's next actor is %+v", actor)
	}

	seed.windowFacts(pullRepo, 140, headTwo, &draft, false, "", nil)
	other, _ := seed.stuck(key)
	held := seed.one(other, key).Line.WaitsOn
	if held.Kind != activity.WaitReview {
		t.Fatalf("a draft state read at another head decides the current one: %s %q", held.Kind, held.Label)
	}
	if !strings.Contains(text(held.Reason), "no draft state at the current head") {
		t.Fatalf("the wait does not say the draft state is missing: %q", text(held.Reason))
	}
}

// TestAPullRequestDispatchHasNotReadIsNotListedAndTheCountSaysSo is the prototype's behind rule,
// and the one Dispatch records: a row with no read time is one GitHub may have moved since, so it
// is not listed and the count is unknown with that reason. The control is the same row once a
// read stamps it.
func TestAPullRequestDispatchHasNotReadIsNotListedAndTheCountSaysSo(t *testing.T) {
	seed := openSeeded(t)
	key := seed.scope("PUL-18")
	unread := time.Time{}
	seed.pull(pullSeed{Number: 150, Issue: key, CheckedAt: &unread})
	seed.exec("leave the pull request unread", `update pull_request_heads set checked_at = null where number = 150`)
	seed.review(pullRepo, 150, "sample-reviewer", "APPROVED", headOne, before(5), 150)

	answer, facts := seed.stuck(key)
	if len(answer.Lines[key]) != 0 {
		t.Fatalf("an unread pull request is listed: %+v", answer.Lines[key])
	}
	total, unknownTotal := facts.total(0)
	if total != nil || unknownTotal == nil || unknownTotal.Reason != activity.ReasonSourceBehind {
		t.Fatalf("the count is %v beside %+v", total, unknownTotal)
	}
	if move := answer.Moves[key]; !strings.Contains(text(move.Reason), "has not read Example/Widgets#150") {
		t.Fatalf("the issue's move does not name the unread pull request: %+v", move)
	}

	seed.exec("read the pull request", `update pull_request_heads set checked_at = $1 where number = 150`, before(1))
	read, readFacts := seed.stuck(key)
	if line := seed.one(read, key); line.Number != 150 {
		t.Fatalf("a read pull request is not listed: %+v", line)
	}
	if _, unknownAgain := readFacts.total(1); unknownAgain != nil {
		t.Fatalf("the count is still unknown: %+v", unknownAgain)
	}
}

// TestAnOpenPullRequestWithNoDatedRecordIsNotListed is the prototype's count of the pull requests
// no record dates: with neither a head change, a review, a check nor a saved event time, the list
// cannot say when it last moved, so it is not listed and the count says so.
func TestAnOpenPullRequestWithNoDatedRecordIsNotListed(t *testing.T) {
	seed := openSeeded(t)
	key := seed.scope("PUL-19")
	seed.pull(pullSeed{Number: 160, Issue: key})
	seed.exec("forget the pull request's event time", `update pull_request_heads set event_at = null where number = 160`)

	answer, facts := seed.stuck(key)
	if len(answer.Lines[key]) != 0 {
		t.Fatalf("a pull request with no dated record is listed: %+v", answer.Lines[key])
	}
	total, unknownTotal := facts.total(0)
	if total != nil || unknownTotal == nil || unknownTotal.Reason != activity.ReasonNotRecorded {
		t.Fatalf("the count is %v beside %+v", total, unknownTotal)
	}
	if unknownTotal.Detail != "Pull requests with no dated step" {
		t.Fatalf("the reason is %q", unknownTotal.Detail)
	}
}

// TestAPullRequestOutsideTheMergeWindowsRepositoriesSaysWhatIsNotSaved is the coverage the
// prototype states for the whole page, here for each line: outside the repositories the merge
// window reads, no draft state, review or merge queue record is saved, and the line says so
// rather than reading the absence as a fact.
func TestAPullRequestOutsideTheMergeWindowsRepositoriesSaysWhatIsNotSaved(t *testing.T) {
	seed := openSeeded(t)
	key := seed.scope("PUL-20")
	seed.pull(pullSeed{Number: 170, Issue: key})

	answer, facts := seed.stuck(key)
	line := seed.one(answer, key)
	if !strings.Contains(text(line.Line.WaitsOn.Reason), "The merge window does not read example/widgets") {
		t.Fatalf("the line does not name the limit: %q", text(line.Line.WaitsOn.Reason))
	}
	if len(facts.notes()) == 0 || !slices.Contains(facts.notes(), "No draft, review or queue data for example/widgets") {
		t.Fatalf("the page does not name the limit: %v", facts.notes())
	}

	seed.windowRepo(pullRepo)
	inside, _ := seed.stuck(key)
	held := seed.one(inside, key).Line.WaitsOn
	if strings.Contains(text(held.Reason), "does not read") {
		t.Fatalf("a repository the window reads still names the limit: %q", text(held.Reason))
	}
}

// TestTheNextActorIsTheAuthorThenTheClaimHolderThenTheAssignee is the prototype's actor order
// (stuck.ts:1078-1118) with the author Dispatch names: a failed check waits on the author, else the
// claim holder of the credited issue; a merge waits on the claim holder, else the assignee, else
// the author. Claims and assignees are read from the issue's events at the cut.
func TestTheNextActorIsTheAuthorThenTheClaimHolderThenTheAssignee(t *testing.T) {
	seed := openSeeded(t)
	key := seed.scope("PUL-21")
	seed.pull(pullSeed{Number: 180, Issue: key, Author: "author@example.test"})
	failed := before(4)
	seed.check(checkSeed{ID: 18001, Name: "unit tests", Conclusion: "failure", StartedAt: &failed,
		CompletedAt: &failed, SuiteID: 7018})
	seed.state(key, "issue.created", map[string]any{"assignee": "owner@example.test"}, before(40))
	seed.state(key, "issue.claimed", map[string]any{"assignee": "owner@example.test",
		"claim": claimOf("session", "fixer-session", before(30))}, before(30))

	answer, _ := seed.stuck(key)
	if actor := seed.one(answer, key).Line.NextActor; text(actor.Login) != "author@example.test" {
		t.Fatalf("the author does not act on a failed check: %+v", actor)
	}

	seed.exec("forget the author", `update pull_request_heads set pull_request_author = null where number = 180`)
	claimed, _ := seed.stuck(key)
	actor := seed.one(claimed, key).Line.NextActor
	if actor.Kind != activity.ActorSession || text(actor.Session) != "fixer-session" {
		t.Fatalf("the claim holder does not act: %+v", actor)
	}
	if !strings.Contains(text(actor.Reason), "do not name the pull request's author") {
		t.Fatalf("the actor does not say the author is missing: %q", text(actor.Reason))
	}

	seed.exec("pass the check", `update ci_check_runs set conclusion = 'success' where check_run_id = 18001`)
	seed.review(pullRepo, 180, "sample-reviewer", "APPROVED", headOne, before(5), 180)
	seed.state(key, "issue.released", map[string]any{"assignee": "owner@example.test", "claim": nil}, before(20))
	assigned, _ := seed.stuck(key)
	line := seed.one(assigned, key).Line
	requireWait(t, line.WaitsOn, activity.WaitMerge, "Approved, not in a merge queue")
	if text(line.NextActor.Login) != "owner@example.test" {
		t.Fatalf("the assignee does not act on a merge: %+v", line.NextActor)
	}

	seed.state(key, "issue.updated", map[string]any{"assignee": nil, "claim": nil}, before(19))
	nobody, _ := seed.stuck(key)
	if actor := seed.one(nobody, key).Line.NextActor; actor.Kind != activity.ActorNone {
		t.Fatalf("somebody acts with no author, claim or assignee: %+v", actor)
	}
}

// TestAClaimMadeAfterTheCutDoesNotNameTheNextActor keeps the cut as the only clock: a claim taken
// after it is no claim at that moment.
func TestAClaimMadeAfterTheCutDoesNotNameTheNextActor(t *testing.T) {
	seed := openSeeded(t)
	key := seed.scope("PUL-22")
	seed.pull(pullSeed{Number: 190, Issue: key})
	failed := before(4)
	seed.check(checkSeed{ID: 19001, Name: "unit tests", Conclusion: "failure", StartedAt: &failed,
		CompletedAt: &failed, SuiteID: 7019})
	seed.state(key, "issue.created", map[string]any{}, before(40))
	seed.state(key, "issue.claimed", map[string]any{"claim": claimOf("user", "lead@example.test", before(2))}, before(2))

	answer, _ := seed.stuck(key)
	if actor := seed.one(answer, key).Line.NextActor; text(actor.Login) != "lead@example.test" {
		t.Fatalf("the claim holder does not act: %+v", actor)
	}

	seed.exec("move the claim after the cut", `update events set created_at = $2 where issue_key = $1 and type = 'issue.claimed'`,
		key, cut.Add(time.Minute))
	later, _ := seed.stuck(key)
	if actor := seed.one(later, key).Line.NextActor; actor.Kind != activity.ActorNone {
		t.Fatalf("a claim taken after the cut acts: %+v", actor)
	}
}

// state writes one state event of an issue: the whole issue, as Dispatch writes it, with the
// fields the test gives; a claim event carries the claim, and every later state event carries it
// again or clears it.
func (s seeded) state(issue, kind string, fields map[string]any, at time.Time) {
	s.t.Helper()
	payload := map[string]any{"key": issue, "title": issue, "status": "in_progress"}
	for name, value := range fields {
		payload[name] = value
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		s.t.Fatalf("build the payload of %s: %v", issue, err)
	}
	s.event(issue, kind, "user", "seed@example.test", string(raw), at)
}

// claimOf is a claim as an issue's state event carries it.
func claimOf(kind, id string, at time.Time) map[string]any {
	return map[string]any{"actor": map[string]any{"kind": kind, "id": id}, "at": at.Format(time.RFC3339Nano)}
}

// TestARecordAfterTheCutIsNoPartOfTheAnswer keeps the cut as the only clock for the records of a
// pull request: a check, a review and a push after it neither move the line nor hold it, and the
// head at the cut is the one the later push replaced, so an approval of that head waits on a merge.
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

	answer, _ := seed.stuck(key)
	line := seed.one(answer, key)
	if line.Line.LastMovedBy != "Review" || !line.Line.LastMovedAt.Equal(before(5)) {
		t.Fatalf("a record after the cut moves the line: %s by %q", when(&line.Line.LastMovedAt), line.Line.LastMovedBy)
	}
	requireWait(t, line.Line.WaitsOn, activity.WaitMerge, "Approved, not in a merge queue")
	if move := answer.Moves[key]; !move.At.Equal(before(5)) {
		t.Fatalf("a record after the cut moves the issue: %+v", move)
	}

	seed.review(pullRepo, 200, "sample-reviewer", "APPROVED", headOne, before(5), 200)
	current, _ := seed.stuck(key)
	requireWait(t, seed.one(current, key).Line.WaitsOn, activity.WaitReview, "Approved on an older commit")
}

// TestTheLinesOfAnIssueComeOldestWaitFirst is the order the list draws them in.
func TestTheLinesOfAnIssueComeOldestWaitFirst(t *testing.T) {
	seed := openSeeded(t)
	key := seed.scope("PUL-24")
	seed.windowRepo(pullRepo)
	seed.pull(pullSeed{Number: 210, Issue: key})
	seed.pull(pullSeed{Number: 211, Issue: key})
	seed.review(pullRepo, 210, "sample-reviewer", "CHANGES_REQUESTED", headOne, before(4), 210)
	seed.review(pullRepo, 211, "sample-reviewer", "CHANGES_REQUESTED", headOne, before(9), 211)

	answer, _ := seed.stuck(key)
	lines := answer.Lines[key]
	if len(lines) != 2 || lines[0].Number != 211 || lines[1].Number != 210 {
		t.Fatalf("the lines come in the order %+v", lines)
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

	answer, _ := seed.stuck(key)
	requireWait(t, seed.one(answer, key).Line.WaitsOn, activity.WaitCheck, "unit tests failed")

	read := seed.read("PUL", []string{key}, cut)
	read.DB = queriesOnly{read.DB}
	facts := &pageFacts{}
	held, err := readPulls(context.Background(), read, cut, facts)
	if err != nil {
		t.Fatalf("read the stuck pull requests: %v", err)
	}
	requirePlainWords(t, held, facts)
	if wait := seed.one(held, key).Line.WaitsOn; wait.Kind != activity.WaitReview {
		t.Fatalf("a reader that reads no check still names one: %s %q", wait.Kind, wait.Label)
	}
	if !slices.Contains(facts.notes(), "Checks not read") {
		t.Fatalf("the page does not say the CI record was not read: %v", facts.notes())
	}
}

// queriesOnly is a querier that runs statements and is not the store's own reader, as a caller
// that hands the readers a transaction of its own would be.
type queriesOnly struct{ activity.Querier }
