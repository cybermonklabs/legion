package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/cicase"
	"github.com/sjawhar/envoy/internal/dispatch/checkapply"
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

// check_states.go publishes the state of each `before_merge` check of an issue at each open head
// of the issue's open pull requests, and at each former head of an open pull request: one
// check.state_changed event on the issue for each change of a state. A former head is a head a
// pull request left while it stays open (pull_request_former_heads, which the `synchronize` pushes
// write): the tester may have tested that head while the pull request moved on, so a result
// recorded there after the move still publishes its state there. A head's states stop, and its
// rows go, once no open pull request is or was at it.
//
// A write that can change a state publishes nothing itself: a trigger on each table a state is
// computed from marks the issue owed in the writer's own transaction (check_states_owe and the
// triggers of the migrations from 20261206090012), and notifies CheckStatesOwedChannel, which
// Postgres delivers at the writer's commit and never for a rollback. A write with no row of its
// own, such as a settlement of a pull request's CI, marks through check_states_owe_pull_request.
//
// The settler (checkStatesSettler) is woken on that channel in every process. A settle of one
// issue runs under the issue's own lease, so one settle at a time computes its states: it reads
// the marks that are due, computes the states from what Dispatch stores alone (the check blocks,
// their results and retractions, the stored pull request heads and former heads) and from the
// listener's CI record of each head (checkStatesCIAt), with no call to GitHub, compares each state
// with the one it published last (check_states), and in one transaction under the issue's owner
// lock appends one event for each difference, stores what it published and deletes the marks it
// read. Changes that land between two computes count as one change, and the event carries the
// state the settle computed then.
//
// A row of check_states or check_state_sets whose event_seq is 0 holds a state no event carried: a
// release that withheld check.state_changed stored it, before this release first ran, beside it
// during a rolling deploy, or after a rollback to that release. The settler takes such a row for a
// state it has yet to publish. A pass settles each issue that holds one (owedIssues), with no mark
// needed, so a process's pass at start publishes what such a release left; and a settle appends the
// event for each such row, carrying the state it computes then, even where that state is the row's.
// The rows such a release left before this process's settler started are its backlog
// (checkStatesBacklog): the first start of this release publishes one event for each check of
// every head they hold, none of them a change anybody made then, so the event of a backlog row
// whose state is still the one stored is quiet (model.CheckStateChangedEventPayload.Quiet) and
// reaches no follower of the issue as a card. The event of a state of no result before any CI run
// of its check ended at the head (noResultYet) is quiet too where the check held no state at the
// head, as each check of a push's new head does and as a check a version of the Verification
// document adds does at each open head, or where the check already held a state of no result
// there: it tells a follower of no change it can act on. A state of no result that replaces a
// pass, a fail or unknown, or that follows a CI run that ended proving nothing, is not quiet. The
// yes of a check new at a head that already holds states, as a check a version adds is, is quiet
// too, since a check added alone makes no head ready; its fail and its unknown are not. The set
// form of a head whose set lost checks, which a version that removes a check publishes where no
// check's own event carries the head's new set, is quiet unless the loss made the head ready
// (readyByRemoval): every state the head still holds is yes, and a check it lost held a state
// there that was not yes. At a head a removal made ready no event is quiet, whichever carries its
// new set, an added check's yes included. A row such a release stores after this process started
// publishes as any other change.
//
// A settle whose row Postgres refuses for good, a check_violation or a data exception (SQLSTATE
// class 22), would be refused again by every compute of the same data: so it stores nothing,
// deletes the marks it read and logs the issue, the repository, the head, the check and the
// constraint at ERROR (dropRefused); the process then computes the issue only for a due mark,
// until a settle of it stores (refusedIssues). A unique_violation or an exclusion_violation, which
// two writers racing can raise, fails the round as any other error does and keeps its marks for
// the next pass.
//
// The settler holds no server and no GitHub client: its fields are the pool, the event broker,
// the document service, the reader of the CI record and the reader of the heads. The state of a
// check at a head is the results route's rule for one subject (subjectState, passAndFailCommits),
// over results placed by stored data alone (checkStatesPlacement).
// The results route (GET /api/v1/issues/{key}/results, which `dispatch results` reads) reads a
// check CI proves from GitHub (readCIRuns), where a settle reads the listener's record: so where
// GitHub and the record differ at a head, `dispatch results` and the stored state can name two
// states of one check there, and the stored state follows the record.
// Both decide by the one selection (cichecks.Select), which reads a run of ci-ok's (ci-ok, or
// ci-ok (<why>)) that started at or after contracts.CIOKEvidenceEnd as no run, the case absent,
// since a check names the job or the test target that proves it, and ci-ok, which judges every job
// of its run, names neither, and decides among the runs of ci-ok's that started before then,
// whatever later run of the name the head holds. The route compares GitHub's started_at, and a
// settle the run's start as the listener's record holds it (cistore.Check.StartedAt, from the
// webhook's and the CI reconcile's started_at), or where the record holds none, the time it last
// observed the run, its completion for a completed run, which is never before its start
// (recordedStart). The record keeps every run of the name (cistore.State.Runs), so a later run
// does not hide the one from before the instant.

// CheckStatesOwedChannel is the Postgres channel check_states_owe notifies each time it marks an
// issue's check states owed, and the trigger check_states_owed_notify_later (migration
// 20261216210824) each time a mark due later is inserted: the wake of the settler's loop
// (runCheckStates).
const CheckStatesOwedChannel = "dispatch_check_states_owed"

// checkStatesLeasePrefix is the start of the name of each issue's lease, which the issue key
// ends: a settle runs under its issue's lease alone, so two processes settle two issues at once
// and never one issue twice at once.
const checkStatesLeasePrefix = "check-states:"

// checkStatesSchedule is the settler's timing, a value so a test shortens it. minGap is the least
// time between the starts of two passes, and the wait before a pass that skipped an issue, read a
// full batch or left a due mark tries again; retry the wait after a pass that failed, and the
// first wait of the mark a settle leaves after a failed read of the CI record, which doubles with
// each failure up to retryMax; batch the most issues one pass reads; rounds the most rounds one
// settle runs. No field is a period: the loop holds a timer only for a moment one of these names
// or a mark's due time.
type checkStatesSchedule struct {
	minGap, retry, retryMax time.Duration
	batch, rounds           int
}

// checkStatesProduction is the schedule a server runs.
var checkStatesProduction = checkStatesSchedule{
	minGap: time.Second, retry: 30 * time.Second, retryMax: 10 * time.Minute,
	batch: 20, rounds: 5,
}

// checkStatesHooks hold a settle or the loop at fixed points in a test; nil in production.
type checkStatesHooks struct {
	afterMarks   func(issue string) // the due marks are read, the compute has not started
	afterCompute func(issue string) // the compute is done, the transaction has not begun
	// waiting is the loop's duty.WokenLoop.Waiting: told each time the loop is about to wait, so a
	// test knows when a pass has ended.
	waiting func(at time.Time, ok bool)
}

// checkStatesSettler settles the issues whose check states are owed. ciRecords is the read
// interface of the listener's CI record and nothing that writes it; heads reads the stored pull
// request heads alone (Attributor.HeadsAttributedTo with no answers). currentHeadExpiry is on in a
// process that runs no CI reconcile pass (Deps.CheckStatesCurrentHeadExpiry), where the settler
// itself wakes when the record of a current head leaves the bucket.
type checkStatesSettler struct {
	pool              *store.Pool
	events            *events.Broker
	docs              docs.API
	ciRecords         delivery.CIRecords
	heads             *delivery.Attributor
	currentHeadExpiry bool
	leases            duty.Leases
	schedule          checkStatesSchedule
	hooks             checkStatesHooks
	// backlog is what run read at its start (readBacklog); nil before, and then no event is quiet.
	backlog *checkStatesBacklog
	// buildCommit is the commit this process serves (Deps.BuildCommit): a settle of an issue the
	// backlog holds waits until every live process serves it (processes.EveryLiveServes, pass).
	buildCommit string
	// refused is the issues whose last settle Postgres refused for good (dropRefused).
	refused refusedIssues
}

// refusedIssues is the issues of a process whose last settle Postgres refused for good
// (checkStateRefusal). Such a settle deletes the marks it read, but an issue that holds a state no
// event published is owed with no mark (owedIssues, holdsUnpublishedStates), and the same compute is
// refused again: so a round with no due mark leaves a refused issue alone, and owedIssues names it
// only by a due mark. A settle of it that stores what it computes releases it. The set is the
// process's own, so each process tries such an issue once before it holds it, and a restart once
// more.
type refusedIssues struct {
	mu     sync.Mutex
	issues map[string]bool
}

// hold adds issue to the set.
func (r *refusedIssues) hold(issue string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.issues == nil {
		r.issues = map[string]bool{}
	}
	r.issues[issue] = true
}

// release takes issue out of the set.
func (r *refusedIssues) release(issue string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.issues, issue)
}

// holds reports whether issue is in the set.
func (r *refusedIssues) holds(issue string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.issues[issue]
}

// list is the set's issues, in no order.
func (r *refusedIssues) list() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	issues := make([]string, 0, len(r.issues))
	for issue := range r.issues {
		issues = append(issues, issue)
	}
	return issues
}

// newCheckStatesSettler is the settler of a server of deps, on leases, the process's reservation
// of the lease pool. It takes from deps what a settle reads and nothing else.
func newCheckStatesSettler(deps Deps, leases duty.Leases, schedule checkStatesSchedule, hooks checkStatesHooks) *checkStatesSettler {
	settler := &checkStatesSettler{
		events: deps.Events, docs: deps.Docs, ciRecords: deps.CIRecords, heads: deps.Attributor,
		currentHeadExpiry: deps.CheckStatesCurrentHeadExpiry, leases: leases,
		schedule: schedule, hooks: hooks, buildCommit: deps.BuildCommit,
	}
	if deps.Store != nil {
		settler.pool = deps.Store.Pool
	}
	return settler
}

// runCheckStates is the settler's loop (Background.RunCheckStates), which every process runs on
// its reservation of the lease pool and its wake on CheckStatesOwedChannel. wake is a wake of the
// process's shared LISTEN connection (pglisten.Hub.Wake), signalled on each notification of the
// channel and after each LISTEN that succeeds, the first one included.
func (s *server) runCheckStates(ctx context.Context, leases duty.Leases, wake <-chan struct{}) {
	newCheckStatesSettler(s.deps, leases, s.checkStatesSchedule, s.checkStatesHooks).run(ctx, wake)
}

// run is a woken loop (duty.RunWoken) with no lease of its own, since each issue has its lease. It
// first reads the backlog (readBacklog), again each retry while the read fails, so that no settle
// runs before the backlog is known. It then runs a pass at start, which settles what a process that
// stopped left owed, every mark written before this process listened, and at its first start every
// issue the backfill migration marked; one on each wake; and one at each due time a pass answers. A
// notification sent while the hub has no connection reaches no process, and the hub's wake after
// its next LISTEN earns the pass that settles its mark, so the loop needs no periodic pass: with
// nothing owed and no mark held for later it holds no timer and sends the database nothing. The
// passes run on this goroutine, under the issues' leases, so the loop needs one connection of the
// lease pool and no more.
func (c *checkStatesSettler) run(ctx context.Context, wake <-chan struct{}) {
	ctx = poolguard.WithTransactionTracking(ctx)
	for {
		err := c.readBacklog(ctx)
		if err == nil {
			break
		}
		if ctx.Err() != nil {
			return
		}
		slog.Warn("dispatch: read the check states no event carried", "error", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(c.schedule.retry):
		}
	}
	duty.RunWoken(ctx, duty.WokenLoop{Wake: wake, MinGap: c.schedule.minGap, Waiting: c.hooks.waiting, Pass: c.pass})
}

// checkStatesBacklog is each row of check_states and check_state_sets that no event carried
// (event_seq 0) when this process's settler started, by issue, as it was stored then: what a
// release that withheld check.state_changed left. A settle marks quiet the event of such a row
// whose state, or set of checks, is still the one stored then and still the one it computes, and
// once its transaction commits drops the issue, whose every row then names an event: a row such a
// release stores after that, or after this process started, is no part of it.
type checkStatesBacklog struct {
	mu     sync.Mutex
	issues map[string]*issueBacklog
}

// issueBacklog is the backlog of one issue: each state by check and head, each set by head.
type issueBacklog struct {
	states map[checkStateKey]publishedCheckState
	sets   map[checkSetKey][]string
}

// readBacklog reads the backlog (checkStatesBacklog), through the partial indexes
// check_states_unpublished and check_state_sets_unpublished, which hold those rows alone.
func (c *checkStatesSettler) readBacklog(ctx context.Context) error {
	backlog := &checkStatesBacklog{issues: map[string]*issueBacklog{}}
	of := func(issue string) *issueBacklog {
		held := backlog.issues[issue]
		if held == nil {
			held = &issueBacklog{states: map[checkStateKey]publishedCheckState{}, sets: map[checkSetKey][]string{}}
			backlog.issues[issue] = held
		}
		return held
	}
	rows, err := c.pool.Query(ctx, `
		select issue_key, repo, head_sha, check_block_id, state, reason, roles, ci_case
		from check_states where event_seq = 0`)
	if err != nil {
		return fmt.Errorf("read the check states no event carried: %w", err)
	}
	for rows.Next() {
		var issue string
		var key checkStateKey
		var row publishedCheckState
		if err := rows.Scan(&issue, &key.repo, &key.head, &key.check, &row.state, &row.reason, &row.roles, &row.ciCase); err != nil {
			rows.Close()
			return fmt.Errorf("read the check states no event carried: %w", err)
		}
		of(issue).states[key] = row
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the check states no event carried: %w", err)
	}
	setRows, err := c.pool.Query(ctx, `select issue_key, repo, head_sha, checks from check_state_sets where event_seq = 0`)
	if err != nil {
		return fmt.Errorf("read the sets of checks no event carried: %w", err)
	}
	for setRows.Next() {
		var issue string
		var key checkSetKey
		var checks []string
		if err := setRows.Scan(&issue, &key.repo, &key.head, &checks); err != nil {
			setRows.Close()
			return fmt.Errorf("read the sets of checks no event carried: %w", err)
		}
		of(issue).sets[key] = checks
	}
	setRows.Close()
	if err := setRows.Err(); err != nil {
		return fmt.Errorf("read the sets of checks no event carried: %w", err)
	}
	c.backlog = backlog
	return nil
}

// heldState reports whether row, a row no event carried, is the state the backlog holds at key of
// issue: one stored before this process's settler started and unchanged since.
func (b *checkStatesBacklog) heldState(issue string, key checkStateKey, row publishedCheckState) bool {
	if b == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	held, ok := b.issues[issue]
	if !ok {
		return false
	}
	stored, ok := held.states[key]
	return ok && stored.state == row.state && stored.reason == row.reason && stored.ciCase == row.ciCase &&
		sameStringSet(stored.roles, row.roles)
}

// heldSet reports whether checks, the set of a row no event carried, is the set the backlog holds
// at key of issue.
func (b *checkStatesBacklog) heldSet(issue string, key checkSetKey, checks []string) bool {
	if b == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	held, ok := b.issues[issue]
	if !ok {
		return false
	}
	stored, ok := held.sets[key]
	return ok && sameStringSet(stored, checks)
}

// drop forgets issue, whose every row a settle's commit left naming an event.
func (b *checkStatesBacklog) drop(issue string) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.issues, issue)
}

// holds reports whether the backlog holds a row of issue; with issue "", whether it holds any.
func (b *checkStatesBacklog) holds(issue string) bool {
	if b == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if issue == "" {
		return len(b.issues) > 0
	}
	_, held := b.issues[issue]
	return held
}

// pass settles up to batch issues that hold a due mark or a state no event published (owedIssues),
// each under its own lease, and answers when the loop next runs with no wake: minGap from now where
// it skipped an issue another process held or the backlog holds, read a full batch or left a due
// mark after an issue's last round; retry from now where a settle failed; else the earliest due
// time of a mark it did not settle, now where one fell due while it ran; and the zero time, no next
// pass, where no mark is held. While the backlog holds an issue and a live process serves another
// build, it leaves that issue for a later pass, its due marks with it, so a rolling deploy delays
// such an issue's states by the deploy and sends none of its backlog as a card. The outbox's
// publisher marks an event quiet on the wire by its own build's events.Quiet, and a build that
// withholds check.state_changed reads no Quiet of the event, so while a process of another build
// lives (processes.EveryLiveServes), it may hold the outbox and send a backlog's quiet event to
// every follower of its issue as a card.
func (c *checkStatesSettler) pass(ctx context.Context) (next time.Time) {
	issues, err := c.owedIssues(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return time.Time{}
		}
		slog.Warn("dispatch: read the issues whose check states are owed", "error", err)
		return time.Now().Add(c.schedule.retry)
	}
	soon := len(issues) >= c.schedule.batch
	failed := false
	holdBacklog := false
	if c.backlog.holds("") {
		uniform, err := processes.EveryLiveServes(ctx, c.pool, c.buildCommit)
		if err != nil {
			if ctx.Err() != nil {
				return time.Time{}
			}
			slog.Warn("dispatch: read whether every server process serves this build", "error", err)
		}
		holdBacklog = !uniform
	}
	for _, issue := range issues {
		if holdBacklog && c.backlog.holds(issue) {
			soon = true
			continue
		}
		ran, settleFailed, owed := c.settle(ctx, issue)
		if ctx.Err() != nil {
			return time.Time{}
		}
		failed = failed || settleFailed
		soon = soon || !ran || owed
	}
	switch {
	case failed:
		return time.Now().Add(c.schedule.retry)
	case soon:
		return time.Now().Add(c.schedule.minGap)
	}
	wait, held, err := c.nextDue(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return time.Time{}
		}
		slog.Warn("dispatch: read the next due check states mark", "error", err)
		return time.Now().Add(c.schedule.retry)
	}
	if !held {
		return time.Time{}
	}
	return time.Now().Add(wait)
}

// owedIssues is up to batch issues to settle: those that hold a due mark, the issue of the oldest
// mark first, then those that hold a row of check_states or check_state_sets no event published
// (event_seq 0), in key order. Such a row needs no mark: a release that withheld the event stored
// it, and its settle may have deleted the mark that a process of this release was woken for while
// the row's issue was under that settle's lease, so a pass after it finds the issue by its row. An
// issue whose last settle Postgres refused for good (refusedIssues) is named by a due mark alone,
// so it holds no place of the batch that another issue's unpublished row could take. The partial
// indexes check_states_unpublished and check_state_sets_unpublished hold those rows alone.
func (c *checkStatesSettler) owedIssues(ctx context.Context) ([]string, error) {
	rows, err := c.pool.Query(ctx, `
		select issue_key from (
			select issue_key, min(id) as first from check_states_owed where due_at <= now() group by issue_key
			union all
			select issue_key, null from check_states where event_seq = 0 and not issue_key = any($2)
			union all
			select issue_key, null from check_state_sets where event_seq = 0 and not issue_key = any($2)
		) owed
		group by issue_key order by min(first) nulls last, issue_key limit $1`, c.schedule.batch, c.refused.list())
	if err != nil {
		return nil, fmt.Errorf("read the issues whose check states are owed: %w", err)
	}
	issues, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the issues whose check states are owed: %w", err)
	}
	return issues, nil
}

// nextDue is how long until the earliest mark held falls due, measured on the database's clock as
// every due time is written, and false where no mark is held. A mark due already is one that fell
// due after the pass read which issues hold a due mark, and answers no wait: no notification
// announces a due time reached.
func (c *checkStatesSettler) nextDue(ctx context.Context) (time.Duration, bool, error) {
	var seconds *float64
	if err := c.pool.QueryRow(ctx, `
		select extract(epoch from min(due_at) - now())::float8 from check_states_owed`).Scan(&seconds); err != nil {
		return 0, false, fmt.Errorf("read the next due check states mark: %w", err)
	}
	if seconds == nil {
		return 0, false, nil
	}
	return max(time.Duration(*seconds*float64(time.Second)), 0), true, nil
}

// settle runs the rounds of one issue under its lease, at most rounds of them. ran is false where
// the lease was not taken: another process holds it and settles the issue, and the wake of the
// same commit earns this process another pass. failed is true where a round failed before its
// commit, which keeps every mark it read; a round whose row Postgres refused for good
// (checkStateRefusal) drops its marks instead and is no failure. owed is true where a due mark is
// left after the last round.
func (c *checkStatesSettler) settle(ctx context.Context, issue string) (ran, failed, owed bool) {
	ran = duty.Exclusive(ctx, nil, c.leases, checkStatesLeasePrefix+issue, time.Time{}, 0, func(ctx context.Context) {
		for range c.schedule.rounds {
			more, err := c.settleRound(ctx, issue)
			if err != nil {
				failed = true
				if ctx.Err() == nil {
					slog.Warn("dispatch: settle the check states of an issue", "issue", issue, "error", err)
				}
				return
			}
			if !more {
				return
			}
		}
		owed = true
	})
	return ran, failed, owed
}

// settleRound is one round of a settle: it reads the issue's due marks, computes the issue's
// states, publishes each change in one transaction that deletes the marks it read, and answers
// whether a due mark is left. A round with no due mark runs where the issue holds a state no event
// published (holdsUnpublishedStates), and does nothing otherwise. A mark is drawn its id at its
// insert and not at its commit, so a mark of a lower id can commit after the round read: the round
// deletes the marks it read by id, never a range of ids, and a mark it did not read stays for the
// next round. Where Postgres refuses a row the compute made for good (checkStateRefusal), the next
// compute makes the same row and is refused again, so the round deletes the marks it read, logs the
// refused row at ERROR, stores nothing, and holds the issue as refused (refusedIssues): no round
// with no due mark computes it again, though it holds a state no event published, until a write
// marks it anew or a mark left due later falls due.
func (c *checkStatesSettler) settleRound(ctx context.Context, issue string) (more bool, err error) {
	marks, failures, err := dueMarksOf(ctx, c.pool, issue)
	if err != nil {
		return false, err
	}
	if len(marks) == 0 {
		if c.refused.holds(issue) {
			return false, nil
		}
		unpublished, err := holdsUnpublishedStates(ctx, c.pool, issue)
		if err != nil || !unpublished {
			return false, err
		}
	}
	if c.hooks.afterMarks != nil {
		c.hooks.afterMarks(issue)
	}
	var exists bool
	if err := c.pool.QueryRow(ctx, `select exists (select 1 from issues where key = $1)`, issue).Scan(&exists); err != nil {
		return false, fmt.Errorf("read whether %s exists: %w", issue, err)
	}
	var published []model.Event
	if !exists {
		// An issue nobody has any more has no state to publish, and its marks settle nothing;
		// its published rows went with its row (on delete cascade).
		if _, err := c.pool.Exec(ctx, `delete from check_states_owed where id = any($1)`, marks); err != nil {
			return false, fmt.Errorf("delete the marks of %s, which no longer exists: %w", issue, err)
		}
	} else {
		// Each mark read committed before this compute, in the transaction of its change, so the
		// compute sees every change the marks record.
		computed, err := c.compute(ctx, issue)
		if err != nil {
			return false, err
		}
		if c.hooks.afterCompute != nil {
			c.hooks.afterCompute(issue)
		}
		if err := c.recordCIExpiry(ctx, &computed); err != nil {
			return false, err
		}
		if err := c.askWholeReads(ctx, computed.wholeReads); err != nil {
			return false, err
		}
		published, err = c.publish(ctx, issue, marks, failures, computed)
		if refusal := (*checkStateRefusal)(nil); errors.As(err, &refusal) {
			return c.dropRefused(ctx, issue, marks, refusal)
		}
		if err != nil {
			return false, err
		}
		c.refused.release(issue)
		for _, event := range published {
			c.events.Publish(event)
		}
	}
	slog.Info("dispatch: check states settled", "issue", issue, "marks", len(marks), "events", len(published))
	return c.dueMarkLeft(ctx, issue)
}

// dropRefused ends a round whose row Postgres refused for good (checkStateRefusal): it deletes the
// marks the round read, holds the issue as refused (refusedIssues), logs the refused row at ERROR,
// and answers whether a due mark is left.
func (c *checkStatesSettler) dropRefused(ctx context.Context, issue string, marks []int64, refusal *checkStateRefusal) (more bool, err error) {
	if _, err := c.pool.Exec(ctx, `delete from check_states_owed where id = any($1)`, marks); err != nil {
		return false, fmt.Errorf("delete the marks of %s, whose check states Postgres refused: %w", issue, err)
	}
	c.refused.hold(issue)
	slog.Error("dispatch: Postgres refused the check states of an issue for good; the settle's marks are dropped",
		"issue", issue, "repo", refusal.key.repo, "head", refusal.key.head, "check", refusal.key.check,
		"constraint", refusal.pg.ConstraintName, "code", refusal.pg.Code, "marks", len(marks), "error", refusal.err)
	return c.dueMarkLeft(ctx, issue)
}

// dueMarkLeft reports whether issue holds a due mark after a round, which earns the settle another
// round.
func (c *checkStatesSettler) dueMarkLeft(ctx context.Context, issue string) (bool, error) {
	var more bool
	if err := c.pool.QueryRow(ctx, `select exists (select 1 from check_states_owed where issue_key = $1 and due_at <= now())`, issue).Scan(&more); err != nil {
		return false, fmt.Errorf("read the marks of %s left: %w", issue, err)
	}
	return more, nil
}

// dueMarksOf is the ids of issue's due marks (due_at <= now() on the database's own clock, so the
// snapshot of the read alone decides which marks are due) and the most failures any of them
// counts. A settle deletes exactly the marks it read here. A mark due later, such as the one a
// settle leaves to read a record again once it leaves the bucket, is not read until it falls due.
func dueMarksOf(ctx context.Context, pool *store.Pool, issue string) ([]int64, int64, error) {
	var marks []int64
	var failures int64
	if err := pool.QueryRow(ctx, `
		select coalesce(array_agg(id), '{}'), coalesce(max(failures), 0)
		from check_states_owed where issue_key = $1 and due_at <= now()`, issue).Scan(&marks, &failures); err != nil {
		return nil, 0, fmt.Errorf("read the due marks of %s: %w", issue, err)
	}
	return marks, failures, nil
}

func holdsUnpublishedStates(ctx context.Context, q queryer, issue string) (bool, error) {
	var held bool
	if err := q.QueryRow(ctx, `
		select exists (select 1 from check_states where issue_key = $1 and event_seq = 0)
			or exists (select 1 from check_state_sets where issue_key = $1 and event_seq = 0)`, issue).Scan(&held); err != nil {
		return false, fmt.Errorf("read whether %s holds a check state no event published: %w", issue, err)
	}
	return held, nil
}

// checkStatesSerial is issue's check states serial: how many check.state_changed events it holds,
// 0 before its first. A settle counts on from it in the transaction that appends the events
// (publish), under the issue's owner lock.
func checkStatesSerial(ctx context.Context, q queryer, issue string) (int64, error) {
	var serial int64
	if err := q.QueryRow(ctx, `select coalesce((select serial from check_state_serials where issue_key = $1), 0)`, issue).Scan(&serial); err != nil {
		return 0, fmt.Errorf("read the check states serial of %s: %w", issue, err)
	}
	return serial, nil
}

// headStates is what the settler computed at one head of an issue, open or former: the head's
// repository, lower-cased, and its commit; the open pull requests of the issue at it or that were
// at it, in number order; the block ids of the issue's `before_merge` checks of the head in
// document order, which is the head's set of checks; and the state of each of them there, in the
// same order.
type headStates struct {
	repo, head   string
	pullRequests []int
	checks       []string
	states       []checkStateAt
}

// checkStateAt is the state of one check at one head: its subject there (subjectState).
type checkStateAt struct {
	check, state, reason, ciCase string
	version                      int
	roles, results               []string
}

// checkStatesComputed is one compute of an issue: the Verification document's id (nil where the
// issue has none), the states at each head, whether a read of the CI record failed in a way a
// later read may mend (ciReadSettles), the expiry of every record a read of it found (subjects),
// and what each read asks of the CI reconcile (wholeReads). expiresAt is the earliest expiry after
// which a settle must read a record again with no write to mark it (recordCIExpiry), zero for
// none.
type checkStatesComputed struct {
	artifact   *string
	heads      []headStates
	retry      bool
	expiries   []checkStateExpiry
	wholeReads []checkStateWholeReads
	expiresAt  time.Time
}

// checkStateWholeReads is what one read of a subject asks of the CI reconcile: the subject's
// repository and commit, and each pull request's (ciWholeReads).
type checkStateWholeReads struct {
	repo, head string
	reads      ciWholeReads
}

// checkStateExpiry is the expiry of the records one read of a subject found: the subject's
// repository and commit, and each pull request's (ciExpiry).
type checkStateExpiry struct {
	repo, head string
	byPR       map[checkStatePRRow]prExpiry
}

// checkStateSubject is one head the settler computes states at: a commit (head) of a repository
// (repo, lower-cased, so two spellings of one repository that differ in case alone are one
// subject), with each open pull request of the issue at it now (isFormer false) or that was at it
// (isFormer true), in number order. current is whether an open pull request is at it now.
type checkStateSubject struct {
	repo, head   string
	pullRequests []checkStatePullRequest
	current      bool
}

// compute reads what the states of issue are computed from and computes them, reading nothing of
// GitHub: the `before_merge` checks of its Verification document with their results and
// retractions, its pull request heads as stored (open ones are subjects, merged ones a basis a
// result is placed at), the former heads of its open pull requests, the repository it resolves
// to, the version of the CI checks map of each subject's repository, in one statement, where a
// subject holds a check CI proves (cichecks.ReadHeads), and the CI record of each subject.
func (c *checkStatesSettler) compute(ctx context.Context, issue string) (checkStatesComputed, error) {
	var computed checkStatesComputed
	artifact, held, err := verificationOf(ctx, c.pool, issue)
	if err != nil {
		return computed, err
	}
	var checks []displaymodel.CheckBlock
	var doc checkapply.Doc
	if held {
		computed.artifact = &artifact.ID
		if checks, doc, err = c.beforeMergeChecks(ctx, artifact); err != nil {
			return computed, err
		}
	}
	heads, err := c.heads.HeadsAttributedTo(ctx, c.pool, issue, delivery.HeadAnswers{})
	if err != nil {
		return computed, err
	}
	subjects, err := c.subjectsOf(ctx, heads)
	if err != nil {
		return computed, err
	}
	placement := checkStatesPlacement{ownRepo: c.ownRepository(ctx, issue), heads: heads}
	for _, head := range heads {
		placement.bases = append(placement.bases, checkStateBasis{repo: strings.ToLower(head.Repo), head: head.HeadSHA})
	}

	// Each subject's CI is read once, for the checks CI proves there. The result a run derived at
	// a commit counts there in whatever repository it was read, when the results there are asked
	// whether a pass and a fail meet (passAndFailCommits), as the results route counts it; a
	// subject's own state takes its own run alone, so another repository's pass at the commit
	// never makes a subject whose own run has not ended yes.
	type subjectCI struct {
		checks, ciChecks []displaymodel.CheckBlock
		cis              map[string]checkStateCI
	}
	reads := make([]subjectCI, len(subjects))
	var mapRepos []string
	for index, subject := range subjects {
		applicable := make(map[string]bool, len(checks))
		for _, pr := range subject.pullRequests {
			for _, id := range checkapply.ChecksForPR(doc, subject.repo, pr.branch) {
				applicable[id] = true
			}
		}
		for _, check := range checks {
			if !applicable[check.BlockID] {
				continue
			}
			reads[index].checks = append(reads[index].checks, check)
			if _, valid := checkapply.RepoScope(check.CIRepo); valid {
				reads[index].ciChecks = append(reads[index].ciChecks, check)
			}
		}
		if key := refs.RepoKey(subject.repo); !slices.Contains(mapRepos, key) && slices.ContainsFunc(reads[index].ciChecks, func(check displaymodel.CheckBlock) bool {
			return validCICheck(check, len(check.Results) > 0)
		}) {
			mapRepos = append(mapRepos, key)
		}
	}
	ciMaps, mapFailed := cichecks.ReadHeads(ctx, c.pool, mapRepos)
	derived := map[string]map[string][]displaymodel.CheckResult{} // check block id, then commit
	for index, subject := range subjects {
		cis, expiry, whole, err := checkStatesCIAt(ctx, c.ciRecords, checkStateHead{repo: subject.repo, sha: subject.head,
			checks: reads[index].ciChecks, pullRequests: subject.pullRequests, ciMap: ciMaps[refs.RepoKey(subject.repo)], mapFailed: mapFailed})
		if err != nil && !ciReadSettles(err) {
			computed.retry = true
		}
		reads[index].cis = cis
		if len(expiry.byPR) > 0 {
			computed.expiries = append(computed.expiries, checkStateExpiry{repo: subject.repo, head: subject.head, byPR: expiry.byPR})
		}
		if len(whole.ask) > 0 || len(whole.clear) > 0 {
			computed.wholeReads = append(computed.wholeReads, checkStateWholeReads{repo: subject.repo, head: subject.head, reads: whole})
		}
		for block, read := range cis {
			if read.result == nil {
				continue
			}
			if derived[block] == nil {
				derived[block] = map[string][]displaymodel.CheckResult{}
			}
			derived[block][subject.head] = append(derived[block][subject.head], placedDerived(*read.result))
		}
	}

	var words checkWordsMemo
	for index := range checks {
		if err := words.annotate(ctx, c.pool, &checks[index]); err != nil {
			return computed, err
		}
	}
	open := placement.place(checks, nil)
	for index, subject := range subjects {
		placed := open
		if !subject.current {
			placed = placement.place(checks, &subject)
		}
		head := headStates{repo: subject.repo, head: subject.head, checks: make([]string, 0, len(reads[index].checks))}
		for i, pr := range subject.pullRequests {
			if i == 0 || pr.number != subject.pullRequests[i-1].number {
				head.pullRequests = append(head.pullRequests, pr.number)
			}
		}
		for _, scoped := range reads[index].checks {
			check := placed[scoped.BlockID]
			read, proved := reads[index].cis[check.BlockID]
			head.checks = append(head.checks, check.BlockID)
			head.states = append(head.states, stateAtSubject(check, subject, read, proved, derived[check.BlockID][subject.head]))
		}
		computed.heads = append(computed.heads, head)
	}
	return computed, nil
}

// stateAtSubject is check's state at subject, check's results placed for it: the results route's
// rule for one subject (subjectState), with read, the subject's own read of a check CI proves
// (proved), and the result its run derived counting at the subject's commit. A pass and a fail
// meet at the commit (passAndFailCommits) over every result that stands there, the results each
// subject's run at the commit derived (derivedThere) among them, and a commit where they meet is
// unknown for pass_and_fail naming the newest of each, whichever subject's run derived it.
func stateAtSubject(check displaymodel.CheckBlock, subject checkStateSubject, read checkStateCI, proved bool, derivedThere []displaymodel.CheckResult) checkStateAt {
	met := check
	met.Results = append(slices.Clone(check.Results), derivedThere...)
	conflicted := passAndFailCommits(met)
	own := check
	var ci *model.CheckCI
	if proved {
		ci = read.ci
		if read.result != nil {
			own.Results = append(slices.Clone(check.Results), placedDerived(*read.result))
		}
	}
	if conflicted[subject.head] {
		own = met
	}
	number := subject.pullRequests[0].number
	basis := model.CheckBasis{Kind: model.CheckBasisPullRequest, Repo: subject.repo, Commit: subject.head, PullRequest: &number}
	state := subjectState(own, basis, conflicted, ci)
	at := checkStateAt{
		check: check.BlockID, version: check.Version, state: state.Answer, reason: state.Reason,
		roles: nonNilStrings(state.Roles), results: nonNilStrings(state.Results),
	}
	if ci != nil {
		at.ciCase = ci.Case
	}
	return at
}

// placedDerived is result, a result a run derived at a subject's commit, placed at that commit
// against the check's words now, as the results route places it at the head it was read at
// (comparison.derivedAt).
func placedDerived(result displaymodel.CheckResult) displaymodel.CheckResult {
	moved := false
	result.CommitStands, result.CheckWordsMoved = &model.ResultCommitStands{Answer: model.CommitAtBasis}, &moved
	return result
}

// verificationOf is issue's Verification document and whether it has one, by the one predicate
// every reader of it in this package uses (verificationRolePredicate).
func verificationOf(ctx context.Context, q queryer, issue string) (model.Artifact, bool, error) {
	artifact, err := docs.ScanArtifact(q.QueryRow(ctx, `
		select `+docs.ArtifactColumns+` from artifacts`+docs.ArtifactDeletionJoin+`
		where issue_key = $1 and `+verificationRolePredicate+`
		limit 1`, issue))
	if errors.Is(err, pgx.ErrNoRows) {
		return model.Artifact{}, false, nil
	}
	if err != nil {
		return model.Artifact{}, false, fmt.Errorf("read the Verification document of %s: %w", issue, err)
	}
	return artifact, true, nil
}

// beforeMergeChecks also returns the applicability document, which includes checks
// of every when because each can name a branch.
func (c *checkStatesSettler) beforeMergeChecks(ctx context.Context, artifact model.Artifact) ([]displaymodel.CheckBlock, checkapply.Doc, error) {
	markdown, err := c.docs.Text(ctx, artifact.ID)
	if err != nil {
		return nil, checkapply.Doc{}, fmt.Errorf("read the Verification document %s: %w", artifact.ID, err)
	}
	all, err := checkBlocksOfRendering(artifact.ID, markdown, nil, nil)
	if err != nil {
		return nil, checkapply.Doc{}, err
	}
	doc := checkapply.DocOf(checkapplyChecks(all))
	type indexed struct {
		version int
		sha256  string
	}
	versions := map[string]indexed{}
	rows, err := c.pool.Query(ctx, `select block_id, changed_version, text_sha256 from document_blocks where artifact_id = $1 and type = 'check'`, artifact.ID)
	if err != nil {
		return nil, checkapply.Doc{}, fmt.Errorf("read the indexed checks of %s: %w", artifact.ID, err)
	}
	for rows.Next() {
		var block string
		var row indexed
		if err := rows.Scan(&block, &row.version, &row.sha256); err != nil {
			rows.Close()
			return nil, checkapply.Doc{}, fmt.Errorf("read the indexed checks of %s: %w", artifact.ID, err)
		}
		versions[block] = row
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, checkapply.Doc{}, fmt.Errorf("read the indexed checks of %s: %w", artifact.ID, err)
	}
	addressChecks(all, artifact)
	recorded, err := loadCheckResults(ctx, c.pool, artifact.ID)
	if err != nil {
		return nil, checkapply.Doc{}, err
	}
	retracted, err := loadCheckResultRetractions(ctx, c.pool, artifact.ID)
	if err != nil {
		return nil, checkapply.Doc{}, err
	}
	checks := make([]displaymodel.CheckBlock, 0, len(all))
	for _, check := range all {
		if check.When != docs.CheckWhenBeforeMerge {
			continue
		}
		if row, held := versions[check.BlockID]; held {
			check.Version, check.SHA256 = row.version, row.sha256
		}
		check.Results = recorded[check.BlockID]
		if check.Results == nil {
			check.Results = []displaymodel.CheckResult{}
		}
		for index := range check.Results {
			if retraction, held := retracted[check.Results[index].ID]; held {
				check.Results[index].Retracted = &retraction
			}
		}
		checks = append(checks, check)
	}
	return checks, doc, nil
}

// ownRepository is the repository issue resolves to, lower-cased, and "" where it resolves to none
// or the lookup did not answer (refs.IssueRepository, which also refuses a parent chain deeper
// than its cap): a result is then placed by its commit alone, as the results route places one
// (resultBasisAt).
func (c *checkStatesSettler) ownRepository(ctx context.Context, issue string) string {
	repo, err := refs.IssueRepository(ctx, c.pool, issue)
	if err != nil || repo == nil {
		return ""
	}
	return strings.ToLower(*repo)
}

// subjectsOf is the subjects of an issue whose stored heads are heads: the head of each open pull
// request, and each former head of an open pull request, read across every case spelling of its
// row's repository (check_states_repo_spellings) and kept only where it is of the pull request's
// open lifetime: no row of the pull request under any spelling closed or reopened (closed_at,
// opened_at), or the push that left the head came after the latest of those. A pull request at a
// head now and at the same head before (a force push back) is at it once, as its open head, which
// carries the commit its row's request for a whole read names. The subjects are in order of
// repository and commit.
//
// A subject is keyed by the repository of its commit (delivery.AttributedHead.Repo), and each pull
// request at it carries the repository its row is keyed under (checkStatePullRequest.rowRepo): the
// two differ for a pull request of a fork's parent, whose row is the parent's (PullRepo) while its
// head and its former heads are the fork's commits. The former heads and the lifetime are read by
// the row's key, and the CI record at the subject by the commit's repository (checkStatesCIAt).
func (c *checkStatesSettler) subjectsOf(ctx context.Context, heads []delivery.AttributedHead) ([]checkStateSubject, error) {
	type subjectKey struct{ repo, head string }
	grouped := map[subjectKey]*checkStateSubject{}
	var order []subjectKey
	add := func(repo, head string, pr checkStatePullRequest) {
		key := subjectKey{strings.ToLower(repo), head}
		subject, held := grouped[key]
		if !held {
			subject = &checkStateSubject{repo: key.repo, head: key.head}
			grouped[key] = subject
			order = append(order, key)
		}
		if slices.ContainsFunc(subject.pullRequests, func(held checkStatePullRequest) bool {
			return held.number == pr.number && strings.EqualFold(held.rowRepo, pr.rowRepo)
		}) {
			return
		}
		subject.pullRequests = append(subject.pullRequests, pr)
		subject.current = subject.current || !pr.isFormer
	}
	var repos, branches, rowRepos []string
	var numbers []int
	for _, head := range heads {
		if head.Open {
			branch, rowRepo := head.ApplicabilityBranch(), head.RowRepo()
			add(head.Repo, head.HeadSHA, checkStatePullRequest{number: head.Number, branch: branch, rowRepo: rowRepo, wholeRead: head.CIReadWholeSHA})
			repos, numbers = append(repos, head.Repo), append(numbers, head.Number)
			branches, rowRepos = append(branches, branch), append(rowRepos, rowRepo)
		}
	}
	if len(repos) > 0 {
		rows, err := c.pool.Query(ctx, `
			with pulls as (
				select p.repo, p.number, p.branch, p.row_repo, check_states_repo_spellings(p.row_repo) as spellings
				from unnest($1::text[], $2::int[], $3::text[], $4::text[]) as p (repo, number, branch, row_repo)
			)
			select p.repo, p.number, f.head_sha, p.branch, p.row_repo
			from pulls p
			join pull_request_former_heads f on lower(f.repo) = any(p.spellings) and f.number = p.number
			cross join lateral (
				select max(greatest(h.closed_at, h.opened_at)) as cutoff
				from pull_request_heads h where lower(h.repo) = any(p.spellings) and h.number = p.number
			) lifetime
			where lifetime.cutoff is null or (f.event_at is not null and f.event_at > lifetime.cutoff)
			order by p.repo, p.number, f.head_sha`, repos, numbers, branches, rowRepos)
		if err != nil {
			return nil, fmt.Errorf("read the former heads of the open pull requests: %w", err)
		}
		type former struct {
			repo, head, branch, rowRepo string
			number                      int
		}
		formers, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (former, error) {
			var f former
			return f, row.Scan(&f.repo, &f.number, &f.head, &f.branch, &f.rowRepo)
		})
		if err != nil {
			return nil, fmt.Errorf("read the former heads of the open pull requests: %w", err)
		}
		for _, f := range formers {
			add(f.repo, f.head, checkStatePullRequest{number: f.number, branch: f.branch, rowRepo: f.rowRepo, isFormer: true})
		}
	}
	slices.SortFunc(order, func(a, b subjectKey) int {
		if byRepo := strings.Compare(a.repo, b.repo); byRepo != 0 {
			return byRepo
		}
		return strings.Compare(a.head, b.head)
	})
	subjects := make([]checkStateSubject, 0, len(order))
	for _, key := range order {
		subject := grouped[key]
		slices.SortFunc(subject.pullRequests, func(a, b checkStatePullRequest) int { return a.number - b.number })
		subjects = append(subjects, *subject)
	}
	return subjects, nil
}

// checkStateBasis is one stored open or merged pull request head of an issue as a placement
// basis: its repository, lower-cased, and its commit.
type checkStateBasis struct {
	repo, head string
}

// checkStatesPlacement places an issue's results by stored data alone, in two steps, as the
// results route places them where its own reads stored what it read (results_comparison.go,
// commitStands and resultBasisAt). ownRepo is the repository the issue resolves to, lower-cased,
// "" where it resolves to none; bases is each open and merged head of the issue, and heads the
// issue's heads as HeadsAttributedTo answers them. A result's repository is the one its row names
// (CommitRepo), lower-cased, or ownRepo where it names none or names a fork's parent whose pull
// request the issue holds read through ownRepo, as the results read takes it (rowRepository,
// parentReadThroughOwn).
//
// For the subjects an open pull request is at now, a result stands at a basis where an open or a
// merged head is at its commit, in its repository where ownRepo is known: a merged head is a basis
// and never a subject, and a former head is neither. For a former head no open pull request is at
// now, a result stands there where its commit is the head's, in the head's repository where
// ownRepo is known. Every other result stands at another commit, and still counts where a pass and
// a fail meet at its commit (passAndFailCommits).
type checkStatesPlacement struct {
	ownRepo string
	bases   []checkStateBasis
	heads   []delivery.AttributedHead
}

// resultRepo is the repository result's commit is taken to be of.
func (p checkStatesPlacement) resultRepo(result displaymodel.CheckResult) string {
	if result.CommitRepo == nil {
		return p.ownRepo
	}
	if p.ownRepo != "" && parentReadThroughOwn(p.heads, p.ownRepo, *result.CommitRepo) {
		return p.ownRepo
	}
	return strings.ToLower(*result.CommitRepo)
}

// at reports whether result stands at repo's head: its commit is head, and its repository repo
// where ownRepo is known.
func (p checkStatesPlacement) at(result displaymodel.CheckResult, repo, head string) bool {
	return result.CommitSHA == head && (p.ownRepo == "" || p.resultRepo(result) == repo)
}

// place is checks with each result placed, by block id: for the subjects open pull requests are
// at where former is nil, and for the former head former alone otherwise.
func (p checkStatesPlacement) place(checks []displaymodel.CheckBlock, former *checkStateSubject) map[string]displaymodel.CheckBlock {
	placed := make(map[string]displaymodel.CheckBlock, len(checks))
	for _, check := range checks {
		scope, valid := checkapply.RepoScope(check.CIRepo)
		if !valid {
			check.Results = nil
			placed[check.BlockID] = check
			continue
		}
		results := slices.Clone(check.Results)
		for index := range results {
			result := &results[index]
			stands := model.CommitOtherCommit
			inScope := true
			if scope != "" {
				resultRepo, _ := checkapply.RepoScope(p.resultRepo(*result))
				inScope = scope == resultRepo
			}
			switch {
			case !inScope:
			case former != nil:
				if (scope == "" || scope == former.repo) && p.at(*result, former.repo, former.head) {
					stands = model.CommitAtBasis
				}
			case slices.ContainsFunc(p.bases, func(basis checkStateBasis) bool {
				return (scope == "" || scope == basis.repo) && p.at(*result, basis.repo, basis.head)
			}):
				stands = model.CommitAtBasis
			}
			result.CommitStands = &model.ResultCommitStands{Answer: stands}
		}
		check.Results = results
		placed[check.BlockID] = check
	}
	return placed
}

// recordCIExpiry stores, before the settle's transaction opens, when the records of each current
// head's pull request leave the CI bucket, on the pull request's row under every spelling of its
// row's repository: pull_request_heads.ci_record_expires_at, which the CI reconcile pass reads to
// read a current head again once its record expires. The row is the one the pull request is keyed
// under (checkStatePRRow.repo), which for a pull request of a fork's parent is the parent's while
// the record is the fork's, the subject's; for every other pull request it is the subject's
// repository. It sets a row's first expiry and moves one that has not passed later (greatest), and
// leaves one that has passed as it is, the -infinity the reconcile pass leaves on a head it left
// unread with its record gone among them (cireconcile's clearExpiry), for the reconcile pass to
// read the head whole (cireconcile's checkExpired): the record may be one a webhook made again
// after the bucket dropped the one before, holding only the runs written since, and a settle reads
// when the newest key expires but not when it was put, so it cannot tell. It then sets
// computed.expiresAt to the earliest expiry of a record that no write will mark once it goes: a
// record of a former head, which no reconcile pass reads again; one of a pull request whose
// record is under more than one key, of which one can go while another stays; one of a pull
// request whose read GitHub refused for good (ci_gave_up_sha at its head), which the reconcile
// pass reads no more; and, in a process that runs no reconcile pass (currentHeadExpiry), every
// one. A settle at that time reads the record again, with no call to GitHub.
func (c *checkStatesSettler) recordCIExpiry(ctx context.Context, computed *checkStatesComputed) error {
	for _, subject := range computed.expiries {
		for row, pr := range subject.byPR {
			givenUp := false
			if !pr.isFormer && !pr.latest.IsZero() {
				rows, err := c.pool.Query(ctx, `
					update pull_request_heads
					set ci_record_expires_at = case when ci_record_expires_at <= now() then ci_record_expires_at
						else greatest(coalesce(ci_record_expires_at, '-infinity'::timestamptz), $3) end
					where lower(repo) = any(check_states_repo_spellings($1)) and number = $2 and head_sha = $4 and state = 'open'
					returning coalesce(ci_gave_up_sha = head_sha, false)`, row.repo, row.number, pr.latest, subject.head)
				if err != nil {
					return fmt.Errorf("store when the CI record of %s#%d at %s expires: %w", row.repo, row.number, subject.head, err)
				}
				answers, err := pgx.CollectRows(rows, pgx.RowTo[bool])
				if err != nil {
					return fmt.Errorf("store when the CI record of %s#%d at %s expires: %w", row.repo, row.number, subject.head, err)
				}
				givenUp = slices.Contains(answers, true)
			}
			if pr.earliest.IsZero() || !(pr.isFormer || pr.multiKey || givenUp || c.currentHeadExpiry) {
				continue
			}
			if computed.expiresAt.IsZero() || pr.earliest.Before(computed.expiresAt) {
				computed.expiresAt = pr.earliest
			}
		}
	}
	return nil
}

// askWholeReads writes what each read of a subject asks of the CI reconcile, before the settle's
// transaction opens, as recordCIExpiry does: a request for a whole read of the subject's commit on
// each pull request's row that asks one, every one of them in one statement
// (delivery.RequestCIWholeReads), and a clear of it on each that clears one
// (delivery.ClearCIWholeRead). Each is a conditional statement, so a row whose head moved since the
// compute keeps what it holds. A process with no GitHub App key writes them too, for the reconcile
// of a process that holds one.
func (c *checkStatesSettler) askWholeReads(ctx context.Context, wholeReads []checkStateWholeReads) error {
	var asks []delivery.CIWholeRead
	for _, subject := range wholeReads {
		for _, row := range subject.reads.ask {
			asks = append(asks, delivery.CIWholeRead{Repo: row.repo, Number: row.number, SHA: subject.head})
		}
	}
	if err := delivery.RequestCIWholeReads(ctx, c.pool, asks); err != nil {
		return err
	}
	for _, subject := range wholeReads {
		for _, row := range subject.reads.clear {
			if err := delivery.ClearCIWholeRead(ctx, c.pool, row.repo, row.number, subject.head); err != nil {
				return fmt.Errorf("clear the request for a whole read of %s#%d at %s: %w", row.repo, row.number, subject.head, err)
			}
		}
	}
	return nil
}

// checkStateKey is one row of check_states: a check at a head of a repository.
type checkStateKey struct {
	repo, head, check string
}

// checkSetKey is one row of check_state_sets: a head of a repository, whose row holds the head's
// set of checks.
type checkSetKey struct {
	repo, head string
}

// publishedCheckState is one row of check_states as the settler compares it. eventSeq is the seq
// of the event that carried its state, 0 where no event did (check_states.go's header).
type publishedCheckState struct {
	state    string
	reason   string
	roles    []string
	ciCase   string
	eventSeq int64
}

// publishedCheckSet is one row of check_state_sets as the settler compares it: the head's set of
// checks, and the seq of the event that carried it, 0 where no event did.
type publishedCheckSet struct {
	checks   []string
	eventSeq int64
}

// sameState reports whether the published row holds the state computed: a change of the state,
// its reason, its roles or its CI case is a change, and a change of its results or its check's
// version alone is none.
func (p publishedCheckState) sameState(state checkStateAt) bool {
	return p.state == state.state && p.reason == state.reason && p.ciCase == state.ciCase &&
		sameStringSet(p.roles, state.roles)
}

// noResultYet reports whether state is no for no result while no CI run of its check has ended at
// the head (cicase.Ended): an ordinary check's, or that of a check CI proves whose run has not
// concluded or is absent. A run that ended and proved nothing (neutral, skipped, cancelled), and
// runs that ended and give no one outcome, are a change a follower acts on.
func noResultYet(state checkStateAt) bool {
	return state.state == model.PassStandsNo && state.reason == model.PassSubjectReasonNoResult &&
		!cicase.Ended(state.ciCase) &&
		// cicase counts ambiguous as not ended, but it comes only once the counting runs ended.
		state.ciCase != cichecks.CaseAmbiguous
}

// readyByRemoval reports whether the checks a head's set lost, from before (the set stored), made
// the head ready: each state the head still holds is yes, and a check it lost held a state there
// that was not yes, or none. A head that was ready before the loss, or that a state not yes still
// holds back, gains nothing a follower acts on.
func readyByRemoval(head headStates, before []string, published map[checkStateKey]publishedCheckState) bool {
	for _, state := range head.states {
		if state.state != model.PassStandsYes {
			return false
		}
	}
	for _, check := range before {
		if slices.Contains(head.checks, check) {
			continue
		}
		if row, held := published[checkStateKey{head.repo, head.head, check}]; !held || row.state != model.PassStandsYes {
			return true
		}
	}
	return false
}

// publish appends one check.state_changed event for each state of computed that differs from the
// one published at that head, or whose row no event carried (event_seq 0), and the set form for
// each head whose set of checks moved, or whose row no event carried, with no check's event to
// carry it, in one transaction under the issue's owner lock: it raises the issue's serial by one
// for each event, stores what each event published, in check_states for a check and in
// check_state_sets for a head's set of checks, deletes the rows of heads it computed no state at
// (no open pull request is or was at them) and of checks no longer in a head's set, with no event,
// and deletes the marks the round read, by id. A head that names no repository is refused before
// it takes a serial, and the whole transaction rolls back with every mark kept, so the next settle
// numbers on with no gap.
//
// Where a read of the CI record failed in a way a later read may mend (computed.retry), the
// states it read publish unknown for read_failed, the marks read are deleted all the same, and one
// new mark is left, due as retryAfter answers, with one more failure than the marks read counted.
// Where a record no write will mark once it leaves the bucket was read (computed.expiresAt), one
// mark is left due a second after it goes, unless one is already due by then. Each of those marks
// notifies CheckStatesOwedChannel at the commit, through the trigger
// check_states_owed_notify_later, so the settler of every process reads its due time (nextDue)
// and holds a timer for it, and the mark is settled when it falls due though this process stops
// first. Only the settler writes check_states and check_state_sets, under the issue's lease, so the
// rows it reads here are the newest published. The event of a row the backlog holds as it is
// (checkStatesBacklog), whose state the settle still computes, is quiet, and the commit drops the
// issue from the backlog; so is the event of a state of no result yet (noResultYet) where the
// check held no state at the head, or where its row already held no result, the yes of a check new
// at a head that holds a set, and the set form of a set that lost checks; but at a head the loss
// made ready (readyByRemoval) no event is quiet. It answers the events, which the caller publishes
// once the transaction has committed.
func (c *checkStatesSettler) publish(ctx context.Context, issue string, marks []int64, failures int64, computed checkStatesComputed) ([]model.Event, error) {
	tx, err := c.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin the settle of %s: %w", issue, err)
	}
	defer tx.Rollback(ctx)
	owner := issueOwner(issue)
	if err := c.events.LockOwners(ctx, tx, owner.event(model.CheckStateChangedEventType, model.CheckStatesActor, nil)); err != nil {
		return nil, err
	}
	published, sets, err := publishedCheckStates(ctx, tx, issue)
	if err != nil {
		return nil, err
	}
	serial, err := checkStatesSerial(ctx, tx, issue)
	if err != nil {
		return nil, err
	}
	artifact := computed.artifact
	var events []model.Event
	appendState := func(payload model.CheckStateChangedEventPayload) (int64, error) {
		if payload.Repo == "" {
			return 0, fmt.Errorf("publish check states for %s at %s: the head names no repository", issue, payload.Head)
		}
		serial++
		payload.Serial = serial
		event, err := c.events.Append(ctx, tx, owner.event(model.CheckStateChangedEventType, model.CheckStatesActor, payload))
		if err != nil {
			return 0, err
		}
		events = append(events, event)
		return int64(event.Seq), nil
	}
	kept, keptSets := map[checkStateKey]bool{}, map[checkSetKey]bool{}
	for _, head := range computed.heads {
		var setEventSeq int64
		set := checkSetKey{head.repo, head.head}
		setRow, setHeld := sets[set]
		sameSet := setHeld && sameStringSet(setRow.checks, head.checks)
		// A head the checks its set lost made ready (readyByRemoval) is a change a follower acts
		// on, so no event at it is quiet, whichever event carries its new set.
		madeReady := setHeld && !sameSet && readyByRemoval(head, setRow.checks, published)
		for _, state := range head.states {
			key := checkStateKey{head.repo, head.head, state.check}
			kept[key] = true
			row, held := published[key]
			if held && row.eventSeq != 0 && row.sameState(state) {
				continue
			}
			// A row no event carried whose state the settle still computes, and that the backlog
			// holds as it is, is the backlog's: its event tells nobody of a change.
			backlog := held && row.eventSeq == 0 && row.sameState(state) && c.backlog.heldState(issue, key, row)
			// A state of no result yet tells nobody of a change where the check held no state at
			// the head (a push's new head, a pull request newly credited to the issue, a check a
			// version of the Verification document adds), or where it already held a state of no
			// result there. One that replaces a pass, a fail or unknown, or that follows a CI run
			// that ended proving nothing, is shown.
			nothingYet := noResultYet(state) &&
				(!held || row.state == model.PassStandsNo && row.reason == model.PassSubjectReasonNoResult)
			// The yes of a check new at a head that holds a set, as a check a version adds is,
			// tells nobody of a change either: a check added alone makes no head ready.
			addedYes := setHeld && !held && state.state == model.PassStandsYes
			check, version, answer := state.check, state.version, state.state
			seq, err := appendState(model.CheckStateChangedEventPayload{
				Issue: issue, CheckArtifactID: artifact, Repo: head.repo, Head: head.head,
				PullRequests: head.pullRequests, Checks: head.checks, Check: &check, CheckVersion: &version,
				State: &answer, Reason: state.reason, Roles: state.roles, Results: state.results, CICase: state.ciCase,
				Quiet: !madeReady && (backlog || nothingYet || addedYes),
			})
			if err != nil {
				return nil, err
			}
			setEventSeq = seq
			if err := upsertCheckState(ctx, tx, issue, key, artifact, state, seq); err != nil {
				return nil, err
			}
		}
		keptSets[set] = true
		if sameSet && setRow.eventSeq != 0 {
			continue
		}
		// The head's set of checks moved, the head is new, or no event carried the set stored. A
		// check's event at this head carries the new set; with none, the set form tells it, so a
		// reader can tell a head with no check from a head no event has reached yet. The set form
		// of a set the backlog holds as it is, still the head's set, is quiet as a state's is. So is
		// that of a set that lost checks, as each open head's does after a version that removes a
		// check (a check added carries the set in its own event), unless the loss made the head
		// ready (readyByRemoval).
		if setEventSeq == 0 {
			backlog := sameSet && setRow.eventSeq == 0 && c.backlog.heldSet(issue, set, setRow.checks)
			notReady := setHeld && !sameSet && !madeReady
			if setEventSeq, err = appendState(model.CheckStateChangedEventPayload{
				Issue: issue, CheckArtifactID: artifact, Repo: head.repo, Head: head.head,
				PullRequests: head.pullRequests, Checks: head.checks, Quiet: backlog || notReady,
			}); err != nil {
				return nil, err
			}
		}
		if err := upsertCheckStateSet(ctx, tx, issue, set, artifact, head, setEventSeq); err != nil {
			return nil, err
		}
	}
	for key := range published {
		if kept[key] {
			continue
		}
		if _, err := tx.Exec(ctx, `delete from check_states where issue_key = $1 and repo = $2 and head_sha = $3 and check_block_id = $4`,
			issue, key.repo, key.head, key.check); err != nil {
			return nil, fmt.Errorf("delete the published state of %s at %s of %s: %w", key.check, key.head, issue, err)
		}
	}
	for set := range sets {
		if keptSets[set] {
			continue
		}
		if _, err := tx.Exec(ctx, `delete from check_state_sets where issue_key = $1 and repo = $2 and head_sha = $3`,
			issue, set.repo, set.head); err != nil {
			return nil, fmt.Errorf("delete the published set of checks at %s of %s: %w", set.head, issue, err)
		}
	}
	if len(events) > 0 {
		if _, err := tx.Exec(ctx, `
			insert into check_state_serials (issue_key, serial) values ($1, $2)
			on conflict (issue_key) do update set serial = excluded.serial`, issue, serial); err != nil {
			return nil, fmt.Errorf("store the check states serial of %s: %w", issue, err)
		}
	}
	if _, err := tx.Exec(ctx, `delete from check_states_owed where id = any($1)`, marks); err != nil {
		return nil, fmt.Errorf("delete the settled marks of %s: %w", issue, err)
	}
	if computed.retry {
		if _, err := tx.Exec(ctx, `
			insert into check_states_owed (issue_key, due_at, failures) values ($1, now() + make_interval(secs => $2), $3)`,
			issue, c.retryAfter(failures).Seconds(), failures+1); err != nil {
			return nil, fmt.Errorf("leave a mark of %s to read its CI record again: %w", issue, err)
		}
	}
	if !computed.expiresAt.IsZero() {
		if _, err := tx.Exec(ctx, `
			with due as (select greatest($2::timestamptz, now()) + interval '1 second' as at)
			insert into check_states_owed (issue_key, due_at)
			select $1, due.at from due
			where not exists (
				select 1 from check_states_owed owed
				where owed.issue_key = $1 and owed.due_at > now() and owed.due_at <= due.at)`,
			issue, computed.expiresAt); err != nil {
			return nil, fmt.Errorf("leave a mark of %s for when its CI record expires: %w", issue, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit the settle of %s: %w", issue, err)
	}
	// Every row of the issue now names an event, so none of it is the backlog's any more.
	c.backlog.drop(issue)
	return events, nil
}

// retryAfter is how long the mark a failed read of the CI record leaves waits: retry, doubled for
// each failure the marks it replaces counted, at most retryMax.
func (c *checkStatesSettler) retryAfter(failures int64) time.Duration {
	wait := c.schedule.retry
	for range failures {
		if wait >= c.schedule.retryMax {
			break
		}
		wait *= 2
	}
	return min(wait, c.schedule.retryMax)
}

// publishedCheckStates is every row of check_states of issue, and each row of check_state_sets of
// issue, by head, read under its owner lock.
func publishedCheckStates(ctx context.Context, tx pgx.Tx, issue string) (map[checkStateKey]publishedCheckState, map[checkSetKey]publishedCheckSet, error) {
	rows, err := tx.Query(ctx, `
		select repo, head_sha, check_block_id, state, reason, roles, ci_case, event_seq
		from check_states where issue_key = $1`, issue)
	if err != nil {
		return nil, nil, fmt.Errorf("read the published check states of %s: %w", issue, err)
	}
	published := map[checkStateKey]publishedCheckState{}
	for rows.Next() {
		var key checkStateKey
		var row publishedCheckState
		if err := rows.Scan(&key.repo, &key.head, &key.check, &row.state, &row.reason, &row.roles, &row.ciCase, &row.eventSeq); err != nil {
			rows.Close()
			return nil, nil, fmt.Errorf("read the published check states of %s: %w", issue, err)
		}
		published[key] = row
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("read the published check states of %s: %w", issue, err)
	}
	setRows, err := tx.Query(ctx, `select repo, head_sha, checks, event_seq from check_state_sets where issue_key = $1`, issue)
	if err != nil {
		return nil, nil, fmt.Errorf("read the published sets of checks of %s: %w", issue, err)
	}
	defer setRows.Close()
	sets := map[checkSetKey]publishedCheckSet{}
	for setRows.Next() {
		var key checkSetKey
		var row publishedCheckSet
		if err := setRows.Scan(&key.repo, &key.head, &row.checks, &row.eventSeq); err != nil {
			return nil, nil, fmt.Errorf("read the published sets of checks of %s: %w", issue, err)
		}
		sets[key] = row
	}
	if err := setRows.Err(); err != nil {
		return nil, nil, fmt.Errorf("read the published sets of checks of %s: %w", issue, err)
	}
	return published, sets, nil
}

// checkStateRefusal is a row of check_states or check_state_sets that Postgres refused for good,
// named by its key: the head's repository and commit, and the check, "" for the head's set of
// checks. A compute of the same stored data makes the same row and is refused again, so the settle
// drops its marks rather than read them again (settleRound).
type checkStateRefusal struct {
	key checkStateKey
	pg  *pgconn.PgError
	err error
}

func (r *checkStateRefusal) Error() string { return r.err.Error() }
func (r *checkStateRefusal) Unwrap() error { return r.err }

// refusedForGood is err, the failed write of the row at key, as a checkStateRefusal where Postgres
// refused the row for good: a check_violation (23514) or a data exception (class 22). Any other
// error is answered as it is, a unique_violation (23505) and an exclusion_violation (23P01) among
// them, which two writers racing can raise, so the settle keeps its marks and a later pass tries
// again.
func refusedForGood(err error, key checkStateKey) error {
	if state := store.ReadSQLState(err); state.Is(pgerrcode.CheckViolation) || state.DataException() {
		return &checkStateRefusal{key: key, pg: state.PgError(), err: err}
	}
	return err
}

func upsertCheckState(ctx context.Context, tx pgx.Tx, issue string, key checkStateKey, artifact *string, state checkStateAt, seq int64) error {
	if _, err := tx.Exec(ctx, `
		insert into check_states (issue_key, repo, head_sha, check_block_id, check_artifact_id, check_version, state,
			reason, roles, ci_case, event_seq)
		values ($1, $2, $3, $4, $5::uuid, $6, $7, $8, $9, $10, $11)
		on conflict (issue_key, repo, head_sha, check_block_id) do update set
			check_artifact_id = excluded.check_artifact_id, check_version = excluded.check_version,
			state = excluded.state, reason = excluded.reason, roles = excluded.roles, ci_case = excluded.ci_case,
			event_seq = excluded.event_seq`,
		issue, key.repo, key.head, key.check, artifact, state.version, state.state, state.reason, nonNilStrings(state.roles), state.ciCase, seq); err != nil {
		return refusedForGood(fmt.Errorf("store the published state of %s at %s of %s: %w", key.check, key.head, issue, err), key)
	}
	return nil
}

func upsertCheckStateSet(ctx context.Context, tx pgx.Tx, issue string, set checkSetKey, artifact *string, head headStates, seq int64) error {
	if _, err := tx.Exec(ctx, `
		insert into check_state_sets (issue_key, repo, head_sha, check_artifact_id, checks, pull_requests, event_seq)
		values ($1, $2, $3, $4::uuid, $5, $6, $7)
		on conflict (issue_key, repo, head_sha) do update set
			check_artifact_id = excluded.check_artifact_id, checks = excluded.checks,
			pull_requests = excluded.pull_requests, event_seq = excluded.event_seq`,
		issue, set.repo, set.head, artifact, nonNilStrings(head.checks), nonNilInts(head.pullRequests), seq); err != nil {
		return refusedForGood(fmt.Errorf("store the published set of checks at %s of %s: %w", set.head, issue, err), checkStateKey{repo: set.repo, head: set.head})
	}
	return nil
}

// nonNilInts is values, or an empty list where it is nil, so a column written from it holds '{}'
// and never null.
func nonNilInts(values []int) []int {
	if values == nil {
		return []int{}
	}
	return values
}

// sameStringSet reports whether a and b hold the same strings, in any order.
func sameStringSet(a, b []string) bool {
	return slices.Equal(slices.Sorted(slices.Values(a)), slices.Sorted(slices.Values(b)))
}
