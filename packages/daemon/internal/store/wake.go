package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// wakeClaimSelect reads a claim of this daemon's project as a listener's report reads it. It is
// deliberately not claimSelect: a report reads no delivery and no launch state, only who the claim
// is, the session it kept, the run it was serving, and its state with the source of a suspension.
const wakeClaimSelect = `select token, project, tree, issue, role, session, serving_generation, state, suspended_by
	from claims where project = $1`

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

// ClaimByToken is the claim a listener's report names by the role token a message was published
// to, in whatever state it is, and whether this daemon's project holds one. The listener knows
// nothing of which daemon owns a token, so every daemon reads its own claims and the one that
// holds the claim is the one that acts. The report marks the claim whatever its state
// (MarkMessage), since its launch may wait in the pacing in any of them.
func (p *PodRecords) ClaimByToken(ctx context.Context, tx pgx.Tx, token string) (supervise.Claim, bool, error) {
	return p.listenerClaim(ctx, tx, `and token = $2`, token, "role token")
}

// ClaimBySession is the claim that keeps session, the session a listener's report names a message
// was sent to, and whether this daemon's project holds one.
func (p *PodRecords) ClaimBySession(ctx context.Context, tx pgx.Tx, session string) (supervise.Claim, bool, error) {
	// The digest is claims_session's key and the literal `session <> ''` its predicate, so a
	// generic plan of this statement can read the index; `session = $2` keeps the answer exact.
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

// MarkMessage is MarkClaimMessageTx, as the workflow reaches it for a listener's report.
func (p *PodRecords) MarkMessage(ctx context.Context, tx pgx.Tx, token claim.Token, at time.Time) (time.Time, error) {
	return MarkClaimMessageTx(ctx, tx, token, at)
}

// MarkClaimMessage is MarkClaimMessageTx in a transaction of its own: the write the outbox makes
// before it runs a start row whose wake carried a message.
func MarkClaimMessage(ctx context.Context, pool *Pool, token claim.Token, at time.Time) (time.Time, error) {
	var mark time.Time
	err := Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		mark, err = MarkClaimMessageTx(ctx, tx, token, at)
		return err
	})
	return mark, err
}

// MarkClaimMessageTx marks the claim token for an Envoy message that has waited since at
// (claims.message_mark_at, dispatch://INFRA-5682 R1), and answers the mark it wrote, or else the
// mark that stands once it has run, the zero time for neither. A mark stands while it is later
// than the claim's last turn start (supervise.Claim.MessageMarked), and of two that stand the
// earlier is kept, since it is the message that has waited longest and the first one Envoy drops.
// So at replaces a mark the role has worked past, and never an earlier one that stands. Where no
// mark stands, at is written even when the role has taken a turn since it, and the answer is then
// a mark that does not stand, which moves no wake (the machine moves one only for a mark that
// stands, Claim.MessageMarked).
//
// A retired claim takes no mark, and neither does a token of no claim. Nothing waits for a
// retired claim and nothing is coming, and its token's next run is another run's: a mark left on
// it would put that run's first wake in the message queue and call it late for a message Envoy
// dropped long before (PutClaim clears the mark a claim holds as it retires).
//
// It is the only write of the column but that clear. A machine writes the whole claim it holds in
// memory (PutClaim), so a mark written with the claim would be undone by the next write of a
// machine that read the claim before the mark was made.
func MarkClaimMessageTx(ctx context.Context, tx pgx.Tx, token claim.Token, at time.Time) (time.Time, error) {
	var mark *time.Time
	err := tx.QueryRow(ctx, `with marked as (
			update claims set message_mark_at = $2 where token = $1 and state <> $3 and (
				message_mark_at is null or message_mark_at <= last_turn_start or
				($2 < message_mark_at and (last_turn_start is null or $2 > last_turn_start)))
			returning message_mark_at)
		select message_mark_at from marked
		union all
		select message_mark_at from claims where token = $1 and state <> $3
			and message_mark_at > coalesce(last_turn_start, '-infinity') and not exists (select 1 from marked)`,
		string(token), at, string(supervise.StateRetired)).Scan(&mark)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("mark the message wake of %s: %w", token, err)
	}
	return orZero(mark), nil
}

// MarkClaimSignOff is markClaimSignOffTx in a transaction of its own: the write the outbox makes
// before it runs a start row that carries the mark of the owner's sign-off
// (record.SuperviseRequest.AfterSignOff).
func MarkClaimSignOff(ctx context.Context, pool *Pool, token claim.Token, row int64, at time.Time, entry int64) (supervise.SignOffMarked, error) {
	var mark supervise.SignOffMarked
	err := Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		mark, err = markClaimSignOffTx(ctx, tx, token, row, at, entry)
		return err
	})
	return mark, err
}

// markClaimSignOffTx marks the claim token for the merger's start that start row row, made at at,
// carries after the owner's sign-off of the merger's phase entry entry (claims.sign_off_mark_row,
// sign_off_mark_at, sign_off_mark_entry), and answers the mark the claim holds once it has run,
// whether or not it stands: the zero Row for none, and a row with the zero time for a mark that has
// ended. Only a row newer than the claim's marks it, so a retry of an older row never replaces the
// mark of a newer one, and a retry of the row whose mark ended never marks it again (PutClaim keeps
// that row). The machine reads whether the answer stands against the start rows it has run
// (supervise.Claim.SignOffMarked): its last start row can be ahead of the store's where its own
// write of that row is still owed.
//
// A retired claim takes the mark too, since the start that brings it back is the row the mark is
// of, and the outbox marks it before that start launches anything. A token of no claim takes none.
//
// A machine writes the whole claim it holds in memory (PutClaim), so a mark written with the claim
// would be undone by the next write of a machine that read the claim before the mark was made.
func markClaimSignOffTx(ctx context.Context, tx pgx.Tx, token claim.Token, row int64, at time.Time, entry int64) (supervise.SignOffMarked, error) {
	mark := supervise.SignOffMarked{Claim: token}
	var markAt *time.Time
	err := tx.QueryRow(ctx, `with marked as (
			update claims set sign_off_mark_row = $2, sign_off_mark_at = $3, sign_off_mark_entry = $4 where token = $1
				and (sign_off_mark_row is null or sign_off_mark_row < $2)
			returning sign_off_mark_row, sign_off_mark_at, sign_off_mark_entry)
		select coalesce(sign_off_mark_row, 0), sign_off_mark_at, coalesce(sign_off_mark_entry, 0) from marked
		union all
		select coalesce(sign_off_mark_row, 0), sign_off_mark_at, coalesce(sign_off_mark_entry, 0) from claims
			where token = $1 and not exists (select 1 from marked)`,
		string(token), row, at, entry).Scan(&mark.Row, &markAt, &mark.Entry)
	if errors.Is(err, pgx.ErrNoRows) {
		return supervise.SignOffMarked{}, nil
	}
	if err != nil {
		return supervise.SignOffMarked{}, fmt.Errorf("mark the sign-off wake of %s: %w", token, err)
	}
	mark.At = orZero(markAt)
	return mark, nil
}

// ClaimRoleState is one claim of an issue as a log line names it: the role, and the state the
// record holds that role's claim in. It is the claim's state alone and never the whole claim,
// because the one reader of it logs what a pod's roles were doing when the pod went, and a
// reader of that line needs no session, no locator and no budget to understand it.
type ClaimRoleState struct {
	Role  claim.Role
	State supervise.ClaimState
}

// ClaimStates is every claim of one issue, in role order, in the one shape a log line renders:
// `architect=retired implementer=failed`. The release of a pod no role can use logs it beside
// the issue and the Sandbox it deleted (outbox.releaseIssue), since the whole case for that
// release is that every one of those claims is failed, retired or suspended, and the line is
// what lets a reader of the daemon's log check that for themselves.
type ClaimStates []ClaimRoleState

// String is the states as that line renders them, one `role=state` per claim, space separated.
func (c ClaimStates) String() string {
	states := make([]string, 0, len(c))
	for _, s := range c {
		states = append(states, string(s.Role)+"="+string(s.State))
	}
	return strings.Join(states, " ")
}

// MarshalText is String for a handler that encodes an attribute rather than formatting it:
// slog's text handler reads a TextMarshaler and its JSON handler marshals the value, and
// encoding/json writes a TextMarshaler as its text, so the line reads the same under either and
// a deployment that ships JSON logs gets one field rather than an array of objects.
func (c ClaimStates) MarshalText() ([]byte, error) { return []byte(c.String()), nil }

// ClaimStatesIn is the state of every claim of issue, in role order, whatever state it is in:
// what the teardown of a release that suspends no role reads before it deletes the pod
// (outbox.releaseIssue), since a release whose whole case is that no claim of the issue can take a
// turn must say so claim by claim.
//
// One statement reads it in a read-only transaction of its own: there is nothing here for a wider
// transaction to make consistent, and the read is of a pod the release is about to delete anyway.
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

// IssuesReleasedForWait is the set of those of keys whose issue the daemon records as waiting on
// another issue: the mark admission writes when it takes a started issue's admission slot back
// for that wait, and clears when it gives the issue a slot again (issues.released_for_wait_at,
// record.Store.ReleaseSlotForWait and ClearReleasedForWait). keys are Dispatch issue keys, the
// issues table's primary key, which is unique across projects: so the read names no project, and
// the primary key's index serves it however many issues the table holds. No keys make no query.
//
// The silence sweep reads it once a pass, for the issues of its silent claims (internal/daemon's
// tellSilentPhaseWorkers), and passes over a quiet worker of such an issue inside
// workflow.WaitSilenceBound, so a worker that waits costs the pass no fact transaction a minute.
// The handler stays the rule: it reads the mark again inside its fact's own transaction, through
// workflow.SilenceBound.
func (s *Store) IssuesReleasedForWait(ctx context.Context, keys []string) (map[string]bool, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	return ReadOnly(ctx, s.pool, fmt.Sprintf("read which of %d issues wait on another issue", len(keys)), func(ctx context.Context, tx pgx.Tx) (map[string]bool, error) {
<<<<<<< ours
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

// RecordPodWakeTx is RecordPodWake inside a caller's transaction: a wake decided by an intake
// fact records itself with the outbox row that brings the pod back, so a committed wake is a
// recorded wake and a rolled-back one is neither. It writes the same pod_resumes row.
//
// A claim has at most one open resume without a first turn. The index makes the take atomic;
// another claim of the same role may take its own wake. The
// caller's transaction is what makes that atomic, so the workflow's four wakes and the outbox's
// delivery wake are held to it alike.
//
// The row's stuck clock starts at the wake's own moment (clock_at); a reservation of its launch
// or a resume of the project moves it later (SetResumeClock, SetProjectResumeClocksTx). res.Pause
// is the pause that holds the wake, 0 for none; a held wake pairs with no release
// (pod_resumes_held_wake_pairs_with_no_release), so its caller passes release 0.
func RecordPodWakeTx(ctx context.Context, tx pgx.Tx, res PodResume) (id int64, taken bool, err error) {
	// The store's own refusals, of the type the claim write of a pause's stop reads as refused
	// (supervise.RulePauseStop): that stop takes its owed launch's wake here (PodRecords.TakePodWake).
	if res.Project == "" || res.Issue == "" || res.Claim == "" || res.Kind == "" {
		return 0, false, refusedRow(supervise.RulePauseStop, "a pod resume record needs its project, issue, claim and wake kind")
	}
	if res.Pause < 0 || (res.Pause > 0 && res.Release != 0) {
		return 0, false, refusedRow(supervise.RulePauseStop, "a wake held by pause %d of %s pairs with release 0, not %d", res.Pause, res.Issue, res.Release)
	}
	// The release the wake was taken after, of whatever kind, which is what the heal of a stuck
	// resume compares against (newestPodRelease, ClosePodGoneResume). It is read here, in the
	// take's own transaction, so the row answers the heal's question with the reading the heal
	// makes, and the two cannot drift. It is not res.Release, the release this wake ends, which
	// is read with the roles filter the woken share rests on (LatestPodRelease).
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

// newestPodRelease is the newest recorded release of issue of whatever kind, or 0 when the issue
// has none. It is the one reading of "a release of this issue's pod was recorded": a wake records
// it as the release it was taken after (RecordPodWakeTx), and the heal asks whether a release has
// been recorded since (ClosePodGoneResume), so the writer and the healer read the same thing.
//
// It reads pod_releases alone. A release whose teardown gave up on its record took the pod too,
// and writes a pod_release_give_ups row in place of the record. No resume holds the id of that
// row, so the heal compares the row's time with the resume's own (ClosePodGoneResume), as the two
// reads of a pause's stop compare it with the stop's end (podReleaseEnded).
//
// It counts a release that suspended no role, where LatestPodRelease below passes over one. The
// two answer different questions: this one is whether a recorded release took the pod away, and
// every release takes the pod away, while that one is which release a wake ends, which a release
// that woke nobody never is.
func newestPodRelease(ctx context.Context, tx pgx.Tx, project, issue string) (int64, error) {
	var id int64
	if err := tx.QueryRow(ctx, `select coalesce(max(id), 0) from pod_releases
		where project = $1 and issue = $2`, project, issue).Scan(&id); err != nil {
		return 0, fmt.Errorf("read the newest release of %s: %w", issue, err)
	}
	return id, nil
}

// LatestPodRelease is the newest release of issue that suspended a role, or 0 when none is: the
// release a wake of that pod ends, which is what pairs a resume with the release it measures.
//
// A release that suspended no role is passed over, whichever rule wrote it, and the filter on a
// roles column that is not empty is what says so. Two releases record their roles empty: every
// release of a pod no claim of the issue can use (workflow.UnownedPodRelease), which changes no
// claim and saves no bundle, and the rare idle release whose every role stop found a claim that
// had failed or retired since the mark, which suspends nobody and so records nobody
// (pod_releases.roles, written from the set ReleaseSuspendedClaim accumulated). Neither comes
// back on a wake — the first's pod comes back at the next start of a claim of the issue, and
// the second suspended no claim for a wake to resume — so no wake ends either, and a wake that
// paired with one would leave the release it really ends with no woken moment of its own: the
// pod hours of that release would run from its own moment to every later read, for ever, and
// the woken share would count it as a release nothing ever woke. The claim a wake is for was
// suspended by the release it pairs with, and that release named a role. So the filter is of
// what a release did and never of which rule wrote it: narrowing it to the second rule would
// pair a wake with an idle release that ended nothing.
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

// OpenPodResume is the newest wake with no first turn yet that names token, whatever role the
// claim held when its wake took it, the project pause that held it (pod_resumes.pause_id, 0 for a
// wake no pause held), and whether there is one: the resume a pod-ready or first-turn observation
// stamps. The agent of a key takes the role of each step it works, so its role can change between
// its wake and its first turn, and the resume stays its own. It is read rather than remembered so
// a daemon that restarted between the wake and the first turn still stamps it. The delivery
// wake's take reads the same resume in its own transaction (openPodResume, TakeDeliveryWake), and
// answers its pause where that resume refuses the take (DeliveryWake.OpenResumePause).
func (s *Store) OpenPodResume(ctx context.Context, project, issue string, token claim.Token) (id, pause int64, found bool, err error) {
	err = TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		id, pause, found, err = openPodResume(ctx, tx, project, issue, token)
		return err
	})
	return id, pause, found, err
}

// WokenClaim is whether a wake brought token's claim back: the claim has a resume no close ended,
// whether a first turn stamped it or not (pod_resumes_woken_claim). A close ends a resume only
// while no first turn has stamped it, as a later release or a pause's stop closes it, so a resume
// a first turn stamped stands for the claim from then on.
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

// wokenClaimQuery is WokenClaim's read, of project, issue and claim.
const wokenClaimQuery = `select exists (select 1 from pod_resumes
	where project = $1 and issue = $2 and claim = $3 and closed_at is null)`

// openPodResume reads the selected claim's resume, regardless of its current role.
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

// CloseRoleOpenResumeTx closes only the resume of this claim.
func CloseRoleOpenResumeTx(ctx context.Context, tx pgx.Tx, project, issue string, token claim.Token, at time.Time) (bool, error) {
	tag, err := tx.Exec(ctx, `update pod_resumes set closed_at = $4
		where project = $1 and issue = $2 and claim = $3 and first_turn_at is null and closed_at is null`,
		project, issue, string(token), at)
	if err != nil {
		return false, fmt.Errorf("close the open resume of %s's claim %s: %w", issue, token, err)
	}
	return tag.RowsAffected() > 0, nil
}

// FinishRejectedWakeResume closes a rejected wake's unfinished resume unless a newer queued
// wake (wakeStartRow) or cancelled-release resume (resumeStartRow with ReleaseResume) brings the
// same claim back, and answers whether that newer start kept the resume open. A cancelled
// release's resume need not carry a WakeKind.
//
// A pause closes before retaking its owed wake (internal/daemon's projectPause.stopTx), and a new
// run's wake need not share the rejected start's generation (workflow's wakeReleased). Lock the
// unique open resume while reading its newer queued start, so a concurrent replacement cannot
// pass between that read and CloseRoleOpenResumeTx. Another claim of the role is untouched.
// A missing or already closed resume is a no-op, so a retry changes no earlier close or first turn.
// project is the project token, as pod_resumes holds it.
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
			return fmt.Errorf("read the unfinished resume of rejected checker wake row %d: %w", rowID, err)
		}
		if kept {
			return nil
		}
		_, err = CloseRoleOpenResumeTx(ctx, tx, project, issue, token, at)
		return err
	})
	return kept, err
}

// SetResumeClock advances this claim's resume clock after pacing lets its launch out.
func (s *Store) SetResumeClock(ctx context.Context, project, issue string, token claim.Token, at time.Time) (bool, error) {
	var changed bool
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update pod_resumes set clock_at = greatest(clock_at, $4), queued = false
			where project = $1 and issue = $2 and claim = $3 and first_turn_at is null and closed_at is null`,
			project, issue, string(token), at)
||||||| base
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

// RecordPodWakeTx is RecordPodWake inside a caller's transaction: a wake decided by an intake
// fact records itself with the outbox row that brings the pod back, so a committed wake is a
// recorded wake and a rolled-back one is neither. It writes the same pod_resumes row.
//
// A claim has at most one open resume without a first turn. The index makes the take atomic;
// another claim of the same role may take its own wake. The
// caller's transaction is what makes that atomic, so the workflow's four wakes and the outbox's
// delivery wake are held to it alike.
//
// The row's stuck clock starts at the wake's own moment (clock_at); a reservation of its launch
// or a resume of the project moves it later (SetResumeClock, SetProjectResumeClocksTx). res.Pause
// is the pause that holds the wake, 0 for none; a held wake pairs with no release
// (pod_resumes_held_wake_pairs_with_no_release), so its caller passes release 0.
func RecordPodWakeTx(ctx context.Context, tx pgx.Tx, res PodResume) (id int64, taken bool, err error) {
	// The store's own refusals, of the type the claim write of a pause's stop reads as refused
	// (supervise.RulePauseStop): that stop takes its owed launch's wake here (PodRecords.TakePodWake).
	if res.Project == "" || res.Issue == "" || res.Claim == "" || res.Kind == "" {
		return 0, false, refusedRow(supervise.RulePauseStop, "a pod resume record needs its project, issue, claim and wake kind")
	}
	if res.Pause < 0 || (res.Pause > 0 && res.Release != 0) {
		return 0, false, refusedRow(supervise.RulePauseStop, "a wake held by pause %d of %s pairs with release 0, not %d", res.Pause, res.Issue, res.Release)
	}
	// The release the wake was taken after, of whatever kind, which is what the heal of a stuck
	// resume compares against (newestPodRelease, ClosePodGoneResume). It is read here, in the
	// take's own transaction, so the row answers the heal's question with the reading the heal
	// makes, and the two cannot drift. It is not res.Release, the release this wake ends, which
	// is read with the roles filter the woken share rests on (LatestPodRelease).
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

// newestPodRelease is the newest recorded release of issue of whatever kind, or 0 when the issue
// has none. It is the one reading of "a release of this issue's pod was recorded": a wake records
// it as the release it was taken after (RecordPodWakeTx), and the heal asks whether a release has
// been recorded since (ClosePodGoneResume), so the writer and the healer read the same thing.
//
// It reads pod_releases alone. A release whose teardown gave up on its record took the pod too,
// and writes a pod_release_give_ups row in place of the record. No resume holds the id of that
// row, so the heal compares the row's time with the resume's own (ClosePodGoneResume), as the two
// reads of a pause's stop compare it with the stop's end (podReleaseEnded).
//
// It counts a release that suspended no role, where LatestPodRelease below passes over one. The
// two answer different questions: this one is whether a recorded release took the pod away, and
// every release takes the pod away, while that one is which release a wake ends, which a release
// that woke nobody never is.
func newestPodRelease(ctx context.Context, tx pgx.Tx, project, issue string) (int64, error) {
	var id int64
	if err := tx.QueryRow(ctx, `select coalesce(max(id), 0) from pod_releases
		where project = $1 and issue = $2`, project, issue).Scan(&id); err != nil {
		return 0, fmt.Errorf("read the newest release of %s: %w", issue, err)
	}
	return id, nil
}

// LatestPodRelease is the newest release of issue that suspended a role, or 0 when none is: the
// release a wake of that pod ends, which is what pairs a resume with the release it measures.
//
// A release that suspended no role is passed over, whichever rule wrote it, and the filter on a
// roles column that is not empty is what says so. Two releases record their roles empty: every
// release of a pod no claim of the issue can use (workflow.UnownedPodRelease), which changes no
// claim and saves no bundle, and the rare idle release whose every role stop found a claim that
// had failed or retired since the mark, which suspends nobody and so records nobody
// (pod_releases.roles, written from the set ReleaseSuspendedClaim accumulated). Neither comes
// back on a wake — the first's pod comes back at the next start of a claim of the issue, and
// the second suspended no claim for a wake to resume — so no wake ends either, and a wake that
// paired with one would leave the release it really ends with no woken moment of its own: the
// pod hours of that release would run from its own moment to every later read, for ever, and
// the woken share would count it as a release nothing ever woke. The claim a wake is for was
// suspended by the release it pairs with, and that release named a role. So the filter is of
// what a release did and never of which rule wrote it: narrowing it to the second rule would
// pair a wake with an idle release that ended nothing.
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

// OpenPodResume is the newest wake with no first turn yet that names token, whatever role the
// claim held when its wake took it, the project pause that held it (pod_resumes.pause_id, 0 for a
// wake no pause held), and whether there is one: the resume a pod-ready or first-turn observation
// stamps. The agent of a key takes the role of each step it works, so its role can change between
// its wake and its first turn, and the resume stays its own. It is read rather than remembered so
// a daemon that restarted between the wake and the first turn still stamps it. The delivery
// wake's take reads the same resume in its own transaction (openPodResume, TakeDeliveryWake), and
// answers its pause where that resume refuses the take (DeliveryWake.OpenResumePause).
func (s *Store) OpenPodResume(ctx context.Context, project, issue string, token claim.Token) (id, pause int64, found bool, err error) {
	err = TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		id, pause, found, err = openPodResume(ctx, tx, project, issue, token)
		return err
	})
	return id, pause, found, err
}

// openPodResume reads the selected claim's resume, regardless of its current role.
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

// CloseRoleOpenResumeTx closes only the resume of this claim.
func CloseRoleOpenResumeTx(ctx context.Context, tx pgx.Tx, project, issue string, token claim.Token, at time.Time) (bool, error) {
	tag, err := tx.Exec(ctx, `update pod_resumes set closed_at = $4
		where project = $1 and issue = $2 and claim = $3 and first_turn_at is null and closed_at is null`,
		project, issue, string(token), at)
	if err != nil {
		return false, fmt.Errorf("close the open resume of %s's claim %s: %w", issue, token, err)
	}
	return tag.RowsAffected() > 0, nil
}

// FinishRejectedWakeResume closes a rejected wake's unfinished resume unless a newer queued
// wake (wakeStartRow) or cancelled-release resume (resumeStartRow with ReleaseResume) brings the
// same claim back, and answers whether that newer start kept the resume open. A cancelled
// release's resume need not carry a WakeKind.
//
// A pause closes before retaking its owed wake (internal/daemon's projectPause.stopTx), and a new
// run's wake need not share the rejected start's generation (workflow's wakeReleased). Lock the
// unique open resume while reading its newer queued start, so a concurrent replacement cannot
// pass between that read and CloseRoleOpenResumeTx. Another claim of the role is untouched.
// A missing or already closed resume is a no-op, so a retry changes no earlier close or first turn.
// project is the project token, as pod_resumes holds it.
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
			return fmt.Errorf("read the unfinished resume of rejected checker wake row %d: %w", rowID, err)
		}
		if kept {
			return nil
		}
		_, err = CloseRoleOpenResumeTx(ctx, tx, project, issue, token, at)
		return err
	})
	return kept, err
}

// SetResumeClock advances this claim's resume clock after pacing lets its launch out.
func (s *Store) SetResumeClock(ctx context.Context, project, issue string, token claim.Token, at time.Time) (bool, error) {
	var changed bool
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update pod_resumes set clock_at = greatest(clock_at, $4), queued = false
			where project = $1 and issue = $2 and claim = $3 and first_turn_at is null and closed_at is null`,
			project, issue, string(token), at)
=======
		rows, err := tx.Query(ctx, `select key from issues where key = any($1) and released_for_wait_at is not null`, keys)
>>>>>>> theirs
		if err != nil {
			return nil, fmt.Errorf("read which of %d issues wait on another issue: %w", len(keys), err)
		}
		keyed, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return nil, fmt.Errorf("read which of %d issues wait on another issue: %w", len(keys), err)
		}
		waiting := make(map[string]bool, len(keyed))
		for _, key := range keyed {
			waiting[key] = true
		}
		return waiting, nil
	})
}

// PodRecords is the pod tables of one project as a caller outside the store reads and writes
// them: the claims a listener's report names and their message marks. It derives the project
// token the claim-keyed tables hold (claim.ProjectToken) once, from the project key its caller
// already has, so no caller carries a second spelling of the project.
//
// The workflow takes it as an interface (workflow.Pods), so nothing of the engine reaches
// Postgres directly.
type PodRecords struct {
	store   *Store
	project string
}

// PodRecordsOf is project's pod tables, refusing a project key that is no project
// (claim.ProjectToken).
func (s *Store) PodRecordsOf(project string) (*PodRecords, error) {
	token, err := claim.ProjectToken(project)
	if err != nil {
		return nil, fmt.Errorf("read the pod records of %s: %w", project, err)
	}
	return &PodRecords{store: s, project: token}, nil
}
