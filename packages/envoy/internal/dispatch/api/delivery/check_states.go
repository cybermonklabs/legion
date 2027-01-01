package delivery

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"iter"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/cicase"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"

	"github.com/sjawhar/envoy/internal/dispatch/checkapply"
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/poolguard"
)

const CheckStatesOwedChannel = "dispatch_check_states_owed"

const CheckStatesGitHubCaller = "check_states"

const checkStatesLeasePrefix = "check-states:"

var CheckStatesProduction = core.CheckStatesSchedule{
	MinGap: time.Second, Retry: 30 * time.Second, RetryMax: 10 * time.Minute,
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
	backlog           *checkStatesBacklog
	buildCommit       string
	refused           refusedIssues
	// forwardMergeManualResults is DISPATCH_FORWARD_MERGE_MANUAL_RESULTS, which each round applies to
	// its reads of the issue's task workflow (core.Deps.WorkflowContext), as the routes do.
	forwardMergeManualResults bool
	offCI                     map[string]checksVersion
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
		schedule:          schedule, hooks: hooks, buildCommit: deps.BuildCommit, offCI: map[string]checksVersion{},
		forwardMergeManualResults: deps.ForwardMergeManualResults,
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
	for {
		err := c.readBacklog(ctx)
		if err == nil {
			break
		}
		if ctx.Err() != nil {
			return
		}
		slog.Warn("dispatch: read the check states no event carried", "error", err)
		if clock.Real().Sleep(ctx, c.schedule.Retry) != nil {
			return
		}
	}
	duty.RunWoken(ctx, duty.WokenLoop{Wake: wake, MinGap: c.schedule.MinGap, Hooks: c.hooks.WokenHooks(), Pass: c.pass})
}

type checkStatesBacklog struct {
	mu     sync.Mutex
	issues map[string]*issueBacklog
}

type issueBacklog struct {
	states map[checkStateKey]publishedCheckState
	sets   map[checkSetKey][]string
}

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

func (b *checkStatesBacklog) drop(issue string) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.issues, issue)
}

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

const checkStateRetryWaiting = `retry.failures > 0 and retry.due_at > now()`

func (c *checkStatesSettler) owedIssues(ctx context.Context) ([]string, error) {
	rows, err := c.pool.Query(ctx, `
		select issue_key from (
			select issue_key, min(id) as first from check_states_owed where due_at <= now() group by issue_key
			union all
			select issue_key, null from check_states where event_seq = 0 and not issue_key = any($2)
			union all
			select issue_key, null from check_state_sets where event_seq = 0 and not issue_key = any($2)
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
	ctx = workflowstore.WithForwardMergeManualResults(githubrate.WithCaller(ctx, CheckStatesGitHubCaller), c.forwardMergeManualResults)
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
	var heads int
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
			err := c.taskGate.settleJoinedTaskMerges(outsideSchema, issue)
			switch {
			case errors.Is(err, core.ErrReportStale):
				computed.recheckJoined = true
			case err != nil:
				slog.Warn("dispatch: settle joined task evidence", "issue", issue, "error", err)
				computed.retry = true
			}
		}
		if c.taskGate != nil && len(marks) != 0 {
			held, err := c.taskGate.returnUncarriedTaskHeads(outsideSchema, issue)
			if err != nil {
				slog.Warn("dispatch: return a task delivery whose head moved", "issue", issue, "error", err)
			}
			// A held return is decided again after the retry delay: the base move it waits for
			// owes no issue without a non-attesting input.
			computed.retry = computed.retry || held || err != nil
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
		heads = len(computed.heads)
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
	}
	slog.Info("dispatch: check states settled", "issue", issue, "marks", len(marks), "events", settled.events, "heads", heads,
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
			exists (select 1 from check_states where issue_key = $1 and event_seq = 0)
			or exists (select 1 from check_state_sets where issue_key = $1 and event_seq = 0)
			or exists (select 1 from check_state_sets where issue_key = $1 and verification_serial is null)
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

type headStates struct {
	repo, head          string
	pullRequests        []int
	checks              []string
	states              []checkStateAt
	pullChecks          []workflowstore.PullCheckScope
	verificationVersion int
}

type checkStateAt struct {
	check, state, reason, ciCase  string
	ciResult, ciLogURL, ciJobName string
	version                       int
	roles, results                []string
	failedCIRunIDs                []int64
	deferred                      bool
}

type checkStatesComputed struct {
	artifact          *string
	basisOwed         *string
	parentBasisOwed   *string
	pullScopeOwed     []string
	legacySerialMoved bool
	heads             []headStates
	retry             bool
	recheckJoined     bool
	ciReadErr         error
	expiries          []checkStateExpiry
	wholeReads        []checkStateWholeReads
	expiresAt         time.Time
	offCI             *checksVersion
}

type checkStateWholeReads struct {
	repo, head string
	reads      ciWholeReads
}

type checkStateExpiry struct {
	repo, head string
	byPR       map[checkStatePRRow]prExpiry
}

func (c *checkStatesSettler) compute(ctx context.Context, issue string) (checkStatesComputed, error) {
	var computed checkStatesComputed
	artifact, held, err := verificationOf(ctx, c.pool, issue)
	if err != nil {
		return computed, err
	}
	var checks []displaymodel.CheckBlock
	var doc checkapply.Doc
	var read checksVersion
	if held {
		computed.artifact = &artifact.ID
		read.artifact = artifact.ID
		// An edit during computation cannot make this projection current
		// for the newly stored version.
		if err := c.pool.QueryRow(ctx, `
			select `+verificationInput+`
			from artifacts a join issues i on i.key = a.issue_key join projects p on p.key = i.project_key
			left join lateral (`+inboxsql.VerificationApprovalSQL+`) approved on true
			where a.id = $1::uuid`,
			artifact.ID).Scan(&read.version, &read.approved, &read.edit); err != nil {
			return computed, fmt.Errorf("read the Verification version of %s: %w", issue, err)
		}
		if checks, doc, err = c.beforeMergeChecks(ctx, artifact, read.approved); err != nil {
			return computed, err
		}
	}
	computed.offCI = c.checksOffCI(ctx, issue, read, checks)
	heads, err := c.heads.HeadsAttributedTo(ctx, c.pool, issue, delivery.HeadAnswers{}, nil, nil)
	if err != nil {
		return computed, err
	}
	subjects, err := checkkit.CheckStateSubjects(ctx, c.pool, heads)
	if err != nil {
		return computed, err
	}
	ownRepo, err := c.ownRepository(ctx, issue)
	if err != nil {
		return computed, err
	}
	placement := checkStatesPlacement{ownRepo: ownRepo, heads: heads, subjects: subjects}
	for _, head := range heads {
		placement.bases = append(placement.bases, checkStateBasis{repo: strings.ToLower(head.CommitRepo()), head: head.HeadSHA})
	}

	var words checkkit.CheckWordsMemo
	for index := range checks {
		if err := words.Annotate(ctx, c.pool, &checks[index]); err != nil {
			return computed, err
		}
	}
	type subjectCI struct {
		checks, ciChecks []displaymodel.CheckBlock
		cis              map[string]checkkit.CheckStateCI
		pullChecks       []workflowstore.PullCheckScope
	}
	reads := make([]subjectCI, len(subjects))
	var mapRepos []string
	for index, subject := range subjects {
		applicable := make(map[string]bool, len(checks))
		for _, pr := range subject.PullRequests {
			ids := checkapply.ChecksForPR(doc, cmp.Or(pr.RowRepo, subject.Repo), subject.Repo, pr.Branch, pr.HeadRef)
			reads[index].pullChecks = append(reads[index].pullChecks, workflowstore.PullCheckScope{
				Repository: pr.RowRepo, Number: pr.Number, Branch: pr.Branch, Checks: checkkit.NonNilStrings(ids),
			})
			for _, id := range ids {
				applicable[id] = true
			}
		}
		slices.SortFunc(reads[index].pullChecks, func(a, b workflowstore.PullCheckScope) int {
			if a.Number != b.Number {
				return a.Number - b.Number
			}
			if repository := strings.Compare(a.Repository, b.Repository); repository != 0 {
				return repository
			}
			return strings.Compare(a.Branch, b.Branch)
		})
		for _, check := range checks {
			if !applicable[check.BlockID] {
				continue
			}
			reads[index].checks = append(reads[index].checks, check)
			if _, valid := checkapply.RepoScope(check.CIRepo); valid && checkkit.ValidCICheck(check, checkkit.HasOrdinaryResult(check.Results)) {
				reads[index].ciChecks = append(reads[index].ciChecks, check)
			}
		}
		if len(reads[index].ciChecks) > 0 {
			for _, repo := range checkStateMapRepos(subject) {
				if key := refs.RepoKey(repo); !slices.Contains(mapRepos, key) {
					mapRepos = append(mapRepos, key)
				}
			}
		}
	}
	event := true
	var modeErr error
	if c.stagedCI && len(mapRepos) > 0 {
		event, modeErr = cievents.Serving(ctx, c.pool)
	}
	var recordPulls checkkit.CiRecordPullRequests
	if !event && modeErr == nil {
		recordPulls = make(checkkit.CiRecordPullRequests)
		for _, subject := range subjects {
			recordPulls.Add(subject.Repo, subject.Head, subject.PullRequests)
		}
	}
	var ciMaps map[string]cichecks.Map
	mapFailed := modeErr
	if modeErr == nil {
		ciMaps, mapFailed = cichecks.ReadHeads(ctx, c.pool, mapRepos)
	}
	type ciBasis struct {
		check, commit string
	}
	derived := make(map[ciBasis][]displaymodel.CheckResult)
	var unread map[ciBasis]bool
	for index, subject := range subjects {
		if len(reads[index].ciChecks) == 0 {
			continue
		}
		head := checkkit.CheckStateHead{Repo: subject.Repo, Sha: subject.Head, Checks: reads[index].ciChecks,
			PullRequests: subject.PullRequests, PullChecks: reads[index].pullChecks, CiMap: ciMaps[refs.RepoKey(subject.Repo)], CiMaps: ciMaps,
			KeepExpired: !subject.Current, ResultStore: c.pool}
		head.RecordPulls = recordPulls
		var cis map[string]checkkit.CheckStateCI
		err := mapFailed
		switch {
		case mapFailed != nil:
		case event:
			cis, err = checkStatesCIAt(ctx, c.evidence, c.dispatch, head)
		default:
			var expiry ciExpiry
			var whole ciWholeReads
			cis, expiry, whole, err = checkStatesListenerCIAt(ctx, c.ciRecords, head)
			if len(expiry.byPR) > 0 {
				computed.expiries = append(computed.expiries, checkStateExpiry{repo: subject.Repo, head: subject.Head, byPR: expiry.byPR})
			}
			if len(whole.ask) > 0 || len(whole.keep) > 0 || len(whole.clear) > 0 {
				computed.wholeReads = append(computed.wholeReads, checkStateWholeReads{repo: subject.Repo, head: subject.Head, reads: whole})
			}
		}
		if !ciReadSettles(err) {
			computed.retry = true
			if computed.ciReadErr == nil {
				computed.ciReadErr = err
			}
			if unread == nil {
				unread = make(map[ciBasis]bool)
			}
			for _, check := range head.Checks {
				unread[ciBasis{check.BlockID, subject.Head}] = true
			}
			continue
		}
		reads[index].cis = cis
		for block, read := range cis {
			if read.Result == nil {
				continue
			}
			key := ciBasis{block, subject.Head}
			derived[key] = append(derived[key], placedDerived(*read.Result))
		}
	}

	open := placement.place(checks, nil)
	for index, subject := range subjects {
		placed := open
		if !subject.Current {
			placed = placement.place(checks, &subject)
		}
		head := headStates{repo: subject.Repo, head: subject.Head, checks: make([]string, 0, len(reads[index].checks)),
			pullChecks: reads[index].pullChecks, verificationVersion: read.version}
		for i, pr := range subject.PullRequests {
			if i == 0 || pr.Number != subject.PullRequests[i-1].Number {
				head.pullRequests = append(head.pullRequests, pr.Number)
			}
		}
		for _, scoped := range reads[index].checks {
			key := ciBasis{scoped.BlockID, subject.Head}
			head.checks = append(head.checks, key.check)
			if unread[key] {
				head.states = append(head.states, checkStateAt{check: key.check, deferred: true})
				continue
			}
			read, proved := reads[index].cis[key.check]
			head.states = append(head.states, stateAtSubject(placed[key.check], subject, read, proved, derived[key]))
		}
		computed.heads = append(computed.heads, head)
	}
	return computed, nil
}

func stateAtSubject(check displaymodel.CheckBlock, subject checkkit.CheckStateSubject, read checkkit.CheckStateCI, proved bool, derivedThere []displaymodel.CheckResult) checkStateAt {
	met := check
	met.Results = append(slices.Clone(check.Results), derivedThere...)
	conflicted := checkkit.PassAndFailCommits(met)
	own := check
	var ci *model.CheckCI
	if proved {
		ci = read.Ci
		if read.Result != nil {
			own.Results = append(slices.Clone(check.Results), placedDerived(*read.Result))
		}
	}
	if conflicted[subject.Head] {
		own = met
	}
	number := subject.PullRequests[0].Number
	basis := model.CheckBasis{Kind: model.CheckBasisPullRequest, Repo: subject.Repo, Commit: subject.Head, PullRequest: &number}
	if read.Fallback {
		own.Results = slices.Clone(own.Results)
		for i := range own.Results {
			result := &own.Results[i]
			if checkkit.FallbackAt(result, subject.Repo, subject.Head, read.FallbackRepos...) {
				result.CommitStands = &model.ResultCommitStands{Answer: model.CommitAtBasis, Basis: &basis}
			}
		}
	}
	state := checkkit.SubjectState(own, basis, subject.Repo, read.Fallback, conflicted, ci, read.FallbackRepos...)
	at := checkStateAt{
		check: check.BlockID, version: check.Version, state: state.Answer, reason: state.Reason,
		roles: checkkit.NonNilStrings(state.Roles), results: checkkit.NonNilStrings(state.Results),
	}
	if ci != nil {
		at.ciCase = ci.Case
		if read.Result != nil && ci.Result == read.Result.ID && ci.State == "fail" && at.reason == model.PassSubjectReasonFail {
			at.ciResult, at.ciLogURL, at.ciJobName = ci.Result, ci.URL, ci.Run
		}
	}
	if len(read.FailedJobs.IDs) > 0 {
		at.failedCIRunIDs = read.FailedJobs.IDs
		at.ciCase = read.FailedJobs.Conclusion
		if !cicase.Ended(at.ciCase) {
			at.ciCase = ciCaseFailure
		}
	}
	return at
}

func placedDerived(result displaymodel.CheckResult) displaymodel.CheckResult {
	moved := false
	result.CommitStands, result.CheckWordsMoved = &model.ResultCommitStands{Answer: model.CommitAtBasis}, &moved
	return result
}

func verificationOf(ctx context.Context, q core.Queryer, issue string) (model.Artifact, bool, error) {
	artifact, err := docs.ScanArtifact(q.QueryRow(ctx, checkkit.VerificationDocumentQuery, issue, ""))
	if errors.Is(err, pgx.ErrNoRows) {
		return model.Artifact{}, false, nil
	}
	if err != nil {
		return model.Artifact{}, false, fmt.Errorf("read the Verification document of %s: %w", issue, err)
	}
	return artifact, true, nil
}

func (c *checkStatesSettler) beforeMergeChecks(ctx context.Context, artifact model.Artifact, approved int) ([]displaymodel.CheckBlock, checkapply.Doc, error) {
	all, err := checkkit.CheckBlocksAt(ctx, c.pool, c.docs, artifact, approved, nil)
	if err != nil {
		return nil, checkapply.Doc{}, err
	}
	doc := checkapply.DocOf(checkkit.CheckapplyChecks(all))
	recorded, err := checkkit.LoadCheckResults(ctx, c.pool, artifact.ID)
	if err != nil {
		return nil, checkapply.Doc{}, err
	}
	retracted, err := checkkit.LoadCheckResultRetractions(ctx, c.pool, artifact.ID)
	if err != nil {
		return nil, checkapply.Doc{}, err
	}
	checks := make([]displaymodel.CheckBlock, 0, len(all))
	for _, check := range all {
		if check.When != docs.CheckWhenBeforeMerge {
			continue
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

func (c *checkStatesSettler) ownRepository(ctx context.Context, issue string) (string, error) {
	repo, err := refs.IssueRepository(ctx, c.pool, issue)
	switch {
	case errors.Is(err, refs.ErrIssueRepoTooDeep), err == nil && repo == nil:
		return "", nil
	case err != nil:
		return "", err
	}
	return strings.ToLower(*repo), nil
}

// checkStateMapRepos is the repositories whose CI maps a read of subject's CI may take: its commit
// repository, and each repository a pull request at it is keyed under (a parent's, whose CI record
// a check may read there: checkStatesCIAt).
func checkStateMapRepos(subject checkkit.CheckStateSubject) []string {
	repos := []string{subject.Repo}
	for _, pr := range subject.PullRequests {
		if pr.RowRepo != "" && !slices.ContainsFunc(repos, func(repo string) bool { return strings.EqualFold(repo, pr.RowRepo) }) {
			repos = append(repos, pr.RowRepo)
		}
	}
	return repos
}

type checkStateBasis struct {
	repo, head string
}

type checkStatesPlacement struct {
	ownRepo  string
	bases    []checkStateBasis
	heads    []delivery.AttributedHead
	subjects []checkkit.CheckStateSubject
}

func (p checkStatesPlacement) resultRepo(result displaymodel.CheckResult) string {
	if result.CommitRepo == nil {
		return p.ownRepo
	}
	if p.ownRepo != "" && checkkit.ParentReadThroughOwn(p.heads, p.ownRepo, *result.CommitRepo) {
		return p.ownRepo
	}
	return strings.ToLower(*result.CommitRepo)
}

func (p checkStatesPlacement) at(result displaymodel.CheckResult, repo, head string) bool {
	return result.CommitSHA == head && (p.ownRepo == "" || p.resultRepo(result) == repo)
}

// linkedParentRecorded is whether result is recorded, under the issue's link, at the head of a
// parent's pull request the issue links whose head is another repository's commit
// (checkkit.LinkedParentHeadRecorded): main named that head by the parent and published the result there, so
// the head's state takes it under a ci_repo that names the link, or under none. Where another
// repository's current pull request holds that pull request's former head, the subject of the
// commit is current and carries both rows (checkkit.CheckStateSubjects), so the open placement answers for
// the former row too.
func (p checkStatesPlacement) linkedParentRecorded(result displaymodel.CheckResult) bool {
	if slices.ContainsFunc(p.heads, func(head delivery.AttributedHead) bool { return checkkit.LinkedParentHeadRecorded(head, result) }) {
		return true
	}
	return slices.ContainsFunc(p.subjects, func(subject checkkit.CheckStateSubject) bool {
		return subject.Current && p.linkedParentFormerRecorded(result, &subject)
	})
}

// linkedParentFormerRecorded is whether result is recorded, under the issue's link, at former, a
// former head of a parent's pull request the issue links whose head is another repository's commit
// (checkkit.LinkedParentRecordedAt). The lifetime lookup (checkkit.CheckStateSubjects) keeps that pull request's row
// repository and number on former; main named the former head by the parent and published the
// result there.
func (p checkStatesPlacement) linkedParentFormerRecorded(result displaymodel.CheckResult, former *checkkit.CheckStateSubject) bool {
	return slices.ContainsFunc(former.PullRequests, func(pr checkkit.CheckStatePullRequest) bool {
		return pr.IsFormer && slices.ContainsFunc(p.heads, func(head delivery.AttributedHead) bool {
			return head.Number == pr.Number && strings.EqualFold(head.Repo, pr.RowRepo) && checkkit.LinkedParentRecordedAt(head, former.Head, result)
		})
	})
}

func (p checkStatesPlacement) place(checks []displaymodel.CheckBlock, former *checkkit.CheckStateSubject) map[string]displaymodel.CheckBlock {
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
			inScope, fallback := true, false
			if scope != "" {
				resultRepo, _ := checkapply.RepoScope(p.resultRepo(*result))
				fallback = result.CIAbsent && p.fallbackInScope(*result, scope, resultRepo, former)
				inScope = scope == resultRepo || fallback
			}
			switch {
			case !inScope:
			case former != nil:
				if (scope == "" || scope == former.Repo || fallback) && p.at(*result, former.Repo, former.Head) ||
					p.linkedParentFormerRecorded(*result, former) {
					stands = model.CommitAtBasis
				}
			case slices.ContainsFunc(p.bases, func(basis checkStateBasis) bool {
				return (scope == "" || scope == basis.repo || fallback) && p.at(*result, basis.repo, basis.head)
			}), p.linkedParentRecorded(*result):
				stands = model.CommitAtBasis
			}
			result.CommitStands = &model.ResultCommitStands{Answer: stands}
		}
		check.Results = results
		placed[check.BlockID] = check
	}
	return placed
}

// fallbackInScope is whether result, a CI-absent result whose repository is resultRepo, stands under
// scope, a ci_repo that names another repository: where resultRepo is the commit repository of a
// head, at the result's commit, of a pull request keyed under scope, a parent's, whose CI record the
// check reads there and in which Dispatch verified the job's absence (resultCIRecords). Placed at
// former, a former subject, it is whether former is that head.
func (p checkStatesPlacement) fallbackInScope(result displaymodel.CheckResult, scope, resultRepo string, former *checkkit.CheckStateSubject) bool {
	if resultRepo == scope {
		return false
	}
	if former != nil {
		return former.Head == result.CommitSHA && strings.EqualFold(former.Repo, resultRepo) && checkkit.CiScopedRowRepo(*former, scope) != ""
	}
	return slices.ContainsFunc(p.heads, func(head delivery.AttributedHead) bool {
		return head.HeadSHA == result.CommitSHA && strings.EqualFold(head.Repo, scope) &&
			strings.EqualFold(head.CommitRepo(), resultRepo) && !strings.EqualFold(head.CommitRepo(), scope)
	})
}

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
	var scoped []delivery.ScopedCIWholeRead
	// pending names each whole read this settle asks or keeps, per row and record repository ("" for
	// the row's own whole read), both lowercased as the database matches them, so a clear never
	// undoes a request made beside it, and a request for one repository's scoped read leaves
	// another's clear standing.
	type pendingRead struct {
		repo   string
		number int
		sha    string
		record string
	}
	pendingOf := func(row checkStatePRRow, sha, record string) pendingRead {
		return pendingRead{strings.ToLower(row.repo), row.number, sha, strings.ToLower(record)}
	}
	pending := make(map[pendingRead]bool)
	for _, subject := range wholeReads {
		for _, row := range subject.reads.ask {
			if requests := subject.reads.scoped[row]; len(requests) != 0 {
				scoped = append(scoped, requests...)
				for _, request := range requests {
					pending[pendingOf(row, subject.head, request.RecordRepo)] = true
				}
			} else {
				asks = append(asks, delivery.CIWholeRead{Repo: row.repo, Number: row.number, SHA: subject.head})
				pending[pendingOf(row, subject.head, "")] = true
			}
		}
		for _, row := range subject.reads.keep {
			pending[pendingOf(row, subject.head, "")] = true
		}
	}
	if len(asks) > 0 {
		if err := duty.WriteFenced(ctx, c.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
			return delivery.RequestCIWholeReads(ctx, tx, asks)
		}); err != nil {
			return err
		}
	}
	if len(scoped) > 0 {
		if err := duty.WriteFenced(ctx, c.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
			return delivery.RequestScopedCIWholeReads(ctx, tx, scoped)
		}); err != nil {
			return err
		}
	}
	for _, subject := range wholeReads {
		for _, row := range subject.reads.clear {
			if pending[pendingOf(row.checkStatePRRow, subject.head, row.recordRepo)] {
				continue
			}
			if err := duty.WriteFenced(ctx, c.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
				if row.recordRepo != "" {
					return delivery.AnswerScopedCIWholeRead(ctx, tx, row.repo, row.number, subject.head, row.recordRepo, row.asks)
				}
				return delivery.ClearCIWholeRead(ctx, tx, row.repo, row.number, subject.head, row.asks)
			}); err != nil {
				return fmt.Errorf("clear the request for a whole read of %s#%d at %s: %w", row.repo, row.number, subject.head, err)
			}
		}
	}
	return nil
}

type checkStateKey struct {
	repo, head, check string
}

type checkSetKey struct {
	repo, head string
}

type publishedCheckState struct {
	state          string
	reason         string
	roles          []string
	results        []string
	ciCase         string
	ciResult       string
	ciLogURL       string
	ciJobName      string
	failedCIRunIDs []int64
	eventSeq       int64
	eventHeld      bool
}

type publishedCheckSet struct {
	checks       []string
	pullRequests []int
	eventSeq     int64
	pullChecks   *workflowstore.PublishedPullChecks
	artifact     string
	unstamped    bool
}

func (p publishedCheckState) sameVerdict(state checkStateAt) bool {
	return p.state == state.state && p.reason == state.reason && p.ciCase == state.ciCase && sameStringSet(p.roles, state.roles)
}

func (p publishedCheckState) sameState(state checkStateAt) bool {
	return p.sameVerdict(state) && slices.Equal(p.failedCIRunIDs, state.failedCIRunIDs)
}

func (p publishedCheckState) published(state checkStateAt) bool {
	if p.eventSeq == 0 {
		return false
	}
	if !p.eventHeld {
		return p.sameVerdict(state)
	}
	return p.sameState(state) && sameStringSet(p.results, state.results)
}

func (p publishedCheckSet) samePullChecks(head headStates) bool {
	return p.pullChecks != nil && p.eventSeq == p.pullChecks.EventSeq &&
		p.pullChecks.VerificationVersion == head.verificationVersion &&
		slices.EqualFunc(p.pullChecks.Pulls, head.pullChecks, func(a, b workflowstore.PullCheckScope) bool {
			return a.Repository == b.Repository && a.Number == b.Number &&
				a.Branch == b.Branch && slices.Equal(a.Checks, b.Checks)
		})
}

func noResultYet(state checkStateAt) bool {
	return state.state == model.PassStandsNo && state.reason == model.PassSubjectReasonNoResult &&
		!cicase.Ended(state.ciCase) &&
		state.ciCase != cichecks.CaseAmbiguous
}

func removalWakesFollowers(head headStates, before []string, published map[checkStateKey]publishedCheckState) bool {
	for _, state := range head.states {
		row := published[checkStateKey{head.repo, head.head, state.check}]
		passes := !state.deferred && state.state == model.PassStandsYes
		lastToldPassing := row.eventSeq != 0 && row.state == model.PassStandsYes
		if !passes && !lastToldPassing {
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

var errSettleOver = errors.New("the settle of an issue's check states is over")

func (c *checkStatesSettler) turnOfEachPart(ctx context.Context, issue string, giveWay time.Duration, opening func(context.Context, pgx.Tx, int) error) iter.Seq2[pgx.Tx, error] {
	return func(yield func(pgx.Tx, error) bool) {
		for {
			err := c.pool.InBackground(ctx, store.BackgroundStep{
				Name: "check-states", Subject: issue, GiveWay: giveWay, Hold: -1,
				Opening: opening,
				Work: func(_ context.Context, tx pgx.Tx) error {
					if !yield(docs.FenceTransactionSchema(ctx, tx), nil) {
						return errSettleOver
					}
					return nil
				},
			})
			if err != nil {
				yield(nil, err)
				return
			}
			giveWay = -1
		}
	}
}

type checkStatesSettled struct {
	events, parts int
	longest       time.Duration
}

func (c *checkStatesSettler) publish(ctx context.Context, issue string, giveWay time.Duration, marks []int64, failures int64, computed checkStatesComputed) (checkStatesSettled, error) {
	var settled checkStatesSettled
	owner := core.IssueOwner(issue)
	var tx pgx.Tx
	var began time.Time
	var serial int64
	var taskWorkflow bool
	var tasks *workflowstore.TaskWorkflow
	var noticeBasis workflowstore.TaskNoticeBasis
	var part []model.Event
	limit := c.schedule.Part
	taskHeads := map[checkSetKey]bool{}
	opening := func(ctx context.Context, tx pgx.Tx, _ int) error {
		began = time.Now()
		if err := duty.CheckFence(ctx, tx); err != nil {
			return err
		}
		if err := c.events.LockOwners(ctx, tx, owner.Event(model.CheckStatesActor)); err != nil {
			return err
		}
		var stored int64
		var runsTasks bool
		if err := tx.QueryRow(ctx, `
			select coalesce((select serial from check_state_serials where issue_key = $1), 0),
			       exists(select 1 from workflow_task_slots where issue_key = $1)`, issue).Scan(&stored, &runsTasks); err != nil {
			return fmt.Errorf("read the check states serial and task workflow of %s: %w", issue, err)
		}
		if settled.parts > 0 {
			if stored != serial {
				return fmt.Errorf("another settle moved its serial from %d to %d", serial, stored)
			}
			if runsTasks != taskWorkflow {
				return errors.New("its task workflow was added or removed")
			}
		}
		serial, taskWorkflow = stored, runsTasks
		return nil
	}
	nextPart, stop := iter.Pull2(c.turnOfEachPart(ctx, issue, giveWay, opening))
	defer stop()
	begin := func() (err error) {
		if tx, err, _ = nextPart(); err != nil {
			return fmt.Errorf("stop the settle of %s after %d events: %w", issue, settled.events, err)
		}
		if !taskWorkflow {
			return nil
		}
		if tasks, err = workflowstore.ReadTaskWorkflow(ctx, tx, issue); err != nil {
			return err
		}
		noticeBasis, limit = tasks.TaskNoticeBasis(), taskPartLimit(tasks, c.schedule.Part)
		return nil
	}
	commit := func() error {
		if err := tx.Commit(ctx); err != nil {
			return fmt.Errorf("commit the settle of %s: %w", issue, err)
		}
		settled.parts++
		settled.events += len(part)
		settled.longest = max(settled.longest, time.Since(began))
		for _, event := range part {
			c.events.Publish(event)
		}
		part = part[:0]
		return nil
	}
	endPart := func() error {
		if _, err := tx.Exec(ctx, `
			insert into check_state_serials (issue_key, serial, verification_serial) values ($1, $2, 0)
			on conflict (issue_key) do update set serial = excluded.serial,
				verification_serial = coalesce(check_state_serials.verification_serial, 0)`, issue, serial); err != nil {
			return fmt.Errorf("store the check states serial of %s: %w", issue, err)
		}
		if taskWorkflow && tasks.Plan.TaskForm() {
			notices, err := legionkit.AppendTaskDependentNotices(ctx, tx, c.events, issue, noticeBasis)
			if err != nil {
				return err
			}
			part = append(part, notices...)
		}
		if err := commit(); err != nil {
			return err
		}
		c.hooks.RunAfterPart(issue)
		return begin()
	}
	appendState := func(payload model.CheckStateChangedEventPayload, beforeCommit func() error) (int64, error) {
		if payload.Repo == "" {
			return 0, fmt.Errorf("publish check states for %s at %s: the head names no repository", issue, payload.Head)
		}
		if !taskWorkflow && limit > 0 && len(part) == limit {
			if err := beforeCommit(); err != nil {
				return 0, err
			}
			if err := endPart(); err != nil {
				return 0, err
			}
		}
		serial++
		payload.Serial = serial
		event, err := c.events.Append(ctx, tx, model.CheckStateChanged.New(owner.Event(model.CheckStatesActor), model.CheckStatesActor, payload))
		if err != nil {
			return 0, err
		}
		if taskWorkflow {
			taskHeads[checkSetKey{strings.ToLower(payload.Repo), payload.Head}] = true
		}
		part = append(part, event)
		return int64(event.Seq), nil
	}
	if err := begin(); err != nil {
		return settled, err
	}
	published, sets, err := publishedCheckStates(ctx, tx, issue)
	if err != nil {
		return settled, err
	}
	artifact := computed.artifact
	kept, keptSets := map[checkStateKey]bool{}, map[checkSetKey]bool{}
	for _, head := range computed.heads {
		keptSets[checkSetKey{head.repo, head.head}] = true
		for _, state := range head.states {
			kept[checkStateKey{head.repo, head.head, state.check}] = true
		}
	}
	var stampLegacy bool
	var scopeCleared bool
	if taskWorkflow && len(computed.pullScopeOwed) != 0 {
		// CI read failures do not make the computed applicability incomplete.
		// Keep any generation that arrived after those inputs were read.
		tag, err := tx.Exec(ctx, deleteCheckStatePullScopeMarks, issue, computed.pullScopeOwed)
		if err != nil {
			return settled, fmt.Errorf("settle the observed pull applicability of %s: %w", issue, err)
		}
		scopeCleared = tag.RowsAffected() != 0
	}
	dropGone := func(gone func(checkStateKey) bool) error {
		var goneStates []checkStateKey
		for key := range published {
			if gone(key) {
				goneStates = append(goneStates, key)
				delete(published, key)
			}
		}
		if err := deleteCheckStates(ctx, tx, issue, goneStates); err != nil {
			return err
		}
		var goneSets []checkSetKey
		for set := range sets {
			if !keptSets[set] {
				goneSets = append(goneSets, set)
				delete(sets, set)
				if taskWorkflow {
					taskHeads[checkSetKey{strings.ToLower(set.repo), set.head}] = true
				}
			}
		}
		return deleteCheckStateSets(ctx, tx, issue, goneSets)
	}
	if taskWorkflow {
		if tasks.Plan.TaskForm() {
			if err := tasks.RetainProtectedTestEvidence(ctx, tx, func(repo, head string) bool {
				return keptSets[checkSetKey{strings.ToLower(repo), head}]
			}); err != nil {
				return settled, fmt.Errorf("retain the evidence of a protected test of %s: %w", issue, err)
			}
		}
		if err := dropGone(func(key checkStateKey) bool { return !keptSets[checkSetKey{key.repo, key.head}] }); err != nil {
			return settled, err
		}
	}
	var deferredBacklog bool
	for index, head := range computed.heads {
		if taskWorkflow && limit > 0 && len(part) > 0 && len(part)+mostEventsOf(head, published) > limit {
			if scopeCleared {
				if err := unstampCheckStateSets(ctx, tx, issue, computed.heads[index:]); err != nil {
					return settled, err
				}
			}
			if err := endPart(); err != nil {
				return settled, err
			}
		}
		var setEventSeq int64
		var deferred bool
		set := checkSetKey{head.repo, head.head}
		setRow, setHeld := sets[set]
		sameSet := setHeld && sameStringSet(setRow.checks, head.checks)
		listTold := sameSet && setRow.eventSeq != 0
		wakeForRemoval := setHeld && !sameSet && removalWakesFollowers(head, setRow.checks, published)
		storeNamedSet := func() error {
			if listTold || setEventSeq == 0 {
				return nil
			}
			return upsertCheckStateSet(ctx, tx, issue, set, artifact, head, setEventSeq, nil)
		}
		for _, state := range head.states {
			key := checkStateKey{head.repo, head.head, state.check}
			row, held := published[key]
			if state.deferred {
				deferred = true
				deferredBacklog = deferredBacklog || held && row.eventSeq == 0
				continue
			}
			if held && row.published(state) {
				if row.ciResult != state.ciResult || row.ciLogURL != state.ciLogURL || row.ciJobName != state.ciJobName {
					if _, err := tx.Exec(ctx, `
						update check_states set ci_result_id = nullif($5, ''), ci_log_url = nullif($6, ''), ci_job_name = nullif($7, '')
						where issue_key = $1 and repo = $2 and head_sha = $3 and check_block_id = $4`,
						issue, key.repo, key.head, key.check, state.ciResult, state.ciLogURL, state.ciJobName); err != nil {
						return settled, err
					}
					if taskWorkflow && row.ciResult != state.ciResult {
						taskHeads[checkSetKey{strings.ToLower(head.repo), head.head}] = true
					}
				}
				continue
			}
			backlog := held && row.eventSeq == 0 && row.sameState(state) && c.backlog.heldState(issue, key, row)
			nothingYet := noResultYet(state) &&
				(!held || row.state == model.PassStandsNo && row.reason == model.PassSubjectReasonNoResult)
			addedYes := setHeld && !held && state.state == model.PassStandsYes && !slices.Contains(setRow.checks, state.check)
			check, version, answer := state.check, state.version, state.state
			seq, err := appendState(model.CheckStateChangedEventPayload{
				Issue: issue, CheckArtifactID: artifact, Repo: head.repo, Head: head.head,
				PullRequests: head.pullRequests, Checks: head.checks, Check: &check, CheckVersion: &version,
				State: &answer, Reason: state.reason, Roles: state.roles, Results: state.results, CICase: state.ciCase,
				FailedCIRunIDs: state.failedCIRunIDs,
				Quiet:          !wakeForRemoval && (backlog || nothingYet || addedYes),
			}, storeNamedSet)
			if err != nil {
				return settled, err
			}
			setEventSeq = seq
			if err := upsertCheckState(ctx, tx, issue, key, artifact, state, seq); err != nil {
				return settled, err
			}
		}
		if listTold {
			stampLegacy = stampLegacy || setRow.unstamped
			if scopeCleared || taskWorkflow && setRow.unstamped || setRow.artifact != core.DerefString(artifact) || !setRow.samePullChecks(head) ||
				!slices.Equal(slices.Sorted(slices.Values(setRow.pullRequests)), slices.Sorted(slices.Values(head.pullRequests))) {
				seq := setRow.eventSeq
				if taskWorkflow {
					// The scope can change without changing the union or any verdict.
					seq, err = appendState(model.CheckStateChangedEventPayload{
						Issue: issue, CheckArtifactID: artifact, Repo: head.repo, Head: head.head,
						PullRequests: head.pullRequests, Checks: head.checks, Quiet: true,
					}, storeNamedSet)
					if err != nil {
						return settled, err
					}
				}
				if err := upsertCheckStateSet(ctx, tx, issue, set, artifact, head, seq, &serial); err != nil {
					return settled, err
				}
			}
			continue
		}
		if setEventSeq == 0 {
			if deferred && (!setHeld || sameSet) {
				deferredBacklog = deferredBacklog || setHeld
				continue
			}
			backlog := sameSet && setRow.eventSeq == 0 && c.backlog.heldSet(issue, set, setRow.checks)
			notReady := setHeld && !sameSet && !wakeForRemoval
			if setEventSeq, err = appendState(model.CheckStateChangedEventPayload{
				Issue: issue, CheckArtifactID: artifact, Repo: head.repo, Head: head.head,
				PullRequests: head.pullRequests, Checks: head.checks, Quiet: backlog || notReady,
			}, storeNamedSet); err != nil {
				return settled, err
			}
		}
		if err := upsertCheckStateSet(ctx, tx, issue, set, artifact, head, setEventSeq, &serial); err != nil {
			return settled, err
		}
	}
	if err := dropGone(func(key checkStateKey) bool { return !kept[key] }); err != nil {
		return settled, err
	}
	if stampLegacy {
		if _, err := tx.Exec(ctx, `
			update check_state_sets set verification_serial = $2
			where issue_key = $1 and verification_serial is null`, issue, serial); err != nil {
			return settled, fmt.Errorf("stamp %s's legacy check sets: %w", issue, err)
		}
	}
	restamp := stampLegacy || computed.legacySerialMoved || computed.basisOwed != nil || computed.parentBasisOwed != nil
	if len(part) > 0 || settled.events > 0 || restamp {
		if _, err := tx.Exec(ctx, `
			insert into check_state_serials as held (issue_key, serial, verification_serial) values ($1, $2, $2)
			on conflict (issue_key) do update set serial = excluded.serial,
				verification_serial = excluded.verification_serial,
				basis_owed = case when held.basis_owed = $3::text::xid8 then null else held.basis_owed end,
				parent_verification_owed = case when held.parent_verification_owed = $4::text::xid8
					then null else held.parent_verification_owed end
		`, issue, serial, computed.basisOwed, computed.parentBasisOwed); err != nil {
			return settled, fmt.Errorf("store the check states serial and Verification stamp of %s: %w", issue, err)
		}
	}
	if !taskWorkflow && len(computed.pullScopeOwed) != 0 {
		if _, err := tx.Exec(ctx, deleteCheckStatePullScopeMarks, issue, computed.pullScopeOwed); err != nil {
			return settled, fmt.Errorf("settle the observed pull applicability of %s: %w", issue, err)
		}
	}
	if _, err := tx.Exec(ctx, deleteCheckStateMarks, marks); err != nil {
		return settled, fmt.Errorf("delete the settled marks of %s: %w", issue, err)
	}
	if computed.retry || computed.recheckJoined {
		delay := c.retryAfter(failures)
		if computed.recheckJoined && !computed.retry && failures == 0 {
			delay = 0
		}
		if _, err := tx.Exec(ctx, `
			with mark as (
				insert into check_states_owed (issue_key, due_at, failures)
				values ($1, now() + make_interval(secs => $2), $3) returning due_at
			)
			select pg_notify('dispatch_check_states_owed', '') from mark where due_at <= now()`,
			issue, delay.Seconds(), failures+1); err != nil {
			return settled, fmt.Errorf("leave a mark of %s to retry its evidence reads: %w", issue, err)
		}
	}
	if !computed.expiresAt.IsZero() {
		if _, err := tx.Exec(ctx, `
			with due as (select greatest($2::timestamptz, now()) + interval '1 second' as at)
			insert into check_states_owed (issue_key, due_at)
			select $1, due.at from due
			where not exists (
				select 1 from check_states_owed owed
				where owed.issue_key = $1 and owed.due_at > now() and owed.due_at <= due.at)`, issue, computed.expiresAt); err != nil {
			return settled, fmt.Errorf("leave a mark of %s for when its CI record expires: %w", issue, err)
		}
	}
	windowWakes, err := delivery.TakeWindowTaskReadinessWakes(ctx, tx, issue)
	if err != nil {
		return settled, err
	}
	// Stamp only the generation visible before reading normalized CI. A later commit
	// leaves a different generation owing even if another build consumes its ordinary mark.
	reviewReads, err := tx.Exec(ctx, `
		update workflow_run_reports r set review_check_generation = owed.generation
		from workflow_review_checks_owed owed where owed.issue_key = $1 and r.id = owed.receipt`, issue)
	if err != nil {
		return settled, fmt.Errorf("advance the review check evidence generation of %s: %w", issue, err)
	}
	waitingReview := reviewReads.RowsAffected() != 0
	if taskWorkflow && !waitingReview && len(marks) != 0 && len(taskHeads) == 0 && !restamp {
		if err := tx.QueryRow(ctx, `select exists (
			select 1 from workflow_run_reports
			where issue_key = $1 and task_decision = 'waiting' and verdict = 'pass' and state in ('accepted', 'applied')
		)`, issue).Scan(&waitingReview); err != nil {
			return settled, fmt.Errorf("read reviews waiting on the checks of %s: %w", issue, err)
		}
	}
	if taskWorkflow && (len(taskHeads) > 0 || restamp || waitingReview || len(windowWakes) > 0) {
		workflow, err := workflowstore.ReadTaskWorkflow(ctx, tx, issue)
		if err != nil {
			return settled, err
		}
		if workflow.Plan.TaskForm() {
			changed, closedTests, err := workflow.SettleTaskChecks(ctx, tx, func(repo, head string) bool {
				return restamp || taskHeads[checkSetKey{strings.ToLower(repo), head}]
			})
			if err != nil {
				return settled, err
			}
			reviews, err := workflow.SettleReviewChecks(ctx, tx, core.ReadReviewCIEvidence)
			if err != nil {
				return settled, err
			}
			for _, task := range reviews {
				if !slices.Contains(changed, task) {
					changed = append(changed, task)
				}
			}
			if len(changed) != 0 && legionkit.HasJoinedMerge(workflow) {
				if _, err := tx.Exec(ctx, `select check_states_owe($1)`, issue); err != nil {
					return settled, err
				}
			}
			if len(part) == 0 || settled.parts > 0 || computed.legacySerialMoved {
				for _, task := range changed {
					wake, err := c.events.Append(ctx, tx, model.WorkflowTaskChanged.New(owner.Event(model.CheckStatesActor), model.CheckStatesActor, report.TaskChanged{Task: task}))
					if err != nil {
						return settled, err
					}
					part = append(part, wake)
				}
			}
			notices, err := legionkit.AppendTaskDependentNotices(ctx, tx, c.events, issue, noticeBasis)
			if err != nil {
				return settled, err
			}
			part = append(part, notices...)
			closedNotices, err := noticeClosedTests(ctx, tx, c.events, issue, closedTests)
			if err != nil {
				return settled, err
			}
			part = append(part, closedNotices...)
		}
	}
	for _, payload := range windowWakes {
		wake, err := c.events.Append(ctx, tx, model.WorkflowTaskGitHubReadinessChanged.New(owner.Event(model.CheckStatesActor), model.CheckStatesActor, payload))
		if err != nil {
			return settled, err
		}
		part = append(part, wake)
	}
	if err := commit(); err != nil {
		return settled, err
	}
	if !deferredBacklog {
		c.backlog.drop(issue)
	}
	return settled, nil
}

func mostEventsOf(head headStates, published map[checkStateKey]publishedCheckState) int {
	events := 1
	for _, state := range head.states {
		row, held := published[checkStateKey{head.repo, head.head, state.check}]
		if !state.deferred && !(held && row.published(state)) {
			events++
		}
	}
	return events
}

func taskPartLimit(workflow *workflowstore.TaskWorkflow, part int) int {
	if part == 0 || !workflow.Plan.TaskForm() {
		return part
	}
	room := 1 + len(workflow.Tasks)
	for i := range workflow.Attempts {
		if attempt := &workflow.Attempts[i]; attempt.Current && attempt.Report == nil && legionkit.HasBoundTaskSession(attempt, 0) {
			room++
		}
	}
	return max(1, part/2, part-room)
}

func unstampCheckStateSets(ctx context.Context, tx pgx.Tx, issue string, untold []headStates) error {
	repos, heads := make([]string, len(untold)), make([]string, len(untold))
	for index, head := range untold {
		repos[index], heads[index] = head.repo, head.head
	}
	if _, err := tx.Exec(ctx, `
		update check_state_sets held set verification_serial = null
		from unnest($2::text[], $3::text[]) as untold (repo, head_sha)
		where held.issue_key = $1 and held.repo = untold.repo and held.head_sha = untold.head_sha`, issue, repos, heads); err != nil {
		return fmt.Errorf("unstamp the %d heads of %s that are still to tell: %w", len(untold), issue, err)
	}
	return nil
}

func deleteCheckStates(ctx context.Context, tx pgx.Tx, issue string, gone []checkStateKey) error {
	if len(gone) == 0 {
		return nil
	}
	repos, heads, checks := make([]string, len(gone)), make([]string, len(gone)), make([]string, len(gone))
	for index, key := range gone {
		repos[index], heads[index], checks[index] = key.repo, key.head, key.check
	}
	if _, err := tx.Exec(ctx, `
		delete from check_states held using unnest($2::text[], $3::text[], $4::text[]) as gone (repo, head_sha, check_block_id)
		where held.issue_key = $1 and held.repo = gone.repo and held.head_sha = gone.head_sha
			and held.check_block_id = gone.check_block_id`, issue, repos, heads, checks); err != nil {
		return fmt.Errorf("delete the %d published states that left %s: %w", len(gone), issue, err)
	}
	return nil
}

func deleteCheckStateSets(ctx context.Context, tx pgx.Tx, issue string, gone []checkSetKey) error {
	if len(gone) == 0 {
		return nil
	}
	repos, heads := make([]string, len(gone)), make([]string, len(gone))
	for index, set := range gone {
		repos[index], heads[index] = set.repo, set.head
	}
	if _, err := tx.Exec(ctx, `
		delete from check_state_sets held using unnest($2::text[], $3::text[]) as gone (repo, head_sha)
		where held.issue_key = $1 and held.repo = gone.repo and held.head_sha = gone.head_sha`, issue, repos, heads); err != nil {
		return fmt.Errorf("delete the %d published sets of checks that left %s: %w", len(gone), issue, err)
	}
	return nil
}

func (c *checkStatesSettler) retryAfter(failures int64) time.Duration {
	return retry.Backoff{Base: c.schedule.Retry, Cap: c.schedule.RetryMax}.Ceiling(int(failures) + 1)
}

func publishedCheckStates(ctx context.Context, tx pgx.Tx, issue string) (map[checkStateKey]publishedCheckState, map[checkSetKey]publishedCheckSet, error) {
	rows, err := tx.Query(ctx, `
		select s.repo, s.head_sha, s.check_block_id, s.state, s.reason, s.roles, s.ci_case, s.event_seq,
		       coalesce(s.ci_result_id, ''), coalesce(s.ci_log_url, ''), coalesce(s.ci_job_name, ''),
		       e.id is not null, e.payload->'results', e.payload->'failed_ci_run_ids'
		from check_states s
		left join events e on e.issue_key = s.issue_key and e.seq = s.event_seq and e.type = $2
		where s.issue_key = $1`, issue, model.CheckStateChangedEventType)
	if err != nil {
		return nil, nil, fmt.Errorf("read the published check states of %s: %w", issue, err)
	}
	published := map[checkStateKey]publishedCheckState{}
	for rows.Next() {
		var key checkStateKey
		var row publishedCheckState
		if err := rows.Scan(&key.repo, &key.head, &key.check, &row.state, &row.reason, &row.roles, &row.ciCase, &row.eventSeq,
			&row.ciResult, &row.ciLogURL, &row.ciJobName, &row.eventHeld, &row.results, &row.failedCIRunIDs); err != nil {
			rows.Close()
			return nil, nil, fmt.Errorf("read the published check states of %s: %w", issue, err)
		}
		published[key] = row
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("read the published check states of %s: %w", issue, err)
	}
	setRows, err := tx.Query(ctx, `
		select repo, head_sha, checks, pull_requests, event_seq, verification_serial is null, pull_checks,
		       coalesce(check_artifact_id::text, '')
		from check_state_sets where issue_key = $1`, issue)
	if err != nil {
		return nil, nil, fmt.Errorf("read the published sets of checks of %s: %w", issue, err)
	}
	defer setRows.Close()
	sets := map[checkSetKey]publishedCheckSet{}
	for setRows.Next() {
		var key checkSetKey
		var row publishedCheckSet
		if err := setRows.Scan(&key.repo, &key.head, &row.checks, &row.pullRequests, &row.eventSeq,
			&row.unstamped, &row.pullChecks, &row.artifact); err != nil {
			return nil, nil, fmt.Errorf("read the published sets of checks of %s: %w", issue, err)
		}
		sets[key] = row
	}
	if err := setRows.Err(); err != nil {
		return nil, nil, fmt.Errorf("read the published sets of checks of %s: %w", issue, err)
	}
	return published, sets, nil
}

type checkStateRefusal struct {
	key checkStateKey
	pg  *pgconn.PgError
	err error
}

func (r *checkStateRefusal) Error() string { return r.err.Error() }
func (r *checkStateRefusal) Unwrap() error { return r.err }

func refusedForGood(err error, key checkStateKey) error {
	if state := store.ReadSQLState(err); state.Is(pgerrcode.CheckViolation) || state.DataException() {
		return &checkStateRefusal{key: key, pg: state.PgError(), err: err}
	}
	return err
}

func upsertCheckState(ctx context.Context, tx pgx.Tx, issue string, key checkStateKey, artifact *string, state checkStateAt, seq int64) error {
	if _, err := tx.Exec(ctx, `
		insert into check_states (issue_key, repo, head_sha, check_block_id, check_artifact_id, check_version, state,
			reason, roles, ci_case, event_seq, ci_result_id, ci_log_url, ci_job_name)
		values ($1, $2, $3, $4, $5::uuid, $6, $7, $8, $9, $10, $11, nullif($12, ''), nullif($13, ''), nullif($14, ''))
		on conflict (issue_key, repo, head_sha, check_block_id) do update set
			check_artifact_id = excluded.check_artifact_id, check_version = excluded.check_version,
			state = excluded.state, reason = excluded.reason, roles = excluded.roles, ci_case = excluded.ci_case,
			event_seq = excluded.event_seq, ci_result_id = excluded.ci_result_id, ci_log_url = excluded.ci_log_url, ci_job_name = excluded.ci_job_name`,
		issue, key.repo, key.head, key.check, artifact, state.version, state.state, state.reason, checkkit.NonNilStrings(state.roles),
		state.ciCase, seq, state.ciResult, state.ciLogURL, state.ciJobName); err != nil {
		return refusedForGood(fmt.Errorf("store the published state of %s at %s of %s: %w", key.check, key.head, issue, err), key)
	}
	return nil
}

func upsertCheckStateSet(ctx context.Context, tx pgx.Tx, issue string, set checkSetKey, artifact *string, head headStates, seq int64, stamp *int64) error {
	if _, err := tx.Exec(ctx, `
		with unlisted as (
			delete from check_states where issue_key = $1 and repo = $2 and head_sha = $3 and not check_block_id = any($5::text[]))
		insert into check_state_sets (issue_key, repo, head_sha, check_artifact_id, checks, pull_requests, event_seq, verification_serial, pull_checks)
		values ($1, $2, $3, $4::uuid, $5, $6, $7, $8, $9)
		on conflict (issue_key, repo, head_sha) do update set
			check_artifact_id = excluded.check_artifact_id, checks = excluded.checks,
			pull_requests = excluded.pull_requests, event_seq = excluded.event_seq, pull_checks = excluded.pull_checks,
			verification_serial = coalesce(check_state_sets.verification_serial, excluded.verification_serial)`,
		issue, set.repo, set.head, artifact, checkkit.NonNilStrings(head.checks), nonNilInts(head.pullRequests), seq, stamp,
		workflowstore.PublishedPullChecks{EventSeq: seq, VerificationVersion: head.verificationVersion, Pulls: head.pullChecks}); err != nil {
		return refusedForGood(fmt.Errorf("store the published set of checks at %s of %s: %w", set.head, issue, err), checkStateKey{repo: set.repo, head: set.head})
	}
	return nil
}

func nonNilInts(values []int) []int {
	if values == nil {
		return []int{}
	}
	return values
}

func sameStringSet(a, b []string) bool {
	return slices.Equal(slices.Sorted(slices.Values(a)), slices.Sorted(slices.Values(b)))
}
