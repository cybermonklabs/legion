package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// PauseStopEnd is how a pause's stop of one role ended (project_pause_stops.ended_as).
type PauseStopEnd string

const (
	// PauseStopStopped: the role's session ended for the pause, or it stood queued with nothing to
	// stop (EndPauseStop).
	PauseStopStopped PauseStopEnd = "stopped"
	// PauseStopTakenOver: something else stopped the role first: a park, a close, a linger, an
	// operator, an earlier pause's late stop or an idle release (EndPauseStop).
	PauseStopTakenOver PauseStopEnd = "taken_over"
	// PauseStopFailed: the claim failed.
	PauseStopFailed PauseStopEnd = "failed"
	// PauseStopCancelled: the resume ended the pause while the stop was still open.
	PauseStopCancelled PauseStopEnd = "cancelled"
)

// PauseStop is one stop a pause asked of one role. EndedAt is zero and End empty while it is
// open; LaunchOwed is whether the role was owed a launch when it stopped.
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

// OpenPauseStopTx opens held's stop of one claim at at, unless that pause already has an open
// stop of the claim (project_pause_stops_one_open), and answers whether it opened one. The pause's
// own transaction opens one per live claim; the boot and the catch-up after a pause open one for
// a claim the pause meets later, in the transaction that queues its `pause_stop` row. The stop
// names the pause's project, whatever the issue's key names: a claim of another project's issue,
// which the operator's spawn makes under this project's token, is stopped by this project's
// pause. The table holds the stop to its pause (its foreign key on (pause_id, project)) and its
// claim to that project's token (project_pause_stops_claim_of_project).
//
// The open row covers its issue's pod from then on (PauseStopPodsOf), so it takes the issue's
// pause lock (LockIssueForPause) before it writes, and a write that fences its act on the stops
// (PauseStopFence) either reads the row or commits first. The controller's stop, which names no
// issue, covers no pod and takes no lock. A transaction that opens stops of several issues takes
// their locks first, in issue order (lockPauseStopIssues), so two of them never wait on each other.
func OpenPauseStopTx(ctx context.Context, tx pgx.Tx, held Pause, stop PauseStopClaim, at time.Time) (bool, error) {
	if err := validPauseStopClaim(stop); err != nil {
		return false, err
	}
	if stop.Issue != "" {
		if err := LockIssueForPause(ctx, tx, stop.Issue); err != nil {
			return false, err
		}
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

// validPauseStopClaim refuses a stop that does not name its claim, a claim's issue and a role: an
// issue key, or no issue for the controller's claim, which an operator's pause stops and which
// names none (Pause.HoldsController). It is the store's own refusal of a pause stop's records
// (supervise.RulePauseStop).
func validPauseStopClaim(stop PauseStopClaim) error {
	controller := stop.Issue == "" && stop.Role == claim.RoleController
	if stop.Claim == "" || !(controller || (claim.IsIssueKey(stop.Issue) && claim.IsRole(stop.Role))) {
		return refusedRow(supervise.RulePauseStop, "a pause's stop names a claim, its issue and its role; it names %q, %q and %q",
			stop.Claim, stop.Issue, stop.Role)
	}
	return nil
}

// lockPauseStopIssues takes the pause lock (LockIssueForPause) of each issue stops name, each
// once and in issue order, for a transaction that opens stops of several issues (OpenPauseStopTx).
// The controller's stop names no issue and takes none.
func lockPauseStopIssues(ctx context.Context, tx pgx.Tx, stops []PauseStopClaim) error {
	issues := make([]string, 0, len(stops))
	for _, stop := range stops {
		if stop.Issue != "" {
			issues = append(issues, stop.Issue)
		}
	}
	slices.Sort(issues)
	for _, issue := range slices.Compact(issues) {
		if err := LockIssueForPause(ctx, tx, issue); err != nil {
			return err
		}
	}
	return nil
}

// EndPauseStop ends pause's open stop of token at at as end and answers whether one was open. The
// `pause_stop` executor ends each stop this way: `stopped` where the pause ended the role's session
// or it stood queued with nothing to stop, `taken_over` where something else stopped it first,
// `failed` where it failed; the resume ends the open ones `cancelled`.
func (s *Store) EndPauseStop(ctx context.Context, pause int64, token claim.Token, end PauseStopEnd, at time.Time) (bool, error) {
	switch end {
	case PauseStopStopped, PauseStopTakenOver, PauseStopFailed, PauseStopCancelled:
	default:
		return false, fmt.Errorf("end pause %d's stop of %s: %q is no way a stop ends", pause, token, end)
	}
	var ended bool
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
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

// LockIssueForPause takes a transaction-scoped advisory lock of issue: the finish of a replacement
// of its pod takes it first (FinishPodReplacement), so two such finishes of one issue run one after
// another, and the later reads what the earlier wrote. The lock is released when tx ends.
//
// It takes pg.KeyPauseIssue (platform/pg, the one place a lock's SQL is written): keyed on
// the issue as record.Postgres.ClaimRow keys an issue's lifecycle lane, but in the two-key form,
// pg_advisory_xact_lock(int, int), where Postgres keeps the two-key space apart from the one-key
// space, so this lock can never be mistaken for another of the daemon's, whatever the hashes give.
//
// A key that is no issue key is refused before the lock, as the store's own refusal of a pause
// stop's records (supervise.RulePauseStop).
func LockIssueForPause(ctx context.Context, tx pgx.Tx, issue string) error {
	if !claim.IsIssueKey(issue) {
		return refusedRow(supervise.RulePauseStop, "lock %q for its pause stop: not an issue key", issue)
	}
	if err := pg.TakeLock(ctx, tx, pg.KeyPauseIssue, issue); err != nil {
		return fmt.Errorf("lock %s for its pause stop: %w", issue, err)
	}
	return nil
}

// pauseStopPodsQuery reads each issue and pod a row of project_pause_stops `s` that covers its
// issue's pod names, each pair once, for pred, the predicate on `s` both branches end with: what
// collectPauseStopPods reads. A row covers where it ended `stopped`, and where it is still open: the
// daemon asks the stop (AskPauseStops) before the machine ends the role's session and ends it
// `stopped` after (EndPauseStop), so an open row may be a stop whose session has already ended and
// whose end has not landed. The stopped branch writes its state in the statement, not bound, so the
// partial index over the stopped rows (project_pause_stops_stopped_pods) serves a generic plan too,
// whose predicate a bound state could not be proved to imply.
func pauseStopPodsQuery(pred string) string {
	return `select s.issue, s.pod_uid from project_pause_stops s where s.ended_as = '` + string(PauseStopStopped) + `' and ` + pred +
		` union select s.issue, s.pod_uid from project_pause_stops s where s.ended_at is null and ` + pred
}

// collectPauseStopPods is what rows of pauseStopPodsQuery say of each issue's pods
// (pods.PauseStopPods): the pods they name, sorted, a row bound while the issue had no pod ("")
// naming none, and Unbound where a row names no pod yet (NULL). An issue no row names is absent.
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

// PauseStopPodsOf is, for each of issues, what the stops of project's pauses that stopped one of
// its roles say of its pods (pods.PauseStopPods): the pods those stops name, each once and sorted,
// and whether a stop names none yet. The stops are the rows of project_pause_stops that ended
// `stopped` and the rows still open, of any pause of project, ended or open (pauseStopPodsQuery): a
// stop that was cancelled, taken over or failed stopped nothing. A row that names no pod (NULL: the
// store writes none when it asks or ends a stop) makes its issue Unbound until BindPauseStopPods
// names a pod on it, and a row bound while the
// issue had no pod ("") names none. An issue none of whose roles a pause stopped is absent, and its
// zero PauseStopPods covers no pod. project is the Dispatch key, as PausePodHoldsSince reads it:
// the pause's own, which each of its stop rows carries whatever project the issue's key names.
func (s *Store) PauseStopPodsOf(ctx context.Context, project string, issues []string) (map[string]pods.PauseStopPods, error) {
	var of map[string]pods.PauseStopPods
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, pauseStopPodsQuery(`s.project = $1 and s.issue = any($2::text[])`), project, issues)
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

// issuePauseStopPodsTx is what the stops of project's pauses that stopped a role of issue say of its
// pods (pods.PauseStopPods), read through tx: the rows PauseStopPodsOf reads, by the project token,
// which lowercases the pause's Dispatch key each stop row carries, as the idle view reads them
// (readIdleView). It takes no lock.
func issuePauseStopPodsTx(ctx context.Context, tx pgx.Tx, project, issue string) (pods.PauseStopPods, error) {
	rows, err := tx.Query(ctx, pauseStopPodsQuery(`lower(s.project) = $1 and s.issue = $2`), project, issue)
	if err != nil {
		return pods.PauseStopPods{}, fmt.Errorf("read the pods the pause stops of %s name: %w", issue, err)
	}
	of, err := collectPauseStopPods(rows)
	if err != nil {
		return pods.PauseStopPods{}, fmt.Errorf("read the pods the pause stops of %s name: %w", issue, err)
	}
	return of[issue], nil
}

// PauseStopFence is the stop check of a write that authorizes an act that takes an issue's pod,
// made in that write's own transaction: a release's commit (CommitIssueRelease) and a replacement's
// record (RecordPodReplacement). The daemon reads the stops before it decides the act, and a stop
// whose record commits after that read and before the write would go unseen by a read outside the
// write. The write takes the issue's pause lock (LockIssueForPause) and then reads the rows that
// cover (refusesTx): a stop's ask takes that lock before it writes its row (OpenPauseStopTx), so a
// stop asked before the write's read is in it, one whose ask holds the lock is waited for and then
// read, and one asked after waits for the write and finds the act authorized, which no stop undoes.
//
// Pod is the uid of the pod the act takes, "" where it takes none, which no stop covers.
// AllHeadsClean is whether the act was decided over the pod's launcher's read of every head of
// Pod's disk that found nothing origin lacks: a pod a stop covers may go over that read, so the
// fence then reads nothing. Any other read is refused where a stop covers the pod: a row ended
// `stopped` or still open (pauseStopPodsQuery) that names Pod, or names no pod yet (NULL), which
// covers whatever pod the issue has (pods.PauseStopPods.Covers).
type PauseStopFence struct {
	Pod           string
	AllHeadsClean bool
}

// refusesTx is whether f refuses its act, read through tx: it takes issue's pause lock
// (LockIssueForPause) and then answers whether a stop of project's pauses of a role of issue
// covers f.Pod (issuePauseStopPodsTx). It takes no lock and reads nothing where f has nothing to
// read: no pod, or a clean read of every head. project is the project token, as the act's write
// holds it. A write that also holds the issue's release mark takes the mark first; a stop's ask
// takes no mark (OpenPauseStopTx), so the two orders close no cycle.
func (f PauseStopFence) refusesTx(ctx context.Context, tx pgx.Tx, project, issue string) (bool, error) {
	if f.Pod == "" || f.AllHeadsClean {
		return false, nil
	}
	if err := LockIssueForPause(ctx, tx, issue); err != nil {
		return false, err
	}
	stops, err := issuePauseStopPodsTx(ctx, tx, project, issue)
	if err != nil {
		return false, err
	}
	return stops.Covers(f.Pod), nil
}

// BindPauseStopPods names pod on each row of project_pause_stops of issue, of any pause of
// project, that covers (ended `stopped` or still open, pauseStopPodsQuery) and names no pod (NULL):
// the store writes none when it asks or ends a stop. The daemon binds such rows to the issue's live
// pod as the runtime reads it at its first read of them, so they cover that pod and not the issue's
// next one, after a restart too; an open row keeps the pod through its end. pod "" is stored as "":
// the issue had no pod at that read, and the rows cover none. A row that names a pod, "" among
// them, keeps it, and so does every row that ended other than `stopped`. project is the Dispatch
// key, as PauseStopPodsOf reads it.
func (s *Store) BindPauseStopPods(ctx context.Context, project, issue, pod string) error {
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update project_pause_stops s set pod_uid = $3
			where (s.ended_as = '`+string(PauseStopStopped)+`' or s.ended_at is null) and s.project = $1 and s.issue = $2 and s.pod_uid is null`,
			project, issue, pod)
		return err
	})
	if err != nil {
		return fmt.Errorf("bind the pause stops of %s to pod %q: %w", issue, pod, err)
	}
	return nil
}

// OpenPauseStopsTx are pause's open stops through tx's snapshot, oldest first: the claims whose
// stop the pause still waits on, which the state names (decision 25).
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

// StoppedByAPause is the id of the pause whose stop of claim token is the claim's newest stop that
// ended `stopped`, whichever pause made it, and 0 where none did. It is the stop heldMessageOwed
// reads (internal/daemon's outbox.heldMessageOwed, the one statement of the held role message's
// debt): a role message a pause held is owed to a role a pause stopped
// until the role's session holds its topic. A later stop of the claim that is still open, or that
// ended any other way, is passed over: a cancelled stop stopped nothing, and what a taken-over or
// failed one signals, the claim's state already says. It reads no ready: an agent the resume
// starts says it is ready (supervise.SaidReady) before its plugin claims the role's Envoy topic,
// and the message is still owed in that gap.
func (s *Store) StoppedByAPause(ctx context.Context, token claim.Token) (int64, error) {
	var pause int64
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select coalesce((select s.pause_id from project_pause_stops s
			where s.claim = $1 and s.ended_as = $2 order by s.id desc limit 1), 0)`,
			string(token), string(PauseStopStopped)).Scan(&pause)
	})
	if err != nil {
		return 0, fmt.Errorf("read the newest pause that stopped %s: %w", token, err)
	}
	return pause, nil
}

// pauseStopRows is the predicate of the outbox's `pause_stop` rows (a `supervise` row whose op is
// `pause_stop`, record.SuperviseRequest), written once for every statement that reads or writes
// them; pauseStopRowsOfPause narrows it to the rows of the pause its statement binds as $1.
const (
	pauseStopRows        = `kind = 'supervise' and payload->>'op' = 'pause_stop'`
	pauseStopRowsOfPause = pauseStopRows + ` and payload->>'pause' = $1::bigint::text`
)

// ExpeditePauseStops makes due at at every `pause_stop` row of pause that waits for a later
// moment, whatever its key (pause.StopKey in internal/pause), and answers how many it moved. A
// stop its claim held for a turn or a launch waits on the row's bounded retry (the outbox's
// pauseStop) while the hold itself lives in the machine's memory, which a restart loses: the boot
// of a paused project makes each of those rows due, so its stop is asked again as soon as the
// outbox runs and the restarted machine holds it again (decision 4 of dispatch://INFRA-3759: a
// restart holds the stop again).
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

// ExpeditePauseStopOf makes due at at pause's `pause_stop` row of stop's claim where it waits for a
// later moment, and answers whether it moved one. The row is the one stopRow, the builder the
// pause's own transaction takes (PauseRequest.StopRow), makes for the claim: the same key and the
// same role, claim and issue in its payload. It locks the pause's row for share first
// (LockPauseTx), as the stops' asks do, so a resume, which deletes the rows its pause has not run,
// waits for it. It is the daemon's word that the claim's turn is over (supervise.Deps.TurnOver): a
// stop the claim answered in its turn waits on the row's bounded retry (the outbox's pauseStop),
// and the turn's end is when it can stop the claim, so the row runs now rather than up to that
// retry's wait later.
func (s *Store) ExpeditePauseStopOf(ctx context.Context, pause int64, stop PauseStopClaim, at time.Time,
	stopRow func(Pause, PauseStopClaim) (PauseRow, error)) (bool, error) {
	var moved bool
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		held, err := LockPauseTx(ctx, tx, pause)
		if err != nil {
			return err
		}
		row, err := stopRow(held, stop)
		if err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `update outbox set next_at = $4
			where `+pauseStopRowsOfPause+` and issue = $2
				and payload->'role' = $3::jsonb->'role'
				and payload->'claim' is not distinct from $3::jsonb->'claim'
				and payload->'issue' is not distinct from $3::jsonb->'issue'
				and next_at > $4`,
			pause, row.Issue, string(row.Payload), at)
		moved = tag.RowsAffected() > 0
		return err
	})
	if err != nil {
		return false, fmt.Errorf("make pause %d's stop of %s due: %w", pause, stop.Claim, err)
	}
	return moved, nil
}
