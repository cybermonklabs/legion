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

type PodReleaseAct string

const (
	PodReleaseIdleRelease  PodReleaseAct = "idle_release"
	PodReleaseLeftPodClose PodReleaseAct = "left_pod_close"
	PodReleaseUpdateRound  PodReleaseAct = "update_round"
)

func (a PodReleaseAct) valid() bool {
	return a == PodReleaseIdleRelease || a == PodReleaseLeftPodClose || a == PodReleaseUpdateRound
}

const workspaceNoReaderKind = "workspace-no-reader"

type WorkspaceNoReader struct {
	Operation PodReleaseAct
	Evidence  []string
	Architect IdleReleaseRow
}

func (w WorkspaceNoReader) check(issue string) error {
	if !w.Operation.valid() {
		return fmt.Errorf("the read of %s's pod that no path can read names no act the records know (%q)", issue, w.Operation)
	}
	if err := noReaderNoticeRow(w.Architect, "notice"); err != nil {
		return fmt.Errorf("the architect's notice of %s's pod that no path can read: %w", issue, err)
	}
	return nil
}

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

type NoReaderRecipient string

const (
	NoReaderArchitect  NoReaderRecipient = "architect"
	NoReaderController NoReaderRecipient = "controller"
)

const NoReaderDelivered = "delivered"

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

var (
	ErrPodReleaseConsentMissing = errors.New("the confirmation does not name the pod, the reason, or, from the controller or the architect, the person and the reference to that person's word")
	ErrPodReleaseOtherProject   = errors.New("the issue is of another project")
	ErrPodReleaseNotNoReader    = errors.New("the daemon does not keep this pod because no path can read its workspace")
	ErrPodReleasePodMismatch    = errors.New("the decline on record names another pod of the issue")
	ErrPodReleaseInTurn         = errors.New("a role of the issue is in a turn")
)

const PodReleaseByArchitect PauseActorKind = "architect"

type PodReleaseRequest struct {
	Issue         string
	PodUID        string
	By            PauseActor
	ConfirmedBy   string
	Source        string
	Reason        string
	Architect     claim.Token
	CheckOwner    func(context.Context, pgx.Tx) error
	OutOfWorkflow func(status string) bool
}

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

type PodReleaseConfirmationResult struct {
	Confirmation PodReleaseConfirmation
	Recorded     bool
	PauseStopped bool
}

func (c PodReleaseConfirmation) Fence() pods.ReleaseConfirmation {
	return pods.ReleaseConfirmation{ID: c.ID, PodUID: c.PodUID, StartedRow: c.StartedRow, TurnStart: c.TurnStart}
}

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

const confirmationColumns = `id, project, issue, pod_uid, caller_kind, caller_session, confirmed_by, source, reason,
	confirmed_at, started_row, turn_start, used_at, coalesce(used_act, '')`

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

const confirmationClaims = `select coalesce(string_agg(token || ' (' || state || ')', ', ' order by token)
		filter (where locator is not null and ` + claimInTurn + `
			and not (token = $3 and role = 'architect' and session = $4 and state = 'working'
				and last_turn_start is not null and (last_turn_end is null or last_turn_start > last_turn_end))), ''),
	coalesce(max(last_start_row), 0), max(last_turn_start)
	from claims where project = $1 and issue = $2`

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

type WorkspaceReleaseRecords struct {
	Observations  []NoReaderObservation
	Confirmations []PodReleaseConfirmation
}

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

type NoReaderDelivery struct {
	OutboxID    int64
	Queued      bool
	Attempts    int
	LastError   string
	NextAt      time.Time
	DeliveredAt time.Time
	Outcome     string
}

func (s *Store) WorkspaceReleaseRecords(ctx context.Context, project, issue string) (WorkspaceReleaseRecords, error) {
	return ReadOnly(ctx, s.pool, fmt.Sprintf("read the workspace release records of %s", issue),
		func(ctx context.Context, tx pgx.Tx) (WorkspaceReleaseRecords, error) {
			return WorkspaceReleaseRecordsTx(ctx, tx, project, issue)
		})
}

func WorkspaceReleaseRecordsTx(ctx context.Context, tx pgx.Tx, project, issue string) (WorkspaceReleaseRecords, error) {
	byIssue, err := readWorkspaceReleaseRecords(ctx, tx, project, issue)
	if err != nil {
		return WorkspaceReleaseRecords{}, err
	}
	return byIssue[issue], nil
}

func WorkspaceReleaseRecordsOfProjectTx(ctx context.Context, tx pgx.Tx, project string) (map[string]WorkspaceReleaseRecords, error) {
	return readWorkspaceReleaseRecords(ctx, tx, project, "")
}

func readWorkspaceReleaseRecords(ctx context.Context, tx pgx.Tx, project, issue string) (map[string]WorkspaceReleaseRecords, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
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
