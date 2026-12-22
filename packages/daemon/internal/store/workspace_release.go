package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// This file is the record of an issue pod that no path can read: the observation of that read and
// of its notice to the owning architect, which the decline writes (IdleReleaseDecline.NoReader,
// recordNoReader); the delivery record each notice writes when its row ends (EndNoReaderNoticeTx),
// the architect's and a controller's copy that an earlier release queued; a person's confirmation
// that the pod's workspace may go (ConfirmPodRelease); the read and the use of a confirmation at an
// act's decision (PodReleaseConfirmationNow, UsePodReleaseConfirmation); and the read of an issue's
// records (WorkspaceReleaseRecords) and of every issue's of a project
// (WorkspaceReleaseRecordsOfProjectTx). Migration 20261207034849_workspace_no_reader made the two
// tables. Nothing deletes a row: the records outlive the decline and the pod.

// PodReleaseAct is an act that deletes an issue pod's disk after it reads the workspace: the idle
// release, the close of a left pod, and an update round over a drift that does not break the pod.
// It is what an observation says read the pod (workspace_no_reader_observations.operation) and the
// act a confirmation last let through at that act's decision
// (workspace_release_confirmations.used_act).
type PodReleaseAct string

// The three acts, as the two tables spell them.
const (
	PodReleaseIdleRelease  PodReleaseAct = "idle_release"
	PodReleaseLeftPodClose PodReleaseAct = "left_pod_close"
	PodReleaseUpdateRound  PodReleaseAct = "update_round"
)

// valid is whether a is one of the three acts.
func (a PodReleaseAct) valid() bool {
	return a == PodReleaseIdleRelease || a == PodReleaseLeftPodClose || a == PodReleaseUpdateRound
}

// workspaceNoReaderKind is the kind of the notice of a pod no path can read,
// record.WorkspaceNoReaderNotice, which this package cannot import (record's own tests import it).
// TestNoReaderObservationQueuesTheArchitectsNoticeAlone holds the two to one spelling.
const workspaceNoReaderKind = "workspace-no-reader"

// WorkspaceNoReader is what a decline of a pod no path can read (pods.DeclineWorkspaceNoReader)
// records beside the decline row: the act that read the pod (Operation), the reader evidence, one
// line for each path the read tried and why it could not read (Evidence, runtime's
// NoWorkspaceReaderError), and the notice that tells of it, encoded by the caller
// (record.NewOutboxRow): the owning architect's notice (Architect, a `notice` row of kind
// workspace-no-reader). The store queues it in the decline's transaction for the first read
// and again when a later read finds different evidence (recordNoReader).
type WorkspaceNoReader struct {
	Operation PodReleaseAct
	Evidence  []string
	Architect IdleReleaseRow
}

// check refuses a record the readers of the observation could not read: an act that is none of
// the three, or a notice row of another outbox kind or another notice kind.
func (w WorkspaceNoReader) check(issue string) error {
	if !w.Operation.valid() {
		return fmt.Errorf("the read of %s's pod that no path can read names no act the records know (%q)", issue, w.Operation)
	}
	if err := noReaderNoticeRow(w.Architect, "notice"); err != nil {
		return fmt.Errorf("the architect's notice of %s's pod that no path can read: %w", issue, err)
	}
	return nil
}

// noReaderNoticeRow refuses row unless it is an outbox row of kind whose payload is a notice of
// kind workspace-no-reader. It reads only the payload's kind; the payload's validation is
// record.NewOutboxRow's, which encoded it.
func noReaderNoticeRow(row IdleReleaseRow, kind string) error {
	var payload struct {
		Kind string `json:"kind"`
	}
	if err := json.Unmarshal(row.Payload, &payload); err != nil {
		return fmt.Errorf("decode its payload: %w", err)
	}
	if row.Kind != kind || row.Boundary || payload.Kind != workspaceNoReaderKind {
		return fmt.Errorf("the row is a %s row of notice kind %q, want a %s row of kind %s", row.Kind, payload.Kind, kind, workspaceNoReaderKind)
	}
	return nil
}

// recordNoReader writes the observation of decline, a decline of a pod no path can read
// (IdleReleaseDecline.NoReader), with its architect's notice row, in the decline's transaction
// under the project barrier (recordDecline's callers), and answers whether it queued the notice.
// It inserts the observation only if none stands for the issue's pod (decline.PodUID). The barrier
// orders competing declines of that pod; the primary key also refuses a duplicate, rolling back
// the notice with it. A new observation does not name a controller row (controller_outbox_id is
// null); only observations from earlier releases can name one.
//
// A later read of a pod an observation names records itself on that observation as the pod's last
// read: its moment (last_read_at, decline.At) and its evidence (last_evidence), as the first read's
// are stored. A reader of the records can so tell that a read after a start of a role or a
// confirmation found no reader again, which neither the pod's hold nor the notice says. A read that
// began before the first read or the last read on record leaves the observation as it is: it is no
// read after either.
//
// Such a later read queues the architect's notice again, and answers true, where the evidence it
// found is not the evidence the last queued notice carried: the pod shows the architect something
// it was not told, such as a role shim that now refuses the read where none was asked before. Every
// read that changes the newest evidence on record (its last read's, else its first read's) queues
// a notice, so that newest evidence is what the last queued notice carried, and the comparison
// needs no record of its own. That holds while the notice before it still waits too: its row carries
// the words of the read before, and a read whose evidence came in that window must reach the
// architect as well. The observation then names the new row and forgets how the one before it ended,
// so the record holds the newest telling and its end (EndNoReaderNoticeTx); the end of a row it no
// longer names writes nothing on it. A later read that finds the evidence the last notice carried
// queues nothing: the architect was told what it says.
func recordNoReader(ctx context.Context, tx pgx.Tx, project, issue string, decline IdleReleaseDecline) (bool, error) {
	read := decline.NoReader
	evidence := read.Evidence
	if evidence == nil {
		evidence = []string{}
	}
	observed, told, err := observedPod(ctx, tx, project, issue, decline.PodUID)
	if err != nil {
		return false, fmt.Errorf("read whether the pod %s of %s was observed before: %w", decline.PodUID, issue, err)
	}
	if observed {
		later, err := tx.Exec(ctx, `update workspace_no_reader_observations set last_read_at = $4, last_evidence = $5
			where project = $1 and issue = $2 and pod_uid = $3 and observed_at < $4 and (last_read_at is null or last_read_at < $4)`,
			project, issue, decline.PodUID, decline.At, evidence)
		if err != nil {
			return false, fmt.Errorf("record the later read of the pod %s of %s that no path can read: %w", decline.PodUID, issue, err)
		}
		if later.RowsAffected() != 1 || slices.Equal(told, evidence) {
			return false, nil
		}
		again, err := insertOutboxRow(ctx, tx, project, issue, read.Architect)
		if err != nil {
			return false, err
		}
		if _, err := tx.Exec(ctx, `update workspace_no_reader_observations
			set architect_outbox_id = $4, architect_outcome = null, architect_delivered_at = null
			where project = $1 and issue = $2 and pod_uid = $3`, project, issue, decline.PodUID, again); err != nil {
			return false, fmt.Errorf("record the architect's later notice of the pod %s of %s: %w", decline.PodUID, issue, err)
		}
		return true, nil
	}
	architect, err := insertOutboxRow(ctx, tx, project, issue, read.Architect)
	if err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, `insert into workspace_no_reader_observations
		(project, issue, pod_uid, operation, evidence, observed_at, architect_outbox_id)
		values ($1, $2, $3, $4, $5, $6, $7)`,
		project, issue, decline.PodUID, string(read.Operation), evidence, decline.At, architect); err != nil {
		return false, fmt.Errorf("record the read of the pod %s of %s that no path can read: %w", decline.PodUID, issue, err)
	}
	return true, nil
}

// observedPod is whether an observation of issue's pod pod stands, as tx reads it under the row's
// lock, with the evidence the last notice it queued carried: the newest evidence it holds, its last
// read's, else its first read's (recordNoReader). A pod no observation names answers false and no
// evidence.
func observedPod(ctx context.Context, tx pgx.Tx, project, issue, pod string) (bool, []string, error) {
	var evidence, last []string
	err := tx.QueryRow(ctx, `select evidence, last_evidence from workspace_no_reader_observations
		where project = $1 and issue = $2 and pod_uid = $3 for update`, project, issue, pod).Scan(&evidence, &last)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil, nil
	}
	if err != nil {
		return false, nil, err
	}
	if last != nil {
		evidence = last
	}
	return true, evidence, nil
}

// NoReaderRecipient is one of the two recipients of a notice row of a pod no path can read.
type NoReaderRecipient string

// The two recipients: the issue's owning architect (a `notice` row), and the project's controller
// (a `controller_notice` row), whose copy only an earlier release queued: the daemon still records
// how such a row ends.
const (
	NoReaderArchitect  NoReaderRecipient = "architect"
	NoReaderController NoReaderRecipient = "controller"
)

// NoReaderDelivered is the outcome of a notice row of a pod no path can read that the listener took
// for its recipient (EndNoReaderNoticeTx). Any other outcome is the reason the row ended undelivered.
const NoReaderDelivered = "delivered"

// EndNoReaderNoticeTx writes, through tx, how the notice row row of a pod no path can read ended
// for recipient, on the observation that queued it (workspace_no_reader_observations): outcome is
// NoReaderDelivered, at the moment at, where the listener took the publish, or the reason the row
// ended undelivered, with no moment. It writes only the recipient's own record, found by the
// recipient's own row id, so a row of the controller never writes the architect's record. A row
// that waits is not ended, and writes nothing. It takes the project barrier, as every writer
// of the observations does. It answers whether an observation names row: one the way back's
// delete of the table left no record of answers false, and so does a row a later notice of the same
// pod took the place of (recordNoReader).
func EndNoReaderNoticeTx(ctx context.Context, tx pgx.Tx, recipient NoReaderRecipient, row int64, outcome string, at time.Time) (bool, error) {
	outcome = strings.TrimSpace(outcome)
	if row <= 0 || outcome == "" || (outcome == NoReaderDelivered && at.IsZero()) {
		return false, fmt.Errorf("the end of the notice row %d of a pod no path can read needs the row, its outcome and, for a delivery, its moment", row)
	}
	var delivered *time.Time
	if outcome == NoReaderDelivered {
		delivered = &at
	}
	var statement string
	switch recipient {
	case NoReaderArchitect:
		statement = `update workspace_no_reader_observations set architect_outcome = $2, architect_delivered_at = $3
			where architect_outbox_id = $1`
	case NoReaderController:
		statement = `update workspace_no_reader_observations set controller_outcome = $2, controller_delivered_at = $3
			where controller_outbox_id = $1`
	default:
		return false, fmt.Errorf("the notice row %d of a pod no path can read names no recipient the records know (%q)", row, recipient)
	}
	if err := treelock.Ensure(ctx, tx); err != nil {
		return false, err
	}
	tag, err := tx.Exec(ctx, statement, row, outcome, delivered)
	if err != nil {
		return false, fmt.Errorf("record how the %s's notice row %d of a pod no path can read ended: %w", recipient, row, err)
	}
	return tag.RowsAffected() == 1, nil
}

// The refusals of a confirmation (ConfirmPodRelease), each a sentinel the daemon's routes map to a
// code of their own. Each is wrapped with what the request named.
var (
	// ErrPodReleaseConsentMissing is a request that lacks what the record of a person's consent
	// needs: the pod and a reason, and from the controller or the architect the person and the
	// reference to that person's word.
	ErrPodReleaseConsentMissing = errors.New("the confirmation does not name the pod, the reason, or, from the controller or the architect, the person and the reference to that person's word")
	// ErrPodReleaseOtherProject is a request for an issue of another project, whose pods only that
	// project's daemon keeps. It wraps claim.ErrKeyOfAnotherProject too.
	ErrPodReleaseOtherProject = errors.New("the issue is of another project")
	// ErrPodReleaseNotNoReader is a request for a pod the daemon does not keep because no path can
	// read its workspace: no read of that pod found no path, or the decline on record is another,
	// a read that found work or an ordinary failed read, or it keeps the work an earlier read of
	// the same pod found (recordDecline). A confirmation does not override any of them.
	ErrPodReleaseNotNoReader = errors.New("the daemon does not keep this pod because no path can read its workspace")
	// ErrPodReleasePodMismatch is a request for a pod other than the one the decline on record
	// names.
	ErrPodReleasePodMismatch = errors.New("the decline on record names another pod of the issue")
	// ErrPodReleaseInTurn is a request blocked by a claim with a process in a turn (claimInTurn).
	// Only the authorized architect's own current turn is allowed at recording; no such turn is
	// allowed when using the confirmation.
	ErrPodReleaseInTurn = errors.New("a role of the issue is in a turn")
)

// PodReleaseByArchitect is the architect that owns the issue, acting from its session: a
// confirmation's caller beside the controller and the operator. The daemon's route judges which
// architect owns the issue (the owner walk its pod notices take), so the architect told of a pod no
// path can read is the one that records the person's word.
const PodReleaseByArchitect PauseActorKind = "architect"

// PodReleaseRequest is a request to record that a person confirmed that the workspace of Issue's
// pod PodUID may go. By is the controller or the architect that owns the issue, each with the
// session it acts from, or the operator with none. The controller and architect supply ConfirmedBy
// and Source, the person and the reference to their consent. An operator who omits ConfirmedBy is
// recorded as `operator`. Every caller supplies Reason.
type PodReleaseRequest struct {
	Issue       string
	PodUID      string
	By          PauseActor
	ConfirmedBy string
	Source      string
	Reason      string
	// Architect is the claim from the architect's redeemed grant, never from the request body.
	Architect claim.Token
	// CheckOwner authorizes an architect in the transaction that records the confirmation.
	CheckOwner func(context.Context, pgx.Tx) error
	// OutOfWorkflow is the workflow's status rule (record.OutOfWorkflow).
	// When nil, a recorded stop covering the pod always warns.
	OutOfWorkflow func(status string) bool
}

// PodReleaseConfirmation is one confirmation on record (workspace_release_confirmations): what the
// request named (PodReleaseRequest), when the daemon took it (ConfirmedAt, the database's clock),
// and the fence it was taken at, the newest start row of the issue's claims (StartedRow) and their
// newest turn start (TurnStart, zero where no claim had a turn). UsedAt and UsedAct are the act the
// confirmation let through that decided last, recorded at that act's decision
// (UsePodReleaseConfirmation), zero and "" where none was. They do not say that the act took the
// pod: its teardown, its suspension or its replacement can still take nothing, as where the pod
// moved before it.
type PodReleaseConfirmation struct {
	ID          int64
	Project     string
	Issue       string
	PodUID      string
	By          PauseActor
	ConfirmedBy string
	Source      string
	Reason      string
	ConfirmedAt time.Time
	StartedRow  int64
	TurnStart   time.Time
	UsedAt      time.Time
	UsedAct     PodReleaseAct
}

// PodReleaseConfirmationResult is a successful confirmation request. Confirmation is the record,
// and Recorded is false when the same pod and fence already had that record. PauseStopped warns
// that a recorded pause stop covers the pod while the workflow or a retro keeps it live; it grants
// no removal authority and changes none of an act's own safety fences.
type PodReleaseConfirmationResult struct {
	Confirmation PodReleaseConfirmation
	Recorded     bool
	PauseStopped bool
}

// Fence is the confirmation as the idle rules read it (pods.IdleDecline.Confirmation), whose Holds
// is the one predicate of its authority.
func (c PodReleaseConfirmation) Fence() pods.ReleaseConfirmation {
	return pods.ReleaseConfirmation{ID: c.ID, PodUID: c.PodUID, StartedRow: c.StartedRow, TurnStart: c.TurnStart}
}

// checked is the request ConfirmPodRelease records: its words with the space around them taken
// off, and the operator's person `operator` where it names none. A request that lacks what consent
// needs, or names no caller the records know, is refused (ErrPodReleaseConsentMissing).
func (r PodReleaseRequest) checked() (PodReleaseRequest, error) {
	r.PodUID, r.ConfirmedBy, r.Source, r.Reason = strings.TrimSpace(r.PodUID), strings.TrimSpace(r.ConfirmedBy),
		strings.TrimSpace(r.Source), strings.TrimSpace(r.Reason)
	r.By.Session = strings.TrimSpace(r.By.Session)
	switch r.By.Kind {
	case PauseByOperator:
		r.By.Session = ""
		if r.ConfirmedBy == "" {
			r.ConfirmedBy = string(PauseByOperator)
		}
	case PauseByController, PodReleaseByArchitect:
		if r.By.Kind == PodReleaseByArchitect && (r.Architect == "" || r.CheckOwner == nil) {
			return r, errors.New("an architect's pod release confirmation needs its claim and an ownership check")
		}
		if r.ConfirmedBy == "" || r.Source == "" {
			return r, fmt.Errorf("%w: the %s's confirmation of %s's pod %q names the person %q and the reference %q",
				ErrPodReleaseConsentMissing, r.By.Kind, r.Issue, r.PodUID, r.ConfirmedBy, r.Source)
		}
	default:
		return r, fmt.Errorf("%w: the confirmation of %s's pod names no caller the records know (%q)", ErrPodReleaseConsentMissing, r.Issue, r.By.Kind)
	}
	if r.PodUID == "" || r.Reason == "" {
		return r, fmt.Errorf("%w: the confirmation of %s names the pod %q and the reason %q", ErrPodReleaseConsentMissing, r.Issue, r.PodUID, r.Reason)
	}
	return r, nil
}

// confirmationColumns is a confirmation's columns as scanConfirmation reads them.
const confirmationColumns = `id, project, issue, pod_uid, caller_kind, caller_session, confirmed_by, source, reason,
	confirmed_at, started_row, turn_start, used_at, coalesce(used_act, '')`

// scanConfirmation reads one row that selects confirmationColumns.
func scanConfirmation(row pgx.Row) (PodReleaseConfirmation, error) {
	var c PodReleaseConfirmation
	var caller, act string
	var turn, used *time.Time
	if err := row.Scan(&c.ID, &c.Project, &c.Issue, &c.PodUID, &caller, &c.By.Session, &c.ConfirmedBy, &c.Source, &c.Reason,
		&c.ConfirmedAt, &c.StartedRow, &turn, &used, &act); err != nil {
		return PodReleaseConfirmation{}, err
	}
	c.By.Kind, c.UsedAct = PauseActorKind(caller), PodReleaseAct(act)
	c.TurnStart, c.UsedAt = orZero(turn), orZero(used)
	return c, nil
}

// ConfirmPodRelease records that a person confirmed that the workspace of request's pod may go,
// and answers the record. project is the claim token's spelling of the daemon's project
// (claims.project), as the decline holds it. The daemon service that calls it refuses a pod that
// is not the issue's pod in the runtime now; this refuses, before anything is written, a request
// that lacks what consent needs (ErrPodReleaseConsentMissing) and an issue of another project
// (ErrPodReleaseOtherProject), and, under the project barrier, a pod no observation names or
// one the decline on record does not hold as a pod no path can read (ErrPodReleaseNotNoReader),
// and a pod other than the one that decline names (ErrPodReleasePodMismatch). A read that found
// work, or an ordinary failed read, is never overridden by a person's word: its decline refuses
// the confirmation, and so does a decline of a pod no path can read that keeps the work an earlier
// read of the same pod found (recordDecline, declinedWorkTx), until a later read finds that work
// gone. A claim with a process in a turn blocks recording (ErrPodReleaseInTurn, claimInTurn),
// except for the authorized architect's own open turn. No act may use the confirmation during
// that turn. A recorded pause stop covering the pod while the workflow or a retro keeps it live
// adds the PauseStopped warning, not a refusal. Idle release, an update round or a launch still
// needs a clean read of every head to take such a pod. A left-pod close may use the confirmation
// once neither the workflow nor a retro needs the pod. A stop that is only owed does not warn.
//
// The record carries the fence it is taken at: the newest start row of the issue's claims and
// their newest turn start. The claims in a turn and the fence come from one read of the issue's
// claims (confirmationClaims), so a turn cannot start between the check for a running turn and
// the read of the fence. The architect's allowed turn is still included in the fence. A claim that
// starts or starts a turn after the fence ends the confirmation's authority
// (pods.ReleaseConfirmation.Holds) but leaves its record.
// If the refusal checks still pass, a request for the same pod and fence returns the first record
// unchanged, with Recorded false. The warning is evaluated again, including a pause stop recorded
// since the first request. It joins the caller's transaction where one is open.
func (s *Store) ConfirmPodRelease(ctx context.Context, project string, request PodReleaseRequest) (result PodReleaseConfirmationResult, err error) {
	if project == "" || request.Issue == "" {
		return PodReleaseConfirmationResult{}, errors.New("the confirmation of a pod's release needs its project and its issue")
	}
	request, err = request.checked()
	if err != nil {
		return PodReleaseConfirmationResult{}, err
	}
	if !claim.KeyOfProject(project, request.Issue) {
		return PodReleaseConfirmationResult{}, fmt.Errorf("%w: %s is not of project %s: %w", ErrPodReleaseOtherProject, request.Issue, project, claim.ErrKeyOfAnotherProject)
	}
	err = TransactScoped(ctx, s.pool, "confirm pod release", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		var ownTurn claim.Token
		if request.By.Kind == PodReleaseByArchitect {
			if err := request.CheckOwner(ctx, tx); err != nil {
				return err
			}
			ownTurn = request.Architect
		}
		observed, _, err := observedPod(ctx, tx, project, request.Issue, request.PodUID)
		if err != nil {
			return err
		}
		if !observed {
			return fmt.Errorf("%w: no read of %s's pod %s found that no path can read its workspace", ErrPodReleaseNotNoReader, request.Issue, request.PodUID)
		}
		var reason, pod string
		err = tx.QueryRow(ctx, `select reason, pod_uid from idle_release_declines where project = $1 and issue = $2`,
			project, request.Issue).Scan(&reason, &pod)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return fmt.Errorf("%w: no decline of %s's pod stands", ErrPodReleaseNotNoReader, request.Issue)
		case err != nil:
			return err
		case reason != pods.DeclineWorkspaceNoReader:
			return fmt.Errorf("%w: the decline of %s's pod on record is %s, not %s", ErrPodReleaseNotNoReader, request.Issue, reason, pods.DeclineWorkspaceNoReader)
		case pod != request.PodUID:
			return fmt.Errorf("%w: the decline of %s names the pod %q, and the confirmation the pod %s", ErrPodReleasePodMismatch, request.Issue, pod, request.PodUID)
		}
		work, err := declinedWorkTx(ctx, tx, project, request.Issue, pod)
		if err != nil {
			return err
		}
		if work.Holds() {
			return fmt.Errorf("%w: the decline of %s's pod %s keeps the work an earlier read of that pod found: %d commit(s) not on origin, working-copy change %t, head %s",
				ErrPodReleaseNotNoReader, request.Issue, pod, work.Commits, work.Changed, work.Head)
		}
		var inTurn string
		var started int64
		var turn *time.Time
		if err := tx.QueryRow(ctx, confirmationClaims, project, request.Issue, string(ownTurn), request.By.Session).Scan(&inTurn, &started, &turn); err != nil {
			return err
		}
		if s.afterConfirmationClaims != nil {
			s.afterConfirmationClaims(ctx)
		}
		if inTurn != "" {
			return fmt.Errorf("%w: %s of %s", ErrPodReleaseInTurn, inTurn, request.Issue)
		}
		result.PauseStopped, err = pauseStopWarningTx(ctx, tx, project, request)
		if err != nil {
			return err
		}
		inserted, err := tx.Exec(ctx, `insert into workspace_release_confirmations
			(project, issue, pod_uid, caller_kind, caller_session, confirmed_by, source, reason, confirmed_at, started_row, turn_start)
			values ($1, $2, $3, $4, $5, $6, $7, $8, now(), $9, $10)
			on conflict (project, issue, pod_uid, started_row, (coalesce(turn_start, '-infinity'::timestamptz))) do nothing`,
			project, request.Issue, request.PodUID, string(request.By.Kind), request.By.Session, request.ConfirmedBy,
			request.Source, request.Reason, started, turn)
		if err != nil {
			return err
		}
		result.Recorded = inserted.RowsAffected() == 1
		result.Confirmation, err = scanConfirmation(tx.QueryRow(ctx, `select `+confirmationColumns+` from workspace_release_confirmations
			where project = $1 and issue = $2 and pod_uid = $3 and started_row = $4 and turn_start is not distinct from $5`,
			project, request.Issue, request.PodUID, started, turn))
		return err
	})
	if err != nil {
		return PodReleaseConfirmationResult{}, fmt.Errorf("confirm the release of %s's pod %s: %w", request.Issue, request.PodUID, err)
	}
	return result, nil
}

// pauseStopWarningTx reports a recorded stop of a project's pause that covers request's pod
// (issuePauseStopPodsTx, by the project token project), while the workflow or a retro keeps it
// live (resumeStanding). Only its later left-pod close may use a confirmation, once neither
// needs the pod. This is warning metadata, not removal authorization. A request that names no
// workflow rule reads the issue as still in the workflow. Owed-only stops do not count.
func pauseStopWarningTx(ctx context.Context, tx pgx.Tx, project string, request PodReleaseRequest) (bool, error) {
	stops, err := issuePauseStopPodsTx(ctx, tx, project, request.Issue)
	if err != nil {
		return false, err
	}
	if !stops.Covers(request.PodUID) {
		return false, nil
	}
	if request.OutOfWorkflow != nil {
		standing, err := resumeStanding(ctx, tx, request.Issue, request.OutOfWorkflow)
		if err != nil {
			return false, err
		}
		return standing.live, nil
	}
	return true, nil
}

// confirmationClaims is ConfirmPodRelease's one read of the claims of issue $2 of project $1. It
// lists each blocking turn (claimInTurn) with a process (locator), as `<token> (<state>)`, "" for
// none. Only the working architect claim $3 in caller session $4 with a recorded open turn is
// omitted. It also reads the fence, the newest start row (0 for none) and turn start (null for
// none) of every claim of the issue, whatever its state, including the caller. A turn counts only
// where its claim records a process. A claim with none, such as a launch waiting for the update
// round over this pod, cannot write to the disk now. Launching a process advances the start row
// past the fence, which ends the confirmation's authority (pods.ReleaseConfirmation.Holds).
// An act reads that fence again at its decision (PodReleaseConfirmationNow,
// UsePodReleaseConfirmation).
const confirmationClaims = `select coalesce(string_agg(token || ' (' || state || ')', ', ' order by token)
		filter (where locator is not null and ` + claimInTurn + `
			and not (token = $3 and role = 'architect' and session = $4 and state = 'working'
				and last_turn_start is not null and (last_turn_end is null or last_turn_start > last_turn_end))), ''),
	coalesce(max(last_start_row), 0), max(last_turn_start)
	from claims where project = $1 and issue = $2`

// PodReleaseConfirmationNow is the confirmation an act over issue's pod pod may go on under now,
// and whether one does: the newest confirmation of that pod, where it holds against the issue's
// claims and decline as they stand (confirmationHolds): no claim with a process is in a turn, no
// claim was started or started a turn since it was given, and the decline on record keeps no work
// of the pod. The read takes the project barrier and joins the caller's transaction where one is
// open, so an act reads the confirmation at its own decision. A confirmation that no longer holds
// is not returned, and its record stays. The act's own fences still apply, and it records its use
// with UsePodReleaseConfirmation.
func (s *Store) PodReleaseConfirmationNow(ctx context.Context, project, issue, pod string) (PodReleaseConfirmation, bool, error) {
	var found PodReleaseConfirmation
	var holds bool
	err := TransactScoped(ctx, s.pool, "read pod release confirmation", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		confirmed, err := scanConfirmation(tx.QueryRow(ctx, `select `+confirmationColumns+` from workspace_release_confirmations
			where project = $1 and issue = $2 and pod_uid = $3 order by id desc limit 1`, project, issue, pod))
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if holds, err = confirmationHolds(ctx, tx, project, issue, pod, confirmed); holds {
			found = confirmed
		}
		return err
	})
	if err != nil {
		return PodReleaseConfirmation{}, false, fmt.Errorf("read the confirmation of the release of %s's pod %s: %w", issue, pod, err)
	}
	return found, holds, nil
}

// UsePodReleaseConfirmation records that the confirmation id of issue's pod pod let act through at
// at, the act's decision (used_at, used_act), and answers whether it did: only where the
// confirmation is that pod's and still holds (confirmationHolds), read under the project
// barrier in the caller's transaction where one is open, which is the transaction the act
// decides in. A confirmation that no longer holds records nothing, and the act does not go on
// under it. A use whose decision comes after the one on record writes over it. A use whose
// decision does not, which commits after a later decision's use, as two acts that decide at once
// in transactions of their own can, leaves the record as it is and still answers true: the
// confirmation let that act through too. The record says what the confirmation let through, not
// that the act took the pod: a teardown, a suspension or a replacement that comes after the
// decision can still take nothing, and the record stays.
func (s *Store) UsePodReleaseConfirmation(ctx context.Context, project, issue, pod string, id int64, act PodReleaseAct, at time.Time) (bool, error) {
	if !act.valid() || at.IsZero() {
		return false, fmt.Errorf("the use of a confirmation of %s's pod needs an act the records know (%q) and its moment", issue, act)
	}
	var used bool
	err := TransactScoped(ctx, s.pool, "use pod release confirmation", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		confirmed, err := scanConfirmation(tx.QueryRow(ctx, `select `+confirmationColumns+` from workspace_release_confirmations
			where id = $1 and project = $2 and issue = $3 for update`, id, project, issue))
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if used, err = confirmationHolds(ctx, tx, project, issue, pod, confirmed); err != nil || !used {
			return err
		}
		_, err = tx.Exec(ctx, `update workspace_release_confirmations set used_at = $2, used_act = $3
			where id = $1 and (used_at is null or used_at < $2)`, id, at, string(act))
		return err
	})
	if err != nil {
		return false, fmt.Errorf("record the use of confirmation %d of %s's pod %s: %w", id, issue, pod, err)
	}
	return used, nil
}

// confirmationHolds is whether confirmed holds over pod against the claims and the decline of
// issue as tx reads them: no process is in a turn, and the fence (pods.ReleaseConfirmation.Holds)
// has not been overtaken by a start row or turn start of any claim of the issue, whatever its
// state, since a start or a turn can change the workspace. The decline must name no work of pod
// (declinedWorkTx), as pods.IdleDecline.Confirmed also requires.
func confirmationHolds(ctx context.Context, tx pgx.Tx, project, issue, pod string, confirmed PodReleaseConfirmation) (bool, error) {
	rows, err := tx.Query(ctx, `select last_start_row, last_turn_start, state, locator is not null from claims where project = $1 and issue = $2`, project, issue)
	if err != nil {
		return false, err
	}
	claims, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (pods.IdleClaim, error) {
		var c pods.IdleClaim
		var turn *time.Time
		err := row.Scan(&c.LastStartRow, &turn, &c.State, &c.HasProcess)
		c.LastTurnStart = orZero(turn)
		return c, err
	})
	if err != nil {
		return false, err
	}
	if !confirmed.Fence().Holds(pod, claims) {
		return false, nil
	}
	work, err := declinedWorkTx(ctx, tx, project, issue, pod)
	if err != nil {
		return false, err
	}
	return !work.Holds(), nil
}

// WorkspaceReleaseRecords is what the store holds of an issue's pods that no path could read: each
// observation, newest first, and each confirmation, newest first. Both stand after the decline and
// the pod are gone.
type WorkspaceReleaseRecords struct {
	Observations  []NoReaderObservation
	Confirmations []PodReleaseConfirmation
}

// NoReaderObservation is one read of a pod that no path could read
// (workspace_no_reader_observations): the pod, the act that read it, the reader evidence, when the
// read began, the newest later read of the same pod that found no reader again (LastReadAt, when it
// began, zero for none, and LastEvidence, its reader evidence, nil for none: recordNoReader), and
// the record of its architect's notice. Controller is the record of the controller's copy where an
// earlier release queued one, and the zero NoReaderDelivery where the observation names none.
type NoReaderObservation struct {
	PodUID       string
	Operation    PodReleaseAct
	Evidence     []string
	ObservedAt   time.Time
	LastReadAt   time.Time
	LastEvidence []string
	Architect    NoReaderDelivery
	Controller   NoReaderDelivery
}

// NoReaderDelivery is the record of one notice of an observation: its outbox row's id (OutboxID);
// whether that row, or a copy of it the notice executor queued again (record.Notice.ResendOf), is
// still queued (Queued), with the newest such row's attempts, last error and next attempt; and how
// the row ended (Outcome, NoReaderDelivered or the reason it ended undelivered, "" while it has
// not), with the moment of the delivery (DeliveredAt, zero for none).
type NoReaderDelivery struct {
	OutboxID    int64
	Queued      bool
	Attempts    int
	LastError   string
	NextAt      time.Time
	DeliveredAt time.Time
	Outcome     string
}

// WorkspaceReleaseRecords reads issue's records (WorkspaceReleaseRecordsTx) in a read-only
// transaction of its own, or in the caller's where one is open.
func (s *Store) WorkspaceReleaseRecords(ctx context.Context, project, issue string) (WorkspaceReleaseRecords, error) {
	return ReadOnly(ctx, s.pool, fmt.Sprintf("read the workspace release records of %s", issue),
		func(ctx context.Context, tx pgx.Tx) (WorkspaceReleaseRecords, error) {
			return WorkspaceReleaseRecordsTx(ctx, tx, project, issue)
		})
}

// WorkspaceReleaseRecordsTx is issue's records as tx reads them (WorkspaceReleaseRecords), so a
// route can take them in the transaction it records a confirmation in. It takes no barrier: it
// decides nothing.
func WorkspaceReleaseRecordsTx(ctx context.Context, tx pgx.Tx, project, issue string) (WorkspaceReleaseRecords, error) {
	byIssue, err := readWorkspaceReleaseRecords(ctx, tx, project, issue)
	if err != nil {
		return WorkspaceReleaseRecords{}, err
	}
	return byIssue[issue], nil
}

// WorkspaceReleaseRecordsOfProjectTx is the records of each issue of project that holds any, by
// issue, as tx reads them (WorkspaceReleaseRecordsTx): an issue that holds none has no entry. It is
// the read of the daemon's state, which takes them in its own snapshot with two statements for the
// whole project rather than two for each issue. It takes no barrier: it decides nothing, and a
// read of the state must not wait behind the facts the daemon applies.
func WorkspaceReleaseRecordsOfProjectTx(ctx context.Context, tx pgx.Tx, project string) (map[string]WorkspaceReleaseRecords, error) {
	return readWorkspaceReleaseRecords(ctx, tx, project, "")
}

// readWorkspaceReleaseRecords is the records of project's issues, by issue, each issue's
// observations and confirmations newest first, as tx reads them: of issue alone, or of every issue
// where issue is "".
func readWorkspaceReleaseRecords(ctx context.Context, tx pgx.Tx, project, issue string) (map[string]WorkspaceReleaseRecords, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	// of names what is read, for the errors; observed and confirmed narrow the observations (`w`)
	// and the confirmations to issue.
	of, observed, confirmed, args := "project "+project, "", "", []any{project}
	if issue != "" {
		of, observed, confirmed, args = issue, ` and w.issue = $2`, ` and issue = $2`, append(args, issue)
	}
	byIssue := map[string]WorkspaceReleaseRecords{}
	rows, err := tx.Query(ctx, `select w.issue, w.pod_uid, w.operation, w.evidence, w.observed_at, w.last_read_at, w.last_evidence,
		w.architect_outbox_id, a.id is not null, coalesce(a.attempts, 0), coalesce(a.last_error, ''), a.next_at,
		w.architect_delivered_at, coalesce(w.architect_outcome, ''),
		coalesce(w.controller_outbox_id, 0), c.id is not null, coalesce(c.attempts, 0), coalesce(c.last_error, ''), c.next_at,
		w.controller_delivered_at, coalesce(w.controller_outcome, '')
		from workspace_no_reader_observations w
		left join lateral (select o.id, o.attempts, o.last_error, o.next_at from outbox o
			where o.issue = w.issue and (o.id = w.architect_outbox_id
				or (o.kind = 'notice' and o.payload->>'resend_of' = w.architect_outbox_id::text))
			order by o.id desc limit 1) a on true
		left join outbox c on c.id = w.controller_outbox_id
		where w.project = $1`+observed+`
		order by w.observed_at desc, w.pod_uid`, args...)
	if err != nil {
		return nil, fmt.Errorf("read the observations of %s: %w", of, err)
	}
	// observationOf is one observation with the issue it is of.
	type observationOf struct {
		issue       string
		observation NoReaderObservation
	}
	observations, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (observationOf, error) {
		var read observationOf
		o := &read.observation
		var operation string
		var lastRead, architectNext, architectAt, controllerNext, controllerAt *time.Time
		err := row.Scan(&read.issue, &o.PodUID, &operation, &o.Evidence, &o.ObservedAt, &lastRead, &o.LastEvidence,
			&o.Architect.OutboxID, &o.Architect.Queued, &o.Architect.Attempts, &o.Architect.LastError, &architectNext,
			&architectAt, &o.Architect.Outcome,
			&o.Controller.OutboxID, &o.Controller.Queued, &o.Controller.Attempts, &o.Controller.LastError, &controllerNext,
			&controllerAt, &o.Controller.Outcome)
		o.Operation, o.LastReadAt = PodReleaseAct(operation), orZero(lastRead)
		o.Architect.NextAt, o.Architect.DeliveredAt = orZero(architectNext), orZero(architectAt)
		o.Controller.NextAt, o.Controller.DeliveredAt = orZero(controllerNext), orZero(controllerAt)
		return read, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the observations of %s: %w", of, err)
	}
	for _, read := range observations {
		records := byIssue[read.issue]
		records.Observations = append(records.Observations, read.observation)
		byIssue[read.issue] = records
	}
	rows, err = tx.Query(ctx, `select `+confirmationColumns+` from workspace_release_confirmations
		where project = $1`+confirmed+` order by id desc`, args...)
	if err != nil {
		return nil, fmt.Errorf("read the confirmations of %s: %w", of, err)
	}
	confirmations, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (PodReleaseConfirmation, error) {
		return scanConfirmation(row)
	})
	if err != nil {
		return nil, fmt.Errorf("read the confirmations of %s: %w", of, err)
	}
	for _, confirmation := range confirmations {
		records := byIssue[confirmation.Issue]
		records.Confirmations = append(records.Confirmations, confirmation)
		byIssue[confirmation.Issue] = records
	}
	return byIssue, nil
}
