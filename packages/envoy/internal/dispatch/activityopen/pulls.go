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

const creditedPulls = `
	with credited as materialized (
		select h.repo, h.number, h.issue_key, h.state, h.head_sha, h.head_before_sha, h.event_at, h.checked_at,
			h.opened_at, coalesce(h.merged_at, h.closed_at) as ended_at, h.title, h.url, h.merged_at, h.closed_at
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
	select c.repo, c.number, c.issue_key, c.state, c.head_then,
		c.event_at, c.checked_at is null, c.opened_at, c.ended_at,
		greatest(pushed.at, journal.pushed_at), least(arrived.at, journal.arrived_at),
		greatest(reviewed.at, journal.reviewed_at), checked.at,
		facts.draft, coalesce(facts.head_sha, ''),
		coalesce(facts.queued, false), coalesce(facts.queue_head, ''), coalesce(facts.unread, '{}'::text[]),
		facts.updated_at, coalesce(drafted.kind, ''),
		coalesce(queued.kind, ''), queued.event_at,
		coalesce(decision.verdict, ''), coalesce(decision.head, ''), staging.started_at, ready.first_ready_at,
		c.title, c.url, c.merged_at, c.closed_at,
		exists (select from merge_window_repositories w where w.repo = lower(c.repo))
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
			max(e.event_at) filter (where e.kind <> 'push' and e.event_at <> e.recorded_at) as reviewed_at
		from merge_window_events e
		where lower(e.repo) = lower(c.repo) and e.number = c.number and e.source = 'github' and e.event_at <= $2
			and e.kind in ('push', 'approved', 'changes_requested', 'review_dismissed')
	) journal on true
	left join lateral (
		select greatest(max(r.started_at) filter (where r.started_at <= $2),
				max(r.completed_at) filter (where r.completed_at <= $2)) as at
		from lives l
		join ci_check_runs r on lower(r.repo) = lower(l.repo) and r.head_sha = l.sha
		where l.repo = c.repo and l.number = c.number and not r.stub
	) checked on true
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
		select e.kind, e.event_at from merge_window_events e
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

const creditedReviews = `
	select lower(r.repo), r.number, r.state, r.commit_sha, r.submitted_at,
		r.submitted_at > $3 or exists (
			select from merge_window_events d
			where lower(d.repo) = lower(r.repo) and d.number = r.number and d.kind = 'review_dismissed'
				and d.source_id = r.review_id::text and d.event_at > $3
		)
	from unnest($1::text[], $2::int[]) as asked(repo, number)
	join pull_request_reviews r on lower(r.repo) = asked.repo and r.number = asked.number
	order by lower(r.repo), r.number, r.submitted_at desc, r.review_id desc`

const reviewsReplaced = "reviews before the cut not kept"

const checkReceipts = `select r.check_run_id, r.first_stored_at from ci_check_runs r
	where r.check_run_id = any($1::bigint[])`

type pullFacts struct {
	Repo          string
	Number        int
	IssueKey      string
	State         string
	Head          string
	EventAt       *time.Time
	Unread        bool
	OpenedAt      *time.Time
	EndedAt       *time.Time
	HeadMovedAt   *time.Time
	HeadArrivedAt *time.Time
	ReviewAt      *time.Time
	CheckAt       *time.Time
	Draft         *bool
	FactsHead     string
	Queued        bool
	QueueHead     string
	FactsUnread   []string
	FactsAt       *time.Time
	DraftKind     string
	QueueKind     string
	QueueAt       *time.Time
	Verdict       string
	VerdictHead   string
	StagingAt     *time.Time
	ReadyAt       *time.Time
	Title         string
	URL           string
	MergedAt      *time.Time
	ClosedAt      *time.Time
	WindowRead    bool
}

type review struct {
	State     string
	CommitSHA string
	At        time.Time
}

const (
	holdCheck   = "check"
	holdChanges = "changes_requested"
	holdQueue   = "queue"
	holdMerge   = "merge"
	holdReview  = "review"
	holdDraft   = "draft"
	holdNone    = "none"
)

type hold struct {
	Kind     string
	At       *time.Time
	Received *time.Time
}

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
	answer.Moves = creditedMoves(pulls, cut)
	open := listed(pulls, cut, facts)
	if len(open) == 0 {
		return answer, nil
	}
	reviews, replaced, err := readReviews(ctx, read, open, cut)
	if err != nil {
		return PullReads{}, err
	}
	if len(replaced) > 0 {
		facts.note(reviewsReplaced)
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

func readCredited(ctx context.Context, read activity.Read, cut time.Time) ([]pullFacts, error) {
	rows, err := read.DB.Query(ctx, creditedPulls, read.Scope.Issues, cut)
	if err != nil {
		return nil, fmt.Errorf("activityopen: read the pull requests credited to %d issues: %w", len(read.Scope.Issues), err)
	}
	pulls, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (pullFacts, error) {
		var pull pullFacts
		err := row.Scan(&pull.Repo, &pull.Number, &pull.IssueKey, &pull.State, &pull.Head, &pull.EventAt,
			&pull.Unread, &pull.OpenedAt, &pull.EndedAt, &pull.HeadMovedAt, &pull.HeadArrivedAt, &pull.ReviewAt,
			&pull.CheckAt, &pull.Draft, &pull.FactsHead, &pull.Queued, &pull.QueueHead, &pull.FactsUnread,
			&pull.FactsAt, &pull.DraftKind, &pull.QueueKind, &pull.QueueAt, &pull.Verdict, &pull.VerdictHead,
			&pull.StagingAt, &pull.ReadyAt, &pull.Title, &pull.URL, &pull.MergedAt, &pull.ClosedAt, &pull.WindowRead)
		return pull, err
	})
	if err != nil {
		return nil, fmt.Errorf("activityopen: read the pull requests credited to %d issues: %w", len(read.Scope.Issues), err)
	}
	return pulls, nil
}

func creditedMoves(pulls []pullFacts, cut time.Time) map[string]Move {
	moves := map[string]Move{}
	for _, pull := range pulls {
		if at, what, ok := pullMove(pull, cut); ok {
			held, seen := moves[pull.IssueKey]
			if !seen || at.After(held.At) {
				moves[pull.IssueKey] = Move{At: at, What: fmt.Sprintf(what, pull.Number)}
			}
		}
	}
	return moves
}

func pullMove(pull pullFacts, cut time.Time) (time.Time, string, bool) {
	var ended *time.Time
	endedWords := "#%d closed"
	if pull.State != "open" {
		ended = pull.EndedAt
	}
	if pull.State == "merged" {
		endedWords = "#%d merged"
	}
	var newest time.Time
	var what string
	for _, move := range []struct {
		at   *time.Time
		what string
	}{
		{pull.HeadMovedAt, "commit on #%d"}, {pull.ReviewAt, "review on #%d"}, {pull.CheckAt, "check on #%d"},
		{pull.OpenedAt, "#%d opened"}, {ended, endedWords},
	} {
		if move.at != nil && !move.at.After(cut) && (what == "" || move.at.After(newest)) {
			newest, what = *move.at, move.what
		}
	}
	return newest, what, what != ""
}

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

func readReviews(ctx context.Context, read activity.Read, pulls []pullFacts, cut time.Time) (map[string][]review, map[string]bool, error) {
	repos, numbers := askedPulls(pulls)
	rows, err := read.DB.Query(ctx, creditedReviews, repos, numbers, cut)
	if err != nil {
		return nil, nil, fmt.Errorf("activityopen: read the reviews of %d pull requests: %w", len(pulls), err)
	}
	reviews, replaced := map[string][]review{}, map[string]bool{}
	defer rows.Close()
	for rows.Next() {
		var repo string
		var number int
		var held review
		var later bool
		if err := rows.Scan(&repo, &number, &held.State, &held.CommitSHA, &held.At, &later); err != nil {
			return nil, nil, fmt.Errorf("activityopen: read a review of a credited pull request: %w", err)
		}
		key := pullKey(repo, number)
		if later {
			replaced[key] = true
			continue
		}
		reviews[key] = append(reviews[key], held)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("activityopen: read the reviews of %d pull requests: %w", len(pulls), err)
	}
	return reviews, replaced, nil
}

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
		if run.CompletedAt.After(cut) || !run.Conclusion.IsExactFailure() {
			continue
		}
		stands := checkHold(run, saved)
		if held == nil || newerHold(*stands, *held) {
			held = stands
		}
	}
	return held
}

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

func checkHold(run cievidence.CheckRun, saved map[int64]time.Time) *hold {
	held := &hold{Kind: holdCheck}
	if !run.CompletedAt.IsZero() {
		at := run.CompletedAt.UTC()
		held.At = &at
	}
	if stored, seen := saved[run.ID]; seen {
		at := stored.UTC()
		held.Received = &at
	}
	return held
}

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

func newerRun(run, other cievidence.CheckRun, saved map[int64]time.Time) bool {
	first, second := started(run, saved), started(other, saved)
	if !first.Equal(second) {
		return first.After(second)
	}
	return run.ID > other.ID
}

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

func approvalWait(pull pullFacts, reviews []review) hold {
	if approval := headApproval(pull, reviews); approval != nil {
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

func headApproval(pull pullFacts, reviews []review) *review {
	var approval *review
	for i, held := range reviews {
		if held.State == "APPROVED" && (approval == nil || held.At.After(approval.At)) {
			approval = &reviews[i]
		}
	}
	if approval == nil || approval.CommitSHA != pull.Head {
		return nil
	}
	return approval
}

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

func factsStand(pull pullFacts, cut time.Time, fact string) bool {
	return pull.FactsAt != nil && !pull.FactsAt.After(cut) && pull.FactsHead == pull.Head &&
		!slices.Contains(pull.FactsUnread, fact)
}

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

func (h hold) order() *time.Time {
	if h.At != nil {
		return h.At
	}
	return h.Received
}

func askedPulls(pulls []pullFacts) ([]string, []int) {
	repos, numbers := make([]string, 0, len(pulls)), make([]int, 0, len(pulls))
	for _, pull := range pulls {
		repos, numbers = append(repos, strings.ToLower(pull.Repo)), append(numbers, pull.Number)
	}
	return repos, numbers
}

func pullKey(repo string, number int) string { return fmt.Sprintf("%s#%d", repo, number) }

func lookupKey(pull pullFacts) string { return pullKey(strings.ToLower(pull.Repo), pull.Number) }
