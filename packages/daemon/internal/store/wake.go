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

// wakeClaimSelect reads a claim of this daemon's project as a wake reads it. It is deliberately
// not claimSelect: a wake reads no delivery and no launch state, only who the claim is, the
// session it kept, the run it was serving, and its state with the source of a suspension, which
// together say whether a wake brings it back (supervise.Claim.Released).
const wakeClaimSelect = `select token, project, tree, issue, role, session, serving_generation, state, suspended_by
	from claims where project = $1`

// releasedClaimSelect reads the released claims among them: suspended with the source `released`
// (supervise.Claim.Released), which is the one state a wake acts on. Every other suspended claim
// is somebody else's to resume — an operator's, a close's, the next boot's for a claim the
// project release stopped — and a path that takes a released claim over (an operator's suspend,
// a linger, the project release) re-stamps its source, which takes it out of every read of it.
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

// ReleasedClaimsOf is every released claim of issue, in token order, which is the set a wake of
// the whole pod resumes.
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

// ClaimByToken is the claim a listener's report names by the role token a message was published
// to, in whatever state it is, and whether this daemon's project holds one. The listener knows
// nothing of which daemon owns a token, so every daemon reads its own claims and the one that
// holds the claim is the one that acts. The report marks the claim whatever its state
// (MarkMessage), since its wake may wait in the pacing in any of them, and wakes it only where it
// is released.
func (p *PodRecords) ClaimByToken(ctx context.Context, tx pgx.Tx, token string) (supervise.Claim, bool, error) {
	return p.listenerClaim(ctx, tx, `and token = $2`, token, "role token")
}

// ClaimBySession is the claim that keeps session, the session a listener's report names a message
// was sent to, and whether this daemon's project holds one. A released claim keeps its session
// id, which is what lets a message addressed to that session find the pod that must come back
// for it. It reads one session's claim, so it is no project read: a wake of a session takes the
// tree of the claim that holds it (treelock.ForSessions), and a write to a claim of another tree
// trips the write fence.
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
// before it runs a start row whose wake carried a message. The transaction names read committed
// rather than taking the database's default level, since the mark's read after its update depends
// on it (MarkClaimMessageTx).
func MarkClaimMessage(ctx context.Context, pool *Pool, token claim.Token, at time.Time) (time.Time, error) {
	var mark time.Time
	err := TransactWith(ctx, pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(ctx context.Context, tx pgx.Tx) error {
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
//
// It runs the update first, and where the update writes nothing, it reads the mark that stands in
// a statement of its own. An update that meets the claim's row held by another transaction waits
// for it, and checks its condition again against the row that transaction commits; a read in the
// update's own statement would read the claim as it stood when the update began, before that
// commit, and answer a mark the other write cleared, a retirement's among them. The read after the
// update has a snapshot of its own, taken once the update has ended, so it reads the mark that
// stands then. tx runs at read committed: at repeatable read the update that waited fails to
// serialize instead, and the read after it would read the claim as the transaction first saw it.
// Both transactions it runs in name that level, whatever the database's default: MarkClaimMessage's
// own, and the fact transaction of a listener's report, which intake.ApplyFact begins
// (PodRecords.MarkMessage).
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

// MarkClaimSignOff is markClaimSignOffTx in a transaction of its own: the write the outbox makes
// before it runs a start row that carries the mark of the owner's sign-off
// (record.SuperviseRequest.AfterSignOff). The transaction names read committed rather than taking
// the database's default level, since the mark's read after its update depends on it
// (markClaimSignOffTx).
func MarkClaimSignOff(ctx context.Context, pool *Pool, token claim.Token, row int64, at time.Time, entry int64) (supervise.SignOffMarked, error) {
	var mark supervise.SignOffMarked
	err := TransactWith(ctx, pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(ctx context.Context, tx pgx.Tx) error {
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
//
// It runs the update first, and where the update writes nothing, it reads the mark the claim holds
// in a statement of its own, as MarkClaimMessageTx reads its mark. An update that waited on another
// transaction's write of the claim, a newer row's mark among them, checks its condition again
// against the row that transaction commits, while a read in its own statement would answer the
// claim as it stood before that commit. tx runs at read committed.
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

// CloseOpenResumes closes every resume of issue no first turn has stamped: what the transaction
// that marks a release which suspends a role writes, so the role's next wake records a resume of
// its own rather than meeting the one left open by a pod that has come and gone. A release that
// suspends no role calls it not at all, since it is no wake's to end (ReleaseIdleIssue).
//
// Closing is its own column (closed_at), never a first turn: first_turn_at is the turn the daemon
// observed, which the release records serve as firstTurnAt and the plugin's statistics measure the
// wake's wait by, and a resume closed here is precisely one whose first turn the daemon never saw.
// Written at the transaction's own now(), as the release's mark is, so the close and the mark it
// belongs to carry one time.
func CloseOpenResumes(ctx context.Context, tx pgx.Tx, project, issue string) error {
	_, err := tx.Exec(ctx, `update pod_resumes set closed_at = now()
		where project = $1 and issue = $2 and first_turn_at is null and closed_at is null`, project, issue)
	if err != nil {
		return fmt.Errorf("close the open resumes of %s: %w", issue, err)
	}
	return nil
}

// CancelPodBackstops drops token's open backstop. An empty token drops every open backstop of the
// issue. Another claim of the same role keeps its own backstop.
func CancelPodBackstops(ctx context.Context, tx pgx.Tx, project, issue string, token claim.Token) error {
	rows, args := backstopsOf(project, issue, token)
	if _, err := tx.Exec(ctx, `delete from pod_wake_backstops where `+rows, args...); err != nil {
		return fmt.Errorf("cancel the backstops of %s: %w", issue, err)
	}
	return nil
}

// backstopsOf matches this claim, including a legacy row that spells its own token as an empty
// claim and its slot as the role. A role the agent acquired later does not change that identity.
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

// CancelPodBackstopsOf cancels the selected claim's backstop in its own transaction.
func (s *Store) CancelPodBackstopsOf(ctx context.Context, project, issue string, token claim.Token) error {
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		return CancelPodBackstops(ctx, tx, project, issue, token)
	})
}

// ReleasedClaimsIn is every released claim of issue, in a transaction of its own: what the
// release's own arming of backstops reads, and what a caller outside a fact transaction asks.
func (s *Store) ReleasedClaimsIn(ctx context.Context, project, issue string) ([]supervise.Claim, error) {
	var claims []supervise.Claim
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		claims, err = ReleasedClaimsOf(ctx, tx, project, issue)
		return err
	})
	return claims, err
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
// (outbox.releaseIssue). It is ReleasedClaimsIn's neighbour and not its sibling — that read
// answers the released claims a wake resumes, and this one answers every claim, since a release
// whose whole case is that no claim of the issue can take a turn must say so claim by claim.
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

// PodWakeBackstop is one armed backstop. Claim is the full token the backstop wakes;
// the stored row names it only when it is not Role's own token. ArmedAt is the instant the
// release used to compute DueAt (internal/daemon's armBackstops). For an issue the daemon
// records as waiting on another issue, the bound is measured from ArmedAt (workflow.WaitSilenceBound).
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

// ArmPodBackstop arms the claim's backstop at DueAt, with the release that Release names, if
// any. A claim with an open backstop keeps it, so retrying a release after a failure does not
// arm a second backstop. A missing arm or due time is refused, so neither time can be written
// as year 1 by omission.
func (s *Store) ArmPodBackstop(ctx context.Context, b PodWakeBackstop) error {
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		return armPodBackstop(ctx, tx, b)
	})
}

func armPodBackstop(ctx context.Context, tx pgx.Tx, b PodWakeBackstop) error {
	// The store's own refusal, of the type the claim write of a pause's stop reads as refused
	// (supervise.RulePauseStop): that stop arms its backstop here (RecordPauseStopTx).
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

// DuePodBackstops are project's open backstops due at or before now, oldest first: the ones this
// pass fires. One that came due while the daemon was down is in this read at the next pass after
// the daemon starts, which is what makes the backstop a stored row rather than a timer. Each
// carries its arm time, which the pass reads for a row of an issue the daemon records as waiting
// on another issue (internal/daemon's fireDueBackstops). A row of the role's own claim whose token
// cannot be built — an issue key or a role the token refuses (claim.NewToken) — is logged to the
// pool's log and left out, so it holds back no other row of the project; it stays armed, and each
// pass logs it again.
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

// ReleasedOwner identifies the claim of an issue's own architect while its pod is released.
type ReleasedOwner struct {
	Issue string
	Token claim.Token
}

// ReleasedOwnersWithNoBackstop gives the issue and token of each owner in project that stands
// in accepting, is suspended by an idle release, and has no open backstop, in issue key order.
// This includes an owner the release before this one released
// with no backstop, since that release armed none for an architect. The first wake tick after the
// boot arms one for each (internal/daemon's armMissedOwnerBackstops), so its fire tells the owner
// its acceptance where it is silent (workflow's ownerBackstopFired).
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

// IssuesReleasedForWait is the set of those of keys whose issue the daemon records as waiting on
// another issue: the mark admission writes when it takes a started issue's admission slot back
// for that wait, and clears when it gives the issue a slot again (issues.released_for_wait_at,
// record.Store.ReleaseSlotForWait and ClearReleasedForWait). keys are Dispatch issue keys, the
// issues table's primary key, which is unique across projects: so the read names no project, and
// the primary key's index serves it however many issues the table holds. No keys make no query.
//
// Two passes read it, once each, for the issues they judge: the silence sweep passes the issues of
// its silent claims (internal/daemon's tellSilentPhaseWorkers) and the wake tick the issues of its
// due rows (fireDueBackstops). Each passes over a quiet worker or a backstop of such an issue
// inside workflow.WaitSilenceBound, so a worker that waits costs neither pass a fact transaction a
// minute. The handlers stay the rule: each reads the mark again inside its fact's own transaction,
// the silence handler through workflow.SilenceBound and the backstop handler in workflow's
// backstopWaits.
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
		if err != nil {
			return fmt.Errorf("set the stuck clock of %s's claim %s: %w", issue, token, err)
		}
		changed = tag.RowsAffected() > 0
		return nil
	})
	return changed, err
}

// SetResumeQueued stops only this claim's resume clock while its launch waits for pacing.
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

// StartQueuedResumeClocks starts every stuck clock of project that a wait in the wake pacing's
// queue had stopped (pod_resumes.queued), at at and never backwards, and answers how many it
// started. It is the boot's: the queue is the daemon's memory, so the launches the previous daemon
// left waiting in it wait in none now, and a clock nothing starts again would keep its resume out
// of the stuck warning and the stranded report for good. project is the project token, as
// pod_resumes holds it.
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

// SetProjectResumeClocksTx moves the stuck clock of every open resume of project to at, the
// resume's moment (decision 14), never backwards (greatest), and answers how many resumes are
// open. A wake that waited out the pause is no wake that is stuck. Only the resume's own
// transaction (Resume) sets every clock of a project at once, so it has no form on the pool.
// project is the project token, as pod_resumes holds it.
func SetProjectResumeClocksTx(ctx context.Context, tx pgx.Tx, project string, at time.Time) (int64, error) {
	tag, err := tx.Exec(ctx, `update pod_resumes set clock_at = greatest(clock_at, $2)
		where project = $1 and first_turn_at is null and closed_at is null`, project, at)
	if err != nil {
		return 0, fmt.Errorf("set the stuck clocks of %s's open resumes: %w", project, err)
	}
	return tag.RowsAffected(), nil
}

// ListenerReadyAt is when the Envoy listener last reported itself ready for project, and whether
// it ever has. A daemon that has read no report releases nothing.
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

// ListenerLive is R7's verdict for the idle rule: whether the Envoy listener has reported itself
// ready for project within window of now. It answers the report's time and whether there was one
// too, so a caller can say in its log which of the three it is — never reported, reported too
// long ago, or live.
//
// A daemon with no fresh report releases nothing. Without a positive signal "the listener sends
// no reports" and "the listener has nothing to report" are the same silence, and a pod released
// into that silence would not come back for a role message or an agent message, because only the
// listener sees either.
func (s *Store) ListenerLive(ctx context.Context, project string, now time.Time, window time.Duration) (bool, time.Time, bool, error) {
	at, found, err := s.ListenerReadyAt(ctx, project)
	if err != nil || !found {
		return false, at, found, err
	}
	return now.UTC().Sub(at) <= window, at, true, nil
}

// PodResumeReadyAt is when resume id's replacement pod was observed ready, zero while nothing
// has observed it. The stuck warning reads it to name the step the resume waits on: the pod, or
// the woken role's first turn.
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

// PodRecords is the pod tables of one project as a caller outside the store reads and writes
// them: the listener's liveness report, the claims a release left released, the wake that brings
// one back and the backstop a wake fires. It derives the project token the claim-keyed tables
// hold (claim.ProjectToken) once, from the project key its caller already has, so no caller
// carries a second spelling of the project — which is what the workflow engine's own copy of it
// was for, and what filed the listener's report under a project the daemon never read.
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

// RecordListenerReady stamps when the Envoy listener last said it is alive and reporting, which
// is the whole of R7's gate: the daemon releases no pod while that stamp is older than the
// freshness window.
func (p *PodRecords) RecordListenerReady(ctx context.Context, tx pgx.Tx, at time.Time) error {
	_, err := tx.Exec(ctx, `insert into listener_reports (project, ready_at) values ($1, $2)
		on conflict (project) do update set ready_at = greatest(listener_reports.ready_at, excluded.ready_at)`,
		p.project, at)
	if err != nil {
		return fmt.Errorf("record the listener's report for %s: %w", p.project, err)
	}
	return nil
}

// ReleasedClaimOfToken reads the released claim that this wake names, not another role holder.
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

// ClaimInReleaseBySession is the live claim that holds session while a release of its issue's pod
// has not ended, when that release was marked, and whether this daemon's project holds one. A
// release stops a role's process before it records the claim as released, so a wake report that
// comes in that gap finds this claim and no released one. Workflow's listenerWake reads this
// first, and the claim of that session in any state (ClaimBySession) only when this finds none.
// Like ClaimBySession, it reads one session's claim and is no project read.
func (p *PodRecords) ClaimInReleaseBySession(ctx context.Context, tx pgx.Tx, session string) (supervise.Claim, time.Time, bool, error) {
	return claimInRelease(ctx, tx, `md5(c.session) = md5($2) and c.session = $2 and c.session <> ''`, p.project, session, "session")
}

// ClaimInReleaseByToken is ClaimInReleaseBySession for the claim whose token is token: the role
// token a role message was published to.
func (p *PodRecords) ClaimInReleaseByToken(ctx context.Context, tx pgx.Tx, token string) (supervise.Claim, time.Time, bool, error) {
	return claimInRelease(ctx, tx, `c.token = $2`, p.project, token, "role token")
}

// claimInRelease is the one claim of project that where selects, in a live state, whose issue's
// release mark stands in issue_releases, with the mark's marked_at, and whether there is one. A
// claim that is suspended, failed or retired is no release's to hold back: a released claim is a
// wake's to take, and a claim another source suspended is that source's.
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

// FirePodBackstop marks backstop id fired and answers whether this call was the one that fired
// it, so a backstop read by two passes wakes its pod once.
func (p *PodRecords) FirePodBackstop(ctx context.Context, tx pgx.Tx, id int64) (bool, error) {
	tag, err := tx.Exec(ctx, `update pod_wake_backstops set fired = true where id = $1 and not fired`, id)
	if err != nil {
		return false, fmt.Errorf("fire backstop %d: %w", id, err)
	}
	return tag.RowsAffected() > 0, nil
}

// PodBackstopArmedAt is when open backstop id was armed (pod_wake_backstops.armed_at), and
// whether such a row is open: one fired, or cancelled by a wake or a take-over, answers false.
// The backstop's handler reads it inside its fact's transaction, before FirePodBackstop, for an
// issue the daemon records as waiting on another issue, whose backstop wakes its pod only
// workflow.WaitSilenceBound after it was armed (workflow's podBackstopDue).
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

// CancelPodBackstops drops every open backstop of issue inside the caller's transaction: a
// parent that moves into awaiting_children has no phase for a backstop to wake any role of it
// into, so the move cancels every backstop a release armed before it (workflow's awaitChildren,
// dispatch://INFRA-3320 R11).
func (p *PodRecords) CancelPodBackstops(ctx context.Context, tx pgx.Tx, issue string) error {
	return CancelPodBackstops(ctx, tx, p.project, issue, "")
}

// ArmPodBackstop arms token's backstop in the caller's transaction, at armed and due at due
// (armPodBackstop). If the owner's backstop fires before the owner has been silent long
// enough, it arms another for when the silence bound will be reached (ownerBackstopFired).
// A claim with an open backstop keeps it.
func (p *PodRecords) ArmPodBackstop(ctx context.Context, tx pgx.Tx, issue string, token claim.Token, role claim.Role, armed, due time.Time) error {
	return armPodBackstop(ctx, tx, PodWakeBackstop{Project: p.project, Issue: issue, Claim: token, Role: role, ArmedAt: armed, DueAt: due})
}

// OpenPodBackstop reports whether token's backstop (backstopsOf) is armed and has not fired. A
// release that suspends a worker with its phase open can arm its backstop to wake the claim when
// it comes due. A wake that takes the claim first cancels it (TakePodWake). A path that takes over
// the pod drops it (CancelPodBackstops).
func (p *PodRecords) OpenPodBackstop(ctx context.Context, tx pgx.Tx, issue string, token claim.Token) (bool, error) {
	rows, args := backstopsOf(p.project, issue, token)
	var open bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from pod_wake_backstops where `+rows+`)`, args...).Scan(&open); err != nil {
		return false, fmt.Errorf("read the open backstop of %s's claim %s: %w", issue, token, err)
	}
	return open, nil
}
