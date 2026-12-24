package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/store/noticelog"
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
		and c.state not in ('queued', 'failed'))`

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
	Generation uint64
	Close      bool
	Rows       []IdleReleaseRow
}

type IdleReleaseDecide = func(pods.IdleView) (IdleReleaseMark, error)

const releaseKindUnowned = "unowned"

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
		and c.state not in ('queued', 'failed'))`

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

var errReleaseInOpenTransaction = errors.New("a pod's release opens its own transactions, and is refused inside an open one")

func (s *Store) ReleaseIdleIssue(ctx context.Context, project, issue string, decide IdleReleaseDecide, marked func(ctx context.Context) error) (bool, error) {
	if project == "" || issue == "" {
		return false, errors.New("an idle release needs its project and its issue")
	}
	if pg.CommitScoped(ctx) {
		return false, fmt.Errorf("release the idle pod of %s: %w", issue, errReleaseInOpenTransaction)
	}
	var view pods.IdleView
	if err := TransactWith(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		view, err = readIdleView(ctx, tx, project, issue)
		return err
	}); err != nil {
		return false, fmt.Errorf("release the idle pod of %s: %w", issue, err)
	}
	mark, err := decide(view)
	if err != nil {
		return false, fmt.Errorf("release the idle pod of %s: %w", issue, err)
	}
	if !idleMarkWrites(view, mark) {
		return false, nil
	}
	var wrote bool
	if err := TransactScoped(ctx, s.pool, "release an idle pod", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if wrote, err = releaseIdleIssueTx(ctx, tx, project, issue, decide); err != nil || !wrote || marked == nil {
			return err
		}
		return marked(ctx)
	}); err != nil {
		return false, fmt.Errorf("release the idle pod of %s: %w", issue, err)
	}
	return wrote, nil
}

func idleMarkWrites(view pods.IdleView, mark IdleReleaseMark) bool {
	return len(mark.Rows) != 0 && !view.Releasing && !view.Paused
}

func (s *Store) ReleaseIdleIssueTx(ctx context.Context, tx pgx.Tx, project, issue string, decide IdleReleaseDecide) (bool, error) {
	if project == "" || issue == "" {
		return false, errors.New("an idle release needs its project and its issue")
	}
	marked, err := releaseIdleIssueTx(ctx, tx, project, issue, decide)
	if err != nil {
		return false, fmt.Errorf("release the idle pod of %s: %w", issue, err)
	}
	return marked, nil
}

func releaseIdleIssueTx(ctx context.Context, tx pgx.Tx, project, issue string, decide IdleReleaseDecide) (bool, error) {
	if err := treelock.Ensure(ctx, tx); err != nil {
		return false, err
	}
	if err := refuseWhileProjectReleasing(ctx, tx, project); err != nil {
		return false, err
	}
	view, err := readIdleView(ctx, tx, project, issue)
	if err != nil {
		return false, err
	}
	mark, err := decide(view)
	if err != nil {
		return false, err
	}
	if !idleMarkWrites(view, mark) {
		return false, nil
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
	if _, err := tx.Exec(ctx, `insert into issue_releases
			(project, issue, generation, first_row, boundary_row, last_row, started_row, role, kind, marked_at, turn_start, teardown)
			values ($1, $2, $3, $4, $5, $6, $7, '', $8, now(), $9, $10)`,
		project, issue, int64(mark.Generation), first, boundary, last, started, releaseKindUnowned, turned,
		string(TeardownNotReached)); err != nil {
		return false, fmt.Errorf("mark the release of %s: %w", issue, err)
	}
	return true, nil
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
	return s.declinePodDelete(ctx, project, issue, decline, "record the update round's keep of")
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
		dc.id, dc.started_row, dc.turn_start
		from idle_release_declines d `+declineConfirmation+`
		where d.project = $1 and d.issue = $2`, project, issue).Scan(&declined.At,
		&declined.CheckedAt, &declined.Reason, &declined.StartedRow, &declined.PodUID, &declined.Work,
		&confirmation, &confirmedRow, &confirmedTurn)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return pods.IdleDecline{}, err
	}
	declined.Confirmation = confirmationOfDecline(declined.PodUID, confirmation, confirmedRow, confirmedTurn)
	return declined, nil
}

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
			and case when $4 then role = $5 and reason = $6 else role <> $5 end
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
		err := tx.QueryRow(ctx, `select head = $3 and commits = $4 and changed = $5 and role = $6 and claim = $7
			from idle_release_declines where project = $1 and issue = $2 for update`,
			project, issue, decline.Head, decline.Commits, decline.Changed, string(decline.Role), string(named)).Scan(&same)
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
			set told_pod = case when $3 then $4 when told_pod = '' and $4 <> '' then $4 else told_pod end
			where project = $1 and issue = $2`, project, issue, tells, decline.PodUID); err != nil {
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

var idleIssueSQL = builtSQL(`with claims as materialized (
		select token, role from claims where issue = $1 and project = $2)
	select i.tree, i.phase, coalesce(i.held_from, ''), i.status, i.generation, i.linger_until,
		root.phase, root.status, root.tree_generation, root.linger_until,
		` + string(retroHoldsPod) + `, ` + checkHoldsPod + `, ` + pods.RunningColumn("i.key", "i.generation") + `
		from issues i join issues root on root.key = i.tree where i.key = $1 and lower(i.project) = $2`)

func readIdleView(ctx context.Context, tx pgx.Tx, project, issue string) (pods.IdleView, error) {
	view := pods.IdleView{Issue: issue, Project: project}
	var issueGeneration, rootGeneration int64
	var issuePhase, rootPhase, heldFrom string
	var running []byte
	err := tx.QueryRow(ctx, string(idleIssueSQL), issue, project).Scan(
		&view.Tree, &issuePhase, &heldFrom, &view.Status, &issueGeneration, &view.LingerUntil,
		&rootPhase, &view.Root.Status, &rootGeneration, &view.Root.LingerUntil,
		&view.RetroHolds, &view.CheckOpen, &running)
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

	claims, err := tx.Query(ctx, `select c.token, c.role, c.state,
		c.last_start_row, c.activity_at, c.activity_background, c.activity_kinds,
		c.updated_at, c.locator is not null,
		greatest(d.delivered_at, d.confirmed_at), c.last_turn_start
		from claims c left join pending_task_deliveries d on d.claim_token = c.token
		where c.project = $1 and c.issue = $2 order by c.token`, project, issue)
	if err != nil {
		return pods.IdleView{}, fmt.Errorf("read the claims of %s for its idle view: %w", issue, err)
	}
	defer claims.Close()
	for claims.Next() {
		var c pods.IdleClaim
		var token, role, state, kinds string
		var activityAt, lastTurn, lastTurnStart *time.Time
		if err := claims.Scan(&token, &role, &state, &c.LastStartRow,
			&activityAt, &c.ActivityBackground, &kinds, &c.UpdatedAt,
			&c.HasProcess, &lastTurn, &lastTurnStart); err != nil {
			return pods.IdleView{}, fmt.Errorf("read the claims of %s for its idle view: %w", issue, err)
		}
		c.Token, c.Role, c.State = claim.Token(token), claim.Role(role), supervise.ClaimState(state)
		c.ActivityAt, c.LastTurnAt = orZero(activityAt), orZero(lastTurn)
		c.LastTurnStart = orZero(lastTurnStart)
		if kinds != "" {
			c.ActivityKinds = strings.Split(kinds, ",")
		}
		view.Claims = append(view.Claims, c)
	}
	if err := claims.Err(); err != nil {
		return pods.IdleView{}, fmt.Errorf("read the claims of %s for its idle view: %w", issue, err)
	}

	if err := tx.QueryRow(ctx, `select
		exists (select 1 from outbox where issue = $1 and `+string(idleWaitingRow)+`),
		exists (select 1 from outbox where issue = $1 and kind = 'supervise'
			and payload->>'op' in ('end_session', 'issue_close', 'tree_close')),
		exists (select 1 from outbox where issue = $1 and kind = 'issue_suspend'),
		exists (select 1 from production_checks where issue = $1 and closed_at is null and look_open),
		exists (select 1 from outbox where issue = $1 and kind = 'issue_bundle')`,
		issue, idleWaitingKinds).Scan(&view.Waiting, &view.RoleStopQueued,
		&view.IssueSuspendQueued, &view.CheckLookOpen, &view.WorkspaceCheckQueued); err != nil {
		return pods.IdleView{}, fmt.Errorf("read the queued rows of %s for its idle view: %w", issue, err)
	}
	if err := tx.QueryRow(ctx, `select exists (select 1 from issue_releases where project = $1 and issue = $2)`,
		project, issue).Scan(&view.Releasing); err != nil {
		return pods.IdleView{}, fmt.Errorf("read whether %s is being released: %w", issue, err)
	}
	view.Declined, err = readIdleDecline(ctx, tx, project, issue)
	if err != nil {
		return pods.IdleView{}, fmt.Errorf("read the declined release of %s: %w", issue, err)
	}
	if err := tx.QueryRow(ctx, `select exists (select 1 from project_pauses
		where project = upper($1) and lower(project) = $1 and ended_at is null)`, project).Scan(&view.Paused); err != nil {
		return pods.IdleView{}, fmt.Errorf("read whether %s's project is paused: %w", issue, err)
	}
	holding, err := openPodHold(ctx, tx, project, issue)
	if err != nil {
		return pods.IdleView{}, err
	}
	view.Holding = holding
	return view, nil
}
