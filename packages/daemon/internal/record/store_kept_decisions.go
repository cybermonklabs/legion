package record

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

func keptCounts(row, owner string) string {
	return `(` + row + `.claimed_by is null or not exists (
		select 1 from outbox claimer join issues claimed on claimed.key = claimer.issue
		where claimer.id = ` + row + `.claimed_by and claimed.tree = ` + owner + `.tree))
		and (` + row + `.held_by_claim is null or not exists (
		select 1 from claims holder join pending_task_deliveries held on held.claim_token = holder.token
		where holder.token = ` + row + `.held_by_claim and held.delivery_id = ` + row + `.held_by_delivery
		and held.confirmed_at is null and holder.tree = ` + owner + `.tree))`
}

var (
	keptNameable     = builtSQL(keptCounts("kept", "owner"))
	approvalNameable = builtSQL(keptCounts("readmitted_approvals", "owner"))
)

func (s *Postgres) AddParkedDecision(ctx context.Context, tx pgx.Tx, decision ParkedDecision) error {
	return keepDecision(ctx, tx, decision, true)
}

// KeepPrimaryReview replaces an older free review of this document, or inserts the first when allowed.
func (s *Postgres) KeepPrimaryReview(ctx context.Context, tx pgx.Tx, review ParkedDecision, allowFirst bool) error {
	if _, err := tx.Exec(ctx, `with replaced as (
		update parked_decisions set decision = $3, actor = $4, at = $5, seq = $6, version = $8
		where issue = $1 and ref = $2 and artifact = $7 and seq > 0 and seq < $6
		and decision in ($10, $11) and claimed_by is null and held_by_claim is null and held_by_delivery is null
		returning 1
	)
	insert into parked_decisions (issue, ref, decision, actor, at, seq, artifact, version)
	select $1, $2, $3, $4, $5, $6, $7, $8
	where $9 and not exists (select 1 from replaced)
	on conflict (issue, ref) do nothing`,
		review.Issue, review.Ref, string(review.Decision), review.Actor, review.At, review.Seq, review.Artifact, review.Version,
		allowFirst, string(DecisionDesignApproved), string(DecisionDesignChangesRequested)); err != nil {
		return fmt.Errorf("keep the primary review of %s at revision %d: %w", review.Issue, review.Seq, err)
	}
	return nil
}

// OweDecisionAgain keeps a decision that a catch-up told and nobody read. Where the same decision is
// kept again already, it stays as it is, with the row that claims it or the start that holds it.
func (s *Postgres) OweDecisionAgain(ctx context.Context, tx pgx.Tx, decision ParkedDecision) error {
	return keepDecision(ctx, tx, decision, false)
}

func keepDecision(ctx context.Context, tx pgx.Tx, decision ParkedDecision, anew bool) error {
	if _, err := tx.Exec(ctx, `insert into parked_decisions (issue, ref, decision, actor, at, seq, artifact, version)
		values ($1, $2, $3, $4, $5, nullif($6::bigint, 0), $7, nullif($8::integer, 0))
		on conflict (issue, ref) do update set decision = excluded.decision, actor = excluded.actor,
		at = excluded.at, seq = excluded.seq, artifact = excluded.artifact, version = excluded.version,
		claimed_by = null, held_by_claim = null, held_by_delivery = null
		where parked_decisions.at < excluded.at or ($9 and parked_decisions.at = excluded.at)`,
		decision.Issue, decision.Ref, string(decision.Decision), decision.Actor, decision.At, decision.Seq,
		decision.Artifact, decision.Version, anew); err != nil {
		return fmt.Errorf("keep the decision %s on %s: %w", decision.Ref, decision.Issue, err)
	}
	return nil
}

func (s *Postgres) ParkedDecisions(ctx context.Context, tx pgx.Tx, tree string) ([]ParkedDecision, error) {
	return parkedDecisions(ctx, tx, tree, false)
}

func (s *Postgres) UnclaimedKept(ctx context.Context, tx pgx.Tx, tree string) ([]ParkedDecision, KeptApproval, error) {
	if _, err := tx.Exec(ctx, `select 1 from parked_decisions kept join issues owner on owner.key = kept.issue
		where owner.tree = $1 order by kept.issue, kept.ref for update of kept`, tree); err != nil {
		return nil, KeptApproval{}, fmt.Errorf("lock the decisions owed to %s: %w", tree, err)
	}
	if _, err := tx.Exec(ctx, `select 1 from readmitted_approvals where issue = $1 for update`, tree); err != nil {
		return nil, KeptApproval{}, fmt.Errorf("lock the approval kept for %s: %w", tree, err)
	}
	decisions, err := parkedDecisions(ctx, tx, tree, true)
	if err != nil {
		return nil, KeptApproval{}, err
	}
	var approval KeptApproval
	err = tx.QueryRow(ctx, `select step, readmitted_approvals.artifact, approved_version, latest_version from readmitted_approvals
		join issues owner on owner.key = readmitted_approvals.issue
		where readmitted_approvals.issue = $1 and `+string(approvalNameable), tree).Scan(&approval.Step, &approval.Artifact,
		&approval.Approved, &approval.Latest)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, KeptApproval{}, fmt.Errorf("read the approval kept for %s: %w", tree, err)
	}
	// kept for one release: design-gate-rows
	if err == nil && !approval.Step.Valid() {
		approval = KeptApproval{}
	}
	return decisions, approval, nil
}

func parkedDecisions(ctx context.Context, tx pgx.Tx, tree string, nameable bool) ([]ParkedDecision, error) {
	rows, err := tx.Query(ctx, `select kept.issue, kept.ref, kept.decision, kept.actor, kept.at,
		coalesce(kept.seq, 0), kept.artifact, coalesce(kept.version, 0), coalesce(kept.claimed_by, 0),
		coalesce(kept.held_by_claim, ''), coalesce(kept.held_by_delivery, '')
		from parked_decisions kept join issues owner on owner.key = kept.issue
		where owner.tree = $1 and (not $2 or (`+string(keptNameable)+`)) order by kept.at desc, kept.ref`, tree, nameable)
	if err != nil {
		return nil, fmt.Errorf("read the decisions owed to %s: %w", tree, err)
	}
	defer rows.Close()
	var decisions []ParkedDecision
	for rows.Next() {
		var decision ParkedDecision
		if err := rows.Scan(&decision.Issue, &decision.Ref, &decision.Decision, &decision.Actor,
			&decision.At, &decision.Seq, &decision.Artifact, &decision.Version, &decision.ClaimedBy,
			&decision.HeldBy.Claim, &decision.HeldBy.Delivery); err != nil {
			return nil, fmt.Errorf("scan a decision owed to %s: %w", tree, err)
		}
		decisions = append(decisions, decision)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the decisions owed to %s: %w", tree, err)
	}
	return decisions, nil
}

func (s *Postgres) KeepReadmittedApproval(ctx context.Context, tx pgx.Tx, root string, approval KeptApproval) error {
	if _, err := tx.Exec(ctx, `insert into readmitted_approvals (issue, step, artifact, approved_version, latest_version)
		values ($1, $2, $3, $4, $5)
		on conflict (issue) do update set step = excluded.step, artifact = excluded.artifact,
		approved_version = excluded.approved_version, latest_version = excluded.latest_version,
		claimed_by = null, held_by_claim = null, held_by_delivery = null`,
		root, string(approval.Step), approval.Artifact, approval.Approved, approval.Latest); err != nil {
		return fmt.Errorf("keep the approval of %s's %s step at version %d below version %d: %w",
			root, approval.Step, approval.Approved, approval.Latest, err)
	}
	return nil
}

func (s *Postgres) OweApprovalAgain(ctx context.Context, tx pgx.Tx, root string, approval KeptApproval) error {
	if _, err := tx.Exec(ctx, `insert into readmitted_approvals (issue, step, artifact, approved_version, latest_version)
		values ($1, $2, $3, $4, $5)
		on conflict (issue) do nothing`,
		root, string(approval.Step.OrSpec()), approval.Artifact, approval.Approved, approval.Latest); err != nil {
		return fmt.Errorf("owe the approval of %s's %s step at version %d again: %w", root, approval.Step.OrSpec(), approval.Approved, err)
	}
	return nil
}

func (s *Postgres) DropReadmittedApprovalOf(ctx context.Context, tx pgx.Tx, root string, steps []DesignStep) error {
	if _, err := tx.Exec(ctx, "delete from readmitted_approvals where issue = $1 and coalesce(nullif(step, ''), $2) = any($3::text[])",
		root, string(DesignStepSpec), steps); err != nil {
		return fmt.Errorf("drop the approval kept for %s of the steps %v: %w", root, steps, err)
	}
	return nil
}

func (s *Postgres) DropReadmittedApproval(ctx context.Context, tx pgx.Tx, root string) error {
	if _, err := tx.Exec(ctx, "delete from readmitted_approvals where issue = $1", root); err != nil {
		return fmt.Errorf("drop the approval kept for %s: %w", root, err)
	}
	return nil
}

func (s *Postgres) ReadmittedApproval(ctx context.Context, tx pgx.Tx, root string) (approved, latest int, err error) {
	err = tx.QueryRow(ctx, "select approved_version, latest_version from readmitted_approvals where issue = $1", root).Scan(&approved, &latest)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, 0, nil
	}
	if err != nil {
		return 0, 0, fmt.Errorf("read the approval kept for %s: %w", root, err)
	}
	return approved, latest, nil
}

func keptMarks(kept KeptDecisions) ([]string, []time.Time) {
	refs := make([]string, 0, len(kept.Decisions))
	at := make([]time.Time, 0, len(kept.Decisions))
	for _, named := range kept.Decisions {
		refs = append(refs, named.Ref)
		at = append(at, named.At)
	}
	return refs, at
}

func (s *Postgres) ClaimKeptDecisions(ctx context.Context, tx pgx.Tx, tree string, kept KeptDecisions, row int64) error {
	if len(kept.Decisions) > 0 {
		refs, at := keptMarks(kept)
		claimed, err := tx.Exec(ctx, `update parked_decisions kept set claimed_by = $4, held_by_claim = null, held_by_delivery = null
			from unnest($2::text[], $3::timestamptz[]) as named (ref, at), issues owner
			where owner.key = kept.issue and owner.tree = $1 and kept.ref = named.ref
			and kept.at = named.at and `+string(keptNameable), tree, refs, at, row)
		if err != nil {
			return fmt.Errorf("claim the decisions named to %s for outbox row %d: %w", tree, row, err)
		}
		if claimed.RowsAffected() != int64(len(kept.Decisions)) {
			return fmt.Errorf("outbox row %d names %d decisions owed to %s and could claim %d: a row names only what it claims",
				row, len(kept.Decisions), tree, claimed.RowsAffected())
		}
	}
	if kept.Approved > 0 {
		claimed, err := tx.Exec(ctx, `update readmitted_approvals set claimed_by = $4, held_by_claim = null, held_by_delivery = null
			from issues owner
			where owner.key = readmitted_approvals.issue and readmitted_approvals.issue = $1
			and approved_version = $2 and latest_version = $3 and `+string(approvalNameable),
			tree, kept.Approved, kept.Latest, row)
		if err != nil {
			return fmt.Errorf("claim the approval named to %s for outbox row %d: %w", tree, row, err)
		}
		if claimed.RowsAffected() != 1 {
			return fmt.Errorf("outbox row %d names the approval kept for %s and could not claim it: a row names only what it claims", row, tree)
		}
	}
	return nil
}

func (s *Postgres) ReleaseKeptClaims(ctx context.Context, tx pgx.Tx, row int64) ([]string, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	trees, err := releasedTrees(ctx, tx, `with decisions as (
		update parked_decisions set claimed_by = null where claimed_by = $1 returning issue
	), approvals as (
		update readmitted_approvals set claimed_by = null where claimed_by = $1 returning issue
	), released as (
		select issue from decisions union all select issue from approvals
	)`, row)
	if err != nil {
		return nil, fmt.Errorf("release the claims of outbox row %d: %w", row, err)
	}
	return trees, nil
}

// ReleaseNoticeClaims releases what outbox row source of issue, or a copy of it that an earlier
// release queued, claims of named. A claim of any other row stands.
func (s *Postgres) ReleaseNoticeClaims(ctx context.Context, tx pgx.Tx, issue string, source int64, named KeptDecisions) error {
	if err := treelock.ProjectRead(ctx); err != nil {
		return err
	}
	refs, _ := keptMarks(named)
	if _, err := tx.Exec(ctx, `select 1 from parked_decisions where ref = any($1::text[]) order by issue, ref for update`, refs); err != nil {
		return fmt.Errorf("lock the decisions that the notice of outbox row %d names: %w", source, err)
	}
	if _, err := tx.Exec(ctx, `select 1 from readmitted_approvals where issue = $1 for update`, issue); err != nil {
		return fmt.Errorf("lock the approval that the notice of outbox row %d names: %w", source, err)
	}
	for _, table := range []string{"parked_decisions", "readmitted_approvals"} {
		if _, err := tx.Exec(ctx, `update `+table+` set claimed_by = null where claimed_by in (select id from outbox
			where kind = $1 and issue = $2 and coalesce((payload->>'resend_of')::bigint, id) = $3)`,
			string(OutboxKindNotice), issue, source); err != nil {
			return fmt.Errorf("release the claims of the notice of outbox row %d and its copies: %w", source, err)
		}
	}
	return nil
}

func (s *Postgres) ReleaseHeldDecisions(ctx context.Context, tx pgx.Tx, token claim.Token, delivery string,
	marks []DecisionMark) ([]string, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	if len(marks) == 0 {
		return nil, nil
	}
	refs := make([]string, 0, len(marks))
	for _, mark := range marks {
		refs = append(refs, mark.Ref)
	}
	trees, err := releasedTrees(ctx, tx, `with released as (
		update parked_decisions set held_by_claim = null, held_by_delivery = null
		where held_by_claim = $1 and held_by_delivery = $3 and ref = any($2::text[]) returning issue
	)`, string(token), refs, delivery)
	if err != nil {
		return nil, fmt.Errorf("release what the task %s held for %s names of another tree: %w", delivery, token, err)
	}
	return trees, nil
}

func (s *Postgres) ReleaseHeldApproval(ctx context.Context, tx pgx.Tx, token claim.Token, delivery, tree string,
	approval KeptApproval) error {
	if _, err := tx.Exec(ctx, `update readmitted_approvals set held_by_claim = null, held_by_delivery = null
		where issue = $1 and approved_version = $2 and latest_version = $3 and held_by_claim = $4 and held_by_delivery = $5`,
		tree, approval.Approved, approval.Latest, string(token), delivery); err != nil {
		return fmt.Errorf("release the approval of %s the task %s held for %s names: %w", tree, delivery, token, err)
	}
	return nil
}

func (s *Postgres) HeldKeptRefs(ctx context.Context, tx pgx.Tx, token claim.Token, delivery string) ([]string, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `select ref from parked_decisions where held_by_claim = $1 and held_by_delivery = $2`,
		string(token), delivery)
	if err != nil {
		return nil, fmt.Errorf("read what the delivery %s on %s holds: %w", delivery, token, err)
	}
	defer rows.Close()
	var refs []string
	for rows.Next() {
		var ref string
		if err := rows.Scan(&ref); err != nil {
			return nil, fmt.Errorf("scan what the delivery %s on %s holds: %w", delivery, token, err)
		}
		refs = append(refs, ref)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read what the delivery %s on %s holds: %w", delivery, token, err)
	}
	return refs, nil
}

func releasedTrees(ctx context.Context, tx pgx.Tx, release string, args ...any) ([]string, error) {
	rows, err := tx.Query(ctx, release+`
		select distinct owner.tree from issues owner
		where owner.key in (select issue from released) order by owner.tree`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var trees []string
	for rows.Next() {
		var tree string
		if err := rows.Scan(&tree); err != nil {
			return nil, err
		}
		trees = append(trees, tree)
	}
	return trees, rows.Err()
}

// ForgetKeptDecisions deletes what outbox row named to tree and answers what it deleted. A decision
// whose issue has left tree, or that another row claims, is not deleted.
func (s *Postgres) ForgetKeptDecisions(ctx context.Context, tx pgx.Tx, tree string, kept KeptDecisions, row int64) (KeptDecisions, error) {
	var forgotten KeptDecisions
	if len(kept.Decisions) > 0 {
		refs, at := keptMarks(kept)
		rows, err := tx.Query(ctx, `delete from parked_decisions kept
			using unnest($2::text[], $3::timestamptz[]) as named (ref, at), issues owner
			where owner.key = kept.issue and owner.tree = $1 and kept.ref = named.ref
			and kept.at = named.at and (kept.claimed_by = $4 or kept.claimed_by is null)
			returning kept.issue, kept.ref`,
			tree, refs, at, row)
		if err != nil {
			return KeptDecisions{}, fmt.Errorf("tell the decisions named to %s: %w", tree, err)
		}
		deleted, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct{ Issue, Ref string }])
		if err != nil {
			return KeptDecisions{}, fmt.Errorf("tell the decisions named to %s: %w", tree, err)
		}
		for _, mark := range kept.Decisions {
			if slices.Contains(deleted, struct{ Issue, Ref string }{mark.Issue, mark.Ref}) {
				forgotten.Decisions = append(forgotten.Decisions, mark)
			}
		}
		if _, err := tx.Exec(ctx, `update parked_decisions kept set claimed_by = null
			from unnest($2::text[], $3::timestamptz[]) as named (ref, at), issues owner
			where owner.key = kept.issue and owner.tree <> $1 and kept.ref = named.ref
			and kept.at = named.at and kept.claimed_by = $4`, tree, refs, at, row); err != nil {
			return KeptDecisions{}, fmt.Errorf("leave the decisions named to %s that its tree no longer owes: %w", tree, err)
		}
	}
	if kept.Approved > 0 {
		deleted, err := tx.Exec(ctx, `delete from readmitted_approvals using issues owner
			where owner.key = readmitted_approvals.issue and owner.tree = $1 and readmitted_approvals.issue = $1
			and approved_version = $2 and latest_version = $3 and (claimed_by = $4 or claimed_by is null)
			and coalesce(nullif(step, ''), 'spec') = $5 and ($6 = '' or readmitted_approvals.artifact = $6)`,
			tree, kept.Approved, kept.Latest, row, string(kept.Step.OrSpec()), kept.Artifact)
		if err != nil {
			return KeptDecisions{}, fmt.Errorf("tell the approval named to %s: %w", tree, err)
		}
		if deleted.RowsAffected() > 0 {
			forgotten.KeptApproval = kept.KeptApproval
		}
	}
	return forgotten, nil
}

// ForgetClaimedApproval deletes the approval kept for root while outbox row claims it, and answers whether
// it did. An admission that keeps the approval for a new run clears the claim.
func (s *Postgres) ForgetClaimedApproval(ctx context.Context, tx pgx.Tx, root string, approval KeptApproval, row int64) (bool, error) {
	deleted, err := tx.Exec(ctx, `delete from readmitted_approvals
		where issue = $1 and approved_version = $2 and latest_version = $3 and claimed_by = $4`,
		root, approval.Approved, approval.Latest, row)
	if err != nil {
		return false, fmt.Errorf("tell the approval that outbox row %d claims for %s: %w", row, root, err)
	}
	return deleted.RowsAffected() > 0, nil
}
