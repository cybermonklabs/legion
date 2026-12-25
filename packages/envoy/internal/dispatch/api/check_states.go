package api

import (
	"cmp"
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

const checkStateIssueBasisOwed = `basis_owed is not null or verification_serial <> serial`

// Older builds can consume ordinary marks, so repair finds unstamped sets and per-issue stamps independently.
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
			select issue_key, null from check_state_serials where (`+checkStateIssueBasisOwed+`) and not issue_key = any($2)
			union all
			select issue_key, null from check_state_serials where parent_verification_owed is not null and not issue_key = any($2)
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
		owed, err := holdsCheckStatesToPublish(ctx, c.pool, issue)
		if err != nil || !owed {
			return false, err
		}
	}
	if c.hooks.afterMarks != nil {
		c.hooks.afterMarks(issue)
	}
	var exists bool
	var basisOwed, parentBasisOwed *string
	var legacySerialMoved bool
	if err := c.pool.QueryRow(ctx, `
		select i.key is not null, s.basis_owed::text, s.parent_verification_owed::text,
		       coalesce(s.verification_serial <> s.serial, false)
		from (values ($1::text)) target(issue_key)
		left join issues i on i.key = target.issue_key
		left join check_state_serials s on s.issue_key = target.issue_key
	`, issue).Scan(&exists, &basisOwed, &parentBasisOwed, &legacySerialMoved); err != nil {
		return false, fmt.Errorf("read the issue and Verification repair stamp of %s: %w", issue, err)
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
		computed.basisOwed = basisOwed
		computed.parentBasisOwed = parentBasisOwed
		computed.legacySerialMoved = legacySerialMoved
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

func holdsCheckStatesToPublish(ctx context.Context, q queryer, issue string) (bool, error) {
	var held bool
	if err := q.QueryRow(ctx, `
		select exists (select 1 from check_states where issue_key = $1 and event_seq = 0)
			or exists (select 1 from check_state_sets where issue_key = $1 and event_seq = 0)
			or exists (select 1 from check_state_sets where issue_key = $1 and verification_serial is null)
			or exists (select 1 from check_state_serials where issue_key = $1 and
				((`+checkStateIssueBasisOwed+`) or parent_verification_owed is not null))`, issue).Scan(&held); err != nil {
		return false, fmt.Errorf("read whether %s has check states to publish: %w", issue, err)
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
	artifact          *string
	basisOwed         *string
	parentBasisOwed   *string
	legacySerialMoved bool
	heads             []headStates
	retry             bool
	expiresAt         time.Time
}

type checkStateSubject struct {
	repo, head   string
	headRepo     string
	pullRequests []checkStatePullRequest
	current      bool
}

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
	placement := checkStatesPlacement{ownRepo: c.ownRepository(ctx, issue)}
	for _, head := range heads {
		placement.bases = append(placement.bases, checkStateBasis{repo: strings.ToLower(head.Repo),
			headRepo: strings.ToLower(cmp.Or(head.HeadRepo, head.Repo)), head: head.HeadSHA, unproven: !head.Proven})
	}

	type subjectCI struct {
		checks, ciChecks []displaymodel.CheckBlock
		cis              map[string]checkStateCI
		unproven         map[string]bool
	}
	reads := make([]subjectCI, len(subjects))
	var mapRepos []string
	for index, subject := range subjects {
		applicable := make(map[string]bool, len(checks))
		unproven := map[string]bool{}
		for _, pr := range subject.pullRequests {
			for _, id := range checkapply.ChecksForPR(doc, subject.repo, subject.headRepo, pr.branch, pr.headRef) {
				applicable[id] = true
				unproven[id] = unproven[id] || pr.unproven
			}
		}
		for _, check := range checks {
			if !applicable[check.BlockID] {
				continue
			}
			reads[index].checks = append(reads[index].checks, check)
			if _, valid := checkapply.RepoScope(check.CIRepo); valid {
				reads[index].ciChecks = append(reads[index].ciChecks, check)
			} else {
				delete(unproven, check.BlockID)
			}
		}
		reads[index].unproven = unproven
		if slices.ContainsFunc(reads[index].ciChecks, func(check displaymodel.CheckBlock) bool {
			return validCICheck(check, len(check.Results) > 0)
		}) {
			for _, repo := range []string{subject.repo, cmp.Or(subject.headRepo, subject.repo)} {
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
	var ciMaps map[string]cichecks.Map
	mapFailed := modeErr
	if event && modeErr == nil {
		ciMaps, mapFailed = cichecks.ReadHeads(ctx, c.pool, mapRepos)
	}
	derived := map[string]map[string][]displaymodel.CheckResult{}
	records := map[[2]string]*checkStateRecord{}
	for index, subject := range subjects {
		head := checkStateHead{repo: subject.repo, headRepo: subject.headRepo, sha: subject.head, checks: reads[index].ciChecks,
			pullRequests: subject.pullRequests, ciMaps: ciMaps, mapFailed: mapFailed, records: records}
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
	}
	// One CI answer for each check at each commit of one head repository (ciHeadKey): among the
	// subjects there the check applies to, the one delivery.CIHeadFor chooses (current before former,
	// proven first, then the lowest number) answers it for every subject there.
	for _, check := range checks {
		bySubject := map[ciHeadKey][]int{}
		var keys []ciHeadKey
		for index, subject := range subjects {
			if _, read := reads[index].cis[check.BlockID]; !read {
				continue
			}
			key := ciHeadKeyOf(cmp.Or(subject.headRepo, subject.repo), subject.head)
			if _, met := bySubject[key]; !met {
				keys = append(keys, key)
			}
			bySubject[key] = append(bySubject[key], index)
		}
		for _, key := range keys {
			sha := key.commit
			var candidates []delivery.NewestHead
			owner := map[delivery.NewestHead]int{}
			current := map[delivery.NewestHead]bool{}
			for _, index := range bySubject[key] {
				subject := subjects[index]
				for _, pr := range subject.pullRequests {
					candidate := delivery.NewestHead{Repo: subject.repo, HeadRepo: cmp.Or(subject.headRepo, subject.repo), Number: pr.number,
						HeadSHA: sha, Proven: !pr.unproven}
					if _, held := owner[candidate]; !held {
						owner[candidate] = index
						candidates = append(candidates, candidate)
					}
					current[candidate] = current[candidate] || !pr.isFormer
				}
			}
			chosen, found := delivery.CIHeadFor(candidates, "", func(delivery.NewestHead) bool { return true },
				func(head delivery.NewestHead) bool { return current[head] }, func(head delivery.NewestHead) bool { return head.Proven })
			if !found {
				continue
			}
			answer := reads[owner[chosen]].cis[check.BlockID]
			for _, index := range bySubject[key] {
				reads[index].cis[check.BlockID] = answer
			}
			if answer.result != nil {
				if derived[check.BlockID] == nil {
					derived[check.BlockID] = map[string][]displaymodel.CheckResult{}
				}
				derived[check.BlockID][sha] = append(derived[check.BlockID][sha], placedDerived(*answer.result))
			}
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
			head.states = append(head.states, stateAtSubject(check, subject, reads[index].unproven[check.BlockID], read, proved, derived[check.BlockID][subject.head]))
		}
		computed.heads = withHeadStates(computed.heads, head)
	}
	return computed, nil
}

// withHeadStates adds head's states to heads, merged into the entry of its key (repo, head) where
// another head repository's subject at that commit already has one: the pull requests are both
// subjects', and a check both publish takes the results route's rule for a check's subjects
// (eachSubjectStands): no where either is no, else unknown where either is unknown, else yes. A
// pass never hides an unread or failing subject; between equal answers, the subject of the lower
// pull request number, which subjectsOf orders first, stands.
func withHeadStates(heads []headStates, head headStates) []headStates {
	at := slices.IndexFunc(heads, func(held headStates) bool { return held.repo == head.repo && held.head == head.head })
	if at < 0 {
		return append(heads, head)
	}
	merged := &heads[at]
	for _, number := range head.pullRequests {
		if !slices.Contains(merged.pullRequests, number) {
			merged.pullRequests = append(merged.pullRequests, number)
		}
	}
	slices.Sort(merged.pullRequests)
	for index, check := range head.checks {
		at := slices.Index(merged.checks, check)
		switch {
		case at < 0:
			merged.checks = append(merged.checks, check)
			merged.states = append(merged.states, head.states[index])
		case publishedRank(head.states[index].state) > publishedRank(merged.states[at].state):
			merged.states[at] = head.states[index]
		}
	}
	return heads
}

// publishedRank orders a subject's answer as eachSubjectStands combines a check's subjects: no
// over unknown over any other answer over yes.
func publishedRank(state string) int {
	switch state {
	case model.PassStandsNo:
		return 3
	case model.PassStandsUnknown:
		return 2
	case model.PassStandsYes:
		return 0
	}
	return 1
}

func stateAtSubject(check displaymodel.CheckBlock, subject checkStateSubject, unproven bool, read checkStateCI, proved bool, derivedThere []displaymodel.CheckResult) checkStateAt {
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
	if subject.headRepo != "" && !strings.EqualFold(subject.headRepo, subject.repo) {
		basis.HeadRepo = subject.headRepo
	}
	state := subjectState(own, basis, conflicted, ci)
	if unproven {
		state = model.PassStandsSubject{Answer: model.PassStandsUnknown, Reason: model.PassSubjectReasonReadFailed}
	}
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
	all, err := checkBlocksOf(ctx, c.pool, c.docs, artifact, nil)
	if err != nil {
		return nil, checkapply.Doc{}, err
	}
	doc := checkapply.DocOf(checkapplyChecks(all))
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
	// A subject is one head repository's pull requests of one repository at one commit: two forks'
	// pull requests of one parent at a commit are two subjects, each with its own applicability and
	// CI, and compute publishes them under the one key (repo, head).
	type subjectKey struct{ repo, headRepo, head string }
	type pullKey struct {
		repo   string
		number int
	}
	grouped := map[subjectKey]*checkStateSubject{}
	unproven := map[pullKey]bool{}
	var order []subjectKey
	add := func(repo, headRepo, head, branch, headRef string, number int, isFormer bool) {
		key := subjectKey{strings.ToLower(repo), strings.ToLower(cmp.Or(headRepo, repo)), head}
		subject, held := grouped[key]
		if !held {
			subject = &checkStateSubject{repo: key.repo, headRepo: key.headRepo, head: key.head}
			grouped[key] = subject
			order = append(order, key)
		}
		if slices.ContainsFunc(subject.pullRequests, func(pr checkStatePullRequest) bool { return pr.number == number }) {
			return
		}
		subject.pullRequests = append(subject.pullRequests, checkStatePullRequest{
			number: number, branch: branch, headRef: headRef, isFormer: isFormer,
			unproven: unproven[pullKey{strings.ToLower(repo), number}],
		})
		subject.current = subject.current || !isFormer
	}
	var repos, branches, headRepos, headRefs []string
	var numbers []int
	for _, head := range heads {
		if head.Open {
			branch := head.ApplicabilityBranch()
			unproven[pullKey{strings.ToLower(head.Repo), head.Number}] = !head.Proven
			add(head.Repo, head.HeadRepo, head.HeadSHA, branch, head.HeadRef, head.Number, false)
			repos, numbers = append(repos, head.Repo), append(numbers, head.Number)
			branches, headRepos, headRefs = append(branches, branch), append(headRepos, cmp.Or(head.HeadRepo, head.Repo)), append(headRefs, head.HeadRef)
		}
	}
	if len(repos) > 0 {
		rows, err := c.pool.Query(ctx, `
			with pulls as (
				select p.repo, p.number, p.branch, p.head_repo, p.head_ref, check_states_repo_spellings(p.repo) as spellings
				from unnest($1::text[], $2::int[], $3::text[], $4::text[], $5::text[]) as p (repo, number, branch, head_repo, head_ref)
			)
			select p.repo, p.number, f.head_sha, p.branch, p.head_repo, p.head_ref
			from pulls p
			join pull_request_former_heads f on lower(f.repo) = any(p.spellings) and f.number = p.number
			cross join lateral (
				select max(greatest(h.closed_at, h.opened_at)) as cutoff
				from pull_request_heads h where lower(h.repo) = any(p.spellings) and h.number = p.number
			) lifetime
			where lifetime.cutoff is null or (f.event_at is not null and f.event_at > lifetime.cutoff)
			order by p.repo, p.number, f.head_sha`, repos, numbers, branches, headRepos, headRefs)
		if err != nil {
			return nil, fmt.Errorf("read the former heads of the open pull requests: %w", err)
		}
		type former struct {
			repo, head, branch, headRepo, headRef string
			number                                int
		}
		formers, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (former, error) {
			var f former
			return f, row.Scan(&f.repo, &f.number, &f.head, &f.branch, &f.headRepo, &f.headRef)
		})
		if err != nil {
			return nil, fmt.Errorf("read the former heads of the open pull requests: %w", err)
		}
		for _, f := range formers {
			add(f.repo, f.headRepo, f.head, f.branch, f.headRef, f.number, true)
		}
	}
	lowest := func(key subjectKey) int {
		low := 0
		for _, pr := range grouped[key].pullRequests {
			if low == 0 || pr.number < low {
				low = pr.number
			}
		}
		return low
	}
	slices.SortFunc(order, func(a, b subjectKey) int {
		if byRepo := strings.Compare(a.repo, b.repo); byRepo != 0 {
			return byRepo
		}
		if byHead := strings.Compare(a.head, b.head); byHead != 0 {
			return byHead
		}
		if byNumber := lowest(a) - lowest(b); byNumber != 0 {
			return byNumber
		}
		return strings.Compare(a.headRepo, b.headRepo)
	})
	subjects := make([]checkStateSubject, 0, len(order))
	for _, key := range order {
		subject := grouped[key]
		slices.SortFunc(subject.pullRequests, func(a, b checkStatePullRequest) int { return a.number - b.number })
		subjects = append(subjects, *subject)
	}
	return subjects, nil
}

// checkStateBasis is one head a result may stand at: the pull request's repository, its head
// commit's, the commit, and whether its credit is unproven (#11645).
type checkStateBasis struct {
	repo, headRepo, head string
	unproven             bool
}

// names is whether repo names either repository of b (refs.NamesEither).
func (b checkStateBasis) names(repo string) bool {
	return refs.NamesEither(b.repo, cmp.Or(b.headRepo, b.repo), repo)
}

type checkStatesPlacement struct {
	ownRepo string
	bases   []checkStateBasis
}

func (p checkStatesPlacement) resultRepo(result displaymodel.CheckResult) string {
	if result.CommitRepo == nil {
		return p.ownRepo
	}
	return strings.ToLower(*result.CommitRepo)
}

// stands is whether result stands at basis b under a check of ci_repo scope: at b's commit, with
// its repository naming either of b's (where the issue resolves to one) and the scope naming
// either of b's (where the check has one).
func (p checkStatesPlacement) stands(result displaymodel.CheckResult, b checkStateBasis, scope string) bool {
	return result.CommitSHA == b.head && (p.ownRepo == "" || b.names(p.resultRepo(result))) && (scope == "" || b.names(scope))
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
			stands := model.ResultCommitStands{Answer: model.CommitOtherCommit}
			atBasis := func(basis checkStateBasis) bool { return p.stands(*result, basis, scope) }
			switch {
			case former != nil:
				if p.stands(*result, checkStateBasis{repo: former.repo, headRepo: former.headRepo, head: former.head}, scope) {
					stands.Answer = model.CommitAtBasis
				}
			case slices.ContainsFunc(p.bases, atBasis):
				stands.Answer = model.CommitAtBasis
				if !slices.ContainsFunc(p.bases, func(basis checkStateBasis) bool { return !basis.unproven && atBasis(basis) }) {
					stands = model.ResultCommitStands{Answer: model.CommitUnknown, Reason: model.ReasonReadFailed}
				}
			}
			result.CommitStands = &stands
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
	checks    []string
	eventSeq  int64
	unstamped bool
}

func (p publishedCheckState) sameState(state checkStateAt) bool {
	return p.state == state.state && p.reason == state.reason && p.ciCase == state.ciCase &&
		sameStringSet(p.roles, state.roles)
}

func noResultYet(state checkStateAt) bool {
	return state.state == model.PassStandsNo && state.reason == model.PassSubjectReasonNoResult &&
		!cicase.Ended(state.ciCase) &&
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
	var stampLegacy bool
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
			stampLegacy = stampLegacy || setRow.unstamped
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
		if err := upsertCheckStateSet(ctx, tx, issue, set, artifact, head, setEventSeq, serial); err != nil {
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
	if stampLegacy {
		if _, err := tx.Exec(ctx, `
			update check_state_sets set verification_serial = $2
			where issue_key = $1 and verification_serial is null`, issue, serial); err != nil {
			return nil, fmt.Errorf("stamp %s's legacy check sets: %w", issue, err)
		}
	}
	if len(events) > 0 || stampLegacy || computed.legacySerialMoved || computed.basisOwed != nil || computed.parentBasisOwed != nil {
		// A review or gate change may have committed after compute started.
		// Clear the stamp only if it is still the one the computation saw.
		if _, err := tx.Exec(ctx, `
			insert into check_state_serials as held (issue_key, serial, verification_serial) values ($1, $2, $2)
			on conflict (issue_key) do update set serial = excluded.serial,
				verification_serial = excluded.verification_serial,
				basis_owed = case when held.basis_owed = $3::text::xid8 then null else held.basis_owed end,
				parent_verification_owed = case when held.parent_verification_owed = $4::text::xid8
					then null else held.parent_verification_owed end
		`, issue, serial, computed.basisOwed, computed.parentBasisOwed); err != nil {
			return nil, fmt.Errorf("store the check states serial and Verification stamp of %s: %w", issue, err)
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
	setRows, err := tx.Query(ctx, `
		select repo, head_sha, checks, event_seq, verification_serial is null
		from check_state_sets where issue_key = $1`, issue)
	if err != nil {
		return nil, nil, fmt.Errorf("read the published sets of checks of %s: %w", issue, err)
	}
	defer setRows.Close()
	sets := map[checkSetKey]publishedCheckSet{}
	for setRows.Next() {
		var key checkSetKey
		var row publishedCheckSet
		if err := setRows.Scan(&key.repo, &key.head, &row.checks, &row.eventSeq, &row.unstamped); err != nil {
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

func upsertCheckStateSet(ctx context.Context, tx pgx.Tx, issue string, set checkSetKey, artifact *string, head headStates, seq, serial int64) error {
	if _, err := tx.Exec(ctx, `
		insert into check_state_sets (issue_key, repo, head_sha, check_artifact_id, checks, pull_requests, event_seq, verification_serial)
		values ($1, $2, $3, $4::uuid, $5, $6, $7, $8)
		on conflict (issue_key, repo, head_sha) do update set
			check_artifact_id = excluded.check_artifact_id, checks = excluded.checks,
			pull_requests = excluded.pull_requests, event_seq = excluded.event_seq,
			verification_serial = coalesce(check_state_sets.verification_serial, excluded.verification_serial)`,
		issue, set.repo, set.head, artifact, nonNilStrings(head.checks), nonNilInts(head.pullRequests), seq, serial); err != nil {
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
