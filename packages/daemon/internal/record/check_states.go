package record

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// HeldCheckState is the newest state of one check at one head of an issue that the daemon took
// from Dispatch's check.state_changed (intake.DispatchCheckState): its state (`yes`, `no` or
// `unknown`), why it is not yes, the roles whose pass counts there, the `ci.case` of a check CI
// proves, and Seq, the sequence of the event in the issue's Dispatch event log, which is what makes
// it the newest.
type HeldCheckState struct {
	Issue, Repo, Head, Check, State, Reason, CICase string
	CheckVersion                                    int
	Roles                                           []string
	Seq                                             int64 // the Dispatch event's sequence
}

// HeadStates is what the daemon holds of an issue's checks at one head: the head's set of checks,
// nil where no event has told it yet and empty where the head has no check, and the newest state of
// each check it holds one of, by check id.
type HeadStates struct {
	Checks []string                  // nil: no set held yet
	States map[string]HeldCheckState // by check id
}

func (s *Postgres) PutCheckState(ctx context.Context, tx pgx.Tx, state HeldCheckState) (bool, error) {
	roles := state.Roles
	if roles == nil {
		roles = []string{}
	}
	tag, err := tx.Exec(ctx, `insert into check_states (issue, repo, head, check_id, state, reason, roles, ci_case, dispatch_seq, check_version)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		on conflict (issue, repo, head, check_id) do update set state = excluded.state, reason = excluded.reason,
			roles = excluded.roles, ci_case = excluded.ci_case, dispatch_seq = excluded.dispatch_seq, check_version = excluded.check_version
		where check_states.dispatch_seq < excluded.dispatch_seq
			or (check_states.dispatch_seq = excluded.dispatch_seq and check_states.check_version = 0
				and excluded.check_version > 0 and check_states.state = excluded.state)`,
		state.Issue, state.Repo, state.Head, state.Check, state.State, state.Reason, roles, state.CICase, state.Seq, state.CheckVersion)
	if err != nil {
		return false, fmt.Errorf("put the state of check %s of %s at %s of %s at sequence %d: %w", state.Check, state.Issue, state.Head, state.Repo, state.Seq, err)
	}
	return tag.RowsAffected() == 1, nil
}

func (s *Postgres) PutCheckSet(ctx context.Context, tx pgx.Tx, issue, repo, head string, checks []string, seq int64) (bool, error) {
	if checks == nil {
		checks = []string{}
	}
	tag, err := tx.Exec(ctx, `insert into check_state_sets (issue, repo, head, checks, dispatch_seq) values ($1, $2, $3, $4, $5)
		on conflict (issue, repo, head) do update set checks = excluded.checks, dispatch_seq = excluded.dispatch_seq
		where check_state_sets.dispatch_seq < excluded.dispatch_seq`,
		issue, repo, head, checks, seq)
	if err != nil {
		return false, fmt.Errorf("put the set of checks of %s at %s of %s at sequence %d: %w", issue, head, repo, seq, err)
	}
	return tag.RowsAffected() == 1, nil
}

func (s *Postgres) HeadStates(ctx context.Context, tx pgx.Tx, issue, repo, head string) (HeadStates, error) {
	held := HeadStates{States: map[string]HeldCheckState{}}
	err := tx.QueryRow(ctx, `select checks from check_state_sets where issue = $1 and repo = $2 and head = $3`,
		issue, repo, head).Scan(&held.Checks)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		held.Checks = nil
	case err != nil:
		return HeadStates{}, fmt.Errorf("read the set of checks of %s at %s of %s: %w", issue, head, repo, err)
	case held.Checks == nil:
		held.Checks = []string{}
	}
	rows, err := tx.Query(ctx, `select check_id, state, reason, roles, ci_case, dispatch_seq, check_version from check_states
		where issue = $1 and repo = $2 and head = $3`, issue, repo, head)
	if err != nil {
		return HeadStates{}, fmt.Errorf("read the check states of %s at %s of %s: %w", issue, head, repo, err)
	}
	state := HeldCheckState{Issue: issue, Repo: repo, Head: head}
	if _, err := pgx.ForEachRow(rows, []any{&state.Check, &state.State, &state.Reason, &state.Roles, &state.CICase, &state.Seq, &state.CheckVersion}, func() error {
		if state.Roles == nil {
			state.Roles = []string{}
		}
		held.States[state.Check] = state
		return nil
	}); err != nil {
		return HeadStates{}, fmt.Errorf("read the check states of %s at %s of %s: %w", issue, head, repo, err)
	}
	return held, nil
}
