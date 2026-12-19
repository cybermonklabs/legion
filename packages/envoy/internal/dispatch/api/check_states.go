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

	"github.com/jackc/pgx/v5"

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
// reaches no follower of the issue as a card. A row such a release stores after this process
// started, and every state that changed, publishes as any other change.
//
// The backlog is settled at a pace of its own, so that its size reaches no writer and no live
// event. A round of an issue the backlog holds publishes whole heads, in the order a settle walks
// them, until the next head would take its transaction past backlogEvents events (the first head
// goes whatever it holds), and commits: the issue's owner lock, which every write to the issue
// waits for, and the safe horizon, which every reader of the event log waits on, are each held for
// one such transaction. A round that leaves heads keeps the issue owed and ends its settle; the
// issue's next round, in a later pass, computes its states again and goes on from the first head
// that still owes an event. A pass reads the issues the backlog holds in places of their own and
// settles them after the others, so the backlog never takes a live issue's place. The backlog's
// quiet events wait once a pass has appended backlogEvents events for the backlog, and while the
// outbox has more than backlogOutboxDue events due to send (outboxOwesMore), so they drain at the
// outbox's pace; a change to an issue the backlog holds goes at once all the same, ahead of the
// issue's quiet events, in a round that appends its changes alone (pass, stateEvent). An issue
// the backlog does not hold settles in one transaction, as any other.
//
// The settler holds no server and no GitHub client: its fields are the pool, the event broker,
// the document service, the reader of the CI record and the reader of the heads. The state of a
// check at a head is the results route's rule for one subject (subjectState, passAndFailCommits),
// over results placed by stored data alone (checkStatesPlacement).
// The results route (GET /api/v1/issues/{key}/results, which `dispatch results` reads) reads a
// check CI proves from GitHub (readCIRuns), where a settle reads the listener's record: so where
// GitHub and the record differ at a head, `dispatch results` and the stored state can name two
// states of one check there, and the stored state follows the record.
// Both read a run of ci-ok's (ci-ok, or ci-ok (<why>)) that started at or after
// contracts.CIOKEvidenceEnd as no run, the case absent, since from then a pull request's run of
// ci.yaml runs no test job; of a head's runs of ci-ok's, the newest that started before then
// decides, whatever later run of the name the head holds. The route compares GitHub's started_at,
// and a settle the run's start as the listener's record holds it (cistore.Check.StartedAt, from
// the webhook's and the CI reconcile's started_at); a record a listener or Dispatch of an earlier
// release wrote holds none, and a settle then compares the time the record last observed the run,
// its completion for a completed run, which is never before its start. The record keeps the
// newest completed run of ci-ok's that began before the instant beside a later run of the name
// (cistore.Check.BeforeCIOKEnd); taking it re-arms the record, and a listener or Dispatch of an
// earlier release drops it at its next write, after which a settle reads the check as having no
// run (checkStatesCIAt).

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
// or a mark's due time. backlogEvents is the most events one transaction of an issue's backlog
// appends (its first head goes whatever it holds), and the backlog events after which a pass
// appends no more of the backlog's quiet events; backlogOutboxDue the events due to the outbox
// above which a pass appends none of them (outboxOwesMore).
type checkStatesSchedule struct {
	minGap, retry, retryMax                        time.Duration
	batch, rounds, backlogEvents, backlogOutboxDue int
}

// checkStatesProduction is the schedule a server runs. A backlog transaction of 500 events holds
// its issue's owner lock about two seconds, at a few milliseconds an event, well inside the 10 s
// the Legion daemon's Dispatch client waits for an answer. The outbox reads 100 events a batch
// (outbox's batchSize), and each process reads the bound once a pass, so the backlog's quiet events
// ahead of a live event are at most one batch and each live process's last pass of them, about
// two transactions; a change to an issue the backlog holds waits on no bound (pass).
var checkStatesProduction = checkStatesSchedule{
	minGap: time.Second, retry: 30 * time.Second, retryMax: 10 * time.Minute,
	batch: 20, rounds: 5, backlogEvents: 500, backlogOutboxDue: 100,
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
	// backlog holds waits until every live process serves it (fleetServesThisBuild).
	buildCommit string
	// outboxPublishes is Deps.OutboxPublishes. With no outbox no event is ever sent, so the events
	// it would owe say nothing of a queue, and the backlog waits on none (outboxOwesMore).
	outboxPublishes bool
}

// newCheckStatesSettler is the settler of a server of deps, on leases, the process's reservation
// of the lease pool. It takes from deps what a settle reads and nothing else.
func newCheckStatesSettler(deps Deps, leases duty.Leases, schedule checkStatesSchedule, hooks checkStatesHooks) *checkStatesSettler {
	settler := &checkStatesSettler{
		events: deps.Events, docs: deps.Docs, ciRecords: deps.CIRecords, heads: deps.Attributor,
		currentHeadExpiry: deps.CheckStatesCurrentHeadExpiry, leases: leases,
		schedule: schedule, hooks: hooks, buildCommit: deps.BuildCommit, outboxPublishes: deps.OutboxPublishes,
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
// the commit of the round that appends every event the issue owes drops the issue, whose every row
// then names an event: a row such a release stores after that, or after this process started, is
// no part of it.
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

// drop forgets issue once its backlog has been published or its rows have gone.
func (b *checkStatesBacklog) drop(issue string) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.issues, issue)
}

// keys is the issues the backlog holds, never nil, so a query reads it as an array.
func (b *checkStatesBacklog) keys() []string {
	keys := []string{}
	if b == nil {
		return keys
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for issue := range b.issues {
		keys = append(keys, issue)
	}
	return keys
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

// fleetServesThisBuild reports whether every live server process (processes.Live) serves this
// process's commit. The outbox's publisher marks an event quiet on the wire by its own build's
// events.Quiet, and a build that withholds check.state_changed reads no Quiet of the event, so
// while a process of another build lives, it may hold the outbox and send a backlog's quiet event
// to every follower of its issue as a card.
func (c *checkStatesSettler) fleetServesThisBuild(ctx context.Context) (bool, error) {
	live, err := processes.Live(ctx, c.pool)
	if err != nil {
		return false, err
	}
	for _, process := range live {
		if process.Commit != c.buildCommit {
			return false, nil
		}
	}
	return true, nil
}

// pass settles issues that hold a due mark or a state no event published (owedIssues), each under
// its own lease: up to batch issues the backlog does not hold, the live issues, and then up to
// batch issues it holds, in places of their own, so the backlog never takes a live issue's place.
// It answers when the loop next runs with no wake: minGap from now where it skipped an issue
// another process held or the backlog holds, read a full batch of either or left a due mark after
// an issue's last round; retry from now where a settle failed, but minGap where the backlog still
// owes events for its pace; else the earliest due time of a mark it did not settle, now where one
// fell due while it ran; and the zero time, no next pass, where no mark is held. While a live
// process serves another build, it leaves every issue the backlog holds for a later pass
// (fleetServesThisBuild), its due marks with it, so a rolling deploy delays such an issue's states
// by the deploy and sends none of its backlog as a card.
//
// The backlog's quiet events go at the backlog's pace: once a pass has appended backlogEvents
// events for the backlog, and while the outbox owes more than backlogOutboxDue events
// (outboxOwesMore, read once a pass, at its first issue the backlog holds, that holds no due
// mark), a pass settles no issue the backlog holds that holds no due mark. An issue the backlog
// holds that holds a due mark it settles whatever the bounds, with rounds that append its changes
// alone (settle with quiet false) and settle its marks, so a change somebody made, a tester's fail
// say, goes at once, ahead of the issue's quiet events, which go from a later pass on. A mark that
// changes nothing, as the sweep of every issue with an open pull request leaves
// (markOpenHeadsOwed), so costs one round that appends nothing, and sends none of the backlog
// past the bounds. A due mark keys no event: which event is a change, publish reads from the
// states alone (stateEvent).
func (c *checkStatesSettler) pass(ctx context.Context) (next time.Time) {
	issues, err := c.owedIssues(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return time.Time{}
		}
		slog.Warn("dispatch: read the issues whose check states are owed", "error", err)
		return time.Now().Add(c.schedule.retry)
	}
	holdBacklog := false
	if c.backlog.holds("") {
		uniform, err := c.fleetServesThisBuild(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return time.Time{}
			}
			slog.Warn("dispatch: read whether every server process serves this build", "error", err)
		}
		holdBacklog = !uniform
	}
	var live, backlog int
	soon, failed, paced := false, false, false
	backlogLeft := c.schedule.backlogEvents
	outboxFull := sync.OnceValue(func() bool { return c.outboxOwesMore(ctx) })
	for _, owed := range issues {
		quiet := true
		if owed.backlog {
			backlog++
			switch {
			case holdBacklog:
				soon = true
				continue
			case owed.marked:
				quiet = false
			case backlogLeft <= 0 || outboxFull():
				soon, paced = true, true
				continue
			}
		} else {
			live++
		}
		ran, settleFailed, more, appended := c.settle(ctx, owed.issue, quiet)
		if ctx.Err() != nil {
			return time.Time{}
		}
		if owed.backlog {
			backlogLeft -= appended
			paced = paced || more
		}
		failed = failed || settleFailed
		soon = soon || !ran || more
	}
	soon = soon || live >= c.schedule.batch || backlog >= c.schedule.batch
	switch {
	// A settle that failed waits the retry, unless the backlog still owes events for its pace:
	// with the backlog spread over many passes, a retry's wait would hold all of it to one pass a
	// retry while any issue fails, as an issue whose every settle Postgres refuses does.
	case failed && !paced:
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

// outboxOwesMore reports whether the outbox has more than backlogOutboxDue events due to send: the
// events it never tried and the back-offs that have fallen due, as its batch reads them
// (outbox/batch_read.go, readBatchSQL), each through the partial index that holds it
// (events_outbox_fresh, events_outbox_retry) and read no further than one past the bound. An event
// that waits on a back-off still to come does not count; a due event counts even where an earlier
// event of its owner holds back its send. A process with no outbox owes nothing (outboxPublishes).
// A read that fails counts as owing more, so the backlog waits for a readable outbox.
func (c *checkStatesSettler) outboxOwesMore(ctx context.Context) bool {
	if !c.outboxPublishes {
		return false
	}
	var due int
	if err := c.pool.QueryRow(ctx, `
		select count(*) from (
			(select 1 from events
			 where published_at is null and next_attempt_at is null
			   and (payload ->> 'pending') is distinct from 'true'
			 order by id limit $1)
			union all
			(select 1 from events
			 where published_at is null and next_attempt_at is not null and next_attempt_at <= now()
			   and (payload ->> 'pending') is distinct from 'true'
			 order by next_attempt_at, id limit $1)
			limit $1
		) due`, c.schedule.backlogOutboxDue+1).Scan(&due); err != nil {
		if ctx.Err() == nil {
			slog.Warn("dispatch: read the events the outbox owes", "error", err)
		}
		return true
	}
	return due > c.schedule.backlogOutboxDue
}

// owedIssue is an issue a pass may settle: whether it holds a due mark, and whether the backlog
// holds it.
type owedIssue struct {
	issue           string
	marked, backlog bool
}

// owedIssues is the issues a pass may settle, in two parts of up to batch each: the issues the
// backlog does not hold, ordered by their due marks, the oldest first, then the ones it holds,
// ordered by their due marks, the newest first; in each part, the issues that hold no due mark come
// last, by key. The backlog's part runs newest first because the sweep of every issue with an open
// pull request (markOpenHeadsOwed) marks nearly all of it at a take-over, and a pass settles an
// issue the backlog holds that holds a due mark with a round of its own (pass): oldest first, a
// tester's fail would wait behind every mark of the sweep. An issue is owed where it holds a due
// mark, or a row of check_states or check_state_sets no event published (event_seq 0). Such a row
// needs no mark: a release that withheld the event stored it, and its settle may have deleted the
// mark that a process of this release was woken for while the row's issue was under that settle's
// lease, so a pass after it finds the issue by its row. An issue the backlog holds that is owed by
// such rows alone waits while it holds a retry mark still to fall due, as an issue owed by a mark
// does (publish); an issue the backlog does not hold settles as before. The partial indexes
// check_states_unpublished and check_state_sets_unpublished hold those rows alone, and the
// backlog's keys join as a hashed set.
func (c *checkStatesSettler) owedIssues(ctx context.Context) ([]owedIssue, error) {
	rows, err := c.pool.Query(ctx, `
		select issue_key, marked, backlog from (
			select owed.issue_key, min(owed.first) is not null as marked, held.key is not null as backlog,
				row_number() over (
					partition by held.key is not null
					order by case when held.key is null then min(owed.first) else -max(owed.last) end nulls last, owed.issue_key
				) as place
			from (
				select issue_key, min(id) as first, max(id) as last from check_states_owed where due_at <= now() group by issue_key
				union all
				select issue_key, null, null from check_states where event_seq = 0
				union all
				select issue_key, null, null from check_state_sets where event_seq = 0
			) owed
			left join unnest($2::text[]) as held (key) on held.key = owed.issue_key
			group by owed.issue_key, held.key
			having min(owed.first) is not null or held.key is null or not exists (
				select 1 from check_states_owed retry
				where retry.issue_key = owed.issue_key and retry.failures > 0 and retry.due_at > now())
		) ranked
		where place <= $1
		order by backlog, place`, c.schedule.batch, c.backlog.keys())
	if err != nil {
		return nil, fmt.Errorf("read the issues whose check states are owed: %w", err)
	}
	issues, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (owedIssue, error) {
		var owed owedIssue
		err := row.Scan(&owed.issue, &owed.marked, &owed.backlog)
		return owed, err
	})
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

// settle runs the rounds of one issue under its lease, at most rounds of them, and answers how
// many events they appended. quiet is whether its rounds may append the backlog's quiet events
// (publish): a pass settles an issue the backlog holds that holds a due mark with quiet false, so
// only the changes it computes go, and its quiet events wait. ran is false where the lease was not
// taken: another process holds it and settles the issue, and the wake of the same commit earns this
// process another pass. failed is true where a round failed before its commit, which keeps every
// mark it read; owed is true where a due mark is left after the last round, and where a round of
// the backlog left events for a later one (roundBacklogLeft), which ends the settle.
func (c *checkStatesSettler) settle(ctx context.Context, issue string, quiet bool) (ran, failed, owed bool, appended int) {
	ran = duty.Exclusive(ctx, nil, c.leases, checkStatesLeasePrefix+issue, time.Time{}, 0, func(ctx context.Context) {
		for range c.schedule.rounds {
			round, err := c.settleRound(ctx, issue, quiet)
			// Counted before the error: a round that fails after its commit appended its events all
			// the same, and the pass's backlog bound counts them.
			appended += round.appended
			if err != nil {
				failed = true
				if ctx.Err() == nil {
					slog.Warn("dispatch: settle the check states of an issue", "issue", issue, "error", err)
				}
				return
			}
			switch round.end {
			case roundBacklogLeft:
				owed = true
				return
			case roundSettled:
				return
			}
		}
		owed = true
	})
	return ran, failed, owed, appended
}

// checkStatesRound is what one round of a settle did: the events it appended, and how it left its
// issue (end).
type checkStatesRound struct {
	appended int
	end      checkStatesRoundEnd
}

// checkStatesRoundEnd is how a round leaves its issue, one of three ways, which settle reads to run
// another round or end. A round that leaves events of the backlog may keep a due mark yet ends the
// settle, so whether a mark is due cannot tell the two apart.
type checkStatesRoundEnd int

const (
	// roundSettled leaves no due mark: the settle ends.
	roundSettled checkStatesRoundEnd = iota
	// roundMarkDue leaves a due mark the round did not read: the settle runs another round for it.
	roundMarkDue
	// roundBacklogLeft is a round of the backlog that left events for a later pass: heads past its
	// bounded transaction, or quiet events a pass whose bounds hold does not append. The issue stays
	// owed by its rows no event carried, or by a mark, and the settle ends.
	roundBacklogLeft
)

// settleRound is one round of a settle: it reads the issue's due marks, computes the issue's
// states, publishes each change in one transaction that deletes the marks it read, and answers
// how it leaves the issue (checkStatesRoundEnd). A round with no due mark runs where the issue
// holds a state no event published (holdsUnpublishedStates), and does nothing otherwise. A mark is
// drawn its id at its insert and not at its commit, so a mark of a lower id can commit after the
// round read: the round deletes the marks it read by id, never a range of ids, and a mark it did
// not read stays for the next round. A round that leaves events of the backlog (publish) ends its
// settle, so it does not read whether a mark is due.
func (c *checkStatesSettler) settleRound(ctx context.Context, issue string, quiet bool) (checkStatesRound, error) {
	marks, failures, err := dueMarksOf(ctx, c.pool, issue)
	if err != nil {
		return checkStatesRound{}, err
	}
	if len(marks) == 0 {
		unpublished, err := holdsUnpublishedStates(ctx, c.pool, issue)
		if err != nil {
			return checkStatesRound{}, err
		}
		if !unpublished {
			c.backlog.drop(issue)
			return checkStatesRound{}, nil
		}
	}
	if c.hooks.afterMarks != nil {
		c.hooks.afterMarks(issue)
	}
	var exists bool
	if err := c.pool.QueryRow(ctx, `select exists (select 1 from issues where key = $1)`, issue).Scan(&exists); err != nil {
		return checkStatesRound{}, fmt.Errorf("read whether %s exists: %w", issue, err)
	}
	var round checkStatesRound
	if !exists {
		// An issue nobody has any more has no state to publish, and its marks settle nothing;
		// its published rows went with its row (on delete cascade).
		if _, err := c.pool.Exec(ctx, `delete from check_states_owed where id = any($1)`, marks); err != nil {
			return checkStatesRound{}, fmt.Errorf("delete the marks of %s, which no longer exists: %w", issue, err)
		}
		c.backlog.drop(issue)
	} else {
		// Each mark read committed before this compute, in the transaction of its change, so the
		// compute sees every change the marks record.
		computed, err := c.compute(ctx, issue)
		if err != nil {
			return checkStatesRound{}, err
		}
		if c.hooks.afterCompute != nil {
			c.hooks.afterCompute(issue)
		}
		if err := c.recordCIExpiry(ctx, &computed); err != nil {
			return checkStatesRound{}, err
		}
		published, left, err := c.publish(ctx, issue, marks, failures, computed, quiet)
		if err != nil {
			return checkStatesRound{}, err
		}
		for _, event := range published {
			c.events.Publish(event)
		}
		round.appended = len(published)
		if left {
			round.end = roundBacklogLeft
		}
	}
	backlogLeft := round.end == roundBacklogLeft
	slog.Info("dispatch: check states settled", "issue", issue, "marks", len(marks), "events", round.appended, "backlog_left", backlogLeft)
	if backlogLeft {
		return round, nil
	}
	var more bool
	if err := c.pool.QueryRow(ctx, `select exists (select 1 from check_states_owed where issue_key = $1 and due_at <= now())`, issue).Scan(&more); err != nil {
		return round, fmt.Errorf("read the marks of %s left: %w", issue, err)
	}
	if more {
		round.end = roundMarkDue
	}
	return round, nil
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

// holdsUnpublishedStates reports whether issue holds a row of check_states or check_state_sets no
// event published (event_seq 0), read on q, a settle's own transaction where it asks after its
// writes.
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
// later read may mend (ciReadSettles), and the expiry of every record a read of it found
// (subjects). expiresAt is the earliest expiry after which a settle must read a record again with
// no write to mark it (recordCIExpiry), zero for none.
type checkStatesComputed struct {
	artifact  *string
	heads     []headStates
	retry     bool
	expiries  []checkStateExpiry
	expiresAt time.Time
}

// checkStateExpiry is the expiry of the records one read of a subject found: the subject's
// repository and commit, and each pull request's (ciExpiry).
type checkStateExpiry struct {
	repo, head string
	byPR       map[int]prExpiry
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
// to, and the CI record of each subject.
func (c *checkStatesSettler) compute(ctx context.Context, issue string) (checkStatesComputed, error) {
	var computed checkStatesComputed
	artifact, held, err := verificationOf(ctx, c.pool, issue)
	if err != nil {
		return computed, err
	}
	var checks []displaymodel.CheckBlock
	if held {
		computed.artifact = &artifact.ID
		if checks, err = c.beforeMergeChecks(ctx, artifact); err != nil {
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
	placement := checkStatesPlacement{ownRepo: c.ownRepository(ctx, issue)}
	for _, head := range heads {
		placement.bases = append(placement.bases, checkStateBasis{repo: strings.ToLower(head.Repo), head: head.HeadSHA})
	}

	// Each subject's CI is read once, for the checks CI proves there. The result a run derived at
	// a commit counts there in whatever repository it was read, when the results there are asked
	// whether a pass and a fail meet (passAndFailCommits), as the results route counts it; a
	// subject's own state takes its own run alone, so another repository's pass at the commit
	// never makes a subject whose own run has not ended yes.
	type subjectCI struct {
		checks []displaymodel.CheckBlock
		cis    map[string]checkStateCI
	}
	reads := make([]subjectCI, len(subjects))
	derived := map[string]map[string][]displaymodel.CheckResult{} // check block id, then commit
	for index, subject := range subjects {
		scoped := placement.checksAt(subject.repo, checks)
		reads[index].checks = scoped
		cis, expiry, err := checkStatesCIAt(ctx, c.ciRecords, checkStateHead{repo: subject.repo, sha: subject.head, checks: scoped, pullRequests: subject.pullRequests})
		if err != nil && !ciReadSettles(err) {
			computed.retry = true
		}
		reads[index].cis = cis
		if len(expiry.byPR) > 0 {
			computed.expiries = append(computed.expiries, checkStateExpiry{repo: subject.repo, head: subject.head, byPR: expiry.byPR})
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

	open := placement.place(checks, nil)
	for index, subject := range subjects {
		placed := open
		if !subject.current {
			placed = placement.place(checks, &subject)
		}
		head := headStates{repo: subject.repo, head: subject.head, checks: make([]string, 0, len(reads[index].checks))}
		for _, pr := range subject.pullRequests {
			head.pullRequests = append(head.pullRequests, pr.number)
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

// beforeMergeChecks is the `before_merge` checks of artifact, in document order, each with the
// version its words last changed in and their digest from the block index, and its results with
// their retractions, as the results route loads them (checkBlocksOf, loadCheckResults,
// loadCheckResultRetractions). A check of another `when` has no state.
func (c *checkStatesSettler) beforeMergeChecks(ctx context.Context, artifact model.Artifact) ([]displaymodel.CheckBlock, error) {
	markdown, err := c.docs.Text(ctx, artifact.ID)
	if err != nil {
		return nil, fmt.Errorf("read the Verification document %s: %w", artifact.ID, err)
	}
	all, err := checkBlocksOfRendering(artifact.ID, markdown, nil, nil)
	if err != nil {
		return nil, err
	}
	type indexed struct {
		version int
		sha256  string
	}
	versions := map[string]indexed{}
	rows, err := c.pool.Query(ctx, `select block_id, changed_version, text_sha256 from document_blocks where artifact_id = $1 and type = 'check'`, artifact.ID)
	if err != nil {
		return nil, fmt.Errorf("read the indexed checks of %s: %w", artifact.ID, err)
	}
	for rows.Next() {
		var block string
		var row indexed
		if err := rows.Scan(&block, &row.version, &row.sha256); err != nil {
			rows.Close()
			return nil, fmt.Errorf("read the indexed checks of %s: %w", artifact.ID, err)
		}
		versions[block] = row
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the indexed checks of %s: %w", artifact.ID, err)
	}
	addressChecks(all, artifact)
	recorded, err := loadCheckResults(ctx, c.pool, artifact.ID)
	if err != nil {
		return nil, err
	}
	retracted, err := loadCheckResultRetractions(ctx, c.pool, artifact.ID)
	if err != nil {
		return nil, err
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
	return checks, nil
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
// repository (check_states_repo_spellings) and kept only where it is of the pull request's open
// lifetime: no row of the pull request under any spelling closed or reopened (closed_at,
// opened_at), or the push that left the head came after the latest of those. A pull request at a
// head now and at the same head before (a force push back) is at it once, as its open head. The
// subjects are in order of repository and commit.
func (c *checkStatesSettler) subjectsOf(ctx context.Context, heads []delivery.AttributedHead) ([]checkStateSubject, error) {
	type subjectKey struct{ repo, head string }
	grouped := map[subjectKey]*checkStateSubject{}
	var order []subjectKey
	add := func(repo, head string, number int, isFormer bool) {
		key := subjectKey{strings.ToLower(repo), head}
		subject, held := grouped[key]
		if !held {
			subject = &checkStateSubject{repo: key.repo, head: key.head}
			grouped[key] = subject
			order = append(order, key)
		}
		if slices.ContainsFunc(subject.pullRequests, func(pr checkStatePullRequest) bool { return pr.number == number }) {
			return
		}
		subject.pullRequests = append(subject.pullRequests, checkStatePullRequest{number: number, isFormer: isFormer})
		subject.current = subject.current || !isFormer
	}
	var repos []string
	var numbers []int
	for _, head := range heads {
		if head.Open {
			add(head.Repo, head.HeadSHA, head.Number, false)
			repos, numbers = append(repos, head.Repo), append(numbers, head.Number)
		}
	}
	if len(repos) > 0 {
		rows, err := c.pool.Query(ctx, `
			with pulls as (
				select p.repo, p.number, check_states_repo_spellings(p.repo) as spellings
				from unnest($1::text[], $2::int[]) as p (repo, number)
			)
			select p.repo, p.number, f.head_sha
			from pulls p
			join pull_request_former_heads f on lower(f.repo) = any(p.spellings) and f.number = p.number
			cross join lateral (
				select max(greatest(h.closed_at, h.opened_at)) as cutoff
				from pull_request_heads h where lower(h.repo) = any(p.spellings) and h.number = p.number
			) lifetime
			where lifetime.cutoff is null or (f.event_at is not null and f.event_at > lifetime.cutoff)
			order by p.repo, p.number, f.head_sha`, repos, numbers)
		if err != nil {
			return nil, fmt.Errorf("read the former heads of the open pull requests: %w", err)
		}
		type former struct {
			repo, head string
			number     int
		}
		formers, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (former, error) {
			var f former
			return f, row.Scan(&f.repo, &f.number, &f.head)
		})
		if err != nil {
			return nil, fmt.Errorf("read the former heads of the open pull requests: %w", err)
		}
		for _, f := range formers {
			add(f.repo, f.head, f.number, true)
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
// "" where it resolves to none; bases is each open and merged head of the issue. A result's
// repository is the one its row names (CommitRepo), lower-cased, or ownRepo where it names none.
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
}

// resultRepo is the repository result's commit is taken to be of.
func (p checkStatesPlacement) resultRepo(result displaymodel.CheckResult) string {
	if result.CommitRepo == nil {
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
// at where former is nil, and for the former head former alone otherwise. Each result also says
// whether the check's words moved since it was recorded (checkWordsMoved).
func (p checkStatesPlacement) place(checks []displaymodel.CheckBlock, former *checkStateSubject) map[string]displaymodel.CheckBlock {
	placed := make(map[string]displaymodel.CheckBlock, len(checks))
	for _, check := range checks {
		results := slices.Clone(check.Results)
		for index := range results {
			result := &results[index]
			moved := checkWordsMoved(&check, result)
			stands := model.CommitOtherCommit
			switch {
			case former != nil:
				if p.at(*result, former.repo, former.head) {
					stands = model.CommitAtBasis
				}
			case slices.ContainsFunc(p.bases, func(basis checkStateBasis) bool { return p.at(*result, basis.repo, basis.head) }):
				stands = model.CommitAtBasis
			}
			result.CheckWordsMoved, result.CommitStands = &moved, &model.ResultCommitStands{Answer: stands}
		}
		check.Results = results
		placed[check.BlockID] = check
	}
	return placed
}

// checksAt is the checks of checks that have a state at a subject of repo: every one but a check
// CI proves whose `ci_repo` names another repository, whose subjects are that repository's heads
// alone (R3, ciRepoScopeOf).
func (p checkStatesPlacement) checksAt(repo string, checks []displaymodel.CheckBlock) []displaymodel.CheckBlock {
	at := make([]displaymodel.CheckBlock, 0, len(checks))
	for _, check := range checks {
		if validCICheck(check, len(check.Results) > 0) {
			scope := docs.CheckAttributesOfBlock(check).CIRepo
			if parsed, ok := refs.ParseExternalRepo(scope); ok {
				scope = parsed
			}
			if scope != "" && strings.ToLower(scope) != repo {
				continue
			}
		}
		at = append(at, check)
	}
	return at
}

// recordCIExpiry stores, before the settle's transaction opens, when the records of each current
// head's pull request leave the CI bucket, on the pull request's row under every spelling of its
// repository: pull_request_heads.ci_record_expires_at, moved later only (greatest), which the CI
// reconcile pass reads to read a current head again once its record expires. It then sets
// computed.expiresAt to the earliest expiry of a record that no write will mark once it goes: a
// record of a former head, which no reconcile pass reads again; one of a pull request whose
// record is under more than one key, of which one can go while another stays; one of a pull
// request whose read GitHub refused for good (ci_gave_up_sha at its head), which the reconcile
// pass reads no more; and, in a process that runs no reconcile pass (currentHeadExpiry), every
// one. A settle at that time reads the record again, with no call to GitHub.
func (c *checkStatesSettler) recordCIExpiry(ctx context.Context, computed *checkStatesComputed) error {
	for _, subject := range computed.expiries {
		for number, pr := range subject.byPR {
			givenUp := false
			if !pr.isFormer && !pr.latest.IsZero() {
				rows, err := c.pool.Query(ctx, `
					update pull_request_heads
					set ci_record_expires_at = greatest(coalesce(ci_record_expires_at, '-infinity'::timestamptz), $3)
					where lower(repo) = any(check_states_repo_spellings($1)) and number = $2 and head_sha = $4 and state = 'open'
					returning coalesce(ci_gave_up_sha = head_sha, false)`, subject.repo, number, pr.latest, subject.head)
				if err != nil {
					return fmt.Errorf("store when the CI record of %s#%d at %s expires: %w", subject.repo, number, subject.head, err)
				}
				answers, err := pgx.CollectRows(rows, pgx.RowTo[bool])
				if err != nil {
					return fmt.Errorf("store when the CI record of %s#%d at %s expires: %w", subject.repo, number, subject.head, err)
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

// carries reports whether an event carried state as the row holds it, so that publish owes no
// event for it: the row of a head no event reached names none, and a zero row stands for a state
// never stored.
func (p publishedCheckState) carries(state checkStateAt) bool {
	return p.eventSeq != 0 && p.sameState(state)
}

// carries reports whether an event carried checks as the head's set, as
// publishedCheckState.carries does for a state.
func (p publishedCheckSet) carries(checks []string) bool {
	return p.eventSeq != 0 && sameStringSet(p.checks, checks)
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
// (stateEvent, setEvent) is quiet, and the commit of a round that appends every event the issue
// owes drops the issue from the backlog. It answers the events, which the caller publishes once
// the transaction has committed.
//
// A round of an issue the backlog holds is bounded to whole heads, walked in computed's order:
// before a head whose events would take the transaction past backlogEvents events, once it holds
// an event, it stops, so the owner lock and the safe horizon are held for one bounded transaction.
// Where quiet is false, the round appends none of the backlog's quiet events: their rows stay as
// they are, for a round of a pass whose bounds let the backlog through, and only the changes go,
// bounded as well. A round that leaves events answers left. Where it left heads, it computed none
// of their states yet, so it deletes no row, leaves no expiry mark and keeps the issue in the
// backlog, and it keeps the marks it read, which may record a change at a head it left; where its
// read of a CI record failed (computed.retry), it replaces them with one retry mark, as a settle
// does, and its issue waits for that mark (owedIssues) rather than reading the record each pass.
// The heads it left are found again by their rows no event carried; where the round read no mark
// and no such row remains, it leaves one mark, due now, so the issue stays owed whatever its rows
// say. A round that walked every head settles its marks as any settle does, whatever quiet events
// it left. A round with quiet true gives the serials, events and quiet flags one transaction would
// give the same heads, in the same order; a round with quiet false puts its changes ahead of the
// quiet events of heads before them, so each check at each head still gets its events in the order
// of their serials, but an issue's serials no longer follow the order of its heads.
func (c *checkStatesSettler) publish(ctx context.Context, issue string, marks []int64, failures int64, computed checkStatesComputed, quiet bool) (_ []model.Event, left bool, _ error) {
	tx, err := c.pool.Begin(ctx)
	if err != nil {
		return nil, false, fmt.Errorf("begin the settle of %s: %w", issue, err)
	}
	defer tx.Rollback(ctx)
	owner := issueOwner(issue)
	if err := c.events.LockOwners(ctx, tx, owner.event(model.CheckStateChangedEventType, model.CheckStatesActor, nil)); err != nil {
		return nil, false, err
	}
	published, sets, err := publishedCheckStates(ctx, tx, issue)
	if err != nil {
		return nil, false, err
	}
	serial, err := checkStatesSerial(ctx, tx, issue)
	if err != nil {
		return nil, false, err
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
	bounded := c.backlog.holds(issue)
	headsLeft, quietLeft := false, false
	for _, head := range computed.heads {
		if bounded && len(events) > 0 {
			if count := c.headEvents(issue, head, published, sets, quiet); count > 0 && count > c.schedule.backlogEvents-len(events) {
				headsLeft = true
				break
			}
		}
		var setEventSeq int64
		for _, state := range head.states {
			key := checkStateKey{head.repo, head.head, state.check}
			kept[key] = true
			owed, quietEvent := c.stateEvent(issue, key, published, state)
			if !owed {
				continue
			}
			if quietEvent && !quiet {
				quietLeft = true
				continue
			}
			check, version, answer := state.check, state.version, state.state
			seq, err := appendState(model.CheckStateChangedEventPayload{
				Issue: issue, CheckArtifactID: artifact, Repo: head.repo, Head: head.head,
				PullRequests: head.pullRequests, Checks: head.checks, Check: &check, CheckVersion: &version,
				State: &answer, Reason: state.reason, Roles: state.roles, Results: state.results, CICase: state.ciCase,
				Quiet: quietEvent,
			})
			if err != nil {
				return nil, false, err
			}
			setEventSeq = seq
			if err := upsertCheckState(ctx, tx, issue, key, artifact, state, seq); err != nil {
				return nil, false, err
			}
		}
		set := checkSetKey{head.repo, head.head}
		keptSets[set] = true
		owed, quietEvent := c.setEvent(issue, head, sets)
		if !owed {
			continue
		}
		// The head's set of checks moved, the head is new, or no event carried the set stored. A
		// check's event at this head carries the new set; with none, the set form tells it, so a
		// reader can tell a head with no check from a head no event has reached yet.
		if setEventSeq == 0 {
			if quietEvent && !quiet {
				quietLeft = true
				continue
			}
			if setEventSeq, err = appendState(model.CheckStateChangedEventPayload{
				Issue: issue, CheckArtifactID: artifact, Repo: head.repo, Head: head.head,
				PullRequests: head.pullRequests, Checks: head.checks, Quiet: quietEvent,
			}); err != nil {
				return nil, false, err
			}
		}
		if err := upsertCheckStateSet(ctx, tx, issue, set, artifact, head, setEventSeq); err != nil {
			return nil, false, err
		}
	}
	if !headsLeft {
		for key := range published {
			if kept[key] {
				continue
			}
			if _, err := tx.Exec(ctx, `delete from check_states where issue_key = $1 and repo = $2 and head_sha = $3 and check_block_id = $4`,
				issue, key.repo, key.head, key.check); err != nil {
				return nil, false, fmt.Errorf("delete the published state of %s at %s of %s: %w", key.check, key.head, issue, err)
			}
		}
		for set := range sets {
			if keptSets[set] {
				continue
			}
			if _, err := tx.Exec(ctx, `delete from check_state_sets where issue_key = $1 and repo = $2 and head_sha = $3`,
				issue, set.repo, set.head); err != nil {
				return nil, false, fmt.Errorf("delete the published set of checks at %s of %s: %w", set.head, issue, err)
			}
		}
	}
	if len(events) > 0 {
		if _, err := tx.Exec(ctx, `
			insert into check_state_serials (issue_key, serial) values ($1, $2)
			on conflict (issue_key) do update set serial = excluded.serial`, issue, serial); err != nil {
			return nil, false, fmt.Errorf("store the check states serial of %s: %w", issue, err)
		}
	}
	switch {
	case headsLeft && computed.retry:
		retry := computed
		retry.expiresAt = time.Time{}
		if err := c.settleMarks(ctx, tx, issue, marks, failures, retry); err != nil {
			return nil, false, err
		}
	case headsLeft && len(marks) == 0:
		unpublished, err := holdsUnpublishedStates(ctx, tx, issue)
		if err != nil {
			return nil, false, err
		}
		if !unpublished {
			if _, err := tx.Exec(ctx, `insert into check_states_owed (issue_key) values ($1)`, issue); err != nil {
				return nil, false, fmt.Errorf("leave a mark of %s for the heads its settle left: %w", issue, err)
			}
		}
	case !headsLeft:
		if err := c.settleMarks(ctx, tx, issue, marks, failures, computed); err != nil {
			return nil, false, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, false, fmt.Errorf("commit the settle of %s: %w", issue, err)
	}
	if !headsLeft && !quietLeft {
		// Every row of the issue now names an event, so none of it is the backlog's any more.
		c.backlog.drop(issue)
	}
	return events, headsLeft || quietLeft, nil
}

// settleMarks deletes the marks a round read, by id, and leaves the marks its compute asks for: one
// to read the CI record again after a failed read (computed.retry), and one for when a record no
// write will mark leaves the bucket (computed.expiresAt), as publish says.
func (c *checkStatesSettler) settleMarks(ctx context.Context, tx pgx.Tx, issue string, marks []int64, failures int64, computed checkStatesComputed) error {
	if _, err := tx.Exec(ctx, `delete from check_states_owed where id = any($1)`, marks); err != nil {
		return fmt.Errorf("delete the settled marks of %s: %w", issue, err)
	}
	if computed.retry {
		if _, err := tx.Exec(ctx, `
			insert into check_states_owed (issue_key, due_at, failures) values ($1, now() + make_interval(secs => $2), $3)`,
			issue, c.retryAfter(failures).Seconds(), failures+1); err != nil {
			return fmt.Errorf("leave a mark of %s to read its CI record again: %w", issue, err)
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
			return fmt.Errorf("leave a mark of %s for when its CI record expires: %w", issue, err)
		}
	}
	return nil
}

// stateEvent reports whether state, computed for the check at key, owes an event against the row
// published there, and whether that event is the backlog's: a row no event carried, whose state the
// settle still computes and the backlog holds as it is, tells nobody of a change, so its event is
// quiet. It is the one place the settler tells the backlog from a change: publish marks an event
// quiet by it, leaves a quiet event for a later round by it where the backlog's bounds hold, and
// counts a head's events by it (headEvents).
func (c *checkStatesSettler) stateEvent(issue string, key checkStateKey, published map[checkStateKey]publishedCheckState, state checkStateAt) (owed, quiet bool) {
	row, held := published[key]
	if row.carries(state) {
		return false, false
	}
	return true, held && row.eventSeq == 0 && row.sameState(state) && c.backlog.heldState(issue, key, row)
}

// setEvent reports the same of head's set of checks, against the set published there: its set
// form owes an event where no event carried the set as it is, and is quiet where the backlog holds
// the set as it is.
func (c *checkStatesSettler) setEvent(issue string, head headStates, sets map[checkSetKey]publishedCheckSet) (owed, quiet bool) {
	set := checkSetKey{head.repo, head.head}
	row, held := sets[set]
	if row.carries(head.checks) {
		return false, false
	}
	return true, held && row.eventSeq == 0 && sameStringSet(row.checks, head.checks) && c.backlog.heldSet(issue, set, row.checks)
}

// headEvents is how many events publish appends at head: one for each state that owes one, else
// one for the set form where it owes one (stateEvent, setEvent), leaving out the backlog's quiet
// events where quiet is false.
func (c *checkStatesSettler) headEvents(issue string, head headStates, published map[checkStateKey]publishedCheckState, sets map[checkSetKey]publishedCheckSet, quiet bool) int {
	count := 0
	for _, state := range head.states {
		if owed, quietEvent := c.stateEvent(issue, checkStateKey{head.repo, head.head, state.check}, published, state); owed && (quiet || !quietEvent) {
			count++
		}
	}
	if count > 0 {
		return count
	}
	if owed, quietEvent := c.setEvent(issue, head, sets); owed && (quiet || !quietEvent) {
		return 1
	}
	return 0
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
		return fmt.Errorf("store the published state of %s at %s of %s: %w", key.check, key.head, issue, err)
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
		return fmt.Errorf("store the published set of checks at %s of %s: %w", set.head, issue, err)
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
