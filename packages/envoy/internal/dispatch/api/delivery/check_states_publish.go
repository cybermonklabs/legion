package delivery

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cicase"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func noResultYet(state checkStateAt) bool {
	return state.state == model.PassStandsNo && state.reason == model.PassSubjectReasonNoResult &&
		!cicase.Ended(state.ciCase) &&
		state.ciCase != cichecks.CaseAmbiguous
}

func removalWakesFollowers(head headStates, before []string, published map[checkStateKey]publishedCheckState) bool {
	for _, state := range head.states {
		row := published[checkStateKey{head.repo, head.head, state.check}]
		passes := !state.deferred && state.state == model.PassStandsYes
		lastToldPassing := row.state == model.PassStandsYes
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

type settlePart struct {
	ctx    context.Context
	tx     pgx.Tx
	stored *bool
}

func (c *checkStatesSettler) turnOfEachPart(ctx context.Context, issue string, giveWay time.Duration, opening func(context.Context, pgx.Tx, int) error) iter.Seq2[settlePart, error] {
	return func(yield func(settlePart, error) bool) {
		for {
			var over, stored bool
			err := c.pool.InBackground(ctx, store.BackgroundStep{
				Name: "check-states", Subject: issue, GiveWay: giveWay,
				Opening: opening,
				Work: func(ctx context.Context, tx pgx.Tx) error {
					over = !yield(settlePart{ctx, docs.FenceTransactionSchema(ctx, tx), &stored}, nil)
					if over && !stored {
						return errSettleOver
					}
					return nil
				},
			})
			if over {
				return
			}
			if err != nil {
				yield(settlePart{}, err)
				return
			}
			giveWay = -1
		}
	}
}

const quietRowsPerEvent = 10

type checkStatesSettled struct {
	events, parts int
	heads         int
	longest       time.Duration
	parked        int64
}

func (c *checkStatesSettler) publish(ctx context.Context, issue string, giveWay time.Duration, marks []int64, failures int64, computed checkStatesComputed) (checkStatesSettled, error) {
	var settled checkStatesSettled
	owner := core.IssueOwner(issue)
	var tx pgx.Tx
	var stored *bool
	var began time.Time
	var serial int64
	var taskWorkflow, mayHide bool
	var tasks *workflowstore.TaskWorkflow
	var noticeBasis workflowstore.TaskNoticeBasis
	var part []model.Event
	var quiet int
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
			       exists(select 1 from workflow_task_slots where issue_key = $1),
			       public.dispatch_privacy_active() or `+store.MayHideSQL, issue).Scan(&stored, &runsTasks, &mayHide); err != nil {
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
	begin := func() error {
		next, err, _ := nextPart()
		if err != nil {
			return fmt.Errorf("stop the settle of %s after %d parts with %d events: %w", issue, settled.parts, settled.events, err)
		}
		ctx, tx, stored = next.ctx, next.tx, next.stored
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
		*stored = true
		settled.parts++
		settled.events += len(part)
		settled.longest = max(settled.longest, time.Since(began))
		c.events.Publish(part...)
		part, quiet = part[:0], 0
		return nil
	}
	endPart := func() error {
		if _, err := tx.Exec(ctx, `
			insert into check_state_serials as held (issue_key, serial, verification_serial) values ($1, $2, least(0, $2::bigint - 1))
			on conflict (issue_key) do update set serial = excluded.serial,
				verification_serial = least(coalesce(held.verification_serial, 0), excluded.serial - 1)`, issue, serial); err != nil {
			return fmt.Errorf("store the check states serial of %s: %w", issue, err)
		}
		if taskWorkflow && tasks.Plan.TaskForm() {
			notices, err := legionkit.AppendTaskDependentNotices(ctx, tx, c.events, issue, legionkit.TaskWorkflowActor, noticeBasis)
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
		if !mayHide {
			payload.ResultSources = nil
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
	if taskWorkflow {
		computed.addStandaloneTestingHeads(tasks)
	}
	settled.heads = len(computed.heads)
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
	for index, head := range computed.heads {
		ends := quiet >= quietRowsPerEvent*limit
		if taskWorkflow {
			ends = len(part) > 0 && len(part)+mostEventsOf(head, published) > limit
		}
		if limit > 0 && ends {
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
		wakeForRemoval := setHeld && !sameSet && removalWakesFollowers(head, setRow.checks, published)
		storeNamedSet := func() error {
			if sameSet || setEventSeq == 0 {
				return nil
			}
			return upsertCheckStateSet(ctx, tx, issue, set, artifact, head, setEventSeq, nil)
		}
		for _, state := range head.states {
			key := checkStateKey{head.repo, head.head, state.check}
			row, held := published[key]
			if state.deferred {
				deferred = true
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
					quiet++
					if taskWorkflow && row.ciResult != state.ciResult {
						taskHeads[checkSetKey{strings.ToLower(head.repo), head.head}] = true
					}
				}
				continue
			}
			nothingYet := noResultYet(state) &&
				(!held || row.state == model.PassStandsNo && row.reason == model.PassSubjectReasonNoResult)
			addedYes := setHeld && !held && state.state == model.PassStandsYes && !slices.Contains(setRow.checks, state.check)
			check, version, answer := state.check, state.version, state.state
			seq, err := appendState(model.CheckStateChangedEventPayload{
				Issue: issue, CheckArtifactID: artifact, Repo: head.repo, Head: head.head,
				PullRequests: head.pullRequests, Checks: head.checks, Check: &check, CheckVersion: &version,
				State: &answer, Reason: state.reason, Roles: state.roles, Results: state.results, ResultSources: state.sources, CICase: state.ciCase,
				FailedCIRunIDs: state.failedCIRunIDs,
				Quiet:          !wakeForRemoval && (nothingYet || addedYes),
			}, storeNamedSet)
			if err != nil {
				return settled, err
			}
			setEventSeq = seq
			if err := upsertCheckState(ctx, tx, issue, key, artifact, state, seq); err != nil {
				return settled, err
			}
		}
		if sameSet {
			stampLegacy = stampLegacy || setRow.unstamped
			if scopeCleared || taskWorkflow && setRow.unstamped || setRow.artifact != core.DerefString(artifact) || !setRow.sameScope(head) ||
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
				quiet++
			}
			continue
		}
		if setEventSeq == 0 {
			if deferred && !setHeld {
				continue
			}
			notReady := setHeld && !wakeForRemoval
			if setEventSeq, err = appendState(model.CheckStateChangedEventPayload{
				Issue: issue, CheckArtifactID: artifact, Repo: head.repo, Head: head.head,
				PullRequests: head.pullRequests, Checks: head.checks, Quiet: notReady,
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
	if len(part) > 0 || settled.parts > 0 || restamp {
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
	if len(computed.baseWaits) != 0 && !computed.retry && !computed.recheckJoined {
		parked, err := c.park(ctx, tx, issue, failures, computed.retry || computed.recheckJoined, computed.baseWaits)
		if err != nil {
			return settled, err
		}
		settled.parked = parked
		c.hooks.RunAfterWait(issue)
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
			notices, err := legionkit.AppendTaskDependentNotices(ctx, tx, c.events, issue, legionkit.TaskWorkflowActor, noticeBasis)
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

func (c *checkStatesSettler) retryAfter(failures int64) time.Duration {
	return retry.Backoff{Base: c.schedule.Retry, Cap: c.schedule.RetryMax}.Ceiling(int(failures) + 1)
}

func (c *checkStatesSettler) park(ctx context.Context, tx pgx.Tx, issue string, failures int64, retrying bool, waits []checkStateBaseWait) (int64, error) {
	repos, waiting := make([]string, len(waits)), make([]bool, len(waits))
	for index, wait := range waits {
		repos[index], waiting[index] = wait.repo, wait.waiting
	}
	var heldUntil []time.Time
	var seconds float64
	if err := tx.QueryRow(ctx, `
		with held as (
			select waited.n, case when waited.waiting then coalesce((
				select max(w.held_until) from check_states_base_waits w join check_states_owed o on o.id = w.mark
				where w.repo = waited.repo and o.issue_key = $3 and w.held_until > now()), now())
			else now() + make_interval(secs => $4) end as at
			from unnest($1::text[], $2::bool[]) with ordinality as waited (repo, waiting, n)
		)
		select array(select at from held order by n), extract(epoch from (select min(at) from held) - now())::float8`,
		repos, waiting, issue, c.schedule.HeldBackstop.Seconds()).Scan(&heldUntil, &seconds); err != nil {
		return 0, fmt.Errorf("read until when the mark of %s holds the reads of its bases back: %w", issue, err)
	}
	at, chain := c.retryAfter(failures), []float64{}
	if !retrying {
		horizon := time.Duration(seconds * float64(time.Second))
		at = 0
		for len(chain) == 0 || at < horizon && len(chain) < checkStatesBaseWaitSteps {
			at += c.retryAfter(failures + int64(len(chain)))
			chain = append(chain, at.Seconds())
		}
	}
	var mark int64
	if err := tx.QueryRow(ctx, `
		insert into check_states_owed (issue_key, due_at, failures)
		values ($1, now() + make_interval(secs => $2), $3) returning id`,
		issue, at.Seconds(), failures+int64(max(len(chain), 1))).Scan(&mark); err != nil {
		return 0, fmt.Errorf("leave a mark of %s to wait for the base it read: %w", issue, err)
	}
	if _, err := tx.Exec(ctx, `
		insert into check_states_base_waits (mark, repo, chain, held_until)
		select $1, waited.repo, array(select now() + make_interval(secs => step.at)
			from unnest($3::float8[]) with ordinality as step (at, n) order by step.n), waited.held_until
		from unnest($2::text[], $4::timestamptz[]) as waited (repo, held_until)`, mark, repos, chain, heldUntil); err != nil {
		return 0, fmt.Errorf("store the bases that the mark of %s waits for: %w", issue, err)
	}
	return mark, nil
}

func (c *checkStatesSettler) wakeMovedBases(ctx context.Context, mark int64, waits []checkStateBaseWait) error {
	repos, branches, bases, versions := make([]string, len(waits)), make([]string, len(waits)), make([]string, len(waits)), make([]string, len(waits))
	for index, wait := range waits {
		repos[index], branches[index], bases[index], versions[index] = wait.repo, wait.branch, wait.base, wait.version
	}
	if _, err := duty.ExecFenced(ctx, c.pool, `
		with stored as materialized (
			select repo, default_branch, base_sha, xmin::text as version from merge_window_repositories where repo = any($2) order by repo for share
		)
		select check_states_wake_base_wait($1) where exists (
			select from unnest($2::text[], $3::text[], $4::text[], $5::text[]) as seen (repo, branch, base, version)
			where not exists (select from stored
				where stored.repo = seen.repo and stored.default_branch = seen.branch and stored.base_sha = seen.base
					and stored.version = seen.version))`,
		mark, repos, branches, bases, versions); err != nil {
		return fmt.Errorf("wake the mark %d whose base moved before it was stored: %w", mark, err)
	}
	return nil
}

func (c *checkStatesSettler) wakeMovedPullRequests(ctx context.Context, mark int64, issue string, moves int64) error {
	if _, err := duty.ExecFenced(ctx, c.pool, `
		insert into check_states_issue_moves (issue_key, moves) values ($1, 0) on conflict (issue_key) do nothing`, issue); err != nil {
		return fmt.Errorf("hold the count of moves of %s: %w", issue, err)
	}
	if _, err := duty.ExecFenced(ctx, c.pool, `
		with counted as materialized (select moves from check_states_issue_moves where issue_key = $2 for share)
		select check_states_wake_base_wait($1) where (select moves from counted) <> $3`,
		mark, issue, moves); err != nil {
		return fmt.Errorf("wake the mark %d whose pull requests moved before it was stored: %w", mark, err)
	}
	return nil
}
