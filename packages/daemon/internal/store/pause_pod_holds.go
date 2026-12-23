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

// LockIssueForPause takes the transaction-scoped advisory lock every writer of issue's pod hold
// takes first, after the project barrier where that writer takes it at all (decisions 6 and 13
// of dispatch://INFRA-3759): two stops of one pod's roles, a resume's end of the pod's hold and
// a role's ready then run one after another, and the later reads what the earlier wrote. The
// lock is released when tx ends.
//
// It is keyed on the issue as record.Postgres.ClaimRow keys an issue's lifecycle lane, but in
// the two-key form, pg_advisory_xact_lock(int, int): Postgres keeps the two-key space apart from
// the one-key space, where every other advisory lock of the daemon lives, so this lock can never
// be mistaken for one of those, whatever the hashes give. The first key names the lock and the
// second the issue; two issues whose keys hash alike only serialize their pod holds.
//
// A key that is no issue key is refused before the lock, as the store's own refusal of a pause
// stop's records (supervise.RulePauseStop), which the claim write a pause's stop makes reads as
// refused (supervise.Deps.PauseStopped).
func LockIssueForPause(ctx context.Context, tx pgx.Tx, issue string) error {
	if !claim.IsIssueKey(issue) {
		return refusedRow(supervise.RulePauseStop, "lock %q for its pod hold: not an issue key", issue)
	}
	if err := pg.TakeLock(ctx, tx, pg.KeyPauseIssue, issue); err != nil {
		return fmt.Errorf("lock %s for its pod hold: %w", issue, err)
	}
	return nil
}

// PausePodHoldEnd is why a pause's hold of a pod ended (project_pause_pod_holds.ended_why).
type PausePodHoldEnd string

const (
	// PausePodHoldResumed: the resume found a live role in the pod (decision 13).
	PausePodHoldResumed PausePodHoldEnd = "resumed"
	// PausePodHoldReady: a role of the pod became ready.
	PausePodHoldReady PausePodHoldEnd = "ready"
	// PausePodHoldDeleted: the pod was deleted.
	PausePodHoldDeleted PausePodHoldEnd = "deleted"
)

// PausePodHold is one hold a pause put on an issue's pod. EndedAt is zero and End empty while it
// stands.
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

// OpenPausePodHoldTx opens held's hold of issue's pod at at, unless a hold of that pod already
// stands (project_pause_pod_holds_one_open), and answers whether it opened one. The caller holds
// issue's lock (LockIssueForPause) and has read held, as the stop transaction and a paused
// cancel of a release do. The hold carries held's project, so a pause of one project cannot hold
// a pod under another project's pause (the table's foreign key on (pause_id, project)).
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

// EndPausePodHold ends the hold of issue's pod in a transaction of its own; see
// EndPausePodHoldTx.
func (s *Store) EndPausePodHold(ctx context.Context, project, issue string, end PausePodHoldEnd, at time.Time) (bool, error) {
	var ended bool
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		ended, err = EndPausePodHoldTx(ctx, tx, project, issue, end, at)
		return err
	})
	return ended, err
}

// EndPausePodHoldTx takes issue's lock (LockIssueForPause) and ends the hold that stands on
// issue's pod under project's pauses, whichever of them put it there, at at for the reason end,
// and answers whether one stood. project is the Dispatch key.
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

// PausePodHoldOf is the hold that stands on issue's pod under project's pauses, and whether one
// does, with its UnusedSince (holdUnusedSince), RolesOnlySince and RolesOnly (holdRolesOnlySince,
// pausePodRolesNeeded) read by the rules PausePodHoldsSince reads them by: a hold over a pod that
// nothing needs any more (unusedPausePod), or that only roles without a recorded process still
// need, reads here as it does in a sweep of the update rounds and in the idle view. project is the
// Dispatch key.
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

// OpenPausePodHolds is every hold standing on a pod of project, by issue: the pods the resume
// ends the holds of where a role is live (decision 22, EndLivePausePodHold), and the pods a
// project release names when it refuses (departure 1). project is the Dispatch key.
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

// PausePodHoldsSince is every hold of project's pods that stands, that ended after since, whose
// pause let out a launch of the pod after since, or whose pause still owes a role of the pod a
// launch, by issue and then by when it began, each with its latest let-out (PausePodHold.LetOut),
// each role its pauses still owe a launch (PausePodHold.Owed, owedRolesOfHold), for a hold that
// stands over an unused pod, the latest pause's end (PausePodHold.UnusedSince), for one that
// stands over a pod only roles without a recorded process still need, the latest pause's end and
// those roles (PausePodHold.RolesOnlySince, RolesOnly), and, for one that
// stands over a pod only claims of the issue still need, the latest pause's end and those claims
// (PausePodHold.ClaimsOnlySince, ClaimsOnly), read in the one statement: what one sweep of the
// update rounds reads (decision 12 of dispatch://INFRA-3759). A round waits over a pod a hold
// stands on, unless the pod is unused, and its bound moves by the time a hold kept its pod after
// the round opened, which runs on to the let-out of the last launch its pause held for a role of
// the pod, or, for an unused pod, to the latest pause's end. So since is the opening of the oldest
// round the sweep reads.
//
// now is the sweep's own reading of the clock, and it is the let-out of a launch that still waits
// in the wake pacing's queue: a place in the queue has no moment until the pacer lets it out, so
// the open resume of such a launch has its clock stopped (pod_resumes.queued), and the hold counts
// on to now while it waits (dispatch://INFRA-5682 R1).
//
// A launch a pause still owes a role is a resume of that pause for the issue and that role that
// no first turn stamped, nothing closed (OpenPodResume), and whose pod no ready stamped
// (MarkPodResumeReady). It is read for each role. The stuck clock of such a resume can be before
// since: a round can open after the hold ended and before the wake pacing lets the launch out
// (SetResumeClock). The pause keeps the pod for that role's work until the role runs in the pod
// again, so the read returns such a hold whatever since. A resume that a ready stamped and that
// stays open owes nothing, so it brings no hold into the read. project is the Dispatch key.
//
// A claim is one of a hold's claims (PausePodHold.ClaimsOnly) where it may run (claimMayRun) or
// where a launch a pause still owes names it (pod_resumes.claim). Two claims of one issue can hold
// one role (record.Run.Claim), and a launch owed to one of them is not the other's: another claim
// of the role is left out only where it may not run and no launch is owed to it. A launch owed to a
// claim the store holds no row of leaves the hold with no claims (pausePodNeededOnlyByClaims).
//
// A hold's pauses (holdsPauses) are its own pause and, while it stands, each later pause of the
// project that opened no hold of its own over the issue's pod: a later pause opens no second hold
// over a hold that stands (OpenPausePodHoldTx), so the standing hold reads what that later pause
// owes the pod's roles. A later pause that opened a hold of its own belongs to that hold instead.
// A standing hold can first become unused at the end of the latest pause (holdEnded).
//
// issues, when it names any, keeps the read to the holds of those issues, so it probes the claims
// of those issues alone: a decision of one issue's pod (internal/daemon's clockWithHoldsNow, the
// controller's pod update request) reads that issue's holds and no other's. Named none, it reads
// every hold of the project, as the minute sweep does.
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
				`, declineControllerTold, `, dc.id, dc.started_row, dc.turn_start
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
			var work, controllerTold *bool
			h, err := scanOwedPausePodHold(row, &letOut, &unused, &rolesOnlySince, &rolesOnly, &claimsOnly, &kept,
				&declinedAt, &checkedAt, &reason, &startedRow, &declinePod, &work, &controllerTold,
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
						StartedRow: *startedRow, PodUID: *declinePod, Work: *work, ControllerTold: *controllerTold,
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

// EndLivePausePodHold ends, at at for the reason end, the hold that stands on issue's pod where a
// role of the pod is live, in a transaction of its own, and answers whether it ended one: the
// resume's end of the holds of pods with a live role (PausePodHoldResumed) and the end at a role's
// ready (PausePodHoldReady, decision 13 of dispatch://INFRA-3759). A live role is a claim that is
// not suspended, failed or retired (supervise.GoneStates) and is not queued or launching with no
// process recorded (no locator): a claim nothing has launched yet, or a launch that waits its turn
// in the wake pacing or that the gate holds, runs nothing. The resume ends the holds after its
// commit has made the held rows claimable and after it has posted the resume by rule of each
// operator's spawn owed a launch (internal/daemon's projectPause.Resumed), so a held start the
// outbox runs in between, or such a spawn's machine, can park a launch so while no role of the
// pod runs. It takes the issue's lock (LockIssueForPause) and then ends the hold in one statement
// that reads the live role itself, so a stop transaction of a role of the same pod commits first
// and the statement sees it: a hold that stop opened stays, since no role of the pod runs then.
// A hold whose pauses owe a launch only to roles the pod was built without stays standing here too
// so the unowned release or update round still reads every head of the disk
// (workspace.ReadAllWork); it reads as unused from the latest pause's end instead
// (PausePodHold.RolesOnly, pods.IdleView.PauseRolesOnly).
//
// project is the project token, as the claims table holds it; the hold's own Dispatch key is read
// as the key it lowercases.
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
