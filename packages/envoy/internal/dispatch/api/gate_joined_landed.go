package api

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/checkapply"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func recordJoinedApproval(ctx context.Context, tx pgx.Tx, issue, repo string, number int, baseRef, base, head string, evidence taskGateResult) error {
	receipts := slices.Clone(evidence.carried)
	slices.Sort(receipts)
	verification := append([]string{}, evidence.verification...)
	slices.Sort(verification)
	verification = slices.Compact(verification)
	basis := evidence.verificationBasis
	basis.Sequence = evidence.snapshot.Revision
	_, err := tx.Exec(ctx, `
		with stamp as materialized (select clock_timestamp() as approved_at)
		update workflow_task_carried_heads c
		set joined_approvals = end_joined_approval(c.joined_approvals, stamp.approved_at) ||
		    jsonb_build_array(jsonb_build_object('tree', $8::text, 'receipts', $9::text[],
		      'verification', $10::text[], 'verification_basis', $11::jsonb, 'approved_at', stamp.approved_at))
		from stamp
		where c.issue_key = $1 and c.repository = lower($2) and c.pull_request = $3 and c.base_ref = $4
		  and c.base_sha = $5 and c.head_sha = $6 and c.receipt_id = $7::uuid and c.landed_sha is null
		  and (c.joined_approvals -> -1 ->> 'tree' is distinct from $8
		       or c.joined_approvals -> -1 -> 'receipts' is distinct from to_jsonb($9::text[])
		       or c.joined_approvals -> -1 -> 'verification' is distinct from to_jsonb($10::text[])
		       or (c.joined_approvals -> -1 -> 'verification_basis') - 'sequence' is distinct from $11::jsonb - 'sequence'
		       or c.joined_approvals -> -1 ->> 'ended_at' is not null)`,
		issue, repo, number, baseRef, base, head, evidence.sourceReceipt, evidence.joinedProof.Tree, receipts, verification, basis)
	return err
}

func (g *GateReader) confirmJoinedApproval(ctx context.Context, issue, repo string, number int, baseRef, base, head string, evidence taskGateResult, wake bool) error {
	tx, err := g.s.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	held, err := lockMergeEvidence(ctx, tx, issue, evidence.basis)
	if err != nil {
		return err
	}
	var active, confirmed bool
	if err := tx.QueryRow(ctx, `
		with target as (
			select c.receipt_id, c.joined_approvals
			from workflow_task_carried_heads c
			join pull_request_heads h on h.repo = $2 and h.number = $3
			join merge_window_repositories b on b.repo = c.repository and b.default_branch = $4 and b.base_sha = $5
			where c.issue_key = $1 and c.repository = lower($2) and c.pull_request = $3 and c.base_ref = $4
			  and c.base_sha = $5 and c.head_sha = $6 and c.receipt_id = $7::uuid
			  and not c.joined_withdrawn and c.joined_approvals -> -1 ->> 'tree' = $8
			  and (c.joined_approvals -> -1 -> 'verification_basis') - 'sequence' = $9::jsonb - 'sequence'
			  and h.issue_key = $1 and h.attribution_complete and h.state = 'open' and h.base_ref = $4 and h.head_sha = $6
			  and not exists (
				select from jsonb_array_elements_text(c.joined_approvals -> -1 -> 'verification') v(id)
				join check_result_retractions r on r.result_id = v.id::uuid)
		), confirmed as (
			update workflow_task_carried_heads c
			set joined_approvals = jsonb_set(c.joined_approvals, array['-1', 'confirmed_at'], to_jsonb(clock_timestamp()))
			from target
			where c.issue_key = $1 and c.repository = lower($2) and c.pull_request = $3 and c.base_ref = $4
			  and c.base_sha = $5 and c.head_sha = $6 and c.receipt_id = target.receipt_id
			  and target.joined_approvals -> -1 ->> 'confirmed_at' is null
			returning c.receipt_id
		)
		select exists (select from target), exists (select from confirmed)`,
		issue, repo, number, baseRef, base, head, evidence.sourceReceipt, evidence.joinedProof.Tree, evidence.verificationBasis).Scan(&active, &confirmed); err != nil {
		return err
	}
	if !active {
		return core.ErrReportStale
	}
	if confirmed || wake {
		return g.publishTaskCarry(ctx, tx, held, evidence.sourceTask)
	}
	return tx.Commit(ctx)
}

func endChangedPlanApprovals(ctx context.Context, tx pgx.Tx, issue string, previous, selected *workflowstore.Plan) error {
	sameRun := previous.Generation == selected.Generation && previous.Group == selected.Group
	if sameRun && samePlanTaskStructure(previous.Tasks, selected.Tasks) {
		return nil
	}
	sameTasks := func(old, next []workflowstore.PlanTask) bool {
		byKey := func(a, b workflowstore.PlanTask) int { return strings.Compare(a.TaskKey(), b.TaskKey()) }
		slices.SortFunc(old, byKey)
		slices.SortFunc(next, byKey)
		return slices.EqualFunc(old, next, func(a, b workflowstore.PlanTask) bool {
			return a.TaskKey() == b.TaskKey() && a.ID == b.ID && a.Role == b.Role && a.Type == b.Type &&
				a.Repository == b.Repository && a.PullRequest == b.PullRequest && a.ChildIssue == b.ChildIssue &&
				slices.Equal(a.Attests, b.Attests) && stringSlicePointersEqual(a.Needs, b.Needs) &&
				reflect.DeepEqual(a.QualifiedNeeds, b.QualifiedNeeds) &&
				previous.SeparatelyMerges(a) == selected.SeparatelyMerges(b)
		})
	}
	var changed []string
	for _, old := range previous.Tasks {
		if !previous.SeparatelyMerges(old) {
			continue
		}
		key := old.TaskKey()
		next := selected.TaskByKey(key)
		if sameRun && next != nil && selected.SeparatelyMerges(*next) {
			oldWork, oldChecks := previous.MergePlanTasks(old)
			nextWork, nextChecks := selected.MergePlanTasks(*next)
			if sameTasks(oldWork, nextWork) && sameTasks(oldChecks, nextChecks) {
				continue
			}
		}
		changed = append(changed, key)
	}
	if len(changed) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `
		with ended as (
			select distinct c.repository, c.pull_request, c.base_ref, c.base_sha, c.head_sha,
			  (select e.payload->>'merge' from events e
			   where e.issue_key = c.issue_key and e.type = $3
			     and lower(e.payload->>'repository') = c.repository
			     and e.payload @> jsonb_build_object('number', c.pull_request, 'base', c.base_ref, 'head', c.head_sha,
			       'state', 'merged', 'protected', true)
			   order by e.seq desc limit 1) as observed_merge
			from workflow_task_carried_heads c
			join workflow_run_reports r on r.id = c.receipt_id and r.issue_key = c.issue_key
			join workflow_task_attempts a on a.id = r.run_id and a.issue_key = c.issue_key
			where c.issue_key = $1 and c.joined_scopes is not null and (not c.joined_withdrawn or c.carry_kept)
			  and c.landed_sha is null and a.task_key = any($2::text[])
		), held as materialized (
			select c.*, e.observed_merge
			from workflow_task_carried_heads c
			join ended e on (e.repository, e.pull_request, e.base_ref, e.base_sha, e.head_sha) =
				(c.repository, c.pull_request, c.base_ref, c.base_sha, c.head_sha)
			where c.issue_key = $1 and c.landed_sha is null and (not c.joined_withdrawn or c.carry_kept)
			order by c.issue_key, c.repository, c.pull_request, c.base_ref, c.head_sha, c.receipt_id, c.base_sha
			for no key update of c
		)
		update workflow_task_carried_heads c
		set joined_withdrawn = true, carry_kept = false,
		    joined_approvals = end_joined_approval(c.joined_approvals, statement_timestamp(), h.observed_merge)
		from held h
		where (c.issue_key, c.repository, c.pull_request, c.base_ref, c.head_sha, c.receipt_id, c.base_sha) =
		      (h.issue_key, h.repository, h.pull_request, h.base_ref, h.head_sha, h.receipt_id, h.base_sha)`, issue, changed, delivery.FinalizedEventType)
	return err
}

func (g *GateReader) settleLandedJoinedTask(ctx context.Context, prior *workflowstore.TaskWorkflow, pull *workflowstore.TaskPull, source *workflowstore.TaskAttempt) error {
	owner, repo, ok := strings.Cut(pull.Repository, "/")
	if !ok {
		return fmt.Errorf("read the delivered merge: %q is not a repository", pull.Repository)
	}
	token, err := g.contentsToken(ctx, owner, repo, pull.Repository)
	if err != nil {
		return err
	}
	tree, err := g.s.Deps.GitHub.CommitTree(ctx, token, owner, repo, pull.Merge)
	if err != nil {
		return err
	}
	err = g.recordLandedTaskCarry(ctx, prior, pull, source, tree, nil)
	var live *joinedLiveVerification
	if !errors.As(err, &live) {
		return err
	}
	live.checks, err = core.LiveCheckBlocks(ctx, g.s.Deps.Store.Pool, g.s.Deps.Docs, live.artifact, nil)
	if err != nil {
		return err
	}
	return g.recordLandedTaskCarry(ctx, prior, pull, source, tree, live)
}

func (g *GateReader) recordLandedTaskCarry(ctx context.Context, prior *workflowstore.TaskWorkflow, pull *workflowstore.TaskPull, source *workflowstore.TaskAttempt, tree string, live *joinedLiveVerification) error {
	s := g.s
	tx, err := s.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := store.LockDeliveryEvidence(ctx, tx); err != nil {
		return err
	}
	held, err := lockMergeEvidence(ctx, tx, prior.Issue, prior.DeliveredEvidenceBasis(*pull, source))
	if err != nil {
		return err
	}
	current := held.Pull(pull.Repository, pull.Number)
	work := held.Attempt(source.ID)
	if !current.Protected || !workflowstore.PlanTask(work.Definition).ProducesWork() || work.Report == nil {
		return core.ErrReportStale
	}
	if !held.JoinedDeliveryOwed(current, work.Report) {
		return tx.Commit(ctx)
	}
	rows, err := tx.Query(ctx, `
		select c.base_sha, a.receipts, a.verification_basis, a.verification::text[], h.head_ref, factual.seq,
		       joined_merge_time_upper_bound(h.merged_at), legacy.sequence
		from workflow_task_carried_heads c
			join pull_request_heads h on h.repo = $3 and h.number = $4
			cross join lateral jsonb_to_recordset(c.joined_approvals)
			  as a(tree text, receipts text[], verification uuid[], verification_basis jsonb, approved_at timestamptz, confirmed_at timestamptz,
			       ended_at timestamptz, observed_merge text)
			join lateral (
				select min(seq) as seq from events
				where issue_key = $1 and type = $8 and lower(payload->>'repository') = lower($3)
				  and payload @> jsonb_build_object('number', $4::int, 'base', $5::text, 'head', $6::text,
				    'merge', $7::text, 'state', 'merged', 'protected', true)
			) factual on factual.seq is not null
			left join lateral (
				select min(e.seq) - 1 as sequence
				from events e
				where a.verification_basis is null and e.issue_key = $1 and e.type = $10
				  and e.actor = '{"kind":"system","id":"dispatch"}'::jsonb and e.payload->>'task' = $11
				  and e.seq < factual.seq and e.created_at between a.approved_at and a.confirmed_at
				  and (e.published_at is null or e.published_at >= a.confirmed_at)
			) legacy on true
			where c.issue_key = $1 and c.receipt_id = $2::uuid and c.repository = lower($3) and c.pull_request = $4
			  and c.base_ref = $5 and c.head_sha = $6 and a.tree = $9
			  and h.issue_key = $1 and h.attribution_complete and h.state = 'merged'
			  and h.base_ref = $5 and h.head_sha = $6 and h.merge_commit_sha = $7
			  and joined_approval_holds_at(a.confirmed_at, a.ended_at, h.merged_at, a.observed_merge = $7)
			  and not exists (select from check_result_retractions r
			    where r.result_id = any(a.verification) and r.created_at < joined_merge_time_upper_bound(h.merged_at))
			order by a.confirmed_at desc, c.base_sha`,
		prior.Issue, source.Report.ID, current.Repository, current.Number, current.Base, current.Head, current.Merge,
		delivery.FinalizedEventType, tree, report.TaskChangedEvent, source.Task)
	if err != nil {
		return err
	}
	type approval struct {
		Base       string
		Receipts   []string
		Basis      *checkapply.VerificationBasis
		Results    []string
		Branch     string
		FinalSeq   int64
		MergeUpper time.Time
		LegacySeq  *int64
	}
	approvals, err := pgx.CollectRows(rows, pgx.RowToStructByPos[approval])
	if err != nil {
		return err
	}
	var selected *approval
	for _, approv := range approvals {
		holds, err := s.joinedVerificationHolds(ctx, tx, prior.Issue, current.Repository, approv.Branch, approv.Basis,
			approv.Results, approv.LegacySeq, approv.FinalSeq, approv.MergeUpper, live)
		if err != nil {
			return err
		}
		if !holds {
			continue
		}
		if selected == nil {
			selected = &approv
		} else if !slices.Equal(selected.Receipts, approv.Receipts) {
			return tx.Commit(ctx)
		}
	}
	if selected == nil {
		return tx.Commit(ctx)
	}
	changed, err := tx.Exec(ctx, `
		with held as materialized (
			select c.* from workflow_task_carried_heads c
			where c.issue_key = $1 and c.repository = lower($2) and c.pull_request = $3 and c.base_ref = $4
			  and c.head_sha = $5 and c.base_sha = $6 and c.receipt_id = any($8::text[]::uuid[])
			  and c.landed_sha is distinct from $7
			  and exists (select from pull_request_heads h where h.repo = $2 and h.number = $3
			    and h.issue_key = $1 and h.attribution_complete and h.state = 'merged'
			    and h.base_ref = $4 and h.head_sha = $5 and h.merge_commit_sha = $7 and h.head_ref = $9
			    and joined_merge_time_upper_bound(h.merged_at) = $10)
			order by c.issue_key, c.repository, c.pull_request, c.base_ref, c.head_sha, c.receipt_id, c.base_sha
			for no key update of c
		)
		update workflow_task_carried_heads c set landed_sha = $7
		from held h
		where (c.issue_key, c.repository, c.pull_request, c.base_ref, c.head_sha, c.receipt_id, c.base_sha) =
		      (h.issue_key, h.repository, h.pull_request, h.base_ref, h.head_sha, h.receipt_id, h.base_sha)`,
		prior.Issue, current.Repository, current.Number, current.Base, current.Head, selected.Base, current.Merge,
		selected.Receipts, selected.Branch, selected.MergeUpper)
	if err != nil {
		return err
	}
	if changed.RowsAffected() == 0 {
		return tx.Commit(ctx)
	}
	return g.publishTaskCarry(ctx, tx, held, source.Task)
}

// withdrawJoinedCarry withdraws the joined approval of source's receipt at pull's head and base, and
// the carry of every receipt there: a check failed, or a step the approval rested on no longer
// passes. A carry that withdrawJoinedApprovalKeepingCarry kept is withdrawn too.
func (g *GateReader) withdrawJoinedCarry(ctx context.Context, tx pgx.Tx, held *workflowstore.TaskWorkflow, pull *workflowstore.TaskPull, base string, source *workflowstore.TaskAttempt) error {
	changed, err := tx.Exec(ctx, `
		with held as materialized (
			select c.* from workflow_task_carried_heads c
			where c.issue_key = $1 and c.repository = lower($2) and c.pull_request = $3
			  and c.base_ref = $4 and c.head_sha = $5 and c.base_sha = $6
			  and (not c.joined_withdrawn or c.carry_kept) and c.landed_sha is null
			  and exists (select from workflow_task_carried_heads source
			      where (source.issue_key, source.repository, source.pull_request, source.base_ref, source.head_sha, source.base_sha) =
			            (c.issue_key, c.repository, c.pull_request, c.base_ref, c.head_sha, c.base_sha)
			        and source.receipt_id = $7::uuid and source.joined_scopes is not null)
			order by c.issue_key, c.repository, c.pull_request, c.base_ref, c.head_sha, c.receipt_id, c.base_sha
			for no key update of c
		)
		update workflow_task_carried_heads c
		set joined_withdrawn = true, carry_kept = false, joined_approvals = end_joined_approval(c.joined_approvals, statement_timestamp())
		from held h
		where (c.issue_key, c.repository, c.pull_request, c.base_ref, c.head_sha, c.receipt_id, c.base_sha) =
		      (h.issue_key, h.repository, h.pull_request, h.base_ref, h.head_sha, h.receipt_id, h.base_sha)`,
		held.Issue, pull.Repository, pull.Number, pull.Base, pull.Head, base, source.Report.ID)
	if err != nil {
		return err
	}
	if changed.RowsAffected() == 0 {
		return tx.Commit(ctx)
	}
	return g.publishTaskCarry(ctx, tx, held, source.Task)
}

// withdrawJoinedApprovalKeepingCarry withdraws the joined approval of the receipt at head and base,
// and keeps the carry of that receipt (carry_kept). It is for a head the producer did not report,
// where only checks that CI does not run and that hold no result there fail (awaitsManualResults):
// R41 asks their decider for a new result or a carry, and the merger, the decider when it made the
// merge, needs the carry to get its task. The caller has proved the carry again in the same
// transaction (recordTaskCarry). It answers whether a row changed.
func withdrawJoinedApprovalKeepingCarry(ctx context.Context, tx pgx.Tx, issue, repo string, number int, baseRef, base, head, receipt string) (bool, error) {
	changed, err := tx.Exec(ctx, `
		update workflow_task_carried_heads c
		set joined_withdrawn = true, carry_kept = true, joined_approvals = end_joined_approval(c.joined_approvals, statement_timestamp())
		where c.issue_key = $1 and c.repository = lower($2) and c.pull_request = $3 and c.base_ref = $4
		  and c.base_sha = $5 and c.head_sha = $6 and c.receipt_id = $7::uuid and c.joined_scopes is not null
		  and (not c.joined_withdrawn or not c.carry_kept) and c.landed_sha is null`,
		issue, repo, number, baseRef, base, head, receipt)
	return err == nil && changed.RowsAffected() != 0, err
}
