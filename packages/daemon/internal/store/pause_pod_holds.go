package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The holds a project's pause puts on its issues' pods (project_pause_pod_holds, decisions 12 and
// 13 of dispatch://INFRA-3759, as migrations/20261115194357_project_pause.up.sql defines them):
// the issue's lock every writer of a hold takes first, the open and the ends of a hold, and its
// reads. A hold keeps the pod of a role the pause stopped, with that role's unpushed work, from an
// update round past its bound and from the idle rule. A hold's project is the pause's Dispatch
// key ("LEGION"), which may differ from the project its issue's key names, so every read of a
// hold is by the project, never by the issue key's prefix, as every read of a pause for a claim
// is (readOpenPauseByToken says why). Each function below says which spelling of the project it
// takes: the Dispatch key, or the token (claim.ProjectToken), which is the key lowercased for
// every key project_pauses admits (^[A-Z][A-Z0-9]*$).

// LockIssueForPause takes the transaction-scoped advisory lock every writer of issue's pod hold
// takes first, after treelifecycle.Serialize where that writer takes it at all (decisions 6 and 13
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
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtext('legion.pause.issue'), hashtext($1::text))`, issue); err != nil {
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
	// PausePodHoldDeleted: a close, a park, a linger, a production check's look or a teardown
	// deleted the pod.
	PausePodHoldDeleted PausePodHoldEnd = "deleted"
)

// PausePodHold is one hold a pause put on an issue's pod. EndedAt is zero and End empty while it
// stands.
type PausePodHold struct {
	ID    int64
	Pause int64
	// UnusedSince is, as PausePodHoldsSince and PausePodHoldOf read it (holdUnusedSince), the end
	// of the latest pause of the project since the hold's own (holdEnded) where the hold still
	// stands and its pod is unused (unusedPausePod), and zero otherwise. Those two reads fill it,
	// and internal/daemon's podHolds.awaited (from ClaimsOnlySince) and podHolds.lacked (from
	// RolesOnlySince) set it on the daemon's copy of a hold only launches waiting on the pod's own
	// round or only roles the pod was built without keep; every other read of a hold leaves it
	// zero. An update round counts such a hold as keeping its pod up to that moment alone
	// (internal/daemon's heldUntil), and replaces the pod only over a read of every head of its
	// disk that found it clean (internal/daemon's podHolds.unused).
	UnusedSince time.Time
	// Project is the pause's project, the Dispatch key.
	Project string
	Issue   string
	HeldAt  time.Time
	EndedAt time.Time
	End     PausePodHoldEnd
	// LetOut is, as PausePodHoldsSince reads it, the latest let-out of a launch the hold's pauses
	// held for a role of the pod (holdsPauses): the greatest stuck clock (pod_resumes.clock_at) of
	// the issue's resumes those pauses held (pod_resumes.pause_id), which the resume starts at its
	// own moment (SetProjectResumeClocksTx) and the let-out of each launch moves to the moment the
	// wake pacing lets that launch out (SetResumeClock). A launch that still waits in the pacing's
	// queue has no let-out yet, and its clock is stopped (pod_resumes.queued), so its let-out is
	// read as the read's own now: not before it. It is zero where the pauses held no launch of the
	// pod, and every other read of a hold leaves it zero. An update round's bound is its one reader
	// (internal/daemon's heldUntil). Whether a pause still keeps the pod for one role is never read
	// from it.
	LetOut time.Time
	// Owed is, as PausePodHoldsSince reads it, each role of the pod that the hold's pauses still
	// owe a launch (holdsPauses, owedRolesOfHold): the role has a resume of one of them for the
	// issue that no first turn stamped, nothing closed, and whose pod no ready stamped
	// (pod_resumes.first_turn_at, closed_at and pod_ready_at). A role that became ready has run in
	// the pod again since the pause stopped it, so the pause owes it nothing more, even where its
	// resume stays open because the daemon suspended it, or it failed or retired, before its first
	// turn. A role whose held launch failed before it became ready has not run since the pause
	// stopped it, so it stays owed. Two claims of one role can each hold an open resume, so a role
	// is named once because the aggregate reads distinct r.role (owedRolesOfHold), and the roles are
	// in order. Every other
	// read of a hold leaves Owed nil. The daemon reads it for the one exception of an update round
	// (internal/daemon's podHolds.owes).
	Owed []claim.Role
	// ClaimsOnlySince is the end of the latest pause since this hold opened, when the hold
	// still stands, pausePodNeededOnlyByClaims is true, and at least one claim may run or
	// is owed a launch (claimMayRun, pauseOwesLaunch). Otherwise it is zero.
	// ClaimsOnly lists the tokens of those claims. Only PausePodHoldsSince fills these
	// fields. A round can treat the hold as unused when all those claims await that round.
	// Decline is the issue's decline on record (idle_release_declines, as the idle view reads it,
	// with the newest confirmation of its pod) beside such a hold, and the zero pods.IdleDecline
	// otherwise; ControllerTold is whether that row is the controller's: its role is the
	// controller, and the controller was told of its pod (recordDecline). The sweep opens no round
	// over the pod again while a read of its disk since the pause keeps it and the controller was
	// told (internal/daemon's podHolds.keptForWaitingLaunch), so no silent keep holds the round back
	// unannounced.
	ClaimsOnlySince time.Time
	ClaimsOnly      []claim.Token
	Decline         pods.IdleDecline
	ControllerTold  bool
	// RolesOnlySince is the end of the latest pause since this hold opened (holdEnded) when the
	// hold still stands, no pause of the project stands, no held outbox row is queued, no claim
	// records a process (pausePodNeededOnlyByRoles), and at least one role still needs the pod by
	// a claim that may run without a recorded process or a launch a pause still owes
	// (pausePodRolesNeeded); zero otherwise. RolesOnly lists those roles in order.
	// PausePodHoldsSince and PausePodHoldOf fill both fields, and every other read of a hold
	// leaves them zero; where the issue's live pod was built without every role in RolesOnly
	// (runtime.IssuePodRoles.PodLacks), the hold reads as unused from RolesOnlySince.
	RolesOnlySince time.Time
	RolesOnly      []claim.Role
}

// pausePodHoldColumns is a hold `h`'s own columns, as scanPausePodHold reads them.
const pausePodHoldColumns = `h.id, h.pause_id, h.project, h.issue, h.held_at, h.ended_at, coalesce(h.ended_why, '')`

// scanPausePodHold reads a row that selects pausePodHoldColumns and then the columns extra names,
// each into its destination.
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

// scanOwedPausePodHold reads a row that selects pausePodHoldColumns, then the roles the hold's
// pauses still owe a launch (owedRolesOfHold), then the columns extra names, into a hold whose
// Owed is those roles, nil for none.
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
		rows, err := tx.Query(ctx, `select `+pausePodHoldColumns+` from project_pause_pod_holds h
			where project = $1 and ended_at is null order by issue`, project)
		if err != nil {
			return err
		}
		holds, err = pgx.AppendRows(holds, rows, func(row pgx.CollectableRow) (PausePodHold, error) { return scanPausePodHold(row) })
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("read the pod holds of %s: %w", project, err)
	}
	return holds, nil
}

// owedRolesOfHold is the roles the pauses of the hold h (holdsPauses) still owe a launch in its
// pod, as a text array in role order, '{}' for none (PausePodHold.Owed): each role with a resume
// of one of those pauses for the hold's issue that no first turn stamped, nothing closed, and
// whose pod no ready stamped.
const owedRolesOfHold = `coalesce((select array_agg(distinct r.role order by r.role) from pod_resumes r
		where r.project = lower(h.project) and r.issue = h.issue and ` + holdsPauses + `
		and r.first_turn_at is null and r.closed_at is null and r.pod_ready_at is null), '{}')`

// unusedPausePod is the predicate, over project (the claim token's spelling) and issue as SQL
// expressions, of a pod a pause's hold keeps for nothing more:
//
//   - no pause of the project stands;
//   - no claim of the issue may still run in the pod (claimMayRun, the store's one statement of
//     such a claim: a state outside suspended, failed and retired, or a locator still recorded);
//   - no outbox row of the issue that a pause held is still queued (outbox.held_by_pause), of any
//     kind. For a held row that the idle rules' waiting rows (idleWaitingRow) leave out — a start
//     for news alone or one that waits for its slot, a kept role message whose claim is no claim
//     this pod answers (heldMessageForNoClaimThisPodAnswers), and a row of a kind outside
//     idleWaitingKinds, a role message among them — this is the one rule that keeps the pod; a
//     held notice or a plain held start keeps it by both;
//   - no resume of any pause still owes a role of the issue a launch (pauseOwesLaunch).
//
// Where nothing else needs the pod, pausePodNeededOnlyByRoles and pausePodRolesNeeded report the
// roles that still need it, so the daemon reads a standing hold as unused from the latest pause's
// end where the pod was built without every such role (runtime.IssuePodRoles.PodLacks),
// while the hold still stands for the all-heads read.
// OFFSET 0 keeps each EXISTS as a correlated probe; the whole-statement growth test measures it.
func unusedPausePod(project, issue string) string {
	return pausePodNeededOnlyByClaims(project, issue, "false") + `
		and not exists (select 1 from claims c where c.project = ` + project + ` and c.issue = ` + issue + ` and ` + claimMayRun + ` offset 0)
		and not exists (` + pauseOwesLaunch(project, issue) + ` offset 0)`
}

// pausePodNeededOnlyByClaims requires an ended pause, no queued held work, and a row of the claim
// each owed launch names (pod_resumes.claim). That column references no claims row, so a launch
// owed to a claim the store holds no row of fails it, even where another claim of the launch's role
// stands. If the issue's reviewer awaits the floor round (reviewerWaiting, a SQL boolean), it
// ignores only merge_forward rows for the reviewer and role_message rows to the token of that
// issue's reviewer claim.
func pausePodNeededOnlyByClaims(project, issue, reviewerWaiting string) string {
	return `not exists (select 1 from project_pauses active where active.project = upper(` + project + `) and lower(active.project) = ` + project + ` and active.ended_at is null offset 0)
		and not exists (select 1 from outbox o where o.issue = ` + issue + ` and o.held_by_pause is not null
			and ((` + reviewerWaiting + `) and (
				(o.kind = 'merge_forward' and o.payload->>'role' = '` + string(claim.RoleReviewer) + `')
				or (o.kind = 'role_message' and exists (select 1 from claims reviewer
					where reviewer.project = ` + project + ` and reviewer.issue = ` + issue + `
					and reviewer.role = '` + string(claim.RoleReviewer) + `'
					and reviewer.token = o.payload->>'role'))
			)) is not true offset 0)
		and not exists (` + pauseOwesLaunch(project, issue) + ` and not exists (select 1 from claims oc
			where oc.project = ` + project + ` and oc.issue = ` + issue + ` and oc.token = owed.claim offset 0) offset 0)`
}

// pausePodNeededOnlyByRoles is the predicate, over project (the claim token's spelling) and issue
// as SQL expressions, of a pod that nothing outside role claims with no recorded process or owed
// pause launches still needs: no pause of the project stands, no outbox row of the issue that a
// pause held is still queued, and no claim of the issue records a process (locator is not null).
func pausePodNeededOnlyByRoles(project, issue string) string {
	return `not exists (select 1 from project_pauses active where active.project = upper(` + project + `) and lower(active.project) = ` + project + ` and active.ended_at is null offset 0)
		and not exists (select 1 from outbox o where o.issue = ` + issue + ` and o.held_by_pause is not null offset 0)
		and not exists (select 1 from claims c where c.project = ` + project + ` and c.issue = ` + issue + ` and c.locator is not null offset 0)`
}

// pausePodRolesNeeded is, over project (the claim token's spelling) and issue as SQL expressions,
// each distinct role in role order that still needs the pod by a claim that may run without a
// recorded process (claimMayRun with locator is null) or by a launch a pause still owes
// (pauseOwesLaunchWhere), '{}' for none.
func pausePodRolesNeeded(project, issue string) string {
	return `coalesce((select array_agg(distinct role order by role) from (
		select c.role from claims c where c.project = ` + project + ` and c.issue = ` + issue + ` and ` + claimMayRun + ` and c.locator is null
		union
		select owed.role from pod_resumes owed where ` + pauseOwesLaunchWhere(project, issue) + `
	) needed), '{}')`
}

// pauseOwesLaunch is the query, over project (the claim token's spelling) and issue as SQL
// expressions, of each resume of any pause that still owes a role of the issue a launch, as
// `owed`: no first turn, close or ready stamped it (pod_resumes.first_turn_at, closed_at,
// pod_ready_at). It reads the resumes of every pause, not only those of the pause whose hold
// stands, since a later pause opens no second hold over a hold that stands (OpenPausePodHoldTx)
// and can still owe the pod a launch.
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
// one role (record.WorkerClaim), and a launch owed to one of them is not the other's: another claim
// of the role is left out only where it may not run and no launch is owed to it. A launch owed to a
// claim the store holds no row of leaves the hold with no claims (pausePodNeededOnlyByClaims).
//
// A hold's pauses (holdsPauses) are its own pause and, while it stands, each later pause of the
// project that opened no hold of its own over the issue's pod: a later pause opens no second hold
// over a hold that stands (OpenPausePodHoldTx), so the standing hold reads what that later pause
// owes the pod's roles. A later pause that opened a hold of its own belongs to that hold instead.
// A standing hold can first become unused at the end of the latest pause (holdEnded).
//
// floorWaits names issues whose reviewer awaits the live pod's round at the contract floor.
// Only ClaimsOnlySince uses it. UnusedSince still counts every queued held row.
//
// issues, when it names any, keeps the read to the holds of those issues, so it probes the claims
// of those issues alone: a decision of one issue's pod (internal/daemon's clockWithHoldsNow, the
// controller's pod update request) reads that issue's holds and no other's. Named none, it reads
// every hold of the project, as the minute sweep does.
func (s *Store) PausePodHoldsSince(ctx context.Context, project string, since, now time.Time, floorWaits, issues []string) ([]PausePodHold, error) {
	var holds []PausePodHold
	args := []any{project, since, now, floorWaits}
	ofIssues := ""
	if len(issues) > 0 {
		ofIssues = " and h.issue = any($5::text[])"
		args = append(args, issues)
	}
	// The unique open-hold index orders issues within a project. Keyset probes keep
	// PostgreSQL from scanning other projects' open holds when its estimates are wrong.
	// An ended hold older than since is needed only when its own pause has a late or owed resume.
	candidates := `with recursive standing_holds as (
		(select h.issue, h.id from project_pause_pod_holds h
			where h.project = $1 and h.ended_at is null` + ofIssues + ` order by h.issue limit 1)
		union all
		select next.issue, next.id from standing_holds previous
			cross join lateral (select h.issue, h.id from project_pause_pod_holds h
				where h.project = $1 and h.ended_at is null and h.issue > previous.issue` + ofIssues + `
				order by h.issue limit 1) next
	), candidate_holds as materialized (
		select id from standing_holds
		union
		select h.id from project_pause_pod_holds h
			where h.project = $1 and h.ended_at > $2` + ofIssues + `
		union
		select h.id from pod_resumes r
			join project_pause_pod_holds h on h.pause_id = r.pause_id and h.issue = r.issue
			where h.project = $1 and r.project = lower($1) and r.pause_id is not null and h.ended_at <= $2` + ofIssues + `
			and (r.clock_at > $2 or
				(r.queued and r.first_turn_at is null and r.closed_at is null and $3::timestamptz > $2) or
				(r.first_turn_at is null and r.closed_at is null and r.pod_ready_at is null))
	) `
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		// The parenthesized part, from `and owed.claim` to `where h.project = $1`, is one constant
		// that holds the decline's join and its confirmation's (declineConfirmation), so the text is
		// a chain of no more parts than the claims walk reads (internal/textcheck/claimwalk's
		// maxDepth).
		rows, err := tx.Query(ctx, candidates+`select `+pausePodHoldColumns+`,
				o.owed_roles, l.let_out,
				`+string(holdUnusedSince)+`,
				`+string(holdRolesOnlySince)+`, ro.roles_only,
				case when h.ended_at is null and p.ended_at is not null and k.kept is not null
					and `+pausePodNeededOnlyByClaims("lower(h.project)", "h.issue", "h.issue = any($4::text[])")+`
					then `+holdEnded+` end,
				k.kept,
				d.declined_at, d.checked_at, d.reason, d.started_row, d.pod_uid, d.commits > 0 or d.changed,
				d.role = '`+string(claim.RoleController)+`' and d.told_pod is not null
					and (d.told_pod = '' or d.pod_uid = '' or d.told_pod = d.pod_uid),
				dc.id, dc.started_row, dc.turn_start
			from candidate_holds candidate
			cross join lateral (select * from project_pause_pod_holds h where h.id = candidate.id offset 0) h
			cross join lateral (select * from project_pauses p where p.id = h.pause_id offset 0) p
			cross join lateral (select `+owedRolesOfHold+` as owed_roles) o
			cross join lateral (select `+pausePodRolesNeeded("lower(h.project)", "h.issue")+` as roles_only) ro
			left join lateral (select max(case when r.queued and r.first_turn_at is null and r.closed_at is null
						then $3::timestamptz else r.clock_at end) as let_out
				from pod_resumes r
				where r.project = lower(h.project) and r.issue = h.issue and `+holdsPauses+`) l on true
			left join lateral (select array_agg(c.token order by c.token) as kept
				from claims c
				where c.project = lower(h.project) and c.issue = h.issue
					and (`+claimMayRun+` or exists (`+pauseOwesLaunch("lower(h.project)", "h.issue")+(` and owed.claim = c.token))) k on true
			left join idle_release_declines d on d.project = lower(h.project) and d.issue = h.issue
				and h.ended_at is null and k.kept is not null
			`+declineConfirmation+`
			where h.project = $1`)+ofIssues+` and (h.ended_at is null or h.ended_at > $2 or l.let_out > $2 or cardinality(o.owed_roles) > 0)
			order by h.issue, h.held_at`, args...)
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
						StartedRow: *startedRow, PodUID: *declinePod, Work: *work,
						Confirmation: confirmationOfDecline(*declinePod, confirmation, confirmedRow, confirmedTurn)}
					h.ControllerTold = *controllerTold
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

// holdsPauses is the predicate, over a resume `r` and a hold `h`, of a resume one of the hold's
// pauses holds: the hold's own pause, or, while the hold stands, a later pause of the project that
// opened no hold of its own over the issue's pod (PausePodHoldsSince says why).
const holdsPauses = `(r.pause_id = h.pause_id or (h.ended_at is null and r.pause_id > h.pause_id
	and not exists (select 1 from project_pause_pod_holds own where own.pause_id = r.pause_id and own.issue = h.issue)))`

// holdEnded is the end of the latest pause of a hold `h`'s project since its own pause: a hold
// that stands keeps its pod at least until no pause of the project stands (unusedPausePod), so it
// counts on to that moment, whichever pause ended last.
const holdEnded = `(select max(latest.ended_at) from project_pauses latest where latest.project = h.project and latest.id >= h.pause_id and latest.ended_at is not null)`

// holdUnusedSince is, over a hold `h` and its own pause `p` (project_pauses joined on h.pause_id),
// the moment from which nothing needs the hold's pod any more (PausePodHold.UnusedSince): the
// latest pause's end (holdEnded) where the hold stands, its pause ended and the pod is unused
// (unusedPausePod), and null otherwise.
var holdUnusedSince = builtSQL(`case when h.ended_at is null and p.ended_at is not null
		and ` + unusedPausePod("lower(h.project)", "h.issue") + `
		then ` + holdEnded + ` end`)

// holdRolesOnlySince is, over a hold `h`, its own pause `p` and the lateral `ro.roles_only`
// (pausePodRolesNeeded), the moment from which only roles without a recorded process still need
// the hold's pod (PausePodHold.RolesOnlySince): the latest pause's end (holdEnded) where the hold
// stands, its pause ended, at least one role still needs it, and nothing else does
// (pausePodNeededOnlyByRoles), and null otherwise.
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

// notStartedStates are the states in which a claim that records no process (no locator) has none
// running or coming up yet, as the text array a query binds: queued, for which nothing was
// launched, and launching, a launch that waits its turn in the wake pacing or that the pause's
// gate holds (EndLivePausePodHold).
func notStartedStates() []string {
	return claimStateNames([]supervise.ClaimState{supervise.StateQueued, supervise.StateLaunching})
}

// endTreePausePodHoldsTx ends, at at, the hold that stands on the pod of each issue of tree: the
// tree's cleanup has deleted every Sandbox of the tree (CleanupReservedTree), so a hold of one of
// its pods holds nothing (PausePodHoldDeleted, decision 13 of dispatch://INFRA-3759). An issue of
// the tree is one the issues table files under it under the hold's project, or one a claim of
// project's names under it: a claim of the operator's spawn has no issue record, of this project's
// issue or of another's, and a record another project's daemon keeps of the same key on a shared
// database is not this project's (internal/daemon's projectRecords.Issue). Each hold ends under
// its issue's lock, in key order. project is the project token, as the claims table holds it.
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
