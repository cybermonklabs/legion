package activityopen

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/activity"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// creditedPulls reads every pull request Dispatch credits to an issue of the scope, as it stood at
// the cut $2, with the times of the records that move it and the facts its wait is decided from.
// A pull request has one row under every spelling of its repository
// (delivery.HeadWinsItsSpellings), and its key is that repository and its number, so it is
// credited to one issue. Its head at the cut is the head a push after the cut replaced, the
// earliest such push deciding, else its current head. The CI record and the merge window's tables
// are read without regard to the case of the repository, and the row of the credited spelling
// wins. A journal entry of the merge window whose time is its receipt (event_at = recorded_at)
// dates no movement.
const creditedPulls = `
	with credited as materialized (
		select h.repo, h.number, h.issue_key, h.state, h.title, h.url, h.head_sha, h.head_before_sha,
			coalesce(h.pull_request_author, '') as author, h.event_at, h.checked_at, h.attribution_complete,
			h.opened_at, coalesce(h.merged_at, h.closed_at) as ended_at
		from pull_request_heads h
		where h.issue_key = any($1::text[]) and ` + delivery.HeadWinsItsSpellings + `
	), placed as materialized (
		select c.*, coalesce(later.head_sha, c.head_sha) as head_then, later.head_sha is not null as replaced
		from credited c
		left join lateral (
			select f.head_sha from pull_request_former_heads f
			where lower(f.repo) = lower(c.repo) and f.number = c.number and f.event_at > $2
			order by f.event_at, f.head_sha limit 1
		) later on true
	), lives as (
		select c.repo, c.number, c.head_sha as sha from credited c
		union
		select c.repo, c.number, f.head_sha from credited c
		join pull_request_former_heads f on lower(f.repo) = lower(c.repo) and f.number = c.number
	)
	select c.repo, c.number, c.issue_key, c.state, c.title, c.url, c.head_then, c.author,
		c.event_at, c.checked_at is null, c.attribution_complete, c.opened_at, c.ended_at,
		greatest(pushed.at, journal.pushed_at), least(arrived.at, journal.arrived_at),
		greatest(reviewed.at, journal.reviewed_at), coalesce(journal.undated, 0),
		checked.at, coalesce(checked.undated, 0),
		window_repo.repo is not null, facts.draft, coalesce(facts.head_sha, ''),
		coalesce(facts.queued, false), coalesce(facts.queue_head, ''), coalesce(facts.unread, '{}'::text[]),
		facts.updated_at, coalesce(drafted.kind, ''),
		coalesce(queued.kind, ''), queued.event_at, coalesce(queued.receipt, false),
		coalesce(decision.verdict, ''), coalesce(decision.head, ''), staging.started_at, ready.first_ready_at
	from placed c
	left join lateral (
		select max(f.event_at) as at from pull_request_former_heads f
		where lower(f.repo) = lower(c.repo) and f.number = c.number and f.event_at <= $2
	) pushed on true
	left join lateral (
		select max(f.event_at) as at from pull_request_former_heads f
		where lower(f.repo) = lower(c.repo) and f.number = c.number and f.event_at <= $2
			and (c.replaced or f.head_sha = c.head_before_sha)
	) arrived on true
	left join lateral (
		select max(r.submitted_at) as at from pull_request_reviews r
		where lower(r.repo) = lower(c.repo) and r.number = c.number and r.submitted_at <= $2
	) reviewed on true
	left join lateral (
		select max(e.event_at) filter (where e.kind = 'push' and e.event_at <> e.recorded_at) as pushed_at,
			min(e.event_at) filter (where e.kind = 'push' and e.head = c.head_then and e.event_at <> e.recorded_at)
				as arrived_at,
			max(e.event_at) filter (where e.kind <> 'push' and e.event_at <> e.recorded_at) as reviewed_at,
			count(*) filter (where e.kind <> 'push' and e.event_at = e.recorded_at) as undated
		from merge_window_events e
		where lower(e.repo) = lower(c.repo) and e.number = c.number and e.source = 'github' and e.event_at <= $2
			and e.kind in ('push', 'approved', 'changes_requested', 'review_dismissed')
	) journal on true
	left join lateral (
		select greatest(max(r.started_at) filter (where r.started_at <= $2),
				max(r.completed_at) filter (where r.completed_at <= $2)) as at,
			count(*) filter (where r.started_at is null and r.completed_at is null and r.first_stored_at <= $2) as undated
		from lives l
		join ci_check_runs r on lower(r.repo) = lower(l.repo) and r.head_sha = l.sha
		where l.repo = c.repo and l.number = c.number and not r.stub
	) checked on true
	left join lateral (
		select w.repo from merge_window_repositories w where w.repo = lower(c.repo) limit 1
	) window_repo on true
	left join lateral (
		select f.draft, f.head_sha, f.queued, f.queue_head, f.unread, f.updated_at from pull_request_window_facts f
		where lower(f.repo) = lower(c.repo) and f.number = c.number
		order by (f.repo = c.repo) desc, f.repo collate "C" limit 1
	) facts on true
	left join lateral (
		select e.kind from merge_window_events e
		where lower(e.repo) = lower(c.repo) and e.number = c.number and e.event_at <= $2
			and e.kind in ('convert_to_draft', 'ready_for_review')
		order by e.event_at desc, e.id desc limit 1
	) drafted on true
	left join lateral (
		select e.kind, e.event_at, e.event_at = e.recorded_at as receipt from merge_window_events e
		where lower(e.repo) = lower(c.repo) and e.number = c.number and e.event_at <= $2
			and e.kind in ('added_to_merge_queue', 'removed_from_merge_queue')
		order by e.event_at desc, e.id desc limit 1
	) queued on true
	left join lateral (
		select d.verdict, d.head from merge_window_decisions d
		where lower(d.repo) = lower(c.repo) and d.number = c.number
		order by (d.repo = c.repo) desc, d.repo collate "C" limit 1
	) decision on true
	left join lateral (
		select s.started_at from merge_bot_stagings s
		where lower(s.repo) = lower(c.repo) and s.started_at <= $2 and (s.ended_at is null or s.ended_at > $2)
			and exists (select from jsonb_array_elements(s.members) m
				where m->>'number' = c.number::text and m->>'head' = c.head_then)
		order by s.started_at desc limit 1
	) staging on true
	left join lateral (
		select r.first_ready_at from merge_bot_first_readiness r
		where lower(r.repo) = lower(c.repo) and r.number = c.number and r.first_ready_at <= $2
		order by (r.repo = c.repo) desc, r.repo collate "C" limit 1
	) ready on true
	order by c.issue_key, lower(c.repo), c.number`

// creditedReviews reads the newest review of each reviewer of the asked pull requests at the cut.
// Dispatch keeps one row for each reviewer, which a dismissal or a later review of the same
// reviewer rewrites, so a row that still says CHANGES_REQUESTED is one nothing has cancelled.
const creditedReviews = `
	select lower(r.repo), r.number, r.reviewer, r.state, r.commit_sha, r.submitted_at, r.review_id
	from unnest($1::text[], $2::int[]) as asked(repo, number)
	join pull_request_reviews r on lower(r.repo) = asked.repo and r.number = asked.number
	where r.submitted_at <= $3
	order by lower(r.repo), r.number, r.submitted_at desc, r.review_id desc`

// checkReceipts reads when Dispatch first saved each check run, which stands for the start of a
// check whose own start GitHub did not give.
const checkReceipts = `select r.check_run_id, r.first_stored_at from ci_check_runs r
	where r.check_run_id = any($1::bigint[])`

// pullFacts is one credited pull request as the records give it at the cut. Head is its head at
// the cut.
type pullFacts struct {
	Repo                string
	Number              int
	IssueKey            string
	State               string
	Title               string
	URL                 string
	Head                string
	Author              string
	EventAt             *time.Time
	Unread              bool
	AttributionComplete bool
	OpenedAt            *time.Time
	EndedAt             *time.Time
	HeadMovedAt         *time.Time
	HeadArrivedAt       *time.Time
	ReviewAt            *time.Time
	UndatedReviews      int
	CheckAt             *time.Time
	UndatedChecks       int
	WindowRead          bool
	Draft               *bool
	FactsHead           string
	Queued              bool
	QueueHead           string
	FactsUnread         []string
	FactsAt             *time.Time
	DraftKind           string
	QueueKind           string
	QueueAt             *time.Time
	QueueReceipt        bool
	Verdict             string
	VerdictHead         string
	StagingAt           *time.Time
	ReadyAt             *time.Time
}

// review is one reviewer's newest review of a pull request at the cut.
type review struct {
	Reviewer  string
	State     string
	CommitSHA string
	At        time.Time
	ID        int64
}

// The kinds of hold on an open pull request: a failed check, a change request, a merge queue, an
// approval of its head that waits on a merge, no approval that waits on review, a draft, and none
// where the records give neither its head nor a hold.
const (
	holdCheck   = "check"
	holdChanges = "changes_requested"
	holdQueue   = "queue"
	holdMerge   = "merge"
	holdReview  = "review"
	holdDraft   = "draft"
	holdNone    = "none"
)

// hold is what holds a pull request: its kind, the time that hold began, nil where no record
// gives it, and when Dispatch received the record, which orders a hold with no time of its own.
type hold struct {
	Kind     string
	At       *time.Time
	Received *time.Time
}

// pullHold is one open pull request credited to an issue with the hold on it at the cut.
type pullHold struct {
	Repo   string
	Number int
	Hold   hold
}

// PullReads is what the pull request half answers, by the key of the issue each pull request is
// credited to: the open pull requests at the cut with their holds, oldest hold first, and the
// newest record that moved a pull request credited to the issue, a merged or closed one included,
// which moves that issue too.
type PullReads struct {
	Open  map[string][]pullHold
	Moves map[string]Move
}

// readPulls answers the open pull requests of the scope with their holds, and the newest record
// that moved a pull request credited to each issue, and adds to facts what the records cannot give
// about the whole page.
func readPulls(ctx context.Context, read activity.Read, cut time.Time, facts *pageFacts) (PullReads, error) {
	answer := PullReads{Open: map[string][]pullHold{}, Moves: map[string]Move{}}
	if len(read.Scope.Issues) == 0 {
		return answer, nil
	}
	pulls, err := readCredited(ctx, read, cut)
	if err != nil {
		return PullReads{}, err
	}
	if len(pulls) == 0 {
		return answer, nil
	}
	answer.Moves = creditedMoves(pulls)
	open := listed(pulls, cut, facts)
	if len(open) == 0 {
		return answer, nil
	}
	reviews, err := readReviews(ctx, read, open, cut)
	if err != nil {
		return PullReads{}, err
	}
	checks, err := readChecks(ctx, read, open, cut, facts)
	if err != nil {
		return PullReads{}, err
	}
	for _, pull := range open {
		key := lookupKey(pull)
		answer.Open[pull.IssueKey] = append(answer.Open[pull.IssueKey], pullHold{
			Repo: pull.Repo, Number: pull.Number, Hold: pullWait(pull, reviews[key], checks[key], cut),
		})
	}
	for key := range answer.Open {
		held := answer.Open[key]
		sort.SliceStable(held, func(a, b int) bool {
			first, second := held[a].Hold.order(), held[b].Hold.order()
			switch {
			case first != nil && second == nil:
				return true
			case first == nil && second != nil:
				return false
			case first != nil && !first.Equal(*second):
				return first.Before(*second)
			}
			return pullKey(held[a].Repo, held[a].Number) < pullKey(held[b].Repo, held[b].Number)
		})
	}
	return answer, nil
}

// readCredited reads every credited pull request of the scope, merged and closed ones included,
// since each of them moves the issue it is credited to.
func readCredited(ctx context.Context, read activity.Read, cut time.Time) ([]pullFacts, error) {
	rows, err := read.DB.Query(ctx, creditedPulls, read.Scope.Issues, cut)
	if err != nil {
		return nil, fmt.Errorf("activityopen: read the pull requests credited to %d issues: %w", len(read.Scope.Issues), err)
	}
	pulls, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (pullFacts, error) {
		var pull pullFacts
		err := row.Scan(&pull.Repo, &pull.Number, &pull.IssueKey, &pull.State, &pull.Title, &pull.URL,
			&pull.Head, &pull.Author, &pull.EventAt, &pull.Unread, &pull.AttributionComplete, &pull.OpenedAt,
			&pull.EndedAt, &pull.HeadMovedAt, &pull.HeadArrivedAt, &pull.ReviewAt, &pull.UndatedReviews,
			&pull.CheckAt, &pull.UndatedChecks, &pull.WindowRead, &pull.Draft, &pull.FactsHead, &pull.Queued,
			&pull.QueueHead, &pull.FactsUnread, &pull.FactsAt, &pull.DraftKind, &pull.QueueKind, &pull.QueueAt,
			&pull.QueueReceipt, &pull.Verdict, &pull.VerdictHead, &pull.StagingAt, &pull.ReadyAt)
		return pull, err
	})
	if err != nil {
		return nil, fmt.Errorf("activityopen: read the pull requests credited to %d issues: %w", len(read.Scope.Issues), err)
	}
	return pulls, nil
}

// creditedMoves is the newest dated record that moved a pull request credited to each issue, over
// every credited pull request, a merged or closed one included. Equal times go to the pull request
// read first, in the order of its repository and its number.
func creditedMoves(pulls []pullFacts) map[string]Move {
	moves := map[string]Move{}
	for _, pull := range pulls {
		if at, what, ok := pullMove(pull); ok {
			held, seen := moves[pull.IssueKey]
			if !seen || at.After(held.At) {
				moves[pull.IssueKey] = Move{At: at, What: fmt.Sprintf("%s on #%d", what, pull.Number)}
			}
		}
	}
	return moves
}

// pullMove is the newest dated record at or before the cut that moved one pull request: a new head
// commit, a review or a check, each at its own recorded time. On equal times a head commit goes
// first, then a review.
func pullMove(pull pullFacts) (time.Time, string, bool) {
	var newest time.Time
	var what string
	for _, move := range []struct {
		at   *time.Time
		what string
	}{{pull.HeadMovedAt, "commit"}, {pull.ReviewAt, "review"}, {pull.CheckAt, "check"}} {
		if move.at != nil && (what == "" || move.at.After(newest)) {
			newest, what = *move.at, move.what
		}
	}
	return newest, what, what != ""
}


// openAt reports whether a pull request was open at the cut, and whether the records say. A row
// that is open now was open then unless it was reopened after the cut, which hides when it was
// closed before; a merged or closed row was open then when it ended after the cut, and closed
// when GitHub's time of its newest record, which its closing wrote, is at or before the cut.
func openAt(pull pullFacts, cut time.Time) (bool, bool) {
	if pull.State == "open" {
		if pull.OpenedAt != nil && pull.OpenedAt.After(cut) {
			return false, false
		}
		return true, true
	}
	if pull.EndedAt != nil {
		return pull.EndedAt.After(cut), true
	}
	if pull.EventAt != nil && !pull.EventAt.After(cut) {
		return false, true
	}
	return false, false
}

// listed is the pull requests of the scope that were open at the cut. It adds to facts each pull
// request the records cannot place: one Dispatch has not read since a record of it changed, and
// one whose state at the cut is not saved.
func listed(pulls []pullFacts, cut time.Time, facts *pageFacts) []pullFacts {
	var open []pullFacts
	unread, unplaced := 0, 0
	for _, pull := range pulls {
		wasOpen, known := openAt(pull, cut)
		switch {
		case !known:
			unplaced++
			continue
		case !wasOpen:
			continue
		case pull.Unread:
			unread++
		}
		open = append(open, pull)
	}
	if unread > 0 {
		facts.note("pull requests not read from GitHub")
	}
	if unplaced > 0 {
		facts.note("pull request state not saved")
	}
	return open
}


// readReviews reads the newest review of each reviewer of the listed pull requests, newest first.
func readReviews(ctx context.Context, read activity.Read, pulls []pullFacts, cut time.Time) (map[string][]review, error) {
	repos, numbers := askedPulls(pulls)
	rows, err := read.DB.Query(ctx, creditedReviews, repos, numbers, cut)
	if err != nil {
		return nil, fmt.Errorf("activityopen: read the reviews of %d pull requests: %w", len(pulls), err)
	}
	reviews := map[string][]review{}
	defer rows.Close()
	for rows.Next() {
		var repo string
		var number int
		var held review
		if err := rows.Scan(&repo, &number, &held.Reviewer, &held.State, &held.CommitSHA, &held.At, &held.ID); err != nil {
			return nil, fmt.Errorf("activityopen: read a review of a credited pull request: %w", err)
		}
		key := pullKey(repo, number)
		reviews[key] = append(reviews[key], held)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("activityopen: read the reviews of %d pull requests: %w", len(pulls), err)
	}
	return reviews, nil
}

// readChecks is the failing check that holds each listed pull request at its head at the cut, from
// the CI record's own reader (cievents.ReadHeads), which reads the record in one snapshot of its
// own. GitHub judges a head by the newest run of each check name, so an older run of a name does
// not count, and neither does a run of an attempt that a later attempt of its workflow run
// replaced. A reader that cannot run the record's statements answers no check, and the page says
// so.
func readChecks(ctx context.Context, read activity.Read, pulls []pullFacts, cut time.Time, facts *pageFacts) (map[string]*hold, error) {
	holds := map[string]*hold{}
	querier, reads := read.DB.(store.Queryer)
	if !reads {
		facts.note("checks not read")
		return holds, nil
	}
	refs := make([]cievents.HeadRef, 0, len(pulls))
	asked := make([]string, 0, len(pulls))
	for _, pull := range pulls {
		if pull.Head == "" {
			continue
		}
		refs = append(refs, cievents.HeadRef{Repo: pull.Repo, SHA: pull.Head})
		asked = append(asked, lookupKey(pull))
	}
	if len(refs) == 0 {
		return holds, nil
	}
	heads, err := cievents.ReadHeads(ctx, querier, refs)
	if err != nil {
		return nil, fmt.Errorf("activityopen: read the CI record of %d pull request heads: %w", len(refs), err)
	}
	var ids []int64
	for _, head := range heads {
		for _, run := range head.Runs {
			ids = append(ids, run.ID)
		}
	}
	if len(ids) == 0 {
		return holds, nil
	}
	saved, err := readCheckReceipts(ctx, querier, ids)
	if err != nil {
		return nil, err
	}
	for i, head := range heads {
		if held := failingCheck(head, saved, cut); held != nil {
			holds[asked[i]] = held
		}
	}
	return holds, nil
}

// readCheckReceipts reads when Dispatch first saved each check run, which stands for the start of
// a check whose own start GitHub did not give.
func readCheckReceipts(ctx context.Context, q store.Queryer, ids []int64) (map[int64]time.Time, error) {
	rows, err := q.Query(ctx, checkReceipts, ids)
	if err != nil {
		return nil, fmt.Errorf("activityopen: read when %d check records were saved: %w", len(ids), err)
	}
	saved := map[int64]time.Time{}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var stored time.Time
		if err := rows.Scan(&id, &stored); err != nil {
			return nil, fmt.Errorf("activityopen: read when a check record was saved: %w", err)
		}
		saved[id] = stored
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("activityopen: read when %d check records were saved: %w", len(ids), err)
	}
	return saved, nil
}

// failingCheck is the newest failing check of a head at the cut: of the newest run of each check
// name that had started by the cut, one that had completed by the cut with a conclusion GitHub
// counts as a failure or a cancellation, and whose attempt no attempt of its workflow run that
// had started by the cut replaced. A run still running at the cut hides an older run of its name.
func failingCheck(head cievents.Head, saved map[int64]time.Time, cut time.Time) *hold {
	newest := newestAttempts(head, saved, cut)
	named := map[string]cievidence.CheckRun{}
	for _, run := range head.Runs {
		if started(run, saved).After(cut) {
			continue
		}
		if attempt := head.Placed[run.ID]; attempt > 0 && newest[run.CheckSuiteID] > attempt {
			continue
		}
		if held, seen := named[run.Name]; seen && !newerRun(run, held, saved) {
			continue
		}
		named[run.Name] = run
	}
	var held *hold
	for _, run := range named {
		if run.CompletedAt.After(cut) {
			continue
		}
		switch run.Conclusion.Class() {
		case cievidence.ClassFail, cievidence.ClassCancelled:
		default:
			continue
		}
		stands := checkHold(run, saved)
		if held == nil || newerHold(*stands, *held) {
			held = stands
		}
	}
	return held
}

// newestAttempts is the newest attempt of each suite's workflow run that had started by the cut:
// an attempt whose own start is at or before it, or one a run placed in it had started by then.
func newestAttempts(head cievents.Head, saved map[int64]time.Time, cut time.Time) map[int64]int {
	newest := map[int64]int{}
	for _, suite := range head.Suites {
		if suite.Workflow == nil {
			continue
		}
		for _, attempt := range suite.Workflow.Attempts {
			if !attempt.StartedAt.IsZero() && !attempt.StartedAt.After(cut) && attempt.Number > newest[suite.ID] {
				newest[suite.ID] = attempt.Number
			}
		}
	}
	for _, run := range head.Runs {
		if attempt := head.Placed[run.ID]; attempt > newest[run.CheckSuiteID] && !started(run, saved).After(cut) {
			newest[run.CheckSuiteID] = attempt
		}
	}
	return newest
}

// checkHold is the hold a failing check makes: from when it started, else from when Dispatch saved
// it, at or before which it started.
func checkHold(run cievidence.CheckRun, saved map[int64]time.Time) *hold {
	held := &hold{Kind: holdCheck}
	if !run.StartedAt.IsZero() {
		at := run.StartedAt.UTC()
		held.At = &at
		return held
	}
	if stored, seen := saved[run.ID]; seen {
		at := stored.UTC()
		held.At = &at
	}
	return held
}


// started is when a check run began as the records give it: its own start, else its completion,
// else when Dispatch saved it.
func started(run cievidence.CheckRun, saved map[int64]time.Time) time.Time {
	switch {
	case !run.StartedAt.IsZero():
		return run.StartedAt
	case !run.CompletedAt.IsZero():
		return run.CompletedAt
	default:
		return saved[run.ID]
	}
}

// newerRun reports whether one run of a check name is newer than another: a later start, then a
// larger check run id.
func newerRun(run, other cievidence.CheckRun, saved map[int64]time.Time) bool {
	first, second := started(run, saved), started(other, saved)
	if !first.Equal(second) {
		return first.After(second)
	}
	return run.ID > other.ID
}

// pullWait is what holds an open pull request at the cut: of the holds, a failed check, a change
// request and a merge queue, the newest decides, its own time else its receipt time ordering them
// and its kind breaking a tie; with none, a pull request with no saved head is held by nothing
// known, a draft by its author, an approval of its head by a merge, and anything else by review.
func pullWait(pull pullFacts, reviews []review, check *hold, cut time.Time) hold {
	var held *hold
	for _, stands := range []*hold{check, changesRequested(reviews), queueHold(pull, cut)} {
		if stands != nil && (held == nil || newerHold(*stands, *held)) {
			held = stands
		}
	}
	switch {
	case held != nil:
		return *held
	case pull.Head == "":
		return hold{Kind: holdNone}
	}
	if draft, known := draftAt(pull, cut); known && draft {
		return hold{Kind: holdDraft}
	}
	return approvalWait(pull, reviews)
}

// approvalWait is the hold on a pull request that no record holds: a merge once its head is
// approved, from the approval, and review for an approval of an older commit, an approval naming
// no commit, or no approval at all, from when the current head was pushed where that is saved.
func approvalWait(pull pullFacts, reviews []review) hold {
	var approval *review
	for i, held := range reviews {
		if held.State == "APPROVED" && (approval == nil || held.At.After(approval.At)) {
			approval = &reviews[i]
		}
	}
	if approval != nil && approval.CommitSHA == pull.Head {
		at := approval.At.UTC()
		return hold{Kind: holdMerge, At: &at}
	}
	held := hold{Kind: holdReview}
	if pull.HeadArrivedAt != nil {
		at := pull.HeadArrivedAt.UTC()
		held.At = &at
	}
	return held
}

// changesRequested is the change request that holds a pull request: a reviewer's newest review
// that asks for changes. Dispatch keeps one row of each reviewer, which a dismissal or a later
// review of that reviewer rewrites, so a row that stands is one nothing cancelled.
func changesRequested(reviews []review) *hold {
	var held *review
	for i, stands := range reviews {
		if stands.State == "CHANGES_REQUESTED" && (held == nil || stands.At.After(held.At)) {
			held = &reviews[i]
		}
	}
	if held == nil {
		return nil
	}
	at := held.At.UTC()
	return &hold{Kind: holdChanges, At: &at}
}


// factsStand reports whether the merge window's facts of a pull request stood at the cut for its
// head then: read at that head, not changed since the cut, and with the named fact read again
// since it last changed.
func factsStand(pull pullFacts, cut time.Time, fact string) bool {
	return pull.FactsAt != nil && !pull.FactsAt.After(cut) && pull.FactsHead == pull.Head &&
		!slices.Contains(pull.FactsUnread, fact)
}

// draftAt reports whether a pull request was a draft at the cut, and whether the records say: the
// window's facts where they stood then, else its newest draft or ready record at or before the cut.
func draftAt(pull pullFacts, cut time.Time) (bool, bool) {
	if pull.Draft != nil && factsStand(pull, cut, "state") {
		return *pull.Draft, true
	}
	switch pull.DraftKind {
	case "convert_to_draft":
		return true, true
	case "ready_for_review":
		return false, true
	}
	return false, false
}

// queueHold is the merge queue that holds a pull request at the cut: GitHub's, from the window's
// facts where they stood then, else from its newest queue record at or before the cut; or
// Dispatch's own merge bot. The window's facts give no time, so a queue they alone place is
// ordered by when they were saved.
func queueHold(pull pullFacts, cut time.Time) *hold {
	queued := pull.QueueKind == "added_to_merge_queue"
	if factsStand(pull, cut, "queue") {
		queued = pull.Queued && pull.QueueHead == pull.Head
	}
	switch {
	case queued && pull.QueueKind != "added_to_merge_queue":
		return &hold{Kind: holdQueue, Received: pull.FactsAt}
	case queued:
		return &hold{Kind: holdQueue, At: pull.QueueAt}
	case pull.StagingAt != nil:
		return &hold{Kind: holdQueue, At: pull.StagingAt}
	case pull.Verdict == "free" && pull.VerdictHead == pull.Head && pull.ReadyAt != nil:
		return &hold{Kind: holdQueue, At: pull.ReadyAt}
	}
	return nil
}


// newerHold reports whether one hold stands over another: the newer record holds, by its own time
// else its receipt time, a hold with neither sinks below one with a time, and the kind's name
// breaks a tie.
func newerHold(stands, held hold) bool {
	first, second := stands.order(), held.order()
	switch {
	case first != nil && second == nil:
		return true
	case first == nil && second != nil:
		return false
	case first != nil && !first.Equal(*second):
		return first.After(*second)
	}
	return stands.Kind < held.Kind
}

// order is the time a hold is ranked by: its own, else when Dispatch received it.
func (h hold) order() *time.Time {
	if h.At != nil {
		return h.At
	}
	return h.Received
}

// askedPulls is the lowercased repositories and the numbers of pull requests, as a statement
// binds them.
func askedPulls(pulls []pullFacts) ([]string, []int) {
	repos, numbers := make([]string, 0, len(pulls)), make([]int, 0, len(pulls))
	for _, pull := range pulls {
		repos, numbers = append(repos, strings.ToLower(pull.Repo)), append(numbers, pull.Number)
	}
	return repos, numbers
}

// pullKey names a pull request as a reader reads it: its repository and its number.
func pullKey(repo string, number int) string { return fmt.Sprintf("%s#%d", repo, number) }

// lookupKey names a pull request as the reads of its records key it, without regard to the case
// of the repository, which each table spells as the record that wrote it did.
func lookupKey(pull pullFacts) string { return pullKey(strings.ToLower(pull.Repo), pull.Number) }
