package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

const wakeClaimSelect = `select token, project, tree, issue, role, session, serving_generation, state, suspended_by
	from claims where project = $1`

const releasedClaimSelect = wakeClaimSelect + ` and state = $2 and suspended_by = $3`

func scanWakeClaims(rows pgx.Rows) ([]supervise.Claim, error) {
	defer rows.Close()
	var out []supervise.Claim
	for rows.Next() {
		var c supervise.Claim
		var generation int64
		if err := rows.Scan(&c.Token, &c.Project, &c.Tree, &c.Issue, &c.Role, &c.Session, &generation, &c.State, &c.SuspendedBy); err != nil {
			return nil, err
		}
		if generation > 0 {
			c.ServingGeneration = uint64(generation)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func ReleasedClaimsOf(ctx context.Context, tx pgx.Tx, project, issue string) ([]supervise.Claim, error) {
	rows, err := tx.Query(ctx, releasedClaimSelect+` and issue = $4 order by token`,
		project, string(supervise.StateSuspended), string(supervise.SuspendedByReleased), issue)
	if err != nil {
		return nil, fmt.Errorf("read the released claims of %s: %w", issue, err)
	}
	claims, err := scanWakeClaims(rows)
	if err != nil {
		return nil, fmt.Errorf("read the released claims of %s: %w", issue, err)
	}
	return claims, nil
}

func (p *PodRecords) ClaimByToken(ctx context.Context, tx pgx.Tx, token string) (supervise.Claim, bool, error) {
	return p.listenerClaim(ctx, tx, `and token = $2`, token, "role token")
}

func (p *PodRecords) ClaimBySession(ctx context.Context, tx pgx.Tx, session string) (supervise.Claim, bool, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return supervise.Claim{}, false, err
	}
	return p.listenerClaim(ctx, tx, `and md5(session) = md5($2) and session = $2 and session <> ''`, session, "session")
}

func (p *PodRecords) listenerClaim(ctx context.Context, tx pgx.Tx, where, value, what string) (supervise.Claim, bool, error) {
	if value == "" {
		return supervise.Claim{}, false, nil
	}
	rows, err := tx.Query(ctx, wakeClaimSelect+" "+where+` order by token limit 1`, p.project, value)
	if err != nil {
		return supervise.Claim{}, false, fmt.Errorf("read the claim of %s %s: %w", what, value, err)
	}
	claims, err := scanWakeClaims(rows)
	if err != nil {
		return supervise.Claim{}, false, fmt.Errorf("read the claim of %s %s: %w", what, value, err)
	}
	if len(claims) == 0 {
		return supervise.Claim{}, false, nil
	}
	return claims[0], true, nil
}

func (p *PodRecords) MarkMessage(ctx context.Context, tx pgx.Tx, token claim.Token, at time.Time) (time.Time, error) {
	return MarkClaimMessageTx(ctx, tx, token, at)
}

func MarkClaimMessage(ctx context.Context, pool *Pool, token claim.Token, at time.Time) (time.Time, error) {
	var mark time.Time
	err := TransactWith(ctx, pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		mark, err = MarkClaimMessageTx(ctx, tx, token, at)
		return err
	})
	return mark, err
}

func MarkClaimMessageTx(ctx context.Context, tx pgx.Tx, token claim.Token, at time.Time) (time.Time, error) {
	var mark *time.Time
	err := tx.QueryRow(ctx, `update claims set message_mark_at = $2 where token = $1 and state <> $3 and (
			message_mark_at is null or message_mark_at <= last_turn_start or
			($2 < message_mark_at and (last_turn_start is null or $2 > last_turn_start)))
		returning message_mark_at`,
		string(token), at, string(supervise.StateRetired)).Scan(&mark)
	if errors.Is(err, pgx.ErrNoRows) {
		err = tx.QueryRow(ctx, `select message_mark_at from claims where token = $1 and state <> $2
			and message_mark_at > coalesce(last_turn_start, '-infinity')`,
			string(token), string(supervise.StateRetired)).Scan(&mark)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("mark the message wake of %s: %w", token, err)
	}
	return orZero(mark), nil
}

func MarkClaimSignOff(ctx context.Context, pool *Pool, token claim.Token, row int64, at time.Time, entry int64) (supervise.SignOffMarked, error) {
	var mark supervise.SignOffMarked
	err := TransactWith(ctx, pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		mark, err = markClaimSignOffTx(ctx, tx, token, row, at, entry)
		return err
	})
	return mark, err
}

func markClaimSignOffTx(ctx context.Context, tx pgx.Tx, token claim.Token, row int64, at time.Time, entry int64) (supervise.SignOffMarked, error) {
	mark := supervise.SignOffMarked{Claim: token}
	var markAt *time.Time
	err := tx.QueryRow(ctx, `update claims set sign_off_mark_row = $2, sign_off_mark_at = $3, sign_off_mark_entry = $4
		where token = $1 and (sign_off_mark_row is null or sign_off_mark_row < $2)
		returning sign_off_mark_row, sign_off_mark_at, sign_off_mark_entry`,
		string(token), row, at, entry).Scan(&mark.Row, &markAt, &mark.Entry)
	if errors.Is(err, pgx.ErrNoRows) {
		err = tx.QueryRow(ctx, `select coalesce(sign_off_mark_row, 0), sign_off_mark_at, coalesce(sign_off_mark_entry, 0)
			from claims where token = $1`, string(token)).Scan(&mark.Row, &markAt, &mark.Entry)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return supervise.SignOffMarked{}, nil
	}
	if err != nil {
		return supervise.SignOffMarked{}, fmt.Errorf("mark the sign-off wake of %s: %w", token, err)
	}
	mark.At = orZero(markAt)
	return mark, nil
}

func CloseOpenResumes(ctx context.Context, tx pgx.Tx, project, issue string) error {
	_, err := tx.Exec(ctx, `update pod_resumes set closed_at = now()
		where project = $1 and issue = $2 and first_turn_at is null and closed_at is null`, project, issue)
	if err != nil {
		return fmt.Errorf("close the open resumes of %s: %w", issue, err)
	}
	return nil
}

func CancelPodBackstops(ctx context.Context, tx pgx.Tx, project, issue string, token claim.Token) error {
	rows, args := backstopsOf(project, issue, token)
	if _, err := tx.Exec(ctx, `delete from pod_wake_backstops where `+rows, args...); err != nil {
		return fmt.Errorf("cancel the backstops of %s: %w", issue, err)
	}
	return nil
}

func backstopsOf(project, issue string, token claim.Token) (string, []any) {
	const open = `project = $1 and issue = $2 and not fired`
	if token == "" {
		return open, []any{project, issue}
	}
	slot, ok := token.Slot()
	if !ok {
		return open + ` and claim = $3`, []any{project, issue, string(token)}
	}
	return open + ` and (claim = $3 or (claim = '' and role = $4))`, []any{project, issue, string(token), string(slot)}
}

func (s *Store) CancelPodBackstopsOf(ctx context.Context, project, issue string, token claim.Token) error {
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		return CancelPodBackstops(ctx, tx, project, issue, token)
	})
}

func (s *Store) ReleasedClaimsIn(ctx context.Context, project, issue string) ([]supervise.Claim, error) {
	var claims []supervise.Claim
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		claims, err = ReleasedClaimsOf(ctx, tx, project, issue)
		return err
	})
	return claims, err
}

type ClaimRoleState struct {
	Role  claim.Role
	State supervise.ClaimState
}

type ClaimStates []ClaimRoleState

func (c ClaimStates) String() string {
	states := make([]string, 0, len(c))
	for _, s := range c {
		states = append(states, string(s.Role)+"="+string(s.State))
	}
	return strings.Join(states, " ")
}

func (c ClaimStates) MarshalText() ([]byte, error) { return []byte(c.String()), nil }

func (s *Store) ClaimStatesIn(ctx context.Context, project, issue string) (ClaimStates, error) {
	var states ClaimStates
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select role, state from claims
			where project = $1 and issue = $2 order by role`, project, issue)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var role, state string
			if err := rows.Scan(&role, &state); err != nil {
				return err
			}
			states = append(states, ClaimRoleState{Role: claim.Role(role), State: supervise.ClaimState(state)})
		}
		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("read the claim states of %s: %w", issue, err)
	}
	return states, nil
}

type PodWakeBackstop struct {
	ID      int64
	Project string
	Issue   string
	Claim   claim.Token
	Role    claim.Role
	Release int64
	ArmedAt time.Time
	DueAt   time.Time
}

func (s *Store) ArmPodBackstop(ctx context.Context, b PodWakeBackstop) error {
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		return armPodBackstop(ctx, tx, b)
	})
}

func armPodBackstop(ctx context.Context, tx pgx.Tx, b PodWakeBackstop) error {
	if b.Project == "" || b.Issue == "" || b.Claim == "" || b.Role == "" || b.ArmedAt.IsZero() || b.DueAt.IsZero() {
		return refusedRow(supervise.RulePauseStop, "a pod wake backstop needs its project, issue, claim, role, arm time and due time")
	}
	named, err := b.Claim.NamedForRole(b.Project, b.Issue, b.Role)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `insert into pod_wake_backstops (project, issue, claim, role, release_id, armed_at, due_at)
		values ($1, $2, $3, $4, $5, $6, $7) on conflict do nothing`,
		b.Project, b.Issue, string(named), string(b.Role), b.Release, b.ArmedAt, b.DueAt)
	if err != nil {
		return fmt.Errorf("arm the backstop of %s's %s: %w", b.Issue, b.Role, err)
	}
	return nil
}

func (s *Store) DuePodBackstops(ctx context.Context, project string, now time.Time) ([]PodWakeBackstop, error) {
	log := s.pool.logger()
	return ReadOnly(ctx, s.pool, "read the due backstops of "+project, func(ctx context.Context, tx pgx.Tx) ([]PodWakeBackstop, error) {
		return duePodBackstops(ctx, tx, log, project, now)
	})
}

func duePodBackstops(ctx context.Context, tx pgx.Tx, log *slog.Logger, project string, now time.Time) ([]PodWakeBackstop, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `select id, project, issue, claim, role, release_id, armed_at, due_at
		from pod_wake_backstops where project = $1 and not fired and due_at <= $2 order by due_at, id`,
		project, now)
	if err != nil {
		return nil, fmt.Errorf("read the due backstops of %s: %w", project, err)
	}
	defer rows.Close()
	var out []PodWakeBackstop
	for rows.Next() {
		var b PodWakeBackstop
		var role string
		if err := rows.Scan(&b.ID, &b.Project, &b.Issue, &b.Claim, &role, &b.Release, &b.ArmedAt, &b.DueAt); err != nil {
			return nil, fmt.Errorf("read the due backstops of %s: %w", project, err)
		}
		b.Role = claim.Role(role)
		if b.Claim == "" {
			if b.Claim, err = claim.NewToken(b.Project, b.Issue, b.Role); err != nil {
				log.Warn("store: a due backstop of a role's own claim is not fired: no claim token can be built for its issue and role",
					"backstop", b.ID, "issue", b.Issue, "role", b.Role, "error", err)
				continue
			}
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

type ReleasedOwner struct {
	Issue string
	Token claim.Token
}

func (s *Store) ReleasedOwnersWithNoBackstop(ctx context.Context, project string) ([]ReleasedOwner, error) {
	return ReadOnly(ctx, s.pool, "read the released owners with no backstop of "+project, func(ctx context.Context, tx pgx.Tx) ([]ReleasedOwner, error) {
		if err := treelock.ProjectRead(ctx); err != nil {
			return nil, err
		}
		rows, err := tx.Query(ctx, `select c.issue, c.token from claims c join issues i on i.key = c.issue
			where c.project = $1 and not c.retired and c.role = $2 and c.state = $3 and c.suspended_by = $4 and i.phase = $5
			and not exists (select 1 from pod_wake_backstops b
				where b.project = c.project and b.issue = c.issue and b.role = c.role and b.claim = '' and not b.fired)
			order by c.issue`, project, string(claim.RoleArchitect), string(supervise.StateSuspended), string(supervise.SuspendedByReleased),
			string(phase.Accepting))
		if err != nil {
			return nil, fmt.Errorf("read the released owners with no backstop of %s: %w", project, err)
		}
		defer rows.Close()
		var owners []ReleasedOwner
		for rows.Next() {
			var owner ReleasedOwner
			if err := rows.Scan(&owner.Issue, &owner.Token); err != nil {
				return nil, fmt.Errorf("read the released owners with no backstop of %s: %w", project, err)
			}
			if !claim.IsIssueKey(owner.Issue) {
				continue
			}
			named, err := owner.Token.NamedForRole(project, owner.Issue, claim.RoleArchitect)
			if err != nil {
				return nil, err
			}
			if named != "" {
				continue
			}
			owners = append(owners, owner)
		}
		return owners, rows.Err()
	})
}

// The wake tick (fireDueBackstops) reads this once for its due rows. It passes over a
// backstop of a waiting issue within workflow.WaitSilenceBound. The handler reads the
// mark again in its fact's transaction (backstopWaits).
func (s *Store) IssuesReleasedForWait(ctx context.Context, keys []string) (map[string]bool, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	return ReadOnly(ctx, s.pool, fmt.Sprintf("read which of %d issues wait on another issue", len(keys)), func(ctx context.Context, tx pgx.Tx) (map[string]bool, error) {
		return issuesReleasedForWait(ctx, tx, keys)
	})
}

func issuesReleasedForWait(ctx context.Context, tx pgx.Tx, keys []string) (map[string]bool, error) {
	rows, err := tx.Query(ctx, `select key from issues where key = any($1) and released_for_wait_at is not null`, keys)
	if err != nil {
		return nil, fmt.Errorf("read which of %d issues wait on another issue: %w", len(keys), err)
	}
	defer rows.Close()
	waiting := map[string]bool{}
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, fmt.Errorf("read which of %d issues wait on another issue: %w", len(keys), err)
		}
		waiting[key] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read which of %d issues wait on another issue: %w", len(keys), err)
	}
	return waiting, nil
}

func RecordPodWakeTx(ctx context.Context, tx pgx.Tx, res PodResume) (id int64, taken bool, err error) {
	if res.Project == "" || res.Issue == "" || res.Claim == "" || res.Kind == "" {
		return 0, false, refusedRow(supervise.RulePauseStop, "a pod resume record needs its project, issue, claim and wake kind")
	}
	if res.Pause < 0 || (res.Pause > 0 && res.Release != 0) {
		return 0, false, refusedRow(supervise.RulePauseStop, "a wake held by pause %d of %s pairs with release 0, not %d", res.Pause, res.Issue, res.Release)
	}
	seen, err := newestPodRelease(ctx, tx, res.Project, res.Issue)
	if err != nil {
		return 0, false, err
	}
	err = tx.QueryRow(ctx, `insert into pod_resumes (release_id, project, issue, role, claim, kind, at, seen_release, clock_at, pause_id)
		values ($1, $2, $3, $4, $9, $5, $6, $7, $6, nullif($8::bigint, 0))
		on conflict do nothing returning id`,
		res.Release, res.Project, res.Issue, res.Role, res.Kind, res.At, seen, res.Pause, res.Claim).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("record the wake of %s: %w", res.Issue, err)
	}
	return id, true, nil
}

func newestPodRelease(ctx context.Context, tx pgx.Tx, project, issue string) (int64, error) {
	var id int64
	if err := tx.QueryRow(ctx, `select coalesce(max(id), 0) from pod_releases
		where project = $1 and issue = $2`, project, issue).Scan(&id); err != nil {
		return 0, fmt.Errorf("read the newest release of %s: %w", issue, err)
	}
	return id, nil
}

func LatestPodRelease(ctx context.Context, tx pgx.Tx, project, issue string) (int64, error) {
	var id int64
	err := tx.QueryRow(ctx, `select id from pod_releases where project = $1 and issue = $2
		and roles <> '' order by id desc limit 1`, project, issue).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("read the newest release of %s: %w", issue, err)
	}
	return id, nil
}

func (s *Store) OpenPodResume(ctx context.Context, project, issue string, token claim.Token) (id, pause int64, found bool, err error) {
	err = TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		id, pause, found, err = openPodResume(ctx, tx, project, issue, token)
		return err
	})
	return id, pause, found, err
}

func (s *Store) WokenClaim(ctx context.Context, project, issue string, token claim.Token) (bool, error) {
	var found bool
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, wokenClaimQuery, project, issue, string(token)).Scan(&found)
	})
	if err != nil {
		return false, fmt.Errorf("read whether a wake brought back %s's claim %s: %w", issue, token, err)
	}
	return found, nil
}

const wokenClaimQuery = `select exists (select 1 from pod_resumes
	where project = $1 and issue = $2 and claim = $3 and closed_at is null)`

func openPodResume(ctx context.Context, tx pgx.Tx, project, issue string, token claim.Token) (id, pause int64, found bool, err error) {
	err = tx.QueryRow(ctx, `select id, coalesce(pause_id, 0) from pod_resumes
		where project = $1 and issue = $2 and claim = $3 and first_turn_at is null and closed_at is null
		order by id desc limit 1`, project, issue, string(token)).Scan(&id, &pause)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, 0, false, nil
	}
	if err != nil {
		return 0, 0, false, fmt.Errorf("read the open resume of %s's claim %s: %w", issue, token, err)
	}
	return id, pause, true, nil
}

func CloseRoleOpenResumeTx(ctx context.Context, tx pgx.Tx, project, issue string, token claim.Token, at time.Time) (bool, error) {
	tag, err := tx.Exec(ctx, `update pod_resumes set closed_at = $4
		where project = $1 and issue = $2 and claim = $3 and first_turn_at is null and closed_at is null`,
		project, issue, string(token), at)
	if err != nil {
		return false, fmt.Errorf("close the open resume of %s's claim %s: %w", issue, token, err)
	}
	return tag.RowsAffected() > 0, nil
}

func FinishRejectedWakeResume(ctx context.Context, pool *Pool, project, issue string, token claim.Token, rowID int64, at time.Time) (kept bool, err error) {
	err = Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `select exists (select 1 from outbox
			where outbox.issue = $2 and outbox.id > $4
			and (`+wakeStartRow+` or (`+resumeStartRow+` and outbox.payload->>'releaseResume' = 'true'))
			and `+startNamesClaim("$3")+`)
			from pod_resumes resume where resume.project = $1 and resume.issue = $2 and resume.claim = $3
			and resume.first_turn_at is null and resume.closed_at is null for update of resume`,
			project, issue, string(token), rowID).Scan(&kept)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read the unfinished resume of rejected wake row %d: %w", rowID, err)
		}
		if kept {
			return nil
		}
		_, err = CloseRoleOpenResumeTx(ctx, tx, project, issue, token, at)
		return err
	})
	return kept, err
}

func (s *Store) SetResumeClock(ctx context.Context, project, issue string, token claim.Token, at time.Time) (bool, error) {
	var changed bool
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update pod_resumes set clock_at = greatest(clock_at, $4), queued = false
			where project = $1 and issue = $2 and claim = $3 and first_turn_at is null and closed_at is null`,
			project, issue, string(token), at)
		if err != nil {
			return fmt.Errorf("set the stuck clock of %s's claim %s: %w", issue, token, err)
		}
		changed = tag.RowsAffected() > 0
		return nil
	})
	return changed, err
}

func (s *Store) SetResumeQueued(ctx context.Context, project, issue string, token claim.Token) error {
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update pod_resumes set queued = true
			where project = $1 and issue = $2 and claim = $3 and first_turn_at is null and closed_at is null and not queued`,
			project, issue, string(token))
		if err != nil {
			return fmt.Errorf("stop the stuck clock of %s's claim %s: %w", issue, token, err)
		}
		return nil
	})
}

func (s *Store) StartQueuedResumeClocks(ctx context.Context, project string, at time.Time) (int64, error) {
	var started int64
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update pod_resumes set clock_at = greatest(clock_at, $2), queued = false
			where project = $1 and queued`, project, at)
		if err != nil {
			return fmt.Errorf("start the stopped stuck clocks of %s: %w", project, err)
		}
		started = tag.RowsAffected()
		return nil
	})
	return started, err
}

func SetProjectResumeClocksTx(ctx context.Context, tx pgx.Tx, project string, at time.Time) (int64, error) {
	tag, err := tx.Exec(ctx, `update pod_resumes set clock_at = greatest(clock_at, $2)
		where project = $1 and first_turn_at is null and closed_at is null`, project, at)
	if err != nil {
		return 0, fmt.Errorf("set the stuck clocks of %s's open resumes: %w", project, err)
	}
	return tag.RowsAffected(), nil
}

func (s *Store) ListenerReadyAt(ctx context.Context, project string) (time.Time, bool, error) {
	var at time.Time
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select ready_at from listener_reports where project = $1`, project).Scan(&at)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, fmt.Errorf("read the listener's report for %s: %w", project, err)
	}
	return at.UTC(), true, nil
}

func (s *Store) ListenerLive(ctx context.Context, project string, now time.Time, window time.Duration) (bool, time.Time, bool, error) {
	at, found, err := s.ListenerReadyAt(ctx, project)
	if err != nil || !found {
		return false, at, found, err
	}
	return now.UTC().Sub(at) <= window, at, true, nil
}

func (s *Store) PodResumeReadyAt(ctx context.Context, id int64) (time.Time, error) {
	var at *time.Time
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select pod_ready_at from pod_resumes where id = $1`, id).Scan(&at)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("read the pod-ready stamp of resume %d: %w", id, err)
	}
	if at == nil {
		return time.Time{}, nil
	}
	return at.UTC(), nil
}

type PodRecords struct {
	store   *Store
	project string
}

func (s *Store) PodRecordsOf(project string) (*PodRecords, error) {
	token, err := claim.ProjectToken(project)
	if err != nil {
		return nil, fmt.Errorf("read the pod records of %s: %w", project, err)
	}
	return &PodRecords{store: s, project: token}, nil
}

func (p *PodRecords) RecordListenerReady(ctx context.Context, tx pgx.Tx, at time.Time) error {
	_, err := tx.Exec(ctx, `insert into listener_reports (project, ready_at) values ($1, $2)
		on conflict (project) do update set ready_at = greatest(listener_reports.ready_at, excluded.ready_at)`,
		p.project, at)
	if err != nil {
		return fmt.Errorf("record the listener's report for %s: %w", p.project, err)
	}
	return nil
}

func (p *PodRecords) ReleasedClaimOfToken(ctx context.Context, tx pgx.Tx, issue string, token claim.Token) (supervise.Claim, bool, error) {
	claims, err := ReleasedClaimsOf(ctx, tx, p.project, issue)
	if err != nil {
		return supervise.Claim{}, false, err
	}
	for _, c := range claims {
		if c.Token == token {
			return c, true, nil
		}
	}
	return supervise.Claim{}, false, nil
}

func (p *PodRecords) ClaimInReleaseBySession(ctx context.Context, tx pgx.Tx, session string) (supervise.Claim, time.Time, bool, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return supervise.Claim{}, time.Time{}, false, err
	}
	return claimInRelease(ctx, tx, `md5(c.session) = md5($2) and c.session = $2 and c.session <> ''`, p.project, session, "session")
}

func (p *PodRecords) ClaimInReleaseByToken(ctx context.Context, tx pgx.Tx, token string) (supervise.Claim, time.Time, bool, error) {
	return claimInRelease(ctx, tx, `c.token = $2`, p.project, token, "role token")
}

func claimInRelease(ctx context.Context, tx pgx.Tx, where, project, value, what string) (supervise.Claim, time.Time, bool, error) {
	if value == "" {
		return supervise.Claim{}, time.Time{}, false, nil
	}
	var c supervise.Claim
	var generation int64
	var marked time.Time
	err := tx.QueryRow(ctx, `select c.token, c.project, c.tree, c.issue, c.role, c.session, c.serving_generation, c.state, r.marked_at
		from claims c join issue_releases r on r.project = c.project and r.issue = c.issue
		where c.project = $1 and c.state not in ('suspended', 'failed', 'retired') and `+where+`
		order by c.token limit 1`, project, value).Scan(
		&c.Token, &c.Project, &c.Tree, &c.Issue, &c.Role, &c.Session, &generation, &c.State, &marked)
	if errors.Is(err, pgx.ErrNoRows) {
		return supervise.Claim{}, time.Time{}, false, nil
	}
	if err != nil {
		return supervise.Claim{}, time.Time{}, false, fmt.Errorf("read the claim of %s %s in a release: %w", what, value, err)
	}
	if generation > 0 {
		c.ServingGeneration = uint64(generation)
	}
	return c, marked, true, nil
}

func (p *PodRecords) FirePodBackstop(ctx context.Context, tx pgx.Tx, id int64) (bool, error) {
	tag, err := tx.Exec(ctx, `update pod_wake_backstops set fired = true where id = $1 and not fired`, id)
	if err != nil {
		return false, fmt.Errorf("fire backstop %d: %w", id, err)
	}
	return tag.RowsAffected() > 0, nil
}

func (p *PodRecords) PodBackstopArmedAt(ctx context.Context, tx pgx.Tx, id int64) (time.Time, bool, error) {
	var at time.Time
	err := tx.QueryRow(ctx, `select armed_at from pod_wake_backstops where id = $1 and not fired`, id).Scan(&at)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, fmt.Errorf("read the arm time of backstop %d: %w", id, err)
	}
	return at.UTC(), true, nil
}

func (p *PodRecords) CancelPodBackstops(ctx context.Context, tx pgx.Tx, issue string) error {
	return CancelPodBackstops(ctx, tx, p.project, issue, "")
}

func (p *PodRecords) ArmPodBackstop(ctx context.Context, tx pgx.Tx, issue string, token claim.Token, role claim.Role, armed, due time.Time) error {
	return armPodBackstop(ctx, tx, PodWakeBackstop{Project: p.project, Issue: issue, Claim: token, Role: role, ArmedAt: armed, DueAt: due})
}

func (p *PodRecords) OpenPodBackstop(ctx context.Context, tx pgx.Tx, issue string, token claim.Token) (bool, error) {
	rows, args := backstopsOf(p.project, issue, token)
	var open bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from pod_wake_backstops where `+rows+`)`, args...).Scan(&open); err != nil {
		return false, fmt.Errorf("read the open backstop of %s's claim %s: %w", issue, token, err)
	}
	return open, nil
}
