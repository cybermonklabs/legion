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

	"github.com/sjawhar/legion/daemon/internal/stateevent"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// gateColumns reads the basis's text columns as "" where no basis stands, its served references
// as nil where it names none, and rests_on as nil for a step that rests on nothing; the verdict's
// digests as "" where no fact named one, and a basis's root version as 0 where a basis written
// before the hash gate recorded none. digest_owed is not read: DigestOwed derives it from the two
// versions as the database does.
const gateColumns = `issue, step, artifact_id, latest_version, approved_version, approved_seq, approved_at, told_changes_version, told_changes_reason, told_changes_seq, told_changes_at, ever_opened,
	coalesce(basis_issue, ''), coalesce(basis_artifact_id, ''), coalesce(basis_version, 0), basis_approved_seq, basis_approved_at, coalesce(basis_approver, ''),
	nullif(basis_serves, '{}'), coalesce(basis_reason, ''), coalesce(basis_session, ''), basis_registered_at, coalesce(basis_pending_ask, ''),
	kept_person_version, kept_person_seq, kept_person_at, nullif(rests_on, '{}'), basis_moves,
	latest_digest_version, approval_current, coalesce(latest_digest, ''), latest_digest_seq, latest_digest_at, coalesce(approved_digest, ''),
	told_open, coalesce(basis_root_version, 0), carried`

// scanGate reads a gate row in the shape PutGate writes: an approval's mark and digest only with
// the approval, a told changes request's reason and mark only with its version, a basis only with
// its document, its approval only while it is not pending, a kept person's approval only while a
// basis stands, and a verdict, and the told standing, only in hash mode. A release before the
// basis, which knows none of the basis columns, may clear a version and leave the rest, so the
// shape is the reader's and the writer's to keep rather than a constraint that would refuse that
// release's write: a basis such a release's write moved is read as ended (basisAsWritten).
//
// A release before the hash gate names none of the columns the hash gate added, so its writes
// leave them as this release last wrote them. No rule here reads past that: a rollback runs the
// migration's way back for the project first, which puts its rows in version mode, and the boot
// after such a release's boot puts every row of the project in version mode again before any fact
// applies (ResetGatesAfterEarlierRelease) (dispatch://INFRA-6065, R2).
//
// extra are the destinations of any columns the statement selects after gateColumns.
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

// GatesOf is every gate issue holds, by step. An issue with no gate gives an empty map.
//
// A row of a step that is not one of DesignSteps is left out here, and in Gates and
// GatesForArtifact: the `decisions` rows an earlier release wrote stay in the table, which still
// admits that step, and no reader of this release is handed one, so none acts on it, writes it
// again or publishes it to Dispatch (GateDocuments). Nothing of this release deletes such a row
// either, but for the clear of a re-admitted tree's whole generation (clearGates).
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

// Gates is the design gates of each of issues, by issue and then step, in one read; an issue with
// no gate has no entry.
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

// GatedIssues is the key of each issue of project that holds at least one design gate and that
// Dispatch does not show as done, in key order. It is the boot's look over every recorded gate
// (the daemon's queueRecordedGatesPublish), which publishes the gates of these issues (Gates):
// two queries whatever the number of issues the project has recorded, rather than a read per
// record. The done ones are left out here rather than by the caller, since the rows nobody
// publishes are rows nobody need read, and the key is the whole of what the caller carries on
// with. The status read is dispatch_status, what Dispatch last showed (DoneStatus), rather than
// status, which is what the daemon means by the issue.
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

// GatesForArtifact is every gate registered on artifactID, in issue and then step order: one row
// for each step of the document's owner that names it, and each copy a hand-over carried to a
// child of its tree. Each row carries its own step.
func (s *Postgres) GatesForArtifact(ctx context.Context, tx pgx.Tx, artifactID string) ([]DesignGate, error) {
	return gatesWhere(ctx, tx, "artifact_id = $1", artifactID, "for artifact "+artifactID)
}

// GatesForBasisArtifact is every gate whose basis names artifactID as the ancestor's document,
// standing or pending, of every tree, in issue and then step order. PutGate writes the basis
// columns only while a basis stands or waits, so an ended basis names no document here. The
// condition is the indexed prefilter, and the row as read decides, as GatesRestingOn's does: a row
// whose basis an earlier release moved still names the document in basis_artifact_id, but reads
// back with no basis (basisAsWritten), so it is no step on that document and is left out.
func (s *Postgres) GatesForBasisArtifact(ctx context.Context, tx pgx.Tx, ancestor, artifactID string) ([]DesignGate, error) {
	if err := treelock.ProjectReadOfAncestors(ctx, tx, ancestor); err != nil {
		return nil, err
	}
	gates, err := gatesWhere(ctx, tx, "basis_artifact_id = $1", artifactID, "on the ancestor's document "+artifactID)
	if err != nil {
		return nil, err
	}
	gates = slices.DeleteFunc(gates, func(gate DesignGate) bool { return gate.Basis == nil })
	return gates, guardOtherAncestors(ctx, tx, ancestor, gates)
}

// GatesByPendingAsk is every gate pending on ask, the ancestor's open approval request, of every
// tree, in issue and then step order.
func (s *Postgres) GatesByPendingAsk(ctx context.Context, tx pgx.Tx, ancestor, ask string) ([]DesignGate, error) {
	if err := treelock.ProjectReadOfAncestors(ctx, tx, ancestor); err != nil {
		return nil, err
	}
	gates, err := gatesWhere(ctx, tx, "basis_pending_ask = $1", ask, "pending on request "+ask)
	if err != nil {
		return nil, err
	}
	return gates, guardOtherAncestors(ctx, tx, ancestor, gates)
}

func guardOtherAncestors(ctx context.Context, tx pgx.Tx, ancestor string, gates []DesignGate) error {
	var others []string
	for _, gate := range gates {
		if gate.Basis != nil && gate.Basis.Issue != ancestor && !slices.Contains(others, gate.Basis.Issue) {
			others = append(others, gate.Basis.Issue)
		}
	}
	// The caller already holds the named ancestor. With no others, there is no further read
	// to guard; passing an empty list would ask for a project-wide read instead.
	if len(others) == 0 {
		return nil
	}
	return treelock.ProjectReadOfAncestors(ctx, tx, others...)
}

// GatesOnBasisOfOtherProjects is every gate of an issue of project, which Dispatch does not show
// done, whose basis names an issue of another project, standing or pending, in issue and then
// step order. An issue key's project is the text before its first "-", as everywhere the daemon
// reads one. PutGate writes basis_issue only while a basis stands or waits, and the row as read
// decides, as GatesForBasisArtifact's does: a row an earlier release left naming an ancestor reads
// back with no basis (basisAsWritten) and is left out. A done issue is left out as GatedIssues
// leaves it out: its steps are read by nothing.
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

// QueuedSeedSteps is each step of an issue of project that a gate seed or a pending-basis seed
// still in the outbox reads, by issue, kind and step; a finished row has left the outbox. A gate
// seed with no step, written before a deployment named steps, reads the spec step
// (DesignStep.OrSpec).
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

// GatesRestingOn is every gate that rests on one of ancestors in this generation
// (DesignGate.RestsOnIssue), of every tree, in issue and then step order: rests_on names each
// ancestor a basis opened the step on, and basis_issue the ancestor of the basis the step stands
// open on or waits on now. The condition is the indexed prefilter, and the rule over each row as
// read decides: a pending row an earlier release's write of a person's approval opened still
// names its ancestor in basis_issue, but reads back with no basis (basisAsWritten), and so rests
// on nothing.
func (s *Postgres) GatesRestingOn(ctx context.Context, tx pgx.Tx, ancestors ...string) ([]DesignGate, error) {
	if len(ancestors) == 0 {
		return nil, nil
	}
	if err := treelock.ProjectReadOfAncestors(ctx, tx, ancestors...); err != nil {
		return nil, err
	}
	gates, err := gatesWhere(ctx, tx, "rests_on && $1::text[] or basis_issue = any($1)", ancestors, "resting on "+strings.Join(ancestors, ", "))
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(gates, func(gate DesignGate) bool { return !slices.ContainsFunc(ancestors, gate.RestsOnIssue) }), nil
}

// gatesWhere is every gate the condition selects with arg as its one parameter, in issue and then
// step order, nil for none; what names them in an error.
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

// PutGate writes the gate of one step of one issue, which is the record's key, keeping the row's
// shape itself: an approval's mark and digest are written only with the approval, a told changes
// request's reason and mark only with its version, a basis's approval only while it is not
// pending, a kept person's approval only while a basis stands, and a verdict and the told standing
// only in hash mode (scanGate). A gate with no basis writes every basis column null, its root
// version among them, which is how a basis that ended leaves the row, and a gate in version mode
// writes every verdict column null. digest_owed is the database's to derive, and no write names it.
// It is the one upsert of a gate row, so it is also the only place ever_opened can rise: a
// generation's clear (clearGates) deletes rows, and the boot's reset (ResetGatesAfterEarlierRelease)
// rewrites the hash gate's columns, and neither writes ever_opened.
//
// It is also where a write moves the gate's answer (GateOpen). With the state events on
// (PublishState), the write is compared with the row it replaces, as an issue's is (PutStanding):
// the row is read with its key locked, so nothing moves it before the upsert, and the upsert
// returns the row as Postgres stores it, so each side's answer is the one every reader of the
// gate reads (scanGate). Where the answer moved, or the step's first row was written, the write
// queues the state change naming the step's designGate (gateChange), due at the transaction's own
// time, now(). The switch decides the read of the old row and the queue alone, so the upsert is
// one statement either way. Every test seed that writes a gate through here with the events off
// queues nothing, which is why this queue can live here and PublishChangedGates' cannot.
//
// A gate built with no step is written as DesignStepSpec (DesignStep.OrSpec, the one place that
// rule is written). Go names no missing field at build time, so a caller that forgets the step
// would otherwise be found only by the stored column's check, at run time, in whatever deployment
// reached that path first. A basis that names no ancestor, document, version or registration time,
// or a pending one that names no request, is refused for the same reason: the readers that find a
// step by its basis (GatesForBasisArtifact, GatesByPendingAsk, GatesRestingOn) and the waiting
// line's moment (TreeGate.OpenedAt) read each. A verdict that names no version is refused too:
// the version is the one GateOpen holds against the latest.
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
	// ever_opened only ever rises: the write ORs what the row holds with what this gate opens with,
	// because a changes request's write carries a gate whose approval it has just cleared and would
	// otherwise put out a mark a past approval lit. What counts as opened is the one statement of
	// it (GateOpen), which classify.DesignGateOpen calls too, and which reads a step a basis opened
	// as open. rests_on only ever grows, for the same reason: each ancestor a basis opened the step
	// on is rested on until a re-admission deletes the row (DesignGate.RestsOn), and a registration
	// builds the step afresh, carrying the one ancestor it opens the step on. So the write keeps
	// every ancestor the row names and adds those the gate names that it does not, in the order
	// each was first written, and a write that carries none takes nothing away.
	//
	// basis_moves is the write's own count of the basis moving (DesignGate.BasisMoves): a new
	// row starts at one where it carries a basis and at zero where it does not, and a write over a
	// row adds one where the basis it writes differs from the row's in its ancestor, document,
	// version or request, which counts a basis set on a row that had none and the end of one, and
	// adds nothing otherwise. The gate's own value is never written.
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

// putGateSQL is PutGate's upsert, returning the row it wrote as scanGate reads it and the
// transaction's own time; PutGate's comment says what each column's write keeps.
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

// lockedGate is the gate of step of issue as the record stores it, read with its row locked until
// tx ends, so that no other write moves it before tx's own write; nil for a step the issue holds
// no row of.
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

// gateChange is the designGate change of one step of an issue that a write moved from before to
// after, the rows the step held before and after it, or none where its answer stands as it was.
// Each side is the step's answer (gateAnswer). A step that is not one of DesignSteps (a
// `decisions` row an earlier release wrote) changes nothing on the lane, as no reader of this
// release is handed its row (GatesOf).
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

// gateAnswer is a step's answer as a designGate change carries it: open where its row's approval
// stands (GateOpen), closed where it does not, and null where the issue holds no row of the step.
func gateAnswer(gate *DesignGate) json.RawMessage {
	switch {
	case gate == nil:
		return stateevent.Null
	case GateOpen(*gate):
		return stateevent.GateOpen
	}
	return stateevent.GateClosed
}
