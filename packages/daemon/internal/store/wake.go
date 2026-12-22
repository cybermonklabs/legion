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
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// wakeClaimSelect reads a claim of this daemon's project as a listener's report reads it. It is
// deliberately not claimSelect: a report reads no delivery and no launch state, only who the claim
// is, the session it kept, the run it was serving, and its state.
const wakeClaimSelect = `select token, project, tree, issue, role, session, serving_generation, state
	from claims where project = $1`

func scanWakeClaims(rows pgx.Rows) ([]supervise.Claim, error) {
	defer rows.Close()
	var out []supervise.Claim
	for rows.Next() {
		var c supervise.Claim
		var generation int64
		if err := rows.Scan(&c.Token, &c.Project, &c.Tree, &c.Issue, &c.Role, &c.Session, &generation, &c.State); err != nil {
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
// was sent to, and whether this daemon's project holds one. A message to a session takes the tree
// of the claim that holds it (treelock.ForSessions). This read needs no exclusive barrier;
// a write to a claim in a different tree trips the write fence.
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
// A token of no claim takes no mark. An over claim takes one: a retro's wake of a closed tree's
// root architect starts it again, and its mark puts that start in the message queue. The claim's
// move into over clears the mark it held (20261222043505_claims_over's triggers), so a mark left
// from before cannot call that start late for a message Envoy dropped long before.
//
// It is the only write of the column but its two clears: PutClaim's as the claim's session ends
// (the move into queued) and the over trigger's. A machine writes the whole claim it holds in
// memory (PutClaim), so a mark written with the claim would be undone by the next write of a
// machine that read the claim before the mark was made.
//
// It runs the update first, and where the update writes nothing, it reads the mark that stands in
// a statement of its own. An update that meets the claim's row held by another transaction waits
// for it, and checks its condition again against the row that transaction commits; a read in the
// update's own statement would read the claim as it stood when the update began, before that
// commit, and answer a mark the other write cleared, a session end's among them. The read after the
// update has a snapshot of its own, taken once the update has ended, so it reads the mark that
// stands then. tx runs at read committed: at repeatable read the update that waited fails to
// serialize instead, and the read after it would read the claim as the transaction first saw it.
// Both transactions it runs in name that level, whatever the database's default: MarkClaimMessage's
// own, and the fact transaction of a listener's report, which intake.ApplyFact begins
// (PodRecords.MarkMessage).
func MarkClaimMessageTx(ctx context.Context, tx pgx.Tx, token claim.Token, at time.Time) (time.Time, error) {
	var mark *time.Time
	err := tx.QueryRow(ctx, `update claims set message_mark_at = $2 where token = $1 and (
			message_mark_at is null or message_mark_at <= last_turn_start or
			($2 < message_mark_at and (last_turn_start is null or $2 > last_turn_start)))
		returning message_mark_at`,
		string(token), at).Scan(&mark)
	if errors.Is(err, pgx.ErrNoRows) {
		err = tx.QueryRow(ctx, `select message_mark_at from claims where token = $1
			and message_mark_at > coalesce(last_turn_start, '-infinity')`,
			string(token)).Scan(&mark)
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
// An over claim takes the mark too, since the start that brings it back is the row the mark is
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

// ClaimRoleState is one claim of an issue as a log line names it: the role, and the state the
// record holds that role's claim in. It is the claim's state alone and never the whole claim,
// because the one reader of it logs what a pod's roles were doing when the pod went, and a
// reader of that line needs no session, no locator and no budget to understand it.
type ClaimRoleState struct {
	Role  claim.Role
	State supervise.ClaimState
}

// ClaimStates is every claim of one issue, in role order, in the one shape a log line renders:
// `architect=queued implementer=failed`. The release of a pod no role can use logs it beside
// the issue and the Sandbox it deleted (outbox.releaseIssue), since the whole case for that
// release is that every one of those claims is queued or failed, and the line is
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
		rows, err := tx.Query(ctx, `select key from issues where key = any($1) and released_for_wait_at is not null`, keys)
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
