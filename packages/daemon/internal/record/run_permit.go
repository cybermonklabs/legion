package record

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

// RunPermit is the permission for one generation of an issue to continue its work.
// A force grant names the credential's owner and the session that requested it;
// an admission grant names neither. Slot releases do not change this permission.
type RunPermit struct {
	Generation uint64
	GrantedAt  time.Time
	Source     RunPermitSource
	Owner      string
	Session    string
}

// RunPermitSource says how a run first received permission to work.
type RunPermitSource string

const (
	RunPermitAdmission RunPermitSource = "admission"
	RunPermitForce     RunPermitSource = "force"
)

// Continues says whether the issue holds permission for its current generation
// and remains in the workflow. A wait, idle release or process restart ends none.
func Continues(issue Issue) bool {
	return issue.RunPermit != nil && issue.RunPermit.Generation == issue.Generation && InWorkflow(issue)
}

// GrantRunPermit grants permission only to the named generation while it remains
// in the workflow. It returns whether it wrote a grant. An existing permit of that
// generation is kept whole, including its first grant time and force attribution.
func (s *Postgres) GrantRunPermit(ctx context.Context, tx pgx.Tx, issue string, permit RunPermit) (bool, error) {
	if permit.Generation > maxInt64 {
		return false, fmt.Errorf("grant run permission for %s: generation %d does not fit a bigint", issue, permit.Generation)
	}
	if permit.GrantedAt.IsZero() {
		return false, fmt.Errorf("grant run permission for %s: the grant time is required", issue)
	}
	switch permit.Source {
	case RunPermitAdmission:
		if permit.Owner != "" || permit.Session != "" {
			return false, fmt.Errorf("grant run permission for %s: admission names no credential owner or session", issue)
		}
	case RunPermitForce:
		if permit.Owner == "" || permit.Session == "" {
			return false, fmt.Errorf("grant run permission for %s: force requires the credential owner and session", issue)
		}
	default:
		return false, fmt.Errorf("grant run permission for %s: unknown source %q", issue, permit.Source)
	}
	tag, err := tx.Exec(ctx, `update issues set run_permit_generation = generation,
		run_permit_granted_at = $3, run_permit_source = $4,
		run_permit_owner = nullif($5::text, ''), run_permit_session = nullif($6::text, '')
		where key = $1 and generation = $2 and phase <> $7 and not (status = any($8))
			and run_permit_generation is distinct from generation`,
		issue, int64(permit.Generation), permit.GrantedAt, string(permit.Source), permit.Owner, permit.Session,
		string(phase.Done), OutOfWorkflowStatuses)
	if err != nil {
		return false, fmt.Errorf("grant run permission for %s: %w", issue, err)
	}
	noteRowsWritten(ctx, tag)
	return tag.RowsAffected() != 0, nil
}

// ClearRunPermit ends only generation's permission, so a late clear cannot end a
// later run. PutIssue never takes grant state from the copy it is handed.
func (s *Postgres) ClearRunPermit(ctx context.Context, tx pgx.Tx, issue string, generation uint64) error {
	if generation > maxInt64 {
		return fmt.Errorf("clear run permission for %s: generation %d does not fit a bigint", issue, generation)
	}
	tag, err := tx.Exec(ctx, `update issues set run_permit_generation = null, run_permit_granted_at = null,
		run_permit_source = null, run_permit_owner = null, run_permit_session = null
		where key = $1 and run_permit_generation = $2`, issue, int64(generation))
	if err != nil {
		return fmt.Errorf("clear run permission for %s: %w", issue, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

// clearRunPermits ends the permissions a generation clear leaves behind. A whole
// tree's rerun ends its members' permissions even where their own generation stays.
func (s *Postgres) clearRunPermits(ctx context.Context, tx pgx.Tx, by clearIssueBy, key string) error {
	tag, err := tx.Exec(ctx, `update issues set run_permit_generation = null, run_permit_granted_at = null,
		run_permit_source = null, run_permit_owner = null, run_permit_session = null
		where `+string(by)+` = $1 and run_permit_generation is not null`, key)
	if err != nil {
		return fmt.Errorf("clear run permissions for %s: %w", key, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}
