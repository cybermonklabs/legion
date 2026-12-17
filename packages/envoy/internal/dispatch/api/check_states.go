package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

// check_states.go settles the state of each `before_merge` check of an issue at each open head of
// the issue's open pull requests, and at each former head of an open pull request, and stores each
// change of a state. A former head is a head a pull request left while it stays open
// (pull_request_former_heads, which the `synchronize` pushes write): the tester may have tested
// that head while the pull request moved on, so a result recorded there after the move still
// changes its state there. A head's states stop, and its rows go, once no open pull request is or
// was at it.
//
// This release appends no check.state_changed event for a change, in either form (publish): it
// withholds the event, as it withholds the marked document delete and restore, because its rollback
// target, legion-envoy-v37.0.0, knows no such type. A page of that build answered one live offers
// its reload banner, and its Activity tab fails on one stored before a rollback. A release may
// append the event again once its rollback target knows the type, as this release's pages do.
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
// with the one it stored last (check_states), and in one transaction under the issue's owner lock
// stores each difference and deletes the marks it read. Changes that land between two computes
// count as one change, and the row holds the state the settle computed then.
//
// The settler holds no server and no GitHub client: its fields are the pool, the event broker,
// the document service, the reader of the CI record and the reader of the heads. The state of a
// check at a head is the results route's rule for one subject (subjectState, passAndFailCommits),
// over results placed by stored data alone (checkStatesPlacement).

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
	// stored is told, once the settle's transaction has committed, each change it stored, in the
	// form check.state_changed would carry it, which this release appends nowhere (publish).
	stored func(issue string, changes []model.CheckStateChangedEventPayload)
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
}

// newCheckStatesSettler is the settler of a server of deps, on leases, the process's reservation
// of the lease pool. It takes from deps what a settle reads and nothing else.
func newCheckStatesSettler(deps Deps, leases duty.Leases, schedule checkStatesSchedule, hooks checkStatesHooks) *checkStatesSettler {
	settler := &checkStatesSettler{
		events: deps.Events, docs: deps.Docs, ciRecords: deps.CIRecords, heads: deps.Attributor,
		currentHeadExpiry: deps.CheckStatesCurrentHeadExpiry, leases: leases,
		schedule: schedule, hooks: hooks,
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
// runs a pass at start, which settles what a process that stopped left owed, every mark written
// before this process listened, and at its first start every issue the backfill migration marked;
// one on each wake; and one at each due time a pass answers. A notification sent while the hub has
// no connection reaches no process, and the hub's wake after its next LISTEN earns the pass that
// settles its mark, so the loop needs no periodic pass: with nothing owed and no mark held for
// later it holds no timer and sends the database nothing. The passes run on this goroutine, under
// the issues' leases, so the loop needs one connection of the lease pool and no more.
func (c *checkStatesSettler) run(ctx context.Context, wake <-chan struct{}) {
	ctx = poolguard.WithTransactionTracking(ctx)
	duty.RunWoken(ctx, duty.WokenLoop{Wake: wake, MinGap: c.schedule.minGap, Waiting: c.hooks.waiting, Pass: c.pass})
}

// pass settles up to batch issues that hold a due mark, the issue of the oldest mark first, each
// under its own lease, and answers when the loop next runs with no wake: minGap from now where it
// skipped an issue another process held, read a full batch or left a due mark after an issue's
// last round; retry from now where a settle failed; else the earliest due time of a mark it did
// not settle, now where one fell due while it ran; and the zero time, no next pass, where no mark
// is held.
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
	for _, issue := range issues {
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

// owedIssues is up to batch issues that hold a due mark, the issue of the oldest mark first.
func (c *checkStatesSettler) owedIssues(ctx context.Context) ([]string, error) {
	rows, err := c.pool.Query(ctx, `
		select issue_key from check_states_owed where due_at <= now()
		group by issue_key order by min(id) limit $1`, c.schedule.batch)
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
// states, stores each change in one transaction that deletes the marks it read, and answers
// whether a due mark is left. A mark is drawn its id at its insert and not at its commit, so a
// mark of a lower id can commit after the round read: the round deletes the marks it read by id,
// never a range of ids, and a mark it did not read stays for the next round. Where Postgres
// refuses a row the compute made for good (checkStateRefusal), the next compute makes the same row
// and is refused again, so the round deletes the marks it read, logs the refused row at ERROR, and
// stores nothing: no pass computes the issue again until a write marks it anew or a mark left due
// later falls due.
func (c *checkStatesSettler) settleRound(ctx context.Context, issue string) (more bool, err error) {
	marks, failures, err := dueMarksOf(ctx, c.pool, issue)
	if err != nil || len(marks) == 0 {
		return false, err
	}
	if c.hooks.afterMarks != nil {
		c.hooks.afterMarks(issue)
	}
	var exists bool
	if err := c.pool.QueryRow(ctx, `select exists (select 1 from issues where key = $1)`, issue).Scan(&exists); err != nil {
		return false, fmt.Errorf("read whether %s exists: %w", issue, err)
	}
	var changed int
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
		changed, err = c.publish(ctx, issue, marks, failures, computed)
		if refusal := (*checkStateRefusal)(nil); errors.As(err, &refusal) {
			return c.dropRefused(ctx, issue, marks, refusal)
		}
		if err != nil {
			return false, err
		}
	}
	slog.Info("dispatch: check states settled", "issue", issue, "marks", len(marks), "changes", changed)
	return c.dueMarkLeft(ctx, issue)
}

// dropRefused ends a round whose row Postgres refused for good (checkStateRefusal): it deletes the
// marks the round read, logs the refused row at ERROR, and answers whether a due mark is left.
func (c *checkStatesSettler) dropRefused(ctx context.Context, issue string, marks []int64, refusal *checkStateRefusal) (more bool, err error) {
	if _, err := c.pool.Exec(ctx, `delete from check_states_owed where id = any($1)`, marks); err != nil {
		return false, fmt.Errorf("delete the marks of %s, whose check states Postgres refused: %w", issue, err)
	}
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

// publishedCheckState is one row of check_states as the settler compares it.
type publishedCheckState struct {
	state  string
	reason string
	roles  []string
	ciCase string
}

// sameState reports whether the published row holds the state computed: a change of the state,
// its reason, its roles or its CI case is a change, and a change of its results or its check's
// version alone is none.
func (p publishedCheckState) sameState(state checkStateAt) bool {
	return p.state == state.state && p.reason == state.reason && p.ciCase == state.ciCase &&
		sameStringSet(p.roles, state.roles)
}

// publish stores each state of computed that differs from the one stored at that head, in
// check_states, and the set of checks of each head whose set moved, in check_state_sets, in one
// transaction under the issue's owner lock; deletes the rows of heads it computed no state at (no
// open pull request is or was at them) and of checks no longer in a head's set; and deletes the
// marks the round read, by id. It answers how many changes it stored. Where a test's stored hook
// is set (checkStatesHooks.stored), it tells the hook, once the transaction has committed, each of
// them in the form check.state_changed carries: a check's state, and the set form for a head whose
// set of checks moved with no check's state to carry it. With no hook it builds none of them:
// production reads the count alone. A head that names no repository is refused, and the whole
// transaction rolls back with every mark kept and the hook told nothing.
//
// It appends no check.state_changed, in either form, and raises no serial: this release withholds
// the event (check_states.go's header says why), so every row it writes names no event, event_seq
// 0, and check_state_serials keeps what a release that appended left, none on a database no such
// release served. A release that appends the event again compares each computed state with these
// rows and finds no change in a state this release stored, so before it relies on the events it
// has to publish the rows whose event_seq is 0, or delete them and mark their issues owed. The
// transaction still takes the issue's owner lock, as the release that appends does, so the gate
// changes what a settle writes and not what it waits for.
//
// Where a read of the CI record failed in a way a later read may mend (computed.retry), the states
// it read are stored unknown for read_failed, the marks read are deleted all the same, and one new
// mark is left, due as retryAfter answers, with one more failure than the marks read counted.
// Where a record no write will mark once it leaves the bucket was read (computed.expiresAt), one
// mark is left due a second after it goes, unless one is already due by then. Each of those marks
// notifies CheckStatesOwedChannel at the commit, through the trigger
// check_states_owed_notify_later, so the settler of every process reads its due time (nextDue)
// and holds a timer for it, and the mark is settled when it falls due though this process stops
// first. Only the settler writes check_states and check_state_sets, under the issue's lease, so the
// rows it reads here are the newest stored.
func (c *checkStatesSettler) publish(ctx context.Context, issue string, marks []int64, failures int64, computed checkStatesComputed) (int, error) {
	tx, err := c.pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("begin the settle of %s: %w", issue, err)
	}
	defer tx.Rollback(ctx)
	owner := issueOwner(issue)
	if err := c.events.LockOwners(ctx, tx, owner.event(model.CheckStateChangedEventType, model.CheckStatesActor, nil)); err != nil {
		return 0, err
	}
	published, sets, err := publishedCheckStates(ctx, tx, issue)
	if err != nil {
		return 0, err
	}
	artifact := computed.artifact
	observed := c.hooks.stored != nil
	changed := 0
	var changes []model.CheckStateChangedEventPayload
	// change counts one change at head: state's, or the set form where state is nil. Only where
	// the stored hook is set does it build the change's payload.
	change := func(head *headStates, state *checkStateAt) error {
		if head.repo == "" {
			return fmt.Errorf("store check states for %s at %s: the head names no repository", issue, head.head)
		}
		changed++
		if !observed {
			return nil
		}
		payload := model.CheckStateChangedEventPayload{
			Issue: issue, CheckArtifactID: artifact, Repo: head.repo, Head: head.head,
			PullRequests: head.pullRequests, Checks: head.checks,
		}
		if state != nil {
			check, version, answer := state.check, state.version, state.state
			payload.Check, payload.CheckVersion, payload.State = &check, &version, &answer
			payload.Reason, payload.Roles, payload.Results, payload.CICase = state.reason, state.roles, state.results, state.ciCase
		}
		changes = append(changes, payload)
		return nil
	}
	kept, keptSets := map[checkStateKey]bool{}, map[checkSetKey]bool{}
	for _, head := range computed.heads {
		stateMoved := false
		for _, state := range head.states {
			key := checkStateKey{head.repo, head.head, state.check}
			kept[key] = true
			if row, held := published[key]; held && row.sameState(state) {
				continue
			}
			if err := change(&head, &state); err != nil {
				return 0, err
			}
			stateMoved = true
			if err := upsertCheckState(ctx, tx, issue, key, artifact, state); err != nil {
				return 0, err
			}
		}
		set := checkSetKey{head.repo, head.head}
		keptSets[set] = true
		if checks, held := sets[set]; held && sameStringSet(checks, head.checks) {
			continue
		}
		// The head's set of checks moved, or the head is new. A check's change at this head carries
		// the new set; with none, the set form tells it, so a reader can tell a head with no check
		// from a head no settle has reached yet.
		if !stateMoved {
			if err := change(&head, nil); err != nil {
				return 0, err
			}
		}
		if err := upsertCheckStateSet(ctx, tx, issue, set, artifact, head); err != nil {
			return 0, err
		}
	}
	for key := range published {
		if kept[key] {
			continue
		}
		if _, err := tx.Exec(ctx, `delete from check_states where issue_key = $1 and repo = $2 and head_sha = $3 and check_block_id = $4`,
			issue, key.repo, key.head, key.check); err != nil {
			return 0, fmt.Errorf("delete the published state of %s at %s of %s: %w", key.check, key.head, issue, err)
		}
	}
	for set := range sets {
		if keptSets[set] {
			continue
		}
		if _, err := tx.Exec(ctx, `delete from check_state_sets where issue_key = $1 and repo = $2 and head_sha = $3`,
			issue, set.repo, set.head); err != nil {
			return 0, fmt.Errorf("delete the published set of checks at %s of %s: %w", set.head, issue, err)
		}
	}
	if _, err := tx.Exec(ctx, `delete from check_states_owed where id = any($1)`, marks); err != nil {
		return 0, fmt.Errorf("delete the settled marks of %s: %w", issue, err)
	}
	if computed.retry {
		if _, err := tx.Exec(ctx, `
			insert into check_states_owed (issue_key, due_at, failures) values ($1, now() + make_interval(secs => $2), $3)`,
			issue, c.retryAfter(failures).Seconds(), failures+1); err != nil {
			return 0, fmt.Errorf("leave a mark of %s to read its CI record again: %w", issue, err)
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
			return 0, fmt.Errorf("leave a mark of %s for when its CI record expires: %w", issue, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("commit the settle of %s: %w", issue, err)
	}
	if observed {
		c.hooks.stored(issue, changes)
	}
	return changed, nil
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

// publishedCheckStates is every row of check_states of issue, and the set of checks of each row of
// check_state_sets of issue, by head, read under its owner lock.
func publishedCheckStates(ctx context.Context, tx pgx.Tx, issue string) (map[checkStateKey]publishedCheckState, map[checkSetKey][]string, error) {
	rows, err := tx.Query(ctx, `
		select repo, head_sha, check_block_id, state, reason, roles, ci_case
		from check_states where issue_key = $1`, issue)
	if err != nil {
		return nil, nil, fmt.Errorf("read the published check states of %s: %w", issue, err)
	}
	published := map[checkStateKey]publishedCheckState{}
	for rows.Next() {
		var key checkStateKey
		var row publishedCheckState
		if err := rows.Scan(&key.repo, &key.head, &key.check, &row.state, &row.reason, &row.roles, &row.ciCase); err != nil {
			rows.Close()
			return nil, nil, fmt.Errorf("read the published check states of %s: %w", issue, err)
		}
		published[key] = row
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("read the published check states of %s: %w", issue, err)
	}
	setRows, err := tx.Query(ctx, `select repo, head_sha, checks from check_state_sets where issue_key = $1`, issue)
	if err != nil {
		return nil, nil, fmt.Errorf("read the published sets of checks of %s: %w", issue, err)
	}
	defer setRows.Close()
	sets := map[checkSetKey][]string{}
	for setRows.Next() {
		var key checkSetKey
		var checks []string
		if err := setRows.Scan(&key.repo, &key.head, &checks); err != nil {
			return nil, nil, fmt.Errorf("read the published sets of checks of %s: %w", issue, err)
		}
		sets[key] = checks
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
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && (pgErr.Code == "23514" || strings.HasPrefix(pgErr.Code, "22")) {
		return &checkStateRefusal{key: key, pg: pgErr, err: err}
	}
	return err
}

// upsertCheckState stores the state of a check at a head, naming no event: event_seq 0, since this
// release appends none (publish). The column is not null and refers to no event.
func upsertCheckState(ctx context.Context, tx pgx.Tx, issue string, key checkStateKey, artifact *string, state checkStateAt) error {
	if _, err := tx.Exec(ctx, `
		insert into check_states (issue_key, repo, head_sha, check_block_id, check_artifact_id, check_version, state,
			reason, roles, ci_case, event_seq)
		values ($1, $2, $3, $4, $5::uuid, $6, $7, $8, $9, $10, 0)
		on conflict (issue_key, repo, head_sha, check_block_id) do update set
			check_artifact_id = excluded.check_artifact_id, check_version = excluded.check_version,
			state = excluded.state, reason = excluded.reason, roles = excluded.roles, ci_case = excluded.ci_case,
			event_seq = excluded.event_seq`,
		issue, key.repo, key.head, key.check, artifact, state.version, state.state, state.reason, nonNilStrings(state.roles), state.ciCase); err != nil {
		return refusedForGood(fmt.Errorf("store the published state of %s at %s of %s: %w", key.check, key.head, issue, err), key)
	}
	return nil
}

// upsertCheckStateSet stores the set of checks, and the pull requests, at a head, naming no event:
// event_seq 0, as upsertCheckState does.
func upsertCheckStateSet(ctx context.Context, tx pgx.Tx, issue string, set checkSetKey, artifact *string, head headStates) error {
	if _, err := tx.Exec(ctx, `
		insert into check_state_sets (issue_key, repo, head_sha, check_artifact_id, checks, pull_requests, event_seq)
		values ($1, $2, $3, $4::uuid, $5, $6, 0)
		on conflict (issue_key, repo, head_sha) do update set
			check_artifact_id = excluded.check_artifact_id, checks = excluded.checks,
			pull_requests = excluded.pull_requests, event_seq = excluded.event_seq`,
		issue, set.repo, set.head, artifact, nonNilStrings(head.checks), nonNilInts(head.pullRequests)); err != nil {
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
