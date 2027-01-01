package delivery

import (
	"context"
	"errors"
	"fmt"

	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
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
	ctx = store.WithoutTurnRequest(ctx)
	var held *workflowstore.TaskWorkflow
	tx, err := g.S.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) (err error) {
		held, err = lockMergeEvidence(ctx, tx, issue, evidence.basis)
		return err
	})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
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

func (g *GateReader) settleLandedJoinedTask(ctx context.Context, prior *workflowstore.TaskWorkflow, pull *workflowstore.TaskPull, source *workflowstore.TaskAttempt) error {
	owner, repo, ok := strings.Cut(pull.Repository, "/")
	if !ok {
		return fmt.Errorf("read the delivered merge: %q is not a repository", pull.Repository)
	}
	token, err := g.contentsToken(ctx, owner, repo, pull.Repository)
	if err != nil {
		return err
	}
	tree, err := g.S.Deps.GitHub.CommitTree(ctx, token, owner, repo, pull.Merge)
	if err != nil {
		return err
	}
	return UnderBackgroundWriteSchema(ctx, func(ctx context.Context) error {
		err := g.recordLandedTaskCarry(ctx, prior, pull, source, tree, nil)
		var live *joinedLiveVerification
		if !errors.As(err, &live) {
			return err
		}
		live.checks, err = checkkit.LiveCheckBlocks(ctx, g.S.Deps.Store.Pool, g.S.Deps.Docs, live.artifact, nil)
		if err != nil {
			return err
		}
		return g.recordLandedTaskCarry(ctx, prior, pull, source, tree, live)
	})
}

func (g *GateReader) recordLandedTaskCarry(ctx context.Context, prior *workflowstore.TaskWorkflow, pull *workflowstore.TaskPull, source *workflowstore.TaskAttempt, tree string, live *joinedLiveVerification) error {
	s := g.S
	ctx = store.WithoutTurnRequest(ctx)
	var held *workflowstore.TaskWorkflow
	tx, err := s.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) (err error) {
		held = nil
		held, err = lockMergeEvidence(ctx, tx, prior.Issue, prior.DeliveredEvidenceBasis(*pull, source))
		return err
	})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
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
				from event_delivery e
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
		holds, err := (&Server{Server: s}).joinedVerificationHolds(ctx, tx, prior.Issue, current.Repository, approv.Branch, approv.Basis,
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
		update workflow_task_carried_heads c set landed_sha = $7
		where c.issue_key = $1 and c.repository = lower($2) and c.pull_request = $3 and c.base_ref = $4
		  and c.head_sha = $5 and c.base_sha = $6 and c.receipt_id = any($8::text[]::uuid[])
		  and c.landed_sha is distinct from $7
		  and exists (select from pull_request_heads h where h.repo = $2 and h.number = $3
		    and h.issue_key = $1 and h.attribution_complete and h.state = 'merged'
		    and h.base_ref = $4 and h.head_sha = $5 and h.merge_commit_sha = $7 and h.head_ref = $9
		    and joined_merge_time_upper_bound(h.merged_at) = $10)`,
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
// passes. A carry that withdrawJoinedApprovalKeepingCarry kept holds no joined scopes, so it stays, as
// a carry that the gate recorded while a check waited does.
func (g *GateReader) withdrawJoinedCarry(ctx context.Context, tx pgx.Tx, held *workflowstore.TaskWorkflow, pull *workflowstore.TaskPull, base string, source *workflowstore.TaskAttempt) error {
	changed, err := tx.Exec(ctx, `
		update workflow_task_carried_heads c
		set joined_withdrawn = true, carry_kept = false, joined_approvals = end_joined_approval(c.joined_approvals, statement_timestamp())
		where c.issue_key = $1 and c.repository = lower($2) and c.pull_request = $3
		  and c.base_ref = $4 and c.head_sha = $5 and c.base_sha = $6
		  and not c.joined_withdrawn and c.landed_sha is null
		  and exists (select from workflow_task_carried_heads source
		      where (source.issue_key, source.repository, source.pull_request, source.base_ref, source.head_sha, source.base_sha) =
		            (c.issue_key, c.repository, c.pull_request, c.base_ref, c.head_sha, c.base_sha)
		        and source.receipt_id = $7::uuid and source.joined_scopes is not null)`,
		held.Issue, pull.Repository, pull.Number, pull.Base, pull.Head, base, source.Report.ID)
	if err != nil {
		return err
	}
	if changed.RowsAffected() == 0 {
		return tx.Commit(ctx)
	}
	return g.publishTaskCarry(ctx, tx, held, source.Task)
}

// withdrawJoinedApprovalKeepingCarry ends the joined approval of the receipt at head and base, where
// one was recorded, and keeps the carry of that receipt in the form that the gate records while a
// check waits before any approval: no joined scopes, not withdrawn, carry_kept. It is for a head the
// producer did not report, where only checks that CI does not run and that hold no result there
// fail (awaitsManualResults): R41 asks their decider for a new result or a carry, and the merger,
// the decider when it made the merge, needs the kept carry to get its task
// (forwardMergeAwaitsDecisions). A joined approval of the receipt at this head and an earlier base
// ends too, and its row loses its scopes and is withdrawn, so neither the approval nor its carry
// outlives the missing result: such a row with no scopes that is not withdrawn would count at a
// merge, and a later plan change would not end it. A plan change ends every carry that has not
// landed at each head and base where a row of a receipt it affects, not withdrawn, holds joined
// scopes or, while the pull request is open, holds the kept carry of a join, whether or not an
// approval stood behind that carry (endChangedPlanApprovals). It affects a receipt whose merge
// contributors differ under the plan before the change and the new plan
// (workflowstore.TaskWorkflow.MergeContributors over the stored inputs, with their stored
// definitions and their delivery as read before the change), whose task's merge work or checks it
// changes, or where it changes the definition, the separate merge or the attesting checks of another
// of those contributors; a join's receipt has more than one contributor under either plan. The kept
// carry of a delivery of one task stands. A merge in that state delivers the
// source's work through the carry kept at base, as for a delivery of one task, and the joined inputs'
// work only once a read of the merge commit finds it there
// (workflowstore.TaskWorkflow.UnheldJoinedInputs): the kept carry proves no joined input. A merge
// made while the ended approval still held, with none of its Verification results retracted before
// the recorded merge time, delivers through that approval where the merge commit holds the tree that
// the approval names and its Verification still holds, also when Dispatch records it later
// (workflowstore.TaskWorkflow.HasJoinedApproval). The caller has proved the carry again in the same
// transaction (recordTaskCarry). It answers whether a row changed.
func withdrawJoinedApprovalKeepingCarry(ctx context.Context, tx pgx.Tx, issue, repo string, number int, baseRef, base, head, receipt string) (bool, error) {
	changed, err := tx.Exec(ctx, `
		update workflow_task_carried_heads c
		set joined_scopes = null, joined_withdrawn = c.base_sha <> $5,
		    carry_kept = c.carry_kept or c.base_sha = $5,
		    joined_approvals = end_joined_approval(c.joined_approvals, statement_timestamp())
		where c.issue_key = $1 and c.repository = lower($2) and c.pull_request = $3 and c.base_ref = $4
		  and c.head_sha = $6 and c.receipt_id = $7::uuid and c.landed_sha is null
		  and (c.joined_scopes is not null or c.base_sha = $5 and not c.joined_withdrawn and not c.carry_kept)`,
		issue, repo, number, baseRef, base, head, receipt)
	return err == nil && changed.RowsAffected() != 0, err
}
