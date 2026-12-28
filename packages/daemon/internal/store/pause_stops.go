package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

type PauseStopEnd string

const (
	PauseStopStopped   PauseStopEnd = "stopped"
	PauseStopTakenOver PauseStopEnd = "taken_over"
	PauseStopFailed    PauseStopEnd = "failed"
	PauseStopCancelled PauseStopEnd = "cancelled"
)

type PauseStop struct {
	ID         int64
	Pause      int64
	Claim      claim.Token
	Issue      string
	Role       claim.Role
	AskedAt    time.Time
	EndedAt    time.Time
	End        PauseStopEnd
	LaunchOwed bool
}

const pauseStopColumns = `id, pause_id, claim, issue, role, asked_at, ended_at, coalesce(ended_as, ''), launch_owed`

func scanPauseStops(rows pgx.Rows) ([]PauseStop, error) {
	defer rows.Close()
	var stops []PauseStop
	for rows.Next() {
		var s PauseStop
		var token, role, end string
		var ended *time.Time
		if err := rows.Scan(&s.ID, &s.Pause, &token, &s.Issue, &role, &s.AskedAt, &ended, &end, &s.LaunchOwed); err != nil {
			return nil, err
		}
		s.Claim, s.Role, s.End, s.EndedAt = claim.Token(token), claim.Role(role), PauseStopEnd(end), orZero(ended)
		stops = append(stops, s)
	}
	return stops, rows.Err()
}

func OpenPauseStopTx(ctx context.Context, tx pgx.Tx, held Pause, stop PauseStopClaim, at time.Time) (bool, error) {
	if err := validPauseStopClaim(stop); err != nil {
		return false, err
	}
	var id int64
	err := tx.QueryRow(ctx, `insert into project_pause_stops (pause_id, project, claim, issue, role, asked_at)
		values ($1, $2, $3, $4, $5, $6) on conflict do nothing returning id`,
		held.ID, held.Project, string(stop.Claim), stop.Issue, string(stop.Role), at).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("open pause %d's stop of %s: %w", held.ID, stop.Claim, err)
	}
	return true, nil
}

func validPauseStopClaim(stop PauseStopClaim) error {
	if stop.Claim == "" || !claim.IsIssueKey(stop.Issue) || !claim.IsRole(stop.Role) {
		return refusedRow(supervise.RulePauseStop, "a pause's stop names a claim, its issue and its role; it names %q, %q and %q",
			stop.Claim, stop.Issue, stop.Role)
	}
	return nil
}

func (s *Store) EndPauseStop(ctx context.Context, pause int64, token claim.Token, end PauseStopEnd, at time.Time) (bool, error) {
	switch end {
	case PauseStopStopped, PauseStopTakenOver, PauseStopFailed, PauseStopCancelled:
	default:
		return false, fmt.Errorf("end pause %d's stop of %s: %q is no way a stop ends", pause, token, end)
	}
	var ended bool
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		ended = false
		if end == PauseStopStopped {
			var issue string
			err := tx.QueryRow(ctx, `select issue from project_pause_stops where pause_id = $1 and claim = $2 and ended_at is null`,
				pause, string(token)).Scan(&issue)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			if err := LockIssueForPause(ctx, tx, issue); err != nil {
				return err
			}
		}
		tag, err := tx.Exec(ctx, `update project_pause_stops set ended_at = $3, ended_as = $4
			where pause_id = $1 and claim = $2 and ended_at is null`, pause, string(token), at, string(end))
		ended = tag.RowsAffected() > 0
		return err
	})
	if err != nil {
		return false, fmt.Errorf("end pause %d's stop of %s: %w", pause, token, err)
	}
	return ended, nil
}

func RecordPauseStoppedTx(ctx context.Context, tx pgx.Tx, held Pause, stop PauseStopClaim, pod string, at time.Time, launchOwed bool) (bool, error) {
	if err := validPauseStopClaim(stop); err != nil {
		return false, err
	}
	var newest int64
	var end string
	err := tx.QueryRow(ctx, `select id, coalesce(ended_as, '') from project_pause_stops
		where pause_id = $1 and claim = $2 order by id desc limit 1`, held.ID, string(stop.Claim)).Scan(&newest, &end)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, fmt.Errorf("record pause %d's stop of %s: %w", held.ID, stop.Claim, err)
	}
	found := err == nil
	switch {
	case found && PauseStopEnd(end) == PauseStopStopped:
		_, err = tx.Exec(ctx, `update project_pause_stops set launch_owed = launch_owed or $2,
			pod_uid = coalesce(nullif(pod_uid, ''), nullif($3::text, ''), pod_uid) where id = $1`, newest, launchOwed, pod)
	case found && (end == "" || PauseStopEnd(end) == PauseStopCancelled):
		_, err = tx.Exec(ctx, `update project_pause_stops set ended_at = $2, ended_as = $4, launch_owed = $3,
			pod_uid = nullif($5::text, '') where id = $1`, newest, at, launchOwed, string(PauseStopStopped), pod)
	default:
		_, err = tx.Exec(ctx, `insert into project_pause_stops
			(pause_id, project, claim, issue, role, asked_at, ended_at, ended_as, launch_owed, pod_uid)
			values ($1, $2, $3, $4, $5, $6, $6, $8, $7, nullif($9::text, ''))`,
			held.ID, held.Project, string(stop.Claim), stop.Issue, string(stop.Role), at, launchOwed, string(PauseStopStopped), pod)
	}
	if err != nil {
		return false, fmt.Errorf("record pause %d's stop of %s: %w", held.ID, stop.Claim, err)
	}
	return !found || PauseStopEnd(end) != PauseStopStopped, nil
}

type PauseStopRecord struct {
	Pause      Pause
	Stop       PauseStopClaim
	At         time.Time
	LaunchOwed bool
	HoldPod    bool
	Backstop   *PodWakeBackstop
	PodUID     string
}

func RecordPauseStopTx(ctx context.Context, tx pgx.Tx, rec PauseStopRecord) (bool, error) {
	if b := rec.Backstop; b != nil && (b.Issue != rec.Stop.Issue || b.Role != rec.Stop.Role || b.Claim != rec.Stop.Claim) {
		return false, refusedRow(supervise.RulePauseStop, "pause %d's stop of %s arms the backstop of %s's %s (%s), not of its own claim",
			rec.Pause.ID, rec.Stop.Claim, b.Issue, b.Role, b.Claim)
	}
	first, err := RecordPauseStoppedTx(ctx, tx, rec.Pause, rec.Stop, rec.PodUID, rec.At, rec.LaunchOwed)
	if err != nil || !first {
		return false, err
	}
	if rec.HoldPod {
		if _, err := OpenPausePodHoldTx(ctx, tx, rec.Pause, rec.Stop.Issue, rec.At); err != nil {
			return false, err
		}
	}
	if rec.Backstop != nil && !rec.LaunchOwed {
		if err := armPodBackstop(ctx, tx, *rec.Backstop); err != nil {
			return false, err
		}
	}
	return true, nil
}

const pauseStopPodsSelect = `select distinct s.issue, s.pod_uid from project_pause_stops s
	where s.ended_as = '` + string(PauseStopStopped) + `' and `

func collectPauseStopPods(rows pgx.Rows) (map[string]pods.PauseStopPods, error) {
	defer rows.Close()
	of := map[string]pods.PauseStopPods{}
	for rows.Next() {
		var issue string
		var pod *string
		if err := rows.Scan(&issue, &pod); err != nil {
			return nil, err
		}
		stops := of[issue]
		switch {
		case pod == nil:
			stops = stops.With("")
		case *pod != "":
			stops = stops.With(*pod)
		}
		of[issue] = stops
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return of, nil
}

func (s *Store) PauseStopPodsOf(ctx context.Context, project string, issues []string) (map[string]pods.PauseStopPods, error) {
	var of map[string]pods.PauseStopPods
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, pauseStopPodsSelect+`s.project = $1 and s.issue = any($2::text[])`, project, issues)
		if err != nil {
			return err
		}
		of, err = collectPauseStopPods(rows)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("read the pods the stops of %s's pauses name: %w", project, err)
	}
	return of, nil
}

func issuePauseStopPodsTx(ctx context.Context, tx pgx.Tx, project, issue string) (pods.PauseStopPods, error) {
	rows, err := tx.Query(ctx, pauseStopPodsSelect+`lower(s.project) = $1 and s.issue = $2`, project, issue)
	if err != nil {
		return pods.PauseStopPods{}, fmt.Errorf("read the pods the pause stops of %s name: %w", issue, err)
	}
	of, err := collectPauseStopPods(rows)
	if err != nil {
		return pods.PauseStopPods{}, fmt.Errorf("read the pods the pause stops of %s name: %w", issue, err)
	}
	return of[issue], nil
}

type PauseStopFence struct {
	Pod           string
	AllHeadsClean bool
	Owed          pods.PauseStopPods
}

func (f PauseStopFence) refusesTx(ctx context.Context, tx pgx.Tx, project, issue string) (bool, error) {
	if f.Pod == "" || f.AllHeadsClean {
		return false, nil
	}
	if err := LockIssueForPause(ctx, tx, issue); err != nil {
		return false, err
	}
	if f.Owed.Covers(f.Pod) {
		return true, nil
	}
	stops, err := issuePauseStopPodsTx(ctx, tx, project, issue)
	if err != nil {
		return false, err
	}
	return stops.Covers(f.Pod), nil
}

func (s *Store) BindPauseStopPods(ctx context.Context, project, issue, pod string) error {
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update project_pause_stops s set pod_uid = $3
			where s.ended_as = '`+string(PauseStopStopped)+`' and s.project = $1 and s.issue = $2 and s.pod_uid is null`,
			project, issue, pod)
		return err
	})
	if err != nil {
		return fmt.Errorf("bind the pause stops of %s to pod %q: %w", issue, pod, err)
	}
	return nil
}

func OpenPauseStopsTx(ctx context.Context, tx pgx.Tx, pause int64) ([]PauseStop, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `select `+pauseStopColumns+` from project_pause_stops
		where pause_id = $1 and ended_at is null order by id`, pause)
	if err != nil {
		return nil, fmt.Errorf("read the open stops of pause %d: %w", pause, err)
	}
	stops, err := scanPauseStops(rows)
	if err != nil {
		return nil, fmt.Errorf("read the open stops of pause %d: %w", pause, err)
	}
	return stops, nil
}

func (s *Store) OwedLaunchesWithNoIssueRecord(ctx context.Context, held Pause) ([]claim.Token, error) {
	var tokens []string
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		if err := treelock.ProjectRead(ctx); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `select distinct s.claim from project_pause_stops s
			join claims c on c.token = s.claim
			where s.project = $1 and (s.pause_id = $2 or s.ended_at >= $3) and s.ended_as = $4 and s.launch_owed
				and c.state = $5 and c.suspended_by = $6
				and not exists (select 1 from issues i where i.key = s.issue and i.project = s.project)
			order by s.claim`, held.Project, held.ID, held.Since, string(PauseStopStopped),
			string(supervise.StateSuspended), string(supervise.SuspendedByReleased))
		if err != nil {
			return err
		}
		tokens, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("read the launches pause %d owes claims of no issue record: %w", held.ID, err)
	}
	owed := make([]claim.Token, len(tokens))
	for i, token := range tokens {
		owed[i] = claim.Token(token)
	}
	return owed, nil
}

const podReleaseEnded = `coalesce(greatest(
	(select max(r.at) from pod_releases r where r.project = $1 and r.issue = $2),
	(select max(g.at) from pod_release_give_ups g where g.project = $1 and g.issue = $2)), '-infinity'::timestamptz)`

func (s *Store) StoppedByAPause(ctx context.Context, project, issue string, token claim.Token) (int64, error) {
	var pause int64
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select coalesce((select case when s.ended_at > `+podReleaseEnded+` then s.pause_id else 0 end
			from project_pause_stops s where s.claim = $3 and s.ended_as = $4 order by s.id desc limit 1), 0)`,
			project, issue, string(token), string(PauseStopStopped)).Scan(&pause)
	})
	if err != nil {
		return 0, fmt.Errorf("read the newest pause that stopped %s: %w", token, err)
	}
	return pause, nil
}

const heldPodDeleted = `coalesce((select max(h.ended_at) from project_pause_pod_holds h
	where lower(h.project) = $1 and h.issue = $2 and h.ended_why = 'deleted'), '-infinity'::timestamptz)`

func StoppingPauseTx(ctx context.Context, tx pgx.Tx, project, issue string, token claim.Token) (int64, error) {
	var pause int64
	if err := tx.QueryRow(ctx, `select coalesce((select case when s.ended_as = $4
			and s.ended_at > `+podReleaseEnded+`
			and s.ended_at > `+heldPodDeleted+`
			and s.ended_at > coalesce((select c.last_ready from claims c where c.token = $3), '-infinity'::timestamptz)
			then s.pause_id else 0 end
		from project_pause_stops s where s.claim = $3 order by s.id desc limit 1), 0)`,
		project, issue, string(token), string(PauseStopStopped)).Scan(&pause); err != nil {
		return 0, fmt.Errorf("read the pause that stopped %s: %w", token, err)
	}
	return pause, nil
}

func IssueHasLiveRoleTx(ctx context.Context, tx pgx.Tx, project, issue string) (bool, error) {
	var live bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from claims where project = $1 and issue = $2 and state <> all($3))`,
		project, issue, goneStates()).Scan(&live); err != nil {
		return false, fmt.Errorf("read whether a role of %s is live: %w", issue, err)
	}
	return live, nil
}

const (
	pauseStopRows        = `kind = 'supervise' and payload->>'op' = 'pause_stop'`
	pauseStopRowsOfPause = pauseStopRows + ` and payload->>'pause' = $1::bigint::text`
)

func ExpeditePauseStopRowsTx(ctx context.Context, tx pgx.Tx, project, issue string, role claim.Role, at time.Time) ([]string, error) {
	rows, err := tx.Query(ctx, `update outbox set next_at = $4
		where `+pauseStopRows+` and project = $1 and (issue = $2 or payload->>'issue' = $2)
		and payload->>'role' = $3 and next_at > $4 returning issue`,
		project, issue, string(role), at)
	if err != nil {
		return nil, fmt.Errorf("make the pause stops of %s's %s due: %w", issue, role, err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("make the pause stops of %s's %s due: %w", issue, role, err)
	}
	slices.Sort(keys)
	return slices.Compact(keys), nil
}

func (s *Store) ExpeditePauseStops(ctx context.Context, pause int64, at time.Time) (int64, error) {
	var moved int64
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update outbox set next_at = $2
			where `+pauseStopRowsOfPause+` and next_at > $2`,
			pause, at)
		moved = tag.RowsAffected()
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("make the stops of pause %d due: %w", pause, err)
	}
	return moved, nil
}

// This supervisor records a pause suspension and its stop together. An
// independent exit suspends the same claim with a different source.
func (s *Store) PauseStoppedSession(ctx context.Context, token claim.Token, session string) (bool, error) {
	return ReadOnly(ctx, s.pool, "identify a pause-stopped conversation", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		var held bool
		err := tx.QueryRow(ctx, `select exists (
			select 1 from claims c
			join project_pause_stops s on s.claim = c.token
			join project_pauses p on p.id = s.pause_id
			where c.token = $1 and c.session = $2 and c.state = 'suspended' and c.locator is null
			and p.ended_at is null and s.ended_as = 'stopped' and c.suspended_by = $3
		)`, string(token), session, string(supervise.SuspendedByReleased)).Scan(&held)
		return held, err
	})
}
