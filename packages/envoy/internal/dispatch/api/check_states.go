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
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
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

// The settler publishes changed states of before_merge checks at the current and
// former heads of open pull requests. It uses the listener's CI record before
// the switch and after rollback, and Dispatch's event record after the switch.
// It never asks GitHub for evidence.

// CheckStatesOwedChannel is the Postgres channel check_states_owe notifies each time it marks an
// issue's check states owed, and the trigger check_states_owed_notify_later (migration
// 20261216210824) each time a mark due later is inserted: the wake of the settler's loop
// (runCheckStates).
const CheckStatesOwedChannel = "dispatch_check_states_owed"

const checkStatesLeasePrefix = "check-states:"

type checkStatesSchedule struct {
	minGap, retry, retryMax time.Duration
	batch, rounds           int
}

var checkStatesProduction = checkStatesSchedule{
	minGap: time.Second, retry: 30 * time.Second, retryMax: 10 * time.Minute,
	batch: 20, rounds: 5,
}

type checkStatesHooks struct {
	afterMarks   func(issue string)
	afterCompute func(issue string)
	waiting      func(at time.Time, ok bool)
}

type checkStatesSettler struct {
	pool              *store.Pool
	events            *events.Broker
	docs              docs.API
	evidence          cievents.Reader
	stagedCI          bool
	legacyCI          delivery.CIRecords
	currentHeadExpiry bool
	dispatch          cievents.DispatchChecks
	heads             *delivery.Attributor
	leases            duty.Leases
	schedule          checkStatesSchedule
	hooks             checkStatesHooks
	backlog           *checkStatesBacklog
	buildCommit       string
	refused           refusedIssues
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

func newCheckStatesSettler(deps Deps, leases duty.Leases, schedule checkStatesSchedule, hooks checkStatesHooks) *checkStatesSettler {
	settler := &checkStatesSettler{
		events: deps.Events, docs: deps.Docs, evidence: deps.ciEvidence(), dispatch: deps.DispatchChecks, heads: deps.Attributor, leases: leases,
		stagedCI: deps.StagedCI, legacyCI: deps.CIRecords,
		currentHeadExpiry: deps.CheckStatesCurrentHeadExpiry,
		schedule:          schedule, hooks: hooks, buildCommit: deps.BuildCommit,
	}
	if deps.Store != nil {
		settler.pool = deps.Store.Pool
	}
	return settler
}

func (s *server) runCheckStates(ctx context.Context, leases duty.Leases, wake <-chan struct{}) {
	newCheckStatesSettler(s.deps, leases, s.checkStatesSchedule, s.checkStatesHooks).run(ctx, wake)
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
		select {
		case <-ctx.Done():
			return
		case <-time.After(c.schedule.retry):
		}
	}
	duty.RunWoken(ctx, duty.WokenLoop{Wake: wake, MinGap: c.schedule.minGap, Waiting: c.hooks.waiting, Pass: c.pass})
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
		if _, err := c.pool.Exec(ctx, `delete from check_states_owed where id = any($1)`, marks); err != nil {
			return false, fmt.Errorf("delete the marks of %s, which no longer exists: %w", issue, err)
		}
	} else {
		computed, err := c.compute(ctx, issue)
		if err != nil {
			return false, err
		}
		if c.hooks.afterCompute != nil {
			c.hooks.afterCompute(issue)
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

func (c *checkStatesSettler) dueMarkLeft(ctx context.Context, issue string) (bool, error) {
	var more bool
	if err := c.pool.QueryRow(ctx, `select exists (select 1 from check_states_owed where issue_key = $1 and due_at <= now())`, issue).Scan(&more); err != nil {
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

func holdsUnpublishedStates(ctx context.Context, q queryer, issue string) (bool, error) {
	var held bool
	if err := q.QueryRow(ctx, `
		select exists (select 1 from check_states where issue_key = $1 and event_seq = 0)
			or exists (select 1 from check_state_sets where issue_key = $1 and event_seq = 0)`, issue).Scan(&held); err != nil {
		return false, fmt.Errorf("read whether %s holds a check state no event published: %w", issue, err)
	}
	return held, nil
}

func checkStatesSerial(ctx context.Context, q queryer, issue string) (int64, error) {
	var serial int64
	if err := q.QueryRow(ctx, `select coalesce((select serial from check_state_serials where issue_key = $1), 0)`, issue).Scan(&serial); err != nil {
		return 0, fmt.Errorf("read the check states serial of %s: %w", issue, err)
	}
	return serial, nil
}

type headStates struct {
	repo, head   string
	pullRequests []int
	checks       []string
	states       []checkStateAt
}

type checkStateAt struct {
	check, state, reason, ciCase string
	version                      int
	roles, results               []string
}

type checkStatesComputed struct {
	artifact  *string
	heads     []headStates
	retry     bool
	expiresAt time.Time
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

// Compute selects one CI source for every subject of the issue.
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

	type subjectCI struct {
		checks, ciChecks []displaymodel.CheckBlock
		cis              map[string]checkStateCI
	}
	reads := make([]subjectCI, len(subjects))
	var mapRepos []string
	for index, subject := range subjects {
		// A check has a state at a subject where it applies to a pull request at it, by the pull
		// request's branch (checkapply.ChecksForPR); its CI is read there where its `ci_repo` reads
		// as a repository or names none (checkapply.RepoScope).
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
	event := true
	var modeErr error
	if c.stagedCI && len(mapRepos) > 0 {
		event, modeErr = cievents.Serving(ctx, c.pool)
	}
	var ciMaps map[string]cichecks.Map
	mapFailed := modeErr
	if event && modeErr == nil {
		ciMaps, mapFailed = cichecks.ReadHeads(ctx, c.pool, mapRepos)
	}
	derived := map[string]map[string][]displaymodel.CheckResult{} // check block id, then commit
	for index, subject := range subjects {
		head := checkStateHead{repo: subject.repo, sha: subject.head, checks: reads[index].ciChecks,
			pullRequests: subject.pullRequests, ciMap: ciMaps[refs.RepoKey(subject.repo)], mapFailed: mapFailed}
		var cis map[string]checkStateCI
		var err error
		if event || modeErr != nil {
			cis, err = checkStatesCIAt(ctx, c.evidence, c.dispatch, head)
		} else {
			var expires map[int]legacyHeadExpiry
			cis, expires, err = legacyCheckStatesCI(ctx, c.legacyCI, head)
			if expiryErr := c.recordLegacyCIExpiry(ctx, &computed, head, expires); err == nil {
				err = expiryErr
			}
		}
		if err != nil {
			computed.retry = true
		}
		reads[index].cis = cis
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

func placedDerived(result displaymodel.CheckResult) displaymodel.CheckResult {
	moved := false
	result.CommitStands, result.CheckWordsMoved = &model.ResultCommitStands{Answer: model.CommitAtBasis}, &moved
	return result
}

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

func (c *checkStatesSettler) ownRepository(ctx context.Context, issue string) string {
	repo, err := refs.IssueRepository(ctx, c.pool, issue)
	if err != nil || repo == nil {
		return ""
	}
	return strings.ToLower(*repo)
}

func (c *checkStatesSettler) subjectsOf(ctx context.Context, heads []delivery.AttributedHead) ([]checkStateSubject, error) {
	type subjectKey struct{ repo, head string }
	grouped := map[subjectKey]*checkStateSubject{}
	var order []subjectKey
	add := func(repo, head, branch, rowRepo string, number int, isFormer bool) {
		key := subjectKey{strings.ToLower(repo), head}
		subject, held := grouped[key]
		if !held {
			subject = &checkStateSubject{repo: key.repo, head: key.head}
			grouped[key] = subject
			order = append(order, key)
		}
		if slices.ContainsFunc(subject.pullRequests, func(pr checkStatePullRequest) bool {
			return pr.number == number && strings.EqualFold(pr.rowRepo, rowRepo)
		}) {
			return
		}
		subject.pullRequests = append(subject.pullRequests, checkStatePullRequest{number: number, branch: branch, isFormer: isFormer, rowRepo: rowRepo})
		subject.current = subject.current || !isFormer
	}
	var repos, branches, rowRepos []string
	var numbers []int
	for _, head := range heads {
		if head.Open {
			branch, rowRepo := head.ApplicabilityBranch(), head.RowRepo()
			add(head.Repo, head.HeadSHA, branch, rowRepo, head.Number, false)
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
			add(f.repo, f.head, f.branch, f.rowRepo, f.number, true)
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

type checkStateBasis struct {
	repo, head string
}

type checkStatesPlacement struct {
	ownRepo string
	bases   []checkStateBasis
	heads   []delivery.AttributedHead
}

func (p checkStatesPlacement) resultRepo(result displaymodel.CheckResult) string {
	if result.CommitRepo == nil {
		return p.ownRepo
	}
	if p.ownRepo != "" && parentReadThroughOwn(p.heads, p.ownRepo, *result.CommitRepo) {
		return p.ownRepo
	}
	return strings.ToLower(*result.CommitRepo)
}

func (p checkStatesPlacement) at(result displaymodel.CheckResult, repo, head string) bool {
	return result.CommitSHA == head && (p.ownRepo == "" || p.resultRepo(result) == repo)
}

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

type checkStateKey struct {
	repo, head, check string
}

type checkSetKey struct {
	repo, head string
}

type publishedCheckState struct {
	state    string
	reason   string
	roles    []string
	ciCase   string
	eventSeq int64
}

type publishedCheckSet struct {
	checks   []string
	eventSeq int64
}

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
// That mark notifies CheckStatesOwedChannel at the commit, through the trigger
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
		madeReady := setHeld && !sameSet && readyByRemoval(head, setRow.checks, published)
		for _, state := range head.states {
			key := checkStateKey{head.repo, head.head, state.check}
			kept[key] = true
			row, held := published[key]
			if held && row.eventSeq != 0 && row.sameState(state) {
				continue
			}
			backlog := held && row.eventSeq == 0 && row.sameState(state) && c.backlog.heldState(issue, key, row)
			nothingYet := noResultYet(state) &&
				(!held || row.state == model.PassStandsNo && row.reason == model.PassSubjectReasonNoResult)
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
				where owed.issue_key = $1 and owed.due_at > now() and owed.due_at <= due.at)`, issue, computed.expiresAt); err != nil {
			return nil, fmt.Errorf("leave a mark of %s for when its CI record expires: %w", issue, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit the settle of %s: %w", issue, err)
	}
	c.backlog.drop(issue)
	return events, nil
}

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

func nonNilInts(values []int) []int {
	if values == nil {
		return []int{}
	}
	return values
}

func sameStringSet(a, b []string) bool {
	return slices.Equal(slices.Sorted(slices.Values(a)), slices.Sorted(slices.Values(b)))
}
