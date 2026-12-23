package record

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// RunPermit is the permission for one generation of an issue to continue its work.
// A force grant always names the credential's owner and names a session only when
// the credential proved one. An admission grant names neither. Slot releases do
// not change this permission.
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
		if permit.Owner == "" {
			return false, fmt.Errorf("grant run permission for %s: force requires the credential owner", issue)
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
	noteIssueRecordRowsWritten(ctx, tag, issue)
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
	noteIssueRecordRowsWritten(ctx, tag, issue)
	return nil
}

// clearRunPermits ends the permissions a generation clear leaves behind. A whole
// tree's rerun ends its members' permissions even where their own generation stays.
func (s *Postgres) clearRunPermits(ctx context.Context, tx pgx.Tx, by clearIssueBy, key string) error {
	rows, err := tx.Query(ctx, `update issues set run_permit_generation = null, run_permit_granted_at = null,
		run_permit_source = null, run_permit_owner = null, run_permit_session = null
		where `+string(by)+` = $1 and run_permit_generation is not null returning key`, key)
	if err != nil {
		return fmt.Errorf("clear run permissions for %s: %w", key, err)
	}
	cleared, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("clear run permissions for %s: %w", key, err)
	}
	noteIssueRecordWrite(ctx, cleared...)
	return nil
}

// CutOverRunPermits takes project's one run permit cutover. A project's first admission pass on
// a release that keeps run permits calls it before the pass reads any record: where the project
// has no run_permit_cutovers row it writes one, at at, and grants admission permission, at the
// current generation, to each of the project's runs in the workflow that an earlier release left
// in flight and that holds no permission of that generation, by the rule the migration
// 20261208082032_run_permit grants its permits by: a run holding a slot row, a run whose row that
// release took back for a wait (Issue.ReleasedForWaitAt), and a run standing in any phase past its
// first start, which is every phase but admitted and held, and held from such a phase. An earlier
// release kept no row in some of those phases (awaiting_children, verifying, and past the review
// without a live binding) and none for work that came back and waits for one, so the phase is the
// only sign of the start such a run left. A hand-over root's carried phase alone proves no run
// in flight in its unopened tree (Issue.HandedOverFrom); a slot or wait-release mark still qualifies.
// Nor does phase alone qualify a carried member of a re-admitted tree that still owes its
// members and has not been promoted: its phase belongs to the run the re-admission ended.
// The root's slot, wait-release mark or standing past admitted distinguishes
// an earlier release's completed promotion, as admit's promotedByEarlierRelease reads it.
// No issue of a tree whose root is out of the workflow (OutOfWorkflowStatuses) with no linger left
// to run at at (Lingering), such as a parked tree, qualifies by any of these signs: such a tree runs
// nothing, and its return needs admission. A tree still in its linger keeps its runs in flight.
// The grant time is the slot's grant, else the release for the wait, else at. It answers the
// issues it granted, in key order, and true; with the project's row already written it changes
// nothing and answers false.
//
// The row is what makes the cutover once per project rather than a reading of every boot: a
// run's phase alone never grants it permission afterwards, so a new generation that owes its
// first start still waits for its first admission. The cutover is per project, and the
// migration's way back deletes the project's row with its permissions, so each of these takes
// the runs in flight into the rule at the project's next pass: a later project's upgrade over a
// shared database, whose old daemon kept starting runs after the migration granted the others,
// and a roll forward after a rollback, which finds the migration's version already recorded.
func (s *Postgres) CutOverRunPermits(ctx context.Context, tx pgx.Tx, project string, at time.Time) ([]string, bool, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, false, err
	}
	tag, err := tx.Exec(ctx, `insert into run_permit_cutovers (project, cut_over_at) values ($1, $2)
		on conflict (project) do nothing`, project, at)
	if err != nil {
		return nil, false, fmt.Errorf("take the run permit cutover of %s: %w", project, err)
	}
	if tag.RowsAffected() == 0 {
		return nil, false, nil
	}
	rows, err := tx.Query(ctx, `with granted as (
		update issues i set run_permit_generation = i.generation,
			run_permit_granted_at = coalesce((select admitted_at from slots where slots.issue = i.key), i.released_for_wait_at, $2),
			run_permit_source = 'admission', run_permit_owner = null, run_permit_session = null
		where i.project = $1 and i.phase <> $3 and not (i.status = any($4))
			and i.run_permit_generation is distinct from i.generation
			and not exists (select 1 from issues root where root.key = i.tree and root.status = any($4)
				and (root.linger_until is null or root.linger_until <= $2))
			and (exists (select 1 from slots where slots.issue = i.key) or i.released_for_wait_at is not null
				or (i.handed_over_from = '' and (not (i.phase = any($5))
					or (i.phase = $6 and i.held_from is not null and not (i.held_from = any($7))))
					and not exists (select 1 from issues root where root.key = i.tree and root.members_owed
						and root.released_for_wait_at is null
						and not exists (select 1 from slots where slots.issue = root.key)
						and (root.handed_over_from <> '' or root.phase = $8
							or (root.phase = $6 and root.held_from = $8)))))
		returning i.key
	)
	select key from granted order by key`, project, at, string(phase.Done), OutOfWorkflowStatuses,
		[]string{string(phase.Admitted), string(phase.Held)}, string(phase.Held), []string{string(phase.Admitted), string(phase.Done)},
		string(phase.Admitted))
	if err != nil {
		return nil, false, fmt.Errorf("grant the run permits of %s's runs in flight: %w", project, err)
	}
	granted, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, false, fmt.Errorf("grant the run permits of %s's runs in flight: %w", project, err)
	}
	noteIssueRecordWrite(ctx, granted...)
	return granted, true, nil
}
