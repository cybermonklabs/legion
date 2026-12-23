package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

func LockIssueForPause(ctx context.Context, tx pgx.Tx, issue string) error {
	if !claim.IsIssueKey(issue) {
		return refusedRow(supervise.RulePauseStop, "lock %q for its pod hold: not an issue key", issue)
	}
	if err := pg.TakeLock(ctx, tx, pg.KeyPauseIssue, issue); err != nil {
		return fmt.Errorf("lock %s for its pod hold: %w", issue, err)
	}
	return nil
}

type PausePodHoldEnd string

const (
	PausePodHoldResumed PausePodHoldEnd = "resumed"
	PausePodHoldReady   PausePodHoldEnd = "ready"
	PausePodHoldDeleted PausePodHoldEnd = "deleted"
)

type PausePodHold struct {
	ID              int64
	Pause           int64
	UnusedSince     time.Time
	Project         string
	Issue           string
	HeldAt          time.Time
	EndedAt         time.Time
	End             PausePodHoldEnd
	LetOut          time.Time
	Owed            []claim.Role
	ClaimsOnlySince time.Time
	ClaimsOnly      []claim.Token
	Decline         pods.IdleDecline
	RolesOnlySince  time.Time
	RolesOnly       []claim.Role
}

const pausePodHoldColumns = `h.id, h.pause_id, h.project, h.issue, h.held_at, h.ended_at, coalesce(h.ended_why, '')`

func scanPausePodHold(row pgx.Row, extra ...any) (PausePodHold, error) {
	var h PausePodHold
	var end string
	var ended *time.Time
	if err := row.Scan(append([]any{&h.ID, &h.Pause, &h.Project, &h.Issue, &h.HeldAt, &ended, &end}, extra...)...); err != nil {
		return PausePodHold{}, err
	}
	h.End, h.EndedAt = PausePodHoldEnd(end), orZero(ended)
	return h, nil
}

func scanOwedPausePodHold(row pgx.Row, extra ...any) (PausePodHold, error) {
	var owed []string
	h, err := scanPausePodHold(row, append([]any{&owed}, extra...)...)
	if err != nil {
		return PausePodHold{}, err
	}
	h.Owed = claimRoles(owed)
	return h, nil
}

func claimRoles(names []string) []claim.Role {
	if len(names) == 0 {
		return nil
	}
	roles := make([]claim.Role, len(names))
	for i, role := range names {
		roles[i] = claim.Role(role)
	}
	return roles
}

func OpenPausePodHoldTx(ctx context.Context, tx pgx.Tx, held Pause, issue string, at time.Time) (bool, error) {
	var id int64
	err := tx.QueryRow(ctx, `insert into project_pause_pod_holds (pause_id, project, issue, held_at)
		values ($1, $2, $3, $4) on conflict do nothing returning id`, held.ID, held.Project, issue, at).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("hold the pod of %s for pause %d: %w", issue, held.ID, err)
	}
	return true, nil
}

func (s *Store) EndPausePodHold(ctx context.Context, project, issue string, end PausePodHoldEnd, at time.Time) (bool, error) {
	var ended bool
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		ended, err = EndPausePodHoldTx(ctx, tx, project, issue, end, at)
		return err
	})
	return ended, err
}

func EndPausePodHoldTx(ctx context.Context, tx pgx.Tx, project, issue string, end PausePodHoldEnd, at time.Time) (bool, error) {
	if err := validPausePodHoldEnd(issue, end); err != nil {
		return false, err
	}
	if err := LockIssueForPause(ctx, tx, issue); err != nil {
		return false, err
	}
	tag, err := tx.Exec(ctx, `update project_pause_pod_holds set ended_at = $3, ended_why = $4
		where project = $1 and issue = $2 and ended_at is null`, project, issue, at, string(end))
	if err != nil {
		return false, fmt.Errorf("end the pod hold of %s: %w", issue, err)
	}
	return tag.RowsAffected() > 0, nil
}

func validPausePodHoldEnd(issue string, end PausePodHoldEnd) error {
	switch end {
	case PausePodHoldResumed, PausePodHoldReady, PausePodHoldDeleted:
		return nil
	}
	return fmt.Errorf("end the pod hold of %s: %q is no reason a hold ends", issue, end)
}

func (s *Store) PausePodHoldOf(ctx context.Context, project, issue string) (PausePodHold, bool, error) {
	var h PausePodHold
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var unused, rolesOnlySince *time.Time
		var rolesOnly []string
		var err error
		h, err = scanPausePodHold(tx.QueryRow(ctx, `select `+pausePodHoldColumns+`, `+string(holdUnusedSince)+`,
				`+string(holdRolesOnlySince)+`, ro.roles_only
			from project_pause_pod_holds h
			join project_pauses p on p.id = h.pause_id
			cross join lateral (select `+pausePodRolesNeeded("lower(h.project)", "h.issue")+` as roles_only) ro
			where h.project = $1 and h.issue = $2 and h.ended_at is null`, project, issue),
			&unused, &rolesOnlySince, &rolesOnly)
		if err != nil {
			return err
		}
		h.UnusedSince = orZero(unused)
		if rolesOnlySince != nil {
			h.RolesOnlySince = *rolesOnlySince
			h.RolesOnly = claimRoles(rolesOnly)
		}
		return nil
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return PausePodHold{}, false, nil
	}
	if err != nil {
		return PausePodHold{}, false, fmt.Errorf("read the pod hold of %s: %w", issue, err)
	}
	return h, true, nil
}

func (s *Store) OpenPausePodHolds(ctx context.Context, project string) ([]PausePodHold, error) {
	var holds []PausePodHold
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		holds, err = openPausePodHolds(ctx, tx, project)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("read the pod holds of %s: %w", project, err)
	}
	return holds, nil
}

func openPausePodHolds(ctx context.Context, tx pgx.Tx, project string) ([]PausePodHold, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `select `+pausePodHoldColumns+` from project_pause_pod_holds h
		where project = $1 and ended_at is null order by issue`, project)
	if err != nil {
		return nil, err
	}
	return pgx.AppendRows([]PausePodHold(nil), rows, func(row pgx.CollectableRow) (PausePodHold, error) { return scanPausePodHold(row) })
}

const owedRolesOfHold = `coalesce((select array_agg(distinct r.role order by r.role) from pod_resumes r
		where r.project = lower(h.project) and r.issue = h.issue and ` + holdsPauses + `
		and r.first_turn_at is null and r.closed_at is null and r.pod_ready_at is null), '{}')`

func unusedPausePod(project, issue string) string {
	return pausePodNeededOnlyByClaims(project, issue) + `
		and not exists (select 1 from claims c where c.project = ` + project + ` and c.issue = ` + issue + ` and ` + claimMayRun + ` offset 0)
		and not exists (` + pauseOwesLaunch(project, issue) + ` offset 0)`
}

func pausePodNeededOnlyByClaims(project, issue string) string {
	return `not exists (select 1 from project_pauses active where active.project = upper(` + project + `) and lower(active.project) = ` + project + ` and active.ended_at is null offset 0)
		and not exists (select 1 from outbox o where o.issue = ` + issue + ` and o.held_by_pause is not null offset 0)
		and not exists (` + pauseOwesLaunch(project, issue) + ` and not exists (select 1 from claims oc
			where oc.project = ` + project + ` and oc.issue = ` + issue + ` and oc.token = owed.claim offset 0) offset 0)`
}

func pausePodNeededOnlyByRoles(project, issue string) string {
	return `not exists (select 1 from project_pauses active where active.project = upper(` + project + `) and lower(active.project) = ` + project + ` and active.ended_at is null offset 0)
		and not exists (select 1 from outbox o where o.issue = ` + issue + ` and o.held_by_pause is not null offset 0)
		and not exists (select 1 from claims c where c.project = ` + project + ` and c.issue = ` + issue + ` and c.locator is not null offset 0)`
}

func pausePodRolesNeeded(project, issue string) string {
	return `coalesce((select array_agg(distinct role order by role) from (
		select c.role from claims c where c.project = ` + project + ` and c.issue = ` + issue + ` and ` + claimMayRun + ` and c.locator is null
		union
		select owed.role from pod_resumes owed where ` + pauseOwesLaunchWhere(project, issue) + `
	) needed), '{}')`
}

func pauseOwesLaunch(project, issue string) string {
	return `select 1 from pod_resumes owed where ` + pauseOwesLaunchWhere(project, issue)
}

func pauseOwesLaunchWhere(project, issue string) string {
	return `owed.project = ` + project + ` and owed.issue = ` + issue + `
			and owed.pause_id is not null and owed.first_turn_at is null and owed.closed_at is null and owed.pod_ready_at is null`
}

func (s *Store) PausePodHoldsSince(ctx context.Context, project string, since, now time.Time, issues []string) ([]PausePodHold, error) {
	var holds []PausePodHold
	args := []any{project, since, now}
	ofIssues := ""
	if len(issues) > 0 {
		ofIssues = " and h.issue = any($4::text[])"
		args = append(args, issues)
	}
	candidates := `with recursive standing_holds as (
		(select h.issue, h.id from project_pause_pod_holds h
			where h.project = $1` + ofIssues + ` and h.ended_at is null order by h.issue limit 1)
		union all
		select next.issue, next.id from standing_holds previous
			cross join lateral (select h.issue, h.id from project_pause_pod_holds h
				where h.project = $1` + ofIssues + ` and h.ended_at is null and h.issue > previous.issue
				order by h.issue limit 1) next
	), candidate_holds as materialized (
		select id from standing_holds
		union
		select h.id from project_pause_pod_holds h
			where h.project = $1` + ofIssues + ` and h.ended_at > $2
		union
		select h.id from pod_resumes r
			join project_pause_pod_holds h on h.pause_id = r.pause_id and h.issue = r.issue
			where h.project = $1` + ofIssues + ` and r.project = lower($1) and r.pause_id is not null and h.ended_at <= $2
			and (r.clock_at > $2 or
				(r.queued and r.first_turn_at is null and r.closed_at is null and $3::timestamptz > $2) or
				(r.first_turn_at is null and r.closed_at is null and r.pod_ready_at is null))
	) `
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		if err := treelock.ProjectRead(ctx); err != nil {
			return err
		}
		query := strings.Join([]string{
			candidates, `select `, pausePodHoldColumns, `,
				o.owed_roles, l.let_out,
				`, string(holdUnusedSince), `,
				`, string(holdRolesOnlySince), `, ro.roles_only,
				case when h.ended_at is null and p.ended_at is not null and k.kept is not null
					and `, pausePodNeededOnlyByClaims("lower(h.project)", "h.issue"), `
					then `, holdEnded, ` end,
				k.kept,
				d.declined_at, d.checked_at, d.reason, d.started_row, d.pod_uid, d.commits > 0 or d.changed,
				`, declineLaunchWaitTold, `, dc.id, dc.started_row, dc.turn_start
			from candidate_holds candidate
			cross join lateral (select * from project_pause_pod_holds h where h.id = candidate.id offset 0) h
			cross join lateral (select * from project_pauses p where p.id = h.pause_id offset 0) p
			cross join lateral (select `, owedRolesOfHold, ` as owed_roles) o
			cross join lateral (select `, pausePodRolesNeeded("lower(h.project)", "h.issue"), ` as roles_only) ro
			left join lateral (select max(case when r.queued and r.first_turn_at is null and r.closed_at is null
						then $3::timestamptz else r.clock_at end) as let_out
				from pod_resumes r
				where r.project = lower(h.project) and r.issue = h.issue and `, holdsPauses, `) l on true
			left join lateral (select array_agg(c.token order by c.token) as kept
				from claims c
				where c.project = lower(h.project) and c.issue = h.issue
					and (`, claimMayRun, ` or exists (`, pauseOwesLaunch("lower(h.project)", "h.issue"), ` and owed.claim = c.token))) k on true
			left join idle_release_declines d on d.project = lower(h.project) and d.issue = h.issue
				and h.ended_at is null and k.kept is not null
			`, declineConfirmation, `
			where h.project = $1`, ofIssues, ` and (h.ended_at is null or h.ended_at > $2 or l.let_out > $2 or cardinality(o.owed_roles) > 0)
			order by h.issue, h.held_at`,
		}, "")
		rows, err := tx.Query(ctx, query, args...)
		if err != nil {
			return err
		}
		holds, err = pgx.AppendRows(holds, rows, func(row pgx.CollectableRow) (PausePodHold, error) {
			var letOut, unused, rolesOnlySince, claimsOnly, declinedAt, checkedAt, confirmedTurn *time.Time
			var rolesOnly, kept []string
			var reason, declinePod *string
			var startedRow, confirmation, confirmedRow *int64
			var work, launchWaitTold *bool
			h, err := scanOwedPausePodHold(row, &letOut, &unused, &rolesOnlySince, &rolesOnly, &claimsOnly, &kept,
				&declinedAt, &checkedAt, &reason, &startedRow, &declinePod, &work, &launchWaitTold,
				&confirmation, &confirmedRow, &confirmedTurn)
			if err != nil {
				return PausePodHold{}, err
			}
			h.LetOut, h.UnusedSince = orZero(letOut), orZero(unused)
			if rolesOnlySince != nil {
				h.RolesOnlySince = *rolesOnlySince
				h.RolesOnly = claimRoles(rolesOnly)
			}
			if claimsOnly != nil {
				h.ClaimsOnlySince = *claimsOnly
				h.ClaimsOnly = make([]claim.Token, len(kept))
				for i, token := range kept {
					h.ClaimsOnly[i] = claim.Token(token)
				}
				if declinedAt != nil {
					h.Decline = pods.IdleDecline{At: *declinedAt, CheckedAt: orZero(checkedAt), Reason: *reason,
						StartedRow: *startedRow, PodUID: *declinePod, Work: *work, LaunchWaitTold: *launchWaitTold,
						Confirmation: confirmationOfDecline(*declinePod, confirmation, confirmedRow, confirmedTurn)}
				}
			}
			return h, nil
		})
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("read the pod holds of %s since %s: %w", project, since.Format(time.RFC3339), err)
	}
	return holds, nil
}

const holdsPauses = `(r.pause_id = h.pause_id or (h.ended_at is null and r.pause_id > h.pause_id
	and not exists (select 1 from project_pause_pod_holds own where own.pause_id = r.pause_id and own.issue = h.issue)))`

const holdEnded = `(select max(latest.ended_at) from project_pauses latest where latest.project = h.project and latest.id >= h.pause_id and latest.ended_at is not null)`

var holdUnusedSince = builtSQL(`case when h.ended_at is null and p.ended_at is not null
		and ` + unusedPausePod("lower(h.project)", "h.issue") + `
		then ` + holdEnded + ` end`)

var holdRolesOnlySince = builtSQL(`case when h.ended_at is null and p.ended_at is not null
		and cardinality(ro.roles_only) > 0
		and ` + pausePodNeededOnlyByRoles("lower(h.project)", "h.issue") + `
		then ` + holdEnded + ` end`)

func (s *Store) EndLivePausePodHold(ctx context.Context, project, issue string, end PausePodHoldEnd, at time.Time) (bool, error) {
	if err := validPausePodHoldEnd(issue, end); err != nil {
		return false, err
	}
	var ended bool
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := LockIssueForPause(ctx, tx, issue); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `update project_pause_pod_holds h set ended_at = $3, ended_why = $4
			where lower(h.project) = $1 and h.issue = $2 and h.ended_at is null
			and exists (select 1 from claims c where c.project = $1 and c.issue = h.issue and c.state <> all($5)
				and not (c.state = any($6) and c.locator is null))`,
			project, issue, at, string(end), goneStates(), notStartedStates())
		if err != nil {
			return fmt.Errorf("end the pod hold of %s: %w", issue, err)
		}
		ended = tag.RowsAffected() > 0
		return nil
	})
	return ended, err
}

func notStartedStates() []string {
	return claimStateNames([]supervise.ClaimState{supervise.StateQueued, supervise.StateLaunching})
}

func endTreePausePodHoldsTx(ctx context.Context, tx pgx.Tx, project, tree string, at time.Time) error {
	rows, err := tx.Query(ctx, `select h.project, h.issue from project_pause_pod_holds h
		where lower(h.project) = $1 and h.ended_at is null
		and (exists (select 1 from issues i where i.key = h.issue and i.project = h.project and i.tree = $2)
			or exists (select 1 from claims c where c.project = $1 and c.issue = h.issue and c.tree = $2))
		order by h.issue`, project, tree)
	if err != nil {
		return fmt.Errorf("read the pod holds of tree %s: %w", tree, err)
	}
	type held struct{ project, issue string }
	holds, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (held, error) {
		var h held
		err := row.Scan(&h.project, &h.issue)
		return h, err
	})
	if err != nil {
		return fmt.Errorf("read the pod holds of tree %s: %w", tree, err)
	}
	for _, h := range holds {
		if _, err := EndPausePodHoldTx(ctx, tx, h.project, h.issue, PausePodHoldDeleted, at); err != nil {
			return err
		}
	}
	return nil
}
