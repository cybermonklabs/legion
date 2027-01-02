package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

const CheckStatesOwedChannel = "dispatch_check_states_owed"

const CheckStatesGitHubCaller = "check_states"

const checkStatesLeasePrefix = "check-states:"

const checkStatesBaseWaitSteps = 64

var CheckStatesProduction = core.CheckStatesSchedule{
	MinGap: time.Second, Retry: 30 * time.Second, RetryMax: 10 * time.Minute, HeldBackstop: time.Hour,
	Batch: 20, Rounds: 5, Part: 50,
}

type checkStatesSettler struct {
	pool              *store.Pool
	events            *events.Broker
	docs              docs.API
	evidence          cievents.Reader
	stagedCI          bool
	ciRecords         delivery.CIRecords
	currentHeadExpiry bool
	dispatch          cievents.DispatchChecks
	heads             *delivery.Attributor
	taskGate          *GateReader
	leases            duty.Leases
	schedule          core.CheckStatesSchedule
	hooks             core.CheckStatesHooks
	refused           refusedIssues
	workflowContext   func(context.Context) context.Context
	offCI             map[string]checksVersion
}

type refusedIssues struct {
	mu     sync.Mutex
	issues map[string]bool
}

func (r *refusedIssues) hold(issue string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.issues == nil {
		r.issues = map[string]bool{}
	}
	r.issues[issue] = true
}

func (r *refusedIssues) release(issue string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.issues, issue)
}

func (r *refusedIssues) holds(issue string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.issues[issue]
}

func (r *refusedIssues) list() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	issues := make([]string, 0, len(r.issues))
	for issue := range r.issues {
		issues = append(issues, issue)
	}
	return issues
}

func newCheckStatesSettler(deps core.Deps, leases duty.Leases, schedule core.CheckStatesSchedule, hooks core.CheckStatesHooks) *checkStatesSettler {
	settler := &checkStatesSettler{
		events: deps.Events, docs: deps.Docs, evidence: deps.CiEvidence(), dispatch: deps.DispatchChecks, heads: deps.Attributor, leases: leases,
		stagedCI: deps.StagedCI, ciRecords: deps.CIRecords,
		currentHeadExpiry: deps.CheckStatesCurrentHeadExpiry,
		schedule:          schedule, hooks: hooks, offCI: map[string]checksVersion{},
		workflowContext: deps.WorkflowContext,
	}
	if deps.GitHub != nil {
		settler.taskGate = NewGateReader(deps, deps.ConflictWorker)
	}
	if deps.Store != nil {
		settler.pool = deps.Store.Pool
	}
	return settler
}

func (s *Server) RunCheckStates(ctx context.Context, leases duty.Leases, wake <-chan struct{}) {
	newCheckStatesSettler(s.Deps, leases, s.CheckStatesSchedule, s.CheckStatesHooks).run(ctx, wake)
}

func (c *checkStatesSettler) run(ctx context.Context, wake <-chan struct{}) {
	ctx = poolguard.WithTransactionTracking(ctx)
	duty.RunWoken(ctx, duty.WokenLoop{Wake: wake, MinGap: c.schedule.MinGap, Hooks: c.hooks.WokenHooks(), Pass: c.pass})
}

func (c *checkStatesSettler) pass(ctx context.Context) (next time.Time) {
	if err := c.dropCIMarks(ctx); err != nil {
		if ctx.Err() != nil {
			return time.Time{}
		}
		slog.Warn("dispatch: drop the marks of CI facts that no check rests on; each issue is settled", "error", err)
	}
	issues, err := c.owedIssues(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return time.Time{}
		}
		slog.Warn("dispatch: read the issues whose check states are owed", "error", err)
		return time.Now().Add(c.schedule.Retry)
	}
	soon := len(issues) >= c.schedule.Batch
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
		return time.Now().Add(c.schedule.Retry)
	case soon:
		return time.Now().Add(c.schedule.MinGap)
	}
	wait, held, err := c.nextDue(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return time.Time{}
		}
		slog.Warn("dispatch: read the next due check states mark", "error", err)
		return time.Now().Add(c.schedule.Retry)
	}
	if !held {
		return time.Time{}
	}
	return time.Now().Add(wait)
}

const checkStateIssueBasisOwed = `basis_owed is not null or verification_serial <> serial`
const checkStatePullScopeOwed = `pull_checks->>'event_seq' is distinct from event_seq::text`
const deleteCheckStateMarks = `delete from check_states_owed where id = any($1)`
const deleteCheckStatePullScopeMarks = `delete from check_state_pull_scope_owed
	where issue_key = $1 and generation in (select id::xid8 from unnest($2::text[]) as observed(id))`

const checkStateRetryWaiting = `retry.failures > 0 and retry.due_at > now()
	and not exists (select from check_states_base_waits parked where parked.mark = retry.id and cardinality(parked.chain) <> 0)`

func (c *checkStatesSettler) owedIssues(ctx context.Context) ([]string, error) {
	rows, err := c.pool.Query(ctx, `
		select issue_key from (
			select issue_key, min(id) as first from check_states_owed where due_at <= now() group by issue_key
			union all
			select issue_key, null from check_state_sets where verification_serial is null and not issue_key = any($2)
			union all
			select issue_key, null from check_state_sets where (`+checkStatePullScopeOwed+`) and not issue_key = any($2)
			union all
			select issue_key, null from check_state_pull_scope_owed where not issue_key = any($2)
			union all
			select issue_key, null from check_state_serials where (`+checkStateIssueBasisOwed+`) and not issue_key = any($2)
			union all
			select issue_key, null from check_state_serials where parent_verification_owed is not null and not issue_key = any($2)
			union all
			select issue_key, null from workflow_review_checks_owed where not issue_key = any($2)
			union all
			select issue_key, null from workflow_task_github_readiness_owed where pending and not issue_key = any($2)
		) owed
		group by issue_key
		having min(first) is not null or not exists (select 1 from check_states_owed retry
			where retry.issue_key = owed.issue_key and `+checkStateRetryWaiting+`)
		order by min(first) nulls last, issue_key limit $1`, c.schedule.Batch, c.refused.list())
	if err != nil {
		return nil, fmt.Errorf("read the issues whose check states are owed: %w", err)
	}
	issues, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the issues whose check states are owed: %w", err)
	}
	return issues, nil
}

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

func (c *checkStatesSettler) settle(ctx context.Context, issue string) (ran, failed, owed bool) {
	ran = duty.ExclusiveFenced(ctx, nil, c.leases, checkStatesLeasePrefix+issue, time.Time{}, 0, func(ctx context.Context) {
		var giveWay time.Duration
		for range c.schedule.Rounds {
			more, err := c.settleRound(ctx, issue, giveWay)
			if docs.IsTransactionSchemaChanged(err) {
				owed = true
				return
			}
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
			giveWay = -1
		}
		owed = true
	})
	return ran, failed, owed
}

func (c *checkStatesSettler) settleRound(ctx context.Context, issue string, giveWay time.Duration) (more bool, err error) {
	ctx = c.workflowContext(githubrate.WithCaller(ctx, CheckStatesGitHubCaller))
	return docs.UnderTransactionSchema(ctx, func(round context.Context) (bool, error) {
		first := giveWay
		giveWay = -1
		return c.settleRoundUnderSchema(round, ctx, issue, first)
	})
}

func (c *checkStatesSettler) settleRoundUnderSchema(ctx, outsideSchema context.Context, issue string, giveWay time.Duration) (more bool, err error) {
	marks, failures, err := dueMarksOf(ctx, c.pool, issue)
	if err != nil {
		return false, err
	}
	if len(marks) == 0 {
		if c.refused.holds(issue) {
			return false, nil
		}
		owed, err := holdsCheckStatesToPublish(ctx, c.pool, issue)
		if err != nil || !owed {
			return false, err
		}
	}
	delete(c.offCI, issue)
	c.hooks.RunAfterMarks(issue)
	var exists bool
	var basisOwed, parentBasisOwed *string
	var pullScopeOwed []string
	var legacySerialMoved bool
	if err := c.pool.QueryRow(ctx, `
		select i.key is not null, s.basis_owed::text, s.parent_verification_owed::text,
		       array(select generation::text from check_state_pull_scope_owed where issue_key = $1),
		       coalesce(s.verification_serial <> s.serial, false)
		from (values ($1::text)) target(issue_key)
		left join issues i on i.key = target.issue_key
		left join check_state_serials s on s.issue_key = target.issue_key
	`, issue).Scan(&exists, &basisOwed, &parentBasisOwed, &pullScopeOwed, &legacySerialMoved); err != nil {
		return false, fmt.Errorf("read the issue and Verification repair stamp of %s: %w", issue, err)
	}
	var settled checkStatesSettled
	if !exists {
		if _, err := duty.ExecFenced(ctx, c.pool, deleteCheckStateMarks, marks); err != nil {
			return false, fmt.Errorf("delete the marks of %s, which no longer exists: %w", issue, err)
		}
		if len(pullScopeOwed) != 0 {
			if _, err := c.pool.Exec(ctx, deleteCheckStatePullScopeMarks, issue, pullScopeOwed); err != nil {
				return false, fmt.Errorf("delete the scope marks of %s, which no longer exists: %w", issue, err)
			}
		}
	} else {
		computed, err := c.compute(ctx, issue)
		if err != nil {
			return false, err
		}
		if c.taskGate != nil && len(marks) != 0 {
			err := c.hooks.RunAfterJoined(issue, c.taskGate.settleJoinedTaskMerges(outsideSchema, issue))
			switch {
			case errors.Is(err, core.ErrReportStale):
				computed.recheckJoined = true
			case err != nil:
				slog.Warn("dispatch: settle joined task evidence", "issue", issue, "error", err)
				computed.retry = true
			}
		}
		if c.taskGate != nil && len(marks) != 0 {
			retry, waits, err := c.taskGate.returnUncarriedTaskHeads(outsideSchema, issue)
			if err != nil {
				slog.Warn("dispatch: return a task delivery whose head moved", "issue", issue, "error", err)
			}
			computed.retry = computed.retry || retry || err != nil || len(waits) != 0
			computed.baseWaits = nil
		}
		if computed.ciReadErr != nil && ctx.Err() == nil {
			slog.Warn("dispatch: check states CI read failed", "issue", issue, "error", computed.ciReadErr)
		}
		computed.basisOwed = basisOwed
		computed.parentBasisOwed = parentBasisOwed
		computed.pullScopeOwed = pullScopeOwed
		computed.legacySerialMoved = legacySerialMoved
		c.hooks.RunAfterCompute(issue)
		if err := c.recordCIExpiry(ctx, &computed); err != nil {
			return false, err
		}
		if err := c.askWholeReads(ctx, computed.wholeReads); err != nil {
			return false, err
		}
		settled, err = c.publish(ctx, issue, giveWay, marks, failures, computed)
		if refusal := (*checkStateRefusal)(nil); errors.As(err, &refusal) {
			return c.dropRefused(ctx, issue, marks, refusal)
		}
		if err != nil {
			return false, err
		}
		c.refused.release(issue)
		if computed.offCI != nil && !computed.retry && !computed.recheckJoined {
			c.offCI[issue] = *computed.offCI
		}
		if settled.parked != 0 {
			if err := c.wakeMovedBases(ctx, settled.parked, computed.baseWaits); err != nil {
				return false, err
			}
			if err := c.wakeMovedPullRequests(ctx, settled.parked, issue, computed.baseWaits[0].moves); err != nil {
				return false, err
			}
		}
	}
	slog.Info("dispatch: check states settled", "issue", issue, "marks", len(marks), "events", settled.events, "heads", settled.heads,
		"parts", settled.parts, "longest_transaction", settled.longest)
	return c.dueMarkLeft(ctx, issue)
}

func (c *checkStatesSettler) dropRefused(ctx context.Context, issue string, marks []int64, refusal *checkStateRefusal) (more bool, err error) {
	if err := docs.CheckTransactionSchema(ctx); err != nil {
		return false, err
	}
	if _, err := duty.ExecFenced(ctx, c.pool, deleteCheckStateMarks, marks); err != nil {
		return false, fmt.Errorf("delete the marks of %s, whose check states Postgres refused: %w", issue, err)
	}
	c.refused.hold(issue)
	slog.Error("dispatch: Postgres refused the check states of an issue for good; the settle's marks are dropped",
		"issue", issue, "repo", refusal.key.repo, "head", refusal.key.head, "check", refusal.key.check,
		"constraint", refusal.pg.ConstraintName, "code", refusal.pg.Code, "marks", len(marks), "error", refusal.err)
	return c.dueMarkLeft(ctx, issue)
}

func (c *checkStatesSettler) dueMarkLeft(ctx context.Context, issue string) (bool, error) {
	var more bool
	if err := c.pool.QueryRow(ctx, `
		select exists (select 1 from check_states_owed where issue_key = $1 and due_at <= now())
			or exists (select 1 from workflow_task_github_readiness_owed where issue_key = $1 and pending)
			or exists (select 1 from check_state_pull_scope_owed where issue_key = $1)`,
		issue).Scan(&more); err != nil {
		return false, fmt.Errorf("read the marks of %s left: %w", issue, err)
	}
	return more, nil
}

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

func holdsCheckStatesToPublish(ctx context.Context, q core.Queryer, issue string) (bool, error) {
	var held bool
	if err := q.QueryRow(ctx, `
		select not exists (select 1 from check_states_owed retry
			where retry.issue_key = $1 and `+checkStateRetryWaiting+`) and (
			exists (select 1 from check_state_sets where issue_key = $1 and verification_serial is null)
			or exists (select 1 from check_state_sets where issue_key = $1 and (`+checkStatePullScopeOwed+`))
			or exists (select 1 from check_state_pull_scope_owed where issue_key = $1)
			or exists (select 1 from workflow_task_github_readiness_owed where issue_key = $1 and pending)
			or exists (select 1 from check_state_serials where issue_key = $1 and
				((`+checkStateIssueBasisOwed+`) or parent_verification_owed is not null))
			or exists (select 1 from workflow_review_checks_owed where issue_key = $1))`, issue).Scan(&held); err != nil {
		return false, fmt.Errorf("read whether %s has check states to publish: %w", issue, err)
	}
	return held, nil
}

//carry:part check_states_compute.go

func (c *checkStatesSettler) recordCIExpiry(ctx context.Context, computed *checkStatesComputed) error {
	for _, subject := range computed.expiries {
		for row, pr := range subject.byPR {
			givenUp := false
			if !pr.isFormer && !pr.latest.IsZero() {
				answers, err := duty.CollectFenced(ctx, c.pool, pgx.RowTo[bool], `
					update pull_request_heads
					set ci_record_expires_at = case when ci_record_expires_at <= now() then ci_record_expires_at
						else greatest(coalesce(ci_record_expires_at, '-infinity'::timestamptz), $3) end
					where lower(repo) = any(check_states_repo_spellings($1)) and number = $2 and head_sha = $4 and state = 'open'
					returning coalesce(ci_gave_up_sha = head_sha, false)`, row.repo, row.number, pr.latest, subject.head)
				if err != nil {
					return fmt.Errorf("store when the CI record of %s#%d at %s expires: %w", row.repo, row.number, subject.head, err)
				}
				givenUp = slices.Contains(answers, true)
			}
			if pr.earliest.IsZero() || (!pr.isFormer && !pr.multiKey && !givenUp && !c.currentHeadExpiry) {
				continue
			}
			if computed.expiresAt.IsZero() || pr.earliest.Before(computed.expiresAt) {
				computed.expiresAt = pr.earliest
			}
		}
	}
	return nil
}

func (c *checkStatesSettler) askWholeReads(ctx context.Context, wholeReads []checkStateWholeReads) error {
	var asks []delivery.CIWholeRead
	for _, subject := range wholeReads {
		for _, row := range subject.reads.ask {
			asks = append(asks, delivery.CIWholeRead{Repo: row.repo, Number: row.number, SHA: subject.head})
		}
	}
	if len(asks) > 0 {
		if err := duty.WriteFenced(ctx, c.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
			return delivery.RequestCIWholeReads(ctx, tx, asks)
		}); err != nil {
			return err
		}
	}
	for _, subject := range wholeReads {
		for _, row := range subject.reads.clear {
			if err := duty.WriteFenced(ctx, c.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
				return delivery.ClearCIWholeRead(ctx, tx, row.repo, row.number, subject.head, row.asks)
			}); err != nil {
				return fmt.Errorf("clear the request for a whole read of %s#%d at %s: %w", row.repo, row.number, subject.head, err)
			}
		}
	}
	return nil
}

//carry:part check_states_rows.go

//carry:part check_states_publish.go

//carry:part check_states_rows.go

//carry:part check_states_publish.go

//carry:part check_states_rows.go
