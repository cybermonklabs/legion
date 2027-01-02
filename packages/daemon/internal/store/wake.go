package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelock"
)

const wakeClaimSelect = `select token, project, tree, issue, role, session, serving_generation, state, release_stopped,
	last_start_row, stopped_start_row
	from claims where project = $1`

func scanWakeClaims(rows pgx.Rows) ([]supervise.Claim, error) {
	defer rows.Close()
	var out []supervise.Claim
	for rows.Next() {
		var c supervise.Claim
		var generation int64
		if err := rows.Scan(&c.Token, &c.Project, &c.Tree, &c.Issue, &c.Role, &c.Session, &generation, &c.State, &c.ProjectReleaseStopped,
			&c.LastStartRow, &c.StoppedStartRow); err != nil {
			return nil, err
		}
		if generation > 0 {
			c.ServingGeneration = uint64(generation)
		}
		out = append(out, c)
	}
	return out, rows.Err()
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
