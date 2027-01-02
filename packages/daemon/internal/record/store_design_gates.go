package record

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/stateevent"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelock"
)

const gateColumns = `issue, step, artifact_id, latest_version, approved_version, approved_seq, approved_at, told_changes_version, told_changes_reason, told_changes_seq, told_changes_at, ever_opened,
	coalesce(basis_issue, ''), coalesce(basis_artifact_id, ''), coalesce(basis_version, 0), basis_approved_seq, basis_approved_at, coalesce(basis_approver, ''),
	nullif(basis_serves, '{}'), coalesce(basis_reason, ''), coalesce(basis_session, ''), basis_registered_at, coalesce(basis_pending_ask, ''),
	kept_person_version, kept_person_seq, kept_person_at, nullif(rests_on, '{}'), basis_moves,
	latest_digest_version, approval_current, coalesce(latest_digest, ''), latest_digest_seq, latest_digest_at, coalesce(approved_digest, ''),
	told_open, coalesce(basis_root_version, 0), carried`

func scanGate(row scanner, extra ...any) (DesignGate, error) {
	var gate DesignGate
	var approvedSeq, toldSeq, basisSeq, keptSeq, digestSeq *int64
	var approvedAt, toldAt, basisAt, registeredAt, keptAt, digestAt *time.Time
	var keptVersion, digestVersion *int
	var current, toldOpen *bool
	var step, pendingAsk, digest string
	var basis GateBasis
	if err := row.Scan(append([]any{&gate.Issue, &step, &gate.ArtifactID, &gate.LatestVersion, &gate.ApprovedVersion, &approvedSeq, &approvedAt,
		&gate.ToldChangesVersion, &gate.ToldChangesReason, &toldSeq, &toldAt, &gate.EverOpened,
		&basis.Issue, &basis.ArtifactID, &basis.Version, &basisSeq, &basisAt, &basis.Approver,
		&basis.Serves, &basis.Reason, &basis.Session, &registeredAt, &pendingAsk,
		&keptVersion, &keptSeq, &keptAt, &gate.RestsOn, &gate.BasisMoves,
		&digestVersion, &current, &digest, &digestSeq, &digestAt, &gate.ApprovedDigest,
		&toldOpen, &basis.RootVersion, &gate.Carried}, extra...)...); err != nil {
		return DesignGate{}, err
	}
	gate.Step = DesignStep(step)
	if gate.ApprovedVersion != nil {
		gate.ApprovedMark = scannedMark(approvedSeq, approvedAt)
	} else {
		gate.ApprovedDigest = ""
	}
	if gate.ToldChangesVersion != nil {
		gate.ToldChangesMark = scannedMark(toldSeq, toldAt)
	} else {
		gate.ToldChangesReason = ""
	}
	if basis.ArtifactID != "" {
		if registeredAt != nil {
			basis.RegisteredAt = registeredAt.UTC()
		}
		if pendingAsk != "" {
			basis.Approver, basis.Pending = "", &PendingBasis{Ask: pendingAsk}
		} else {
			basis.Approval = scannedMark(basisSeq, basisAt)
		}
		gate.Basis = &basis
	}
	if gate.OnBasis() && keptVersion != nil {
		gate.KeptPerson = &PersonApproval{Version: *keptVersion, Mark: scannedMark(keptSeq, keptAt)}
	}
	if digestVersion != nil && current != nil {
		gate.Verdict = &GateVerdict{Version: *digestVersion, Current: *current, Digest: digest, Mark: scannedMark(digestSeq, digestAt)}
		gate.ToldOpen = toldOpen
	}
	return basisAsWritten(gate), nil
}

func (s *Postgres) GatesOf(ctx context.Context, tx pgx.Tx, issue string) (map[DesignStep]DesignGate, error) {
	rows, err := tx.Query(ctx, `select `+gateColumns+` from design_gates where issue = $1 order by step`, issue)
	if err != nil {
		return nil, fmt.Errorf("read design gates for %s: %w", issue, err)
	}
	defer rows.Close()
	gates := map[DesignStep]DesignGate{}
	for rows.Next() {
		gate, err := scanGate(rows)
		if err != nil {
			return nil, fmt.Errorf("read design gates for %s: %w", issue, err)
		}
		// kept for one release: design-gate-rows
		if !gate.Step.Valid() {
			continue
		}
		gates[gate.Step] = gate
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read design gates for %s: %w", issue, err)
	}
	return gates, nil
}

func (s *Postgres) Gates(ctx context.Context, tx pgx.Tx, issues []string) (map[string]map[DesignStep]DesignGate, error) {
	gates := make(map[string]map[DesignStep]DesignGate, len(issues))
	if len(issues) == 0 {
		return gates, nil
	}
	rows, err := tx.Query(ctx, `select `+gateColumns+` from design_gates where issue = any($1) order by issue, step`, issues)
	if err != nil {
		return nil, fmt.Errorf("read the design gates of %d issues: %w", len(issues), err)
	}
	defer rows.Close()
	for rows.Next() {
		gate, err := scanGate(rows)
		if err != nil {
			return nil, fmt.Errorf("read the design gates of %d issues: %w", len(issues), err)
		}
		// kept for one release: design-gate-rows
		if !gate.Step.Valid() {
			continue
		}
		if gates[gate.Issue] == nil {
			gates[gate.Issue] = map[DesignStep]DesignGate{}
		}
		gates[gate.Issue][gate.Step] = gate
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the design gates of %d issues: %w", len(issues), err)
	}
	return gates, nil
}

func (s *Postgres) GatedIssues(ctx context.Context, tx pgx.Tx, project string) ([]string, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `select key from issues
		where project = $1 and dispatch_status <> 'done'
		and exists (select 1 from design_gates where design_gates.issue = issues.key)
		order by key`, project)
	if err != nil {
		return nil, fmt.Errorf("list the gated issues of project %s: %w", project, err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("list the gated issues of project %s: %w", project, err)
	}
	return keys, nil
}

func (s *Postgres) GatesForArtifact(ctx context.Context, tx pgx.Tx, artifactID string) ([]DesignGate, error) {
	return gatesWhere(ctx, tx, "artifact_id = $1", artifactID, "for artifact "+artifactID)
}

func (s *Postgres) GatesForBasisArtifact(ctx context.Context, tx pgx.Tx, artifactID string) ([]DesignGate, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	gates, err := gatesWhere(ctx, tx, "basis_artifact_id = $1", artifactID, "on the ancestor's document "+artifactID)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(gates, func(gate DesignGate) bool { return gate.Basis == nil }), nil
}

func (s *Postgres) GatesByPendingAsk(ctx context.Context, tx pgx.Tx, ask string) ([]DesignGate, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	return gatesWhere(ctx, tx, "basis_pending_ask = $1", ask, "pending on request "+ask)
}

func (s *Postgres) GatesOnBasisOfOtherProjects(ctx context.Context, tx pgx.Tx, project string) ([]DesignGate, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	gates, err := gatesWhere(ctx, tx, `basis_issue is not null and split_part(basis_issue, '-', 1) <> $1
		and issue in (select key from issues where project = $1 and dispatch_status <> 'done')`, project, "of project "+project+" on a basis of another project")
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(gates, func(gate DesignGate) bool { return gate.Basis == nil }), nil
}

func (s *Postgres) QueuedSeedSteps(ctx context.Context, tx pgx.Tx, project string) (map[SeedStep]struct{}, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `select distinct issue, kind, coalesce(nullif(payload->>'step', ''), $2) from outbox
		where kind in ('`+string(OutboxKindGateSeed)+`', '`+string(OutboxKindPendingBasisSeed)+`') and project = $1`,
		project, string(DesignStepSpec))
	if err != nil {
		return nil, fmt.Errorf("list the queued seeds of %s: %w", project, err)
	}
	defer rows.Close()
	queued := map[SeedStep]struct{}{}
	for rows.Next() {
		var seed SeedStep
		if err := rows.Scan(&seed.Issue, &seed.Kind, &seed.Step); err != nil {
			return nil, fmt.Errorf("scan a queued seed of %s: %w", project, err)
		}
		queued[seed] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list the queued seeds of %s: %w", project, err)
	}
	return queued, nil
}

func (s *Postgres) GatesRestingOn(ctx context.Context, tx pgx.Tx, ancestors ...string) ([]DesignGate, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	gates, err := gatesWhere(ctx, tx, "rests_on && $1::text[] or basis_issue = any($1)", ancestors, "resting on "+strings.Join(ancestors, ", "))
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(gates, func(gate DesignGate) bool { return !slices.ContainsFunc(ancestors, gate.RestsOnIssue) }), nil
}

func gatesWhere(ctx context.Context, tx pgx.Tx, condition string, arg any, what string) ([]DesignGate, error) {
	rows, err := tx.Query(ctx, `select `+gateColumns+` from design_gates where `+condition+` order by issue, step`, arg)
	if err != nil {
		return nil, fmt.Errorf("list design gates %s: %w", what, err)
	}
	defer rows.Close()
	var gates []DesignGate
	for rows.Next() {
		gate, err := scanGate(rows)
		if err != nil {
			return nil, fmt.Errorf("scan design gate %s: %w", what, err)
		}
		// kept for one release: design-gate-rows
		if !gate.Step.Valid() {
			continue
		}
		gates = append(gates, gate)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list design gates %s: %w", what, err)
	}
	return gates, nil
}

func (s *Postgres) PutGate(ctx context.Context, tx pgx.Tx, gate DesignGate) error {
	step := gate.Step.OrSpec()
	approvedSeq, approvedAt := markValues(gate.ApprovedMark)
	if gate.ApprovedVersion == nil {
		approvedSeq, approvedAt = nil, nil
	}
	toldSeq, toldAt := markValues(gate.ToldChangesMark)
	toldReason := gate.ToldChangesReason
	if gate.ToldChangesVersion == nil {
		toldSeq, toldAt, toldReason = nil, nil, ""
	}
	var basisIssue, basisArtifact, basisVersion, basisSeq, basisAt, basisApprover, basisReason, basisSession, registeredAt, pendingAsk, rootVersion any
	var basisServes []string
	if basis := gate.Basis; basis != nil {
		switch {
		case basis.Issue == "" || basis.ArtifactID == "" || basis.Version <= 0:
			return fmt.Errorf("put design gate for %s: a basis names its ancestor, the ancestor's document and a version of it", gate.Issue)
		case basis.RegisteredAt.IsZero():
			return fmt.Errorf("put design gate for %s: a basis names the daemon's own time of its registration", gate.Issue)
		case basis.Pending != nil && basis.Pending.Ask == "":
			return fmt.Errorf("put design gate for %s: a pending basis names the approval request it waits on", gate.Issue)
		}
		basisIssue, basisArtifact, basisVersion = basis.Issue, basis.ArtifactID, basis.Version
		basisServes, basisReason, basisSession, registeredAt = basis.Serves, basis.Reason, basis.Session, basis.RegisteredAt
		if basis.RootVersion > 0 {
			rootVersion = basis.RootVersion
		}
		if basis.Pending != nil {
			pendingAsk = basis.Pending.Ask
		} else {
			basisSeq, basisAt = markValues(basis.Approval)
			basisApprover = basis.Approver
		}
	}
	var keptVersion, keptSeq, keptAt any
	if kept := gate.KeptPerson; kept != nil && gate.OnBasis() {
		keptVersion = kept.Version
		keptSeq, keptAt = markValues(kept.Mark)
	}
	var approvedDigest any
	if gate.ApprovedVersion != nil {
		approvedDigest = nullableText(gate.ApprovedDigest)
	}
	var digestVersion, current, digest, digestSeq, digestAt, toldOpen any
	if verdict := gate.Verdict; verdict != nil {
		if verdict.Version <= 0 {
			return fmt.Errorf("put design gate for %s: a verdict names the version of the document it is for", gate.Issue)
		}
		digestVersion, current, digest = verdict.Version, verdict.Current, nullableText(verdict.Digest)
		digestSeq, digestAt = markValues(verdict.Mark)
		if gate.ToldOpen != nil {
			toldOpen = *gate.ToldOpen
		}
	}
	args := []any{gate.Issue, string(step), gate.ArtifactID, gate.LatestVersion, gate.ApprovedVersion, approvedSeq, approvedAt,
		gate.ToldChangesVersion, toldReason, toldSeq, toldAt,
		gate.EverOpened || GateOpen(gate),
		basisIssue, basisArtifact, basisVersion, basisSeq, basisAt, basisApprover, basisServes,
		basisReason, basisSession, registeredAt, pendingAsk, keptVersion, keptSeq, keptAt, gate.RestsOn,
		digestVersion, current, digest, digestSeq, digestAt, approvedDigest, toldOpen, rootVersion, gate.Carried}
	state := s.state.Load()
	var before *DesignGate
	if state != nil {
		var err error
		if before, err = lockedGate(ctx, tx, gate.Issue, step); err != nil {
			return fmt.Errorf("put design gate for %s: read the row it replaces: %w", gate.Issue, err)
		}
	}
	var due time.Time
	after, err := scanGate(tx.QueryRow(ctx, putGateSQL, args...), &due)
	if err != nil {
		return fmt.Errorf("put design gate for %s: %w", gate.Issue, err)
	}
	noteRecordWrite(ctx)
	if state == nil {
		return nil
	}
	return s.queueStateChange(ctx, tx, state, keyProject(gate.Issue), gate.Issue, gateChange(step, before, &after), due)
}

const putGateSQL = `insert into design_gates (issue, step, artifact_id, latest_version, approved_version, approved_seq, approved_at,
		told_changes_version, told_changes_reason, told_changes_seq, told_changes_at, ever_opened,
		basis_issue, basis_artifact_id, basis_version, basis_approved_seq, basis_approved_at, basis_approver, basis_serves,
		basis_reason, basis_session, basis_registered_at, basis_pending_ask, kept_person_version, kept_person_seq, kept_person_at, rests_on,
		basis_moves, latest_digest_version, approval_current, latest_digest, latest_digest_seq, latest_digest_at, approved_digest, told_open,
		basis_root_version, carried)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12,
		$13, $14, $15, $16, $17, $18, $19::text[], $20, $21, $22, $23, $24, $25, $26, nullif($27::text[], '{}'),
		case when $13::text is null then 0 else 1 end, $28, $29, $30, $31, $32, $33, $34, $35, $36)
		on conflict (issue, step) do update set artifact_id = excluded.artifact_id,
		latest_version = excluded.latest_version, approved_version = excluded.approved_version,
		approved_seq = excluded.approved_seq, approved_at = excluded.approved_at,
		told_changes_version = excluded.told_changes_version, told_changes_reason = excluded.told_changes_reason,
		told_changes_seq = excluded.told_changes_seq, told_changes_at = excluded.told_changes_at,
		ever_opened = design_gates.ever_opened or excluded.ever_opened,
		basis_issue = excluded.basis_issue, basis_artifact_id = excluded.basis_artifact_id, basis_version = excluded.basis_version,
		basis_approved_seq = excluded.basis_approved_seq, basis_approved_at = excluded.basis_approved_at,
		basis_approver = excluded.basis_approver, basis_serves = excluded.basis_serves, basis_reason = excluded.basis_reason,
		basis_session = excluded.basis_session, basis_registered_at = excluded.basis_registered_at,
		basis_pending_ask = excluded.basis_pending_ask, kept_person_version = excluded.kept_person_version,
		kept_person_seq = excluded.kept_person_seq, kept_person_at = excluded.kept_person_at,
		latest_digest_version = excluded.latest_digest_version, approval_current = excluded.approval_current,
		latest_digest = excluded.latest_digest, latest_digest_seq = excluded.latest_digest_seq, latest_digest_at = excluded.latest_digest_at,
		approved_digest = excluded.approved_digest, told_open = excluded.told_open, basis_root_version = excluded.basis_root_version,
		carried = excluded.carried,
		rests_on = (select array_agg(ancestor order by first) from (
			select ancestor, min(place) as first
			from unnest(coalesce(design_gates.rests_on, '{}') || coalesce(excluded.rests_on, '{}')) with ordinality as named (ancestor, place)
			group by ancestor) as kept),
		basis_moves = design_gates.basis_moves + case
			when (design_gates.basis_issue, design_gates.basis_artifact_id, design_gates.basis_version, design_gates.basis_pending_ask)
				is distinct from (excluded.basis_issue, excluded.basis_artifact_id, excluded.basis_version, excluded.basis_pending_ask) then 1
			else 0 end
		returning ` + gateColumns + `, now()`

func lockedGate(ctx context.Context, tx pgx.Tx, issue string, step DesignStep) (*DesignGate, error) {
	gate, err := scanGate(tx.QueryRow(ctx, `select `+gateColumns+` from design_gates where issue = $1 and step = $2 for update`, issue, string(step)))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &gate, nil
}

func gateChange(step DesignStep, before, after *DesignGate) []StateFieldChange {
	if !step.Valid() {
		return nil
	}
	old, answer := gateAnswer(before), gateAnswer(after)
	if bytes.Equal(old, answer) {
		return nil
	}
	return []StateFieldChange{{Field: StateFieldDesignGate, Step: string(step), Old: old, New: answer}}
}

func gateAnswer(gate *DesignGate) json.RawMessage {
	switch {
	case gate == nil:
		return stateevent.Null
	case GateOpen(*gate):
		return stateevent.GateOpen
	}
	return stateevent.GateClosed
}
