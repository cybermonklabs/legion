package record

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

func (s *Postgres) DesignOpenings(ctx context.Context, tx pgx.Tx, keys []string) (map[string]bool, error) {
	result := make(map[string]bool, len(keys))
	if len(keys) == 0 {
		return result, nil
	}
	rows, err := tx.Query(ctx, `select issue from design_openings where issue = any($1)`, keys)
	if err != nil {
		return nil, fmt.Errorf("read design openings: %w", err)
	}
	var key string
	if _, err := pgx.ForEachRow(rows, []any{&key}, func() error {
		result[key] = true
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read design openings: %w", err)
	}
	return result, nil
}

func (s *Postgres) MarkDesignOpen(ctx context.Context, tx pgx.Tx, issue Issue) (bool, error) {
	result, err := tx.Exec(ctx, `insert into design_openings (issue) select key from issues where key = $1 and generation = $2
		on conflict do nothing`, issue.Key, issue.Generation)
	if err != nil {
		return false, fmt.Errorf("mark the design open for %s: %w", issue.Key, err)
	}
	return result.RowsAffected() == 1, nil
}

// A mark on the same version can order reviews without turning a re-approval into new design news.
func (s *Postgres) RecordDesignApproval(ctx context.Context, tx pgx.Tx, key, document string, step DesignStep, version int, mark EventMark) (bool, error) {
	var inserted bool
	err := tx.QueryRow(ctx, `insert into design_approvals (issue, document, step, version, approval_seq, approval_at)
		values ($1, $2, $3, $4, $5, $6)
		on conflict (issue, document, version) do update
		set approval_seq = excluded.approval_seq, approval_at = excluded.approval_at
		where design_approvals.step = excluded.step and (`+newerApprovalMark+`)
		returning xmax = 0`, key, document, step, version, mark.Seq, approvalTime(mark)).Scan(&inserted)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("record approval of %s version %d of %s: %w", step, version, key, err)
	}
	return inserted, nil
}

// The event sequence is authoritative; receipt times can invert commit order.
const newerApprovalMark = `case
	when excluded.approval_seq > 0 or design_approvals.approval_seq > 0
		then excluded.approval_seq > design_approvals.approval_seq
	else excluded.approval_at is not null
		and (design_approvals.approval_at is null or excluded.approval_at > design_approvals.approval_at)
end`

func approvalTime(mark EventMark) pgtype.Timestamptz {
	return pgtype.Timestamptz{Time: mark.At, Valid: !mark.At.IsZero()}
}

type DesignVerdictUpdate struct {
	ApprovalStands bool
	BecameApproved bool
}

const upsertDesignVerdict = `insert into design_review_verdicts as held (issue, document, step, version, approved, review_seq, review_at)
	values ($1, $2, $3, $4, $5, $6, $7)
	on conflict (issue, document, version) do update
	set approved = excluded.approved, review_seq = excluded.review_seq, review_at = excluded.review_at
	where held.step = excluded.step and (excluded.review_seq > held.review_seq or (
		excluded.review_seq = 0 and held.review_seq = 0 and excluded.review_at is not null
		and (held.review_at is null or excluded.review_at > held.review_at)
	))`

// The CTE's table reads see the verdict before the write; RETURNING sees what it wrote.
const applyApprovedDesignVerdict = `with written as (` + upsertDesignVerdict + ` returning approved),
	prior as (
		select exists (select 1 from (` + standingDesignApprovals + `) standing
			where issue = $1 and document = $2 and step = $3 and version = $4) as approved
	)
	select coalesce((select approved from written), prior.approved),
		not prior.approved and exists (select 1 from written)
	from prior`

// A snapshot's issue sequence fences its verdicts; it is not an approval event mark.
func RecordDesignVerdicts(ctx context.Context, tx pgx.Tx, key, document string, step DesignStep, seq int64, verdicts []dispatch.DesignReviewVerdict, approvalVersion int) (DesignVerdictUpdate, error) {
	var update DesignVerdictUpdate
	if len(verdicts) == 0 && approvalVersion <= 0 {
		return update, nil
	}
	var batch pgx.Batch
	var readApproval bool
	for _, verdict := range verdicts {
		query := upsertDesignVerdict
		if verdict.Approved {
			query = applyApprovedDesignVerdict
		}
		queued := batch.Queue(query, key, document, step, verdict.Version, verdict.Approved, seq,
			pgtype.Timestamptz{Time: verdict.At, Valid: !verdict.At.IsZero()})
		if verdict.Approved {
			selected := verdict.Version == approvalVersion
			readApproval = readApproval || selected
			queued.QueryRow(func(row pgx.Row) error {
				var stands, becameApproved bool
				if err := row.Scan(&stands, &becameApproved); err != nil {
					return err
				}
				if selected {
					update.ApprovalStands = stands
				}
				update.BecameApproved = update.BecameApproved || becameApproved
				return nil
			})
		}
	}
	if approvalVersion > 0 && !readApproval {
		batch.Queue(`select not exists (select 1 from design_review_verdicts
			where issue = $1 and document = $2 and step = $3 and version = $4 and not approved)`,
			key, document, step, approvalVersion).QueryRow(func(row pgx.Row) error {
			return row.Scan(&update.ApprovalStands)
		})
	}
	if err := tx.SendBatch(ctx, &batch).Close(); err != nil {
		return DesignVerdictUpdate{}, fmt.Errorf("record review verdicts of %s for %s: %w", document, key, err)
	}
	return update, nil
}

func (s *Postgres) SupersedingDesignApproval(ctx context.Context, tx pgx.Tx, key, document string, step DesignStep, version int, mark EventMark) (int, error) {
	if document == "" || version <= 0 {
		return 0, nil
	}
	var approved int
	err := tx.QueryRow(ctx, `select coalesce(max(version), 0) from design_approvals
		where issue = $1 and document = $2 and step = $3 and (version > $4 or (version = $4 and case
			when approval_seq > 0 and $5::bigint > 0 then approval_seq >= $5
			else approval_at >= $6
		end))`, key, document, step, version, mark.Seq, approvalTime(mark)).Scan(&approved)
	if err != nil {
		return 0, fmt.Errorf("read approval superseding %s version %d of %s: %w", step, version, key, err)
	}
	return approved, nil
}

const standingDesignApprovals = `
	select issue, step, document, version from design_review_verdicts where approved
	union all
	select a.issue, a.step, a.document, a.version from design_approvals a
	where not exists (
		select 1 from design_review_verdicts v
		where (v.issue, v.document, v.version) = (a.issue, a.document, a.version) and v.step = a.step
	)`

// Dispatch does not replace the primary document. Only reviews of that document are recorded as spec.
const standingSpecApprovalRows = ` from (` + standingDesignApprovals + `) approvals where step = 'spec'`

func (s *Postgres) StandingSpecApproval(ctx context.Context, tx pgx.Tx, issue string) (int, bool, error) {
	var version int
	err := tx.QueryRow(ctx, `select coalesce(max(version), 0)`+standingSpecApprovalRows+` and issue = $1`, issue).Scan(&version)
	if err != nil {
		return 0, false, fmt.Errorf("read standing spec approval of %s: %w", issue, err)
	}
	return version, version > 0, nil
}

func (s *Postgres) StandingSpecApprovals(ctx context.Context, tx pgx.Tx, project string) (map[string]int, error) {
	rows, err := tx.Query(ctx, `select issue, max(version)`+standingSpecApprovalRows+`
		and issue in (select key from issues where project = $1)
		group by issue`, project)
	if err != nil {
		return nil, fmt.Errorf("read standing spec approvals of %s: %w", project, err)
	}
	approvals := make(map[string]int)
	var issue string
	var version int
	if _, err := pgx.ForEachRow(rows, []any{&issue, &version}, func() error {
		approvals[issue] = version
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read standing spec approvals of %s: %w", project, err)
	}
	return approvals, nil
}

func (s *Postgres) DesignApproved(ctx context.Context, tx pgx.Tx, key, spec, verification string) (specApproved, verificationApproved bool, err error) {
	err = tx.QueryRow(ctx, `with standing as (
		select step, document from (`+standingDesignApprovals+`) approvals
		where issue = $1 and document in ($2, $3)
	)
	select exists (select 1 from standing where step = 'spec' and document = $2),
		exists (select 1 from standing where step = 'criteria' and document = $3)`, key, spec, verification).Scan(&specApproved, &verificationApproved)
	if err != nil {
		return false, false, fmt.Errorf("read design approval for %s: %w", key, err)
	}
	return specApproved, verificationApproved, nil
}

func (s *Postgres) TakeDesignOpeningBackfill(ctx context.Context, tx pgx.Tx, project string) (bool, error) {
	result, err := tx.Exec(ctx, `delete from design_opening_backfills where project = $1`, project)
	if err != nil {
		return false, fmt.Errorf("read design opening backfill for %s: %w", project, err)
	}
	return result.RowsAffected() == 1, nil
}

func (s *Postgres) DesignOpeningBackfillIssues(ctx context.Context, tx pgx.Tx, project string) ([]Issue, error) {
	return queryIssues(ctx, tx, "select "+string(issueColumns)+" from issues where project = $1 and work_start is not null order by key", project)
}

// ImportLegacyDesignApprovals reads the old approval through its own normalizer:
// a direct review from an earlier release can supersede a retained basis.
func ImportLegacyDesignApprovals(ctx context.Context, tx pgx.Tx, project string) (map[string]map[DesignStep]DesignGate, error) {
	gates, err := gatesWhere(ctx, tx, "issue in (select key from issues where project = $1)", project, "of project "+project)
	if err != nil {
		return nil, err
	}
	byIssue := make(map[string]map[DesignStep]DesignGate)
	var batch pgx.Batch
	for _, gate := range gates {
		if byIssue[gate.Issue] == nil {
			byIssue[gate.Issue] = make(map[DesignStep]DesignGate)
		}
		byIssue[gate.Issue][gate.Step] = gate
		if approval := gate.ApprovedByPerson(); !gate.Carried && gate.ArtifactID != "" && approval != nil && approval.Version > 0 {
			batch.Queue(`insert into design_approvals (issue, document, step, version, approval_seq, approval_at, legacy_news_key)
				values ($1, $2, $3, $4, $5, $6, true)
				on conflict (issue, document, version) do update set legacy_news_key = true,
					approval_seq = case when `+newerApprovalMark+` then excluded.approval_seq else design_approvals.approval_seq end,
					approval_at = case when `+newerApprovalMark+` then excluded.approval_at else design_approvals.approval_at end
				where design_approvals.step = excluded.step`,
				gate.Issue, gate.ArtifactID, gate.Step, approval.Version, approval.Mark.Seq, approvalTime(approval.Mark))
		}
	}
	if batch.Len() != 0 {
		if err := tx.SendBatch(ctx, &batch).Close(); err != nil {
			return nil, fmt.Errorf("import legacy approvals of %s: %w", project, err)
		}
	}
	return byIssue, nil
}
