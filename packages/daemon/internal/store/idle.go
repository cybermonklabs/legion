package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/store/noticelog"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

type builtSQL string

var idleWaitingKinds = []string{"supervise", "notice", "phase_ended", "hook_prompt", "cap_prompt", "update_ask", "merge_queue_read",
	"merge_queue_removal", "conflict_confirm", "merge_forward", "pull_request_link_read", "pull_request_branch_read", "agent_message"}

var idleWaitingRow = builtSQL(`kind = any($2) and not (kind = 'supervise' and coalesce(payload->>'news', '') = 'true')
	and not (` + slotWaitingStart + `)
	and not (` + heldMessageForNoClaimThisPodAnswers + `) and not ` + pods.StartWaitsForPodSQL("outbox"))

const slotWaitingStart = `kind = 'supervise' and payload->>'op' = 'start' and coalesce(payload->>'needsSlot', '') = 'true'
	and not exists (select 1 from slots where slots.issue = outbox.issue)`

const heldMessageForNoClaimThisPodAnswers = `kind in ('hook_prompt', 'cap_prompt', 'phase_ended') and not exists (select 1 from claims c
	where c.issue = outbox.issue and c.project = lower(split_part(outbox.issue, '-', 1))
		and c.token = coalesce(outbox.payload->>'claim',
			'legion-' || c.project || '-' || lower(outbox.issue) || '-' || (outbox.payload->>'role'))
		and (c.state not in ('suspended', 'failed', 'retired') or (c.state = 'suspended' and c.suspended_by = 'released')))`

var retroHoldsPod = builtSQL(`(exists (select 1 from run_retros rr where rr.opened_at is not null and rr.ended_at is null and rr.issue = i.key)
	or (i.key = i.tree and ` + pods.RetroWakeHoldsSQL("i.key", "now()") + `))`)

const checkHoldsPod = `exists (select 1 from production_checks pc where pc.issue = i.key and pc.closed_at is null)`

func StandsForUnstartedClaim(ctx context.Context, tx pgx.Tx, issue string, outOfWorkflow func(status string) bool) (bool, error) {
	var issuePhase, status, rootPhase, rootStatus string
	var lingering, rootLingering, openCheck bool
	err := tx.QueryRow(ctx, `select i.phase, i.status, i.linger_until is not null,
		root.phase, root.status, root.linger_until is not null,
		exists (select 1 from production_checks pc where pc.issue = i.key and pc.closed_at is null)
		from issues i join issues root on root.key = i.tree where i.key = $1 for share of i, root`, issue).Scan(
		&issuePhase, &status, &lingering, &rootPhase, &rootStatus, &rootLingering, &openCheck)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read whether %s stands for a claim no start has run against: %w", issue, err)
	}
	if openCheck {
		return true, nil
	}
	return pods.InWorkflowNotLingering(
		pods.Standing{Phase: phase.Phase(issuePhase), Status: status, Lingers: lingering},
		pods.Standing{Phase: phase.Phase(rootPhase), Status: rootStatus, Lingers: rootLingering},
		outOfWorkflow), nil
}

type IdleReleaseRow struct {
	Kind     string
	Payload  []byte
	Boundary bool
}

type IdleReleaseMark struct {
	Generation     uint64
	Role           claim.Role
	SuspendsNoRole bool
	ActorUID       string
	Close          bool
	Rows           []IdleReleaseRow
}

type IdleReleaseDecide = func(pods.IdleView) (IdleReleaseMark, error)

func ActorWakePhase(phase string) bool {
	switch phase {
	case "suspend-queued", "suspend-admission", "suspend-release", "suspend-freeze",
		"suspend-call", "suspended", "suspend-abort", "suspend-abort-frozen", "suspend-reopen", "resume-call", "resume-open", "resume-cold":
		return true
	}
	return false
}

func RecordActorWake(ctx context.Context, tx pgx.Tx, key ActorOwnerKey) (bool, error) {
	return recordActorWake(ctx, tx, key, false)
}

func RecordActorDeliveryWake(ctx context.Context, tx pgx.Tx, key ActorOwnerKey) (bool, error) {
	return recordActorWake(ctx, tx, key, true)
}

func recordActorWake(ctx context.Context, tx pgx.Tx, key ActorOwnerKey, delivery bool) (bool, error) {
	owner, err := LockActorOwner(ctx, tx, key)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil || !ActorWakePhase(owner.Phase) {
		return false, err
	}
	if delivery && owner.Phase == "suspend-queued" {
		next := owner
		next.Phase, next.TransitionID, next.OwedWake = "", "", false
		return false, UpdateActorOwner(ctx, tx, owner, next)
	}
	if owner.OwedWake {
		return true, nil
	}
	next := owner
	next.OwedWake = true
	return true, UpdateActorOwner(ctx, tx, owner, next)
}

const (
	releaseKindIdle    = "idle"
	releaseKindUnowned = "unowned"
)

func (s *Store) IdlePods(ctx context.Context, project string) ([]string, error) {
	what := "list the pods of " + project
	var issues []string
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		if err := treelock.ProjectRead(ctx); err != nil {
			return err
		}
		var err error
		issues, err = storetext.LiveRead(ctx, tx, func() ([]string, error) {
			rows, err := tx.Query(ctx, `select distinct issue from claims
			where project = $1 and not retired and state not in ('failed', 'suspended') and issue <> '' order by issue`, project)
			if err != nil {
				return nil, err
			}
			return issueKeys(rows)
		})
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	return issues, nil
}

func issueKeys(rows pgx.Rows) ([]string, error) {
	defer rows.Close()
	var issues []string
	for rows.Next() {
		var issue string
		if err := rows.Scan(&issue); err != nil {
			return nil, err
		}
		issues = append(issues, issue)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return issues, nil
}

func (s *Store) UnownedPods(ctx context.Context, project, claimProject string, outOfWorkflow []string) ([]string, error) {
	what := "list the pods of " + project + " no claim owns"
	var issues []string
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		if err := treelock.ProjectRead(ctx); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `select i.key from issues i join issues root on root.key = i.tree
			where i.project = $1
			and i.status <> all($2) and i.phase <> 'done' and i.linger_until is null
			and root.status <> all($2) and root.phase <> 'done' and root.linger_until is null
			and `+unownedClaims+`
			union
			select i.key from run_retros rr
			join issues i on i.key = rr.issue or (i.key = rr.tree and i.tree = rr.tree)
			join issues root on root.key = i.tree
			where rr.opened_at is not null and i.project = $1
			and `+string(retroHoldsPod)+`
			and `+unownedClaims+`
			union
			select i.key from production_checks pc join issues i on i.key = pc.issue
			where pc.closed_at is null and i.project = $1
			and (i.phase in ('verifying', 'done') or i.status = any($2))
			and `+unownedClaims+`
			order by key`, project, outOfWorkflow, claimProject)
		if err != nil {
			return err
		}
		issues, err = issueKeys(rows)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	return issues, nil
}

const unownedClaims = `exists (select 1 from claims c where c.issue = i.key and c.project = $3)
	and not exists (select 1 from claims c where c.issue = i.key and c.project = $3
		and c.state not in ('failed', 'retired', 'suspended'))`

func (s *Store) LeftPods(ctx context.Context, project, claimProject string, outOfWorkflow []string) ([]string, error) {
	what := "list the pods of " + project + " whose issue left the workflow under a running tree"
	var issues []string
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		if err := treelock.ProjectRead(ctx); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `select i.key from issues i join issues root on root.key = i.tree
			where i.project = $1 and i.key <> i.tree
			and i.phase = 'done' and i.status = any($2) and i.linger_until is null
			and root.status <> all($2) and root.phase <> 'done' and root.linger_until is null
			and exists (select 1 from claims c where c.issue = i.key and c.project = $3)
			and not exists (select 1 from claims c where c.issue = i.key and c.project = $3
				and c.state not in ('failed', 'retired', 'suspended'))
			and not `+string(retroHoldsPod)+`
			and not (`+checkHoldsPod+`)
			order by i.key`, project, outOfWorkflow, claimProject)
		if err != nil {
			return err
		}
		issues, err = issueKeys(rows)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	return issues, nil
}

var errReleaseInOpenTransaction = errors.New("an idle release opens its own transactions, and is refused inside an open one")

func (s *Store) ReleaseIdleIssue(ctx context.Context, project, issue string, decide IdleReleaseDecide, marked func(ctx context.Context) error) (bool, error) {
	if project == "" || issue == "" {
		return false, errors.New("an idle release needs its project and its issue")
	}
	if pg.CommitScoped(ctx) {
		return false, fmt.Errorf("release the idle pod of %s: %w", issue, errReleaseInOpenTransaction)
	}
	records := s.idleRecordsOf()
	var view pods.IdleView
	if err := TransactWith(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		view, err = readIdleView(ctx, tx, project, issue, records)
		return err
	}); err != nil {
		return false, fmt.Errorf("release the idle pod of %s: %w", issue, err)
	}
	mark, err := decide(view)
	if err != nil {
		return false, fmt.Errorf("release the idle pod of %s: %w", issue, err)
	}
	writes, err := idleMarkWrites(issue, view, mark)
	if err != nil {
		return false, fmt.Errorf("release the idle pod of %s: %w", issue, err)
	}
	if !writes {
		return false, nil
	}
	var wrote bool
	if err := TransactScoped(ctx, s.pool, "release an idle pod", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if wrote, err = releaseIdleIssueTx(ctx, tx, project, issue, records, decide); err != nil || !wrote || marked == nil {
			return err
		}
		return marked(ctx)
	}); err != nil {
		return false, fmt.Errorf("release the idle pod of %s: %w", issue, err)
	}
	return wrote, nil
}

func idleMarkWrites(issue string, view pods.IdleView, mark IdleReleaseMark) (bool, error) {
	if len(mark.Rows) == 0 {
		return false, nil
	}
	if !mark.Close && mark.Role == "" && !mark.SuspendsNoRole {
		return false, fmt.Errorf("the release of %s names no role and is not a release that suspends none", issue)
	}
	return !view.Releasing && !view.Paused, nil
}

func (s *Store) ReleaseIdleIssueTx(ctx context.Context, tx pgx.Tx, project, issue string, decide IdleReleaseDecide) (bool, error) {
	if project == "" || issue == "" {
		return false, errors.New("an idle release needs its project and its issue")
	}
	marked, err := releaseIdleIssueTx(ctx, tx, project, issue, s.idleRecordsOf(), decide)
	if err != nil {
		return false, fmt.Errorf("release the idle pod of %s: %w", issue, err)
	}
	return marked, nil
}

func releaseIdleIssueTx(ctx context.Context, tx pgx.Tx, project, issue string, records IdleRecords, decide IdleReleaseDecide) (bool, error) {
	if err := treelock.Ensure(ctx, tx); err != nil {
		return false, err
	}
	if err := refuseWhileProjectReleasing(ctx, tx, project); err != nil {
		return false, err
	}
	view, err := readIdleView(ctx, tx, project, issue, records)
	if err != nil {
		return false, err
	}
	mark, err := decide(view)
	if err != nil {
		return false, err
	}
	writes, err := idleMarkWrites(issue, view, mark)
	if err != nil || !writes {
		return false, err
	}
	if mark.ActorUID != "" {
		return queueIdleActorSuspend(ctx, tx, project, issue, mark)
	}
	if mark.Close {
		for _, row := range mark.Rows {
			if _, err := insertOutboxRow(ctx, tx, project, issue, row); err != nil {
				return false, err
			}
		}
		return true, nil
	}
	var first, boundary, last int64
	for _, row := range mark.Rows {
		id, err := insertOutboxRow(ctx, tx, project, issue, row)
		if err != nil {
			return false, err
		}
		if first == 0 {
			first = id
		}
		last = id
		if row.Boundary {
			boundary = id
		}
	}
	if boundary == 0 {
		return false, fmt.Errorf("the release of %s named no boundary row", issue)
	}
	var started int64
	for _, c := range view.Claims {
		started = max(started, c.LastStartRow)
	}
	var turned *time.Time
	if newest := view.NewestTurnStart(); !newest.IsZero() {
		turned = &newest
	}
	var wake int64
	if err := tx.QueryRow(ctx, `select coalesce(max(id), 0) from pod_resumes where project = $1 and issue = $2`,
		project, issue).Scan(&wake); err != nil {
		return false, fmt.Errorf("read the newest wake of %s: %w", issue, err)
	}
	kind, role := releaseKindIdle, string(mark.Role)
	if mark.SuspendsNoRole {
		kind, role = releaseKindUnowned, ""
	}
	if _, err := tx.Exec(ctx, `insert into issue_releases
			(project, issue, generation, first_row, boundary_row, last_row, started_row, wake_row, role, kind, marked_at, turn_start, teardown)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, now(), $11, $12)`,
		project, issue, int64(mark.Generation), first, boundary, last, started, wake, role, kind, turned,
		string(TeardownNotReached)); err != nil {
		return false, fmt.Errorf("mark the release of %s: %w", issue, err)
	}
	if !mark.SuspendsNoRole {
		if err := CloseOpenResumes(ctx, tx, project, issue); err != nil {
			return false, err
		}
	}
	return true, nil
}

func queueIdleActorSuspend(ctx context.Context, tx pgx.Tx, project, issue string, mark IdleReleaseMark) (bool, error) {
	if len(mark.Rows) != 1 || mark.Close || mark.SuspendsNoRole || mark.Rows[0].Kind != "issue_release" {
		return false, fmt.Errorf("actor suspend of %s needs one issue release row", issue)
	}
	owner, err := LockActorOwner(ctx, tx, ActorOwnerKey{Project: project, Kind: "issue", Key: issue})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if owner.ActorUID != mark.ActorUID || owner.IntendedState != "running" || owner.Phase != "" || owner.OwedWake || owner.MaintenanceOperation != nil {
		return false, nil
	}
	row, err := insertOutboxRow(ctx, tx, project, issue, mark.Rows[0])
	if err != nil {
		return false, err
	}
	next := owner
	next.Phase, next.TransitionID = "suspend-queued", fmt.Sprint(row)
	return true, UpdateActorOwner(ctx, tx, owner, next)
}

func insertOutboxRow(ctx context.Context, tx pgx.Tx, project, issue string, row IdleReleaseRow) (int64, error) {
	if !claim.KeyOfProject(project, issue) {
		return 0, fmt.Errorf("queue the %s row of %s for project %s: %w", row.Kind, issue, project, claim.ErrKeyOfAnotherProject)
	}
	var id int64
	if err := tx.QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token)
		values ($1, $2, $3, 0, now(), '', '') returning id`, row.Kind, issue, string(row.Payload)).Scan(&id); err != nil {
		return 0, fmt.Errorf("queue the %s row of %s: %w", row.Kind, issue, err)
	}
	noticelog.Queued(ctx, id, row.Kind, issue, row.Payload)
	return id, nil
}

type IdleReleaseDecline struct {
	At       time.Time
	Role     claim.Role
	Claim    claim.Token
	Reason   string
	Head     string
	Commits  int
	Changed  bool
	PodUID   string
	Message  *IdleReleaseRow
	Kept     bool
	NoReader *WorkspaceNoReader
}

func (d IdleReleaseDecline) check(issue string) error {
	if d.At.IsZero() || d.Role == "" || (d.Reason != pods.DeclineUnpushedWork && d.Reason != pods.DeclineWorkspaceUnread &&
		d.Reason != pods.DeclineWorkspaceNoReader) || d.Commits < 0 {
		return fmt.Errorf("the decline of %s's release needs its moment, its role and a reason the idle rule reads (%q)", issue, d.Reason)
	}
	if noReader := d.Reason == pods.DeclineWorkspaceNoReader; noReader != (d.NoReader != nil) {
		return fmt.Errorf("the decline of %s's release carries the record of a pod no path can read exactly where its reason is %s (%q)",
			issue, pods.DeclineWorkspaceNoReader, d.Reason)
	}
	if d.NoReader == nil {
		return nil
	}
	if d.PodUID == "" || d.Message != nil || d.Head != "" || d.Commits != 0 || d.Changed {
		return fmt.Errorf("the decline of %s's pod that no path can read names its pod, found no work and carries no message of its own", issue)
	}
	return d.NoReader.check(issue)
}

func (s *Store) DeclineLeftPodClose(ctx context.Context, project, issue string, decline IdleReleaseDecline) (bool, error) {
	return s.declinePodDelete(ctx, project, issue, decline, "decline the close of")
}

func (s *Store) DeclinePodReplacement(ctx context.Context, project, issue string, decline IdleReleaseDecline) (bool, error) {
	return s.declinePodDelete(ctx, project, issue, decline, "record the keep of")
}

func (s *Store) declinePodDelete(ctx context.Context, project, issue string, decline IdleReleaseDecline, what string) (bool, error) {
	if project == "" || issue == "" {
		return false, errors.New("the decline of a pod's delete needs its project and its issue")
	}
	if err := decline.check(issue); err != nil {
		return false, err
	}
	var told bool
	err := TransactScoped(ctx, s.pool, "decline pod delete", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) (err error) {
		told, err = recordDecline(ctx, tx, project, issue, decline)
		return err
	})
	if err != nil {
		return false, fmt.Errorf("%s %s's pod: %w", what, issue, err)
	}
	return told, nil
}

var podKeepSQL = builtSQL(`select i.phase, coalesce(i.held_from, ''), ` + pods.RunningColumn("i.key", "i.generation") + `
		from issues i where i.key = $1 and lower(i.project) = $2`)

func (s *Store) PodKeepOf(ctx context.Context, project, issue string) (pods.StepStanding, error) {
	var keep pods.StepStanding
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var issuePhase, heldFrom string
		var running []byte
		err := tx.QueryRow(ctx, string(podKeepSQL), issue, project).Scan(&issuePhase, &heldFrom, &running)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		keep.Phase, keep.HeldFrom = phase.Phase(issuePhase), phase.Phase(heldFrom)
		keep.Running, keep.Planned, err = pods.DecodeRunning(running)
		return err
	})
	if err != nil {
		return pods.StepStanding{}, fmt.Errorf("read the kept pod of %s: %w", issue, err)
	}
	return keep, nil
}

func (s *Store) IdleDeclineOf(ctx context.Context, project, issue string) (pods.IdleDecline, error) {
	var declined pods.IdleDecline
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		declined, err = readIdleDecline(ctx, tx, project, issue)
		return err
	})
	if err != nil {
		return pods.IdleDecline{}, fmt.Errorf("read the declined release of %s: %w", issue, err)
	}
	return declined, nil
}

func readIdleDecline(ctx context.Context, tx pgx.Tx, project, issue string) (pods.IdleDecline, error) {
	var declined pods.IdleDecline
	var confirmation, confirmedRow *int64
	var confirmedTurn *time.Time
	err := tx.QueryRow(ctx, `select d.declined_at, d.checked_at, d.reason, d.started_row, d.pod_uid, d.commits > 0 or d.changed,
		`+declineControllerTold+`, dc.id, dc.started_row, dc.turn_start
		from idle_release_declines d `+declineConfirmation+`
		where d.project = $1 and d.issue = $2`, project, issue).Scan(&declined.At,
		&declined.CheckedAt, &declined.Reason, &declined.StartedRow, &declined.PodUID, &declined.Work,
		&declined.ControllerTold, &confirmation, &confirmedRow, &confirmedTurn)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return pods.IdleDecline{}, err
	}
	declined.Confirmation = confirmationOfDecline(declined.PodUID, confirmation, confirmedRow, confirmedTurn)
	return declined, nil
}

const declineControllerTold = `d.role = '` + string(claim.RoleController) + `' and d.told_pod is not null
	and (d.told_pod = '' or d.pod_uid = '' or d.told_pod = d.pod_uid)`

const declineConfirmation = `left join lateral (select c.id, c.started_row, c.turn_start
		from workspace_release_confirmations c
		where c.project = d.project and c.issue = d.issue and c.pod_uid = d.pod_uid
		order by c.id desc limit 1) dc on true`

func confirmationOfDecline(pod string, id, startedRow *int64, turnStart *time.Time) pods.ReleaseConfirmation {
	if id == nil || startedRow == nil {
		return pods.ReleaseConfirmation{}
	}
	return pods.ReleaseConfirmation{ID: *id, PodUID: pod, StartedRow: *startedRow, TurnStart: orZero(turnStart)}
}

func (s *Store) LeftPodTurned(ctx context.Context, project, issue string, turnStart time.Time) (bool, error) {
	var turned bool
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, string(leftPodTurnedQuery), project, issue, turnStart).Scan(&turned)
	})
	if err != nil {
		return false, fmt.Errorf("read whether a claim of %s turned since its close was queued: %w", issue, err)
	}
	return turned, nil
}

var leftPodTurnedQuery = builtSQL(`select exists (select 1 from claims where project = $1 and issue = $2
	and ` + claimWorkedSince(`$3`) + `)`)

func recordDecline(ctx context.Context, tx pgx.Tx, project, issue string, decline IdleReleaseDecline) (bool, error) {
	var named claim.Token
	if decline.Claim != "" {
		var err error
		if named, err = decline.Claim.NamedForRole(project, issue, decline.Role); err != nil {
			return false, err
		}
	}
	const startedRow = `(select coalesce(max(last_start_row), 0) from claims where project = $1 and issue = $2)`
	var told bool
	if decline.Kept {
		err := tx.QueryRow(ctx, `select told_pod is not null and (told_pod = $3 or told_pod = '' or $3 = '')
			and case when $4 then role = $5 and told_reason is not distinct from $6 else role <> $5 end
			from idle_release_declines where project = $1 and issue = $2 for update`,
			project, issue, decline.PodUID, decline.Role == claim.RoleController, string(claim.RoleController),
			decline.Reason).Scan(&told)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return false, fmt.Errorf("read the decline of %s's release: %w", issue, err)
		}
	}
	unread := decline.Reason == pods.DeclineWorkspaceUnread
	noReader := decline.Reason == pods.DeclineWorkspaceNoReader
	var same bool
	if !unread && !noReader {
		err := tx.QueryRow(ctx, `select head = $3 and commits = $4 and changed = $5 and (role = $6 and claim = $7
			or $8 and pod_uid = $9 and (role <> $11 or told_reason is not distinct from $10))
			from idle_release_declines where project = $1 and issue = $2 for update`,
			project, issue, decline.Head, decline.Commits, decline.Changed, string(decline.Role), string(named),
			decline.Kept && decline.Message == nil, decline.PodUID, decline.Reason, string(claim.RoleController)).Scan(&same)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return false, fmt.Errorf("read the decline of %s's release: %w", issue, err)
		}
	}
	tells := decline.Message != nil && !told && (decline.Kept || (!unread && !same))
	switch {
	case noReader:
		const again = `idle_release_declines.reason = excluded.reason and idle_release_declines.pod_uid = excluded.pod_uid`
		if _, err := tx.Exec(ctx, `insert into idle_release_declines
			(project, issue, declined_at, checked_at, role, reason, started_row, pod_uid, claim)
			values ($1, $2, $3, $3, $4, $5, `+startedRow+`, $6, $7)
			on conflict (project, issue) do update set
				declined_at = case when `+again+` then idle_release_declines.declined_at else excluded.declined_at end,
				checked_at = `+latestDeclineCheck+`,
				claim = case when idle_release_declines.role = excluded.role then idle_release_declines.claim else excluded.claim end,
				role = excluded.role, reason = excluded.reason, `+keptWork+`,
				started_row = excluded.started_row, pod_uid = excluded.pod_uid`,
			project, issue, decline.At, string(decline.Role), decline.Reason, decline.PodUID, string(named)); err != nil {
			return false, fmt.Errorf("record the decline of %s's release: %w", issue, err)
		}
	case unread:
		if _, err := tx.Exec(ctx, `insert into idle_release_declines
			(project, issue, declined_at, checked_at, role, reason, started_row, pod_uid)
			values ($1, $2, $3, $3, $4, $5, `+startedRow+`, $6)
			on conflict (project, issue) do update set reason = excluded.reason,
				checked_at = greatest(idle_release_declines.declined_at, `+latestDeclineCheck+`), `+keptWork+`,
				started_row = excluded.started_row, pod_uid = excluded.pod_uid`,
			project, issue, decline.At, string(decline.Role), decline.Reason, decline.PodUID); err != nil {
			return false, fmt.Errorf("record the decline of %s's release: %w", issue, err)
		}
		if tells {
			if _, err := tx.Exec(ctx, `update idle_release_declines set role = $3, declined_at = $4, claim = $5
				where project = $1 and issue = $2`, project, issue, string(decline.Role), decline.At, string(named)); err != nil {
				return false, fmt.Errorf("record the decline of %s's release: %w", issue, err)
			}
		}
	case same:
		if _, err := tx.Exec(ctx, `update idle_release_declines set checked_at = greatest(checked_at, $3),
			reason = $4, started_row = `+startedRow+`, pod_uid = $5 where project = $1 and issue = $2`,
			project, issue, decline.At, decline.Reason, decline.PodUID); err != nil {
			return false, fmt.Errorf("record the decline of %s's release: %w", issue, err)
		}
	default:
		if _, err := tx.Exec(ctx, `insert into idle_release_declines
			(project, issue, declined_at, checked_at, role, reason, head, commits, changed, started_row, pod_uid, claim)
			values ($1, $2, $3, $3, $4, $5, $6, $7, $8, `+startedRow+`, $9, $10)
			on conflict (project, issue) do update set declined_at = excluded.declined_at,
				checked_at = `+latestDeclineCheck+`, role = excluded.role, reason = excluded.reason,
				head = excluded.head, commits = excluded.commits, changed = excluded.changed,
				started_row = excluded.started_row, pod_uid = excluded.pod_uid, claim = excluded.claim`,
			project, issue, decline.At, string(decline.Role), decline.Reason, decline.Head, decline.Commits, decline.Changed,
			decline.PodUID, string(named)); err != nil {
			return false, fmt.Errorf("record the decline of %s's release: %w", issue, err)
		}
	}
	if decline.Kept {
		if _, err := tx.Exec(ctx, `update idle_release_declines
			set told_pod = case when $3 then $4 when told_pod = '' and $4 <> '' then $4 else told_pod end,
				told_reason = case when $5 then $6 else told_reason end
			where project = $1 and issue = $2`, project, issue, tells, decline.PodUID,
			tells && decline.Role == claim.RoleController, decline.Reason); err != nil {
			return false, fmt.Errorf("record whom the decline of %s's release told: %w", issue, err)
		}
	}
	if noReader {
		return recordNoReader(ctx, tx, project, issue, decline)
	}
	if !tells {
		return false, nil
	}
	if _, err := insertOutboxRow(ctx, tx, project, issue, *decline.Message); err != nil {
		return false, err
	}
	return true, nil
}

const otherPod = `idle_release_declines.pod_uid <> '' and excluded.pod_uid <> ''
	and idle_release_declines.pod_uid <> excluded.pod_uid`

const latestDeclineCheck = `case when ` + otherPod + ` then excluded.checked_at
	else greatest(idle_release_declines.checked_at, excluded.checked_at) end`

const keptWork = `head = case when ` + otherPod + ` then '' else idle_release_declines.head end,
	commits = case when ` + otherPod + ` then 0 else idle_release_declines.commits end,
	changed = case when ` + otherPod + ` then false else idle_release_declines.changed end`

type DeclinedWork struct {
	Head    string
	Commits int
	Changed bool
}

func (w DeclinedWork) Holds() bool { return w.Commits > 0 || w.Changed }

func (s *Store) DeclinedWorkOf(ctx context.Context, project, issue, pod string) (DeclinedWork, error) {
	what := fmt.Sprintf("read the work the decline of %s's pod %s names", issue, pod)
	return ReadOnly(ctx, s.pool, what, func(ctx context.Context, tx pgx.Tx) (DeclinedWork, error) {
		work, err := declinedWorkTx(ctx, tx, project, issue, pod)
		if err != nil {
			return DeclinedWork{}, fmt.Errorf("%s: %w", what, err)
		}
		return work, nil
	})
}

func declinedWorkTx(ctx context.Context, tx pgx.Tx, project, issue, pod string) (DeclinedWork, error) {
	var work DeclinedWork
	err := tx.QueryRow(ctx, `select head, commits, changed from idle_release_declines
		where project = $1 and issue = $2 and (pod_uid = '' or $3 = '' or pod_uid = $3)`, project, issue, pod).
		Scan(&work.Head, &work.Commits, &work.Changed)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return DeclinedWork{}, nil
	case err != nil:
		return DeclinedWork{}, err
	}
	return work, nil
}

func (s *Store) ForgetIdleDecline(ctx context.Context, project, issue string) error {
	if err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `delete from idle_release_declines where project = $1 and issue = $2`, project, issue)
		return err
	}); err != nil {
		return fmt.Errorf("forget the declined release of %s: %w", issue, err)
	}
	return nil
}

func (s *Store) ClearIssueRelease(ctx context.Context, project, issue string) error {
	if err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		return deleteIssueRelease(ctx, tx, project, issue)
	}); err != nil {
		return fmt.Errorf("clear the release mark of %s: %w", issue, err)
	}
	return nil
}

func (s *Store) NoteReleaseTeardown(ctx context.Context, project, issue string, release int64, teardown ReleaseTeardown) error {
	if err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update issue_releases set teardown = $4 where project = $1 and issue = $2 and id = $3`,
			project, issue, release, string(teardown))
		return err
	}); err != nil {
		return fmt.Errorf("note the teardown of the release of %s: %w", issue, err)
	}
	return nil
}

func deleteIssueRelease(ctx context.Context, tx pgx.Tx, project, issue string) error {
	_, err := tx.Exec(ctx, `delete from issue_releases where project = $1 and issue = $2`, project, issue)
	return err
}

type IdleRecords func(ctx context.Context, tx pgx.Tx, issue string, generation uint64, standing pods.StepStanding, claims []pods.IdleClaim) error

func (s *Store) ReadIdleRecordsWith(read IdleRecords) {
	s.idleRecords.Store(&read)
}

func (s *Store) idleRecordsOf() IdleRecords {
	if read := s.idleRecords.Load(); read != nil {
		return *read
	}
	return nil
}

var idleIssueSQL = builtSQL(`with claims as materialized (
		select token, role from claims where issue = $1 and project = $2)
	select i.tree, i.phase, coalesce(i.held_from, ''), i.status, i.generation, i.linger_until,
		root.phase, root.status, root.tree_generation, root.linger_until,
		root.phase = 'awaiting_person', root.awaiting_answered_at is not null, ` + string(retroHoldsPod) + `, ` + checkHoldsPod + `, ` + pods.RunningColumn("i.key", "i.generation") + `
		from issues i join issues root on root.key = i.tree where i.key = $1 and lower(i.project) = $2`)

func readIdleView(ctx context.Context, tx pgx.Tx, project, issue string, records IdleRecords) (pods.IdleView, error) {
	view := pods.IdleView{Issue: issue, Project: project}
	var issueGeneration, rootGeneration int64
	var issuePhase, rootPhase, heldFrom string
	var running []byte
	err := tx.QueryRow(ctx, string(idleIssueSQL), issue, project).Scan(
		&view.Tree, &issuePhase, &heldFrom, &view.Status, &issueGeneration, &view.LingerUntil,
		&rootPhase, &view.Root.Status, &rootGeneration, &view.Root.LingerUntil,
		&view.Root.AwaitingPerson, &view.Root.Answered, &view.RetroHolds, &view.CheckOpen, &running)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return view, nil
	case err != nil:
		return pods.IdleView{}, fmt.Errorf("read %s for its idle view: %w", issue, err)
	}
	view.Found = true
	view.Phase, view.Root.Phase, view.HeldFrom = phase.Phase(issuePhase), phase.Phase(rootPhase), phase.Phase(heldFrom)
	if view.Running, view.Planned, err = pods.DecodeRunning(running); err != nil {
		return pods.IdleView{}, fmt.Errorf("read %s for its idle view: %w", issue, err)
	}
	view.Generation, view.Root.Generation = uint64(issueGeneration), uint64(rootGeneration)
	var served []supervise.Claim

	claims, err := tx.Query(ctx, `select c.token, c.role, c.state, c.plugin_contract,
		c.last_start_row, c.activity_at, c.activity_background, c.activity_kinds, c.activity_next_reminder_at,
		c.update_round, c.updated_at, c.locator is not null, c.suspended_by,
		greatest(d.delivered_at, d.confirmed_at), c.last_turn_start,
		c.serving_generation, c.served_entry, c.role_entries, c.update_signalled_at,
		d.delivery_id is not null, coalesce(d.delivery_id, ''), coalesce(d.phase, ''), coalesce(d.generation, 0), coalesce(d.entry, 0),
		d.delivered_at, d.confirmed_at, coalesce(d.prompted, false), coalesce(d.role, '')
		from claims c left join pending_task_deliveries d on d.claim_token = c.token
		where c.project = $1 and c.issue = $2 order by c.token`, project, issue)
	if err != nil {
		return pods.IdleView{}, fmt.Errorf("read the claims of %s for its idle view: %w", issue, err)
	}
	defer claims.Close()
	for claims.Next() {
		var c pods.IdleClaim
		var of supervise.Claim
		var pending supervise.Delivery
		var servingGeneration, pendingGeneration int64
		var roleEntries []byte
		var pendingPhase, pendingRole string
		var hasPending bool
		var delivered, confirmed *time.Time
		var token, role, state, kinds, suspendedBy string
		var activityAt, reminder, lastTurn, lastTurnStart *time.Time
		if err := claims.Scan(&token, &role, &state, &c.PluginContract, &c.LastStartRow,
			&activityAt, &c.ActivityBackground, &kinds, &reminder, &c.UpdateRound, &c.UpdatedAt,
			&c.HasProcess, &suspendedBy, &lastTurn, &lastTurnStart,
			&servingGeneration, &of.ServedEntry, &roleEntries, &of.UpdateSignalledAt,
			&hasPending, &pending.ID, &pendingPhase, &pendingGeneration, &pending.Entry,
			&delivered, &confirmed, &pending.Prompted, &pendingRole); err != nil {
			return pods.IdleView{}, fmt.Errorf("read the claims of %s for its idle view: %w", issue, err)
		}
		c.Token, c.Role, c.State = claim.Token(token), claim.Role(role), supervise.ClaimState(state)
		c.SuspendedBy = supervise.SuspendSource(suspendedBy)
		c.ActivityAt, c.ActivityNextReminderAt, c.LastTurnAt = orZero(activityAt), orZero(reminder), orZero(lastTurn)
		c.LastTurnStart = orZero(lastTurnStart)
		if kinds != "" {
			c.ActivityKinds = strings.Split(kinds, ",")
		}
		view.Claims = append(view.Claims, c)
		of.Token, of.Role, of.ServingGeneration, of.UpdateRound = c.Token, c.Role, uint64(servingGeneration), c.UpdateRound
		if of.RoleEntries, err = supervise.DecodeRoleEntries(roleEntries); err != nil {
			return pods.IdleView{}, fmt.Errorf("read the entries of claim %s for its idle view: %w", token, err)
		}
		if hasPending {
			pending.Phase, pending.Role, pending.Generation = phase.Phase(pendingPhase), claim.Role(pendingRole), uint64(pendingGeneration)
			pending.DeliveredAt, pending.ConfirmedAt = orZero(delivered), orZero(confirmed)
			of.Pending = &pending
		}
		served = append(served, of)
	}
	if err := claims.Err(); err != nil {
		return pods.IdleView{}, fmt.Errorf("read the claims of %s for its idle view: %w", issue, err)
	}
	if records != nil {
		if err := records(ctx, tx, issue, view.Generation, view.StepStanding, view.Claims); err != nil {
			return pods.IdleView{}, fmt.Errorf("read the record of %s's roles for its idle view: %w", issue, err)
		}
	}
	for i := range view.Claims {
		at := view.Phase
		if view.Claims[i].WorkTask != "" {
			at = view.Claims[i].WorkPhase
		}
		view.Claims[i].ReadServing(served[i], view.Generation, at)
	}

	if err := tx.QueryRow(ctx, `select
		exists (select 1 from outbox where issue = $1 and `+string(idleWaitingRow)+`),
		exists (select 1 from outbox where issue = $1 and kind = 'supervise'
			and payload->>'op' in ('suspend', 'issue_close', 'tree_close', 'release')),
		exists (select 1 from outbox where issue = $1 and kind = 'issue_suspend'),
		exists (select 1 from production_checks where issue = $1 and closed_at is null and look_open),
		exists (select 1 from outbox where issue = $1 and kind = 'issue_bundle')`,
		issue, idleWaitingKinds).Scan(&view.Waiting, &view.RoleStopQueued,
		&view.IssueSuspendQueued, &view.CheckLookOpen, &view.WorkspaceCheckQueued); err != nil {
		return pods.IdleView{}, fmt.Errorf("read the queued rows of %s for its idle view: %w", issue, err)
	}
	waitingForPod, err := tx.Query(ctx, `select payload->>'role', coalesce(payload->>'claim', '') from outbox
		where issue = $1 and `+pods.StartWaitsForPodSQL("outbox")+` order by id`, issue)
	if err != nil {
		return pods.IdleView{}, fmt.Errorf("read the starts of %s that wait for its pod: %w", issue, err)
	}
	starts, err := pgx.CollectRows(waitingForPod, func(row pgx.CollectableRow) (pods.PodWaitingStart, error) {
		var role, claimed string
		if err := row.Scan(&role, &claimed); err != nil {
			return pods.PodWaitingStart{}, err
		}
		_, slot, err := claim.ResolveSlot(project, issue, claim.Role(role), claim.Token(claimed))
		if err != nil {
			return pods.PodWaitingStart{}, err
		}
		return pods.PodWaitingStart{Role: claim.Role(role), Slot: slot}, nil
	})
	if err != nil {
		return pods.IdleView{}, fmt.Errorf("read the starts of %s that wait for its pod: %w", issue, err)
	}
	for _, start := range starts {
		if !slices.Contains(view.WaitingStarts, start) {
			view.WaitingStarts = append(view.WaitingStarts, start)
		}
	}
	if err := tx.QueryRow(ctx, `select coalesce((select reason from pod_holds
		where project = $1 and issue = $2 and not ended order by id desc limit 1), '')`,
		project, issue).Scan(&view.HeldFor); err != nil {
		return pods.IdleView{}, fmt.Errorf("read the running hold streak of %s: %w", issue, err)
	}
	if err := tx.QueryRow(ctx, `select exists (select 1 from issue_releases where project = $1 and issue = $2)`,
		project, issue).Scan(&view.Releasing); err != nil {
		return pods.IdleView{}, fmt.Errorf("read whether %s is being released: %w", issue, err)
	}
	view.Declined, err = readIdleDecline(ctx, tx, project, issue)
	if err != nil {
		return pods.IdleView{}, fmt.Errorf("read the declined release of %s: %w", issue, err)
	}
	var pauseRolesOnly []string
	if err := tx.QueryRow(ctx, `select
		exists (select 1 from project_pauses where project = upper($1) and lower(project) = $1 and ended_at is null),
		exists (select 1 from project_pause_pod_holds where project = upper($1) and lower(project) = $1 and issue = $2 and ended_at is null),
		`+unusedPausePod("$1", "$2")+`,
		case when `+pausePodNeededOnlyByRoles("$1", "$2")+`
			then `+pausePodRolesNeeded("$1", "$2")+` else '{}'::text[] end`,
		project, issue).Scan(&view.Paused, &view.PauseHeld, &view.PauseUnused, &pauseRolesOnly); err != nil {
		return pods.IdleView{}, fmt.Errorf("read whether a pause holds %s: %w", issue, err)
	}
	if view.PauseHeld && !view.PauseUnused && len(pauseRolesOnly) > 0 {
		view.PauseRolesOnly = claimRoles(pauseRolesOnly)
	}
	stops, err := issuePauseStopPodsTx(ctx, tx, project, issue)
	if err != nil {
		return pods.IdleView{}, err
	}
	view.PauseStops = stops
	holding, err := openPodHold(ctx, tx, project, issue)
	if err != nil {
		return pods.IdleView{}, err
	}
	view.Holding = holding
	return view, nil
}
