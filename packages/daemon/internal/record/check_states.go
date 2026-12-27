package record

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

type HeldCheckState struct {
	Issue, Repo, Head, Check, State, Reason, CICase string
	Roles                                           []string
	Seq                                             int64
}

type HeadStates struct {
	Checks []string
	States map[string]HeldCheckState
}

func (s *Postgres) PutCheckState(ctx context.Context, tx pgx.Tx, state HeldCheckState) (bool, error) {
	roles := state.Roles
	if roles == nil {
		roles = []string{}
	}
	tag, err := tx.Exec(ctx, `insert into check_states (issue, repo, head, check_id, state, reason, roles, ci_case, dispatch_seq)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		on conflict (issue, repo, head, check_id) do update set state = excluded.state, reason = excluded.reason,
			roles = excluded.roles, ci_case = excluded.ci_case, dispatch_seq = excluded.dispatch_seq
		where check_states.dispatch_seq < excluded.dispatch_seq`,
		state.Issue, state.Repo, state.Head, state.Check, state.State, state.Reason, roles, state.CICase, state.Seq)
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

type heldCheckKey struct{ repo, head, check string }

type HeldCheckStateSeqs struct {
	sets   map[heldCheckKey]int64
	states map[heldCheckKey]int64
}

func (h HeldCheckStateSeqs) Carries(repo, head, check string, seq int64) bool {
	set, ok := h.sets[heldCheckKey{repo: repo, head: head}]
	if !ok || set < seq {
		return false
	}
	if check == "" {
		return true
	}
	state, ok := h.states[heldCheckKey{repo: repo, head: head, check: check}]
	return ok && state >= seq
}

func (s *Postgres) HeldCheckStateSeqs(ctx context.Context, tx pgx.Tx, issue string) (HeldCheckStateSeqs, error) {
	held := HeldCheckStateSeqs{sets: map[heldCheckKey]int64{}, states: map[heldCheckKey]int64{}}
	var key heldCheckKey
	var seq int64
	rows, err := tx.Query(ctx, `select repo, head, dispatch_seq from check_state_sets where issue = $1`, issue)
	if err == nil {
		_, err = pgx.ForEachRow(rows, []any{&key.repo, &key.head, &seq}, func() error {
			held.sets[key] = seq
			return nil
		})
	}
	if err != nil {
		return HeldCheckStateSeqs{}, fmt.Errorf("read the sets of checks %s holds: %w", issue, err)
	}
	rows, err = tx.Query(ctx, `select repo, head, check_id, dispatch_seq from check_states where issue = $1`, issue)
	if err == nil {
		_, err = pgx.ForEachRow(rows, []any{&key.repo, &key.head, &key.check, &seq}, func() error {
			held.states[key] = seq
			return nil
		})
	}
	if err != nil {
		return HeldCheckStateSeqs{}, fmt.Errorf("read the check states %s holds: %w", issue, err)
	}
	return held, nil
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
	rows, err := tx.Query(ctx, `select check_id, state, reason, roles, ci_case, dispatch_seq from check_states
		where issue = $1 and repo = $2 and head = $3`, issue, repo, head)
	if err != nil {
		return HeadStates{}, fmt.Errorf("read the check states of %s at %s of %s: %w", issue, head, repo, err)
	}
	state := HeldCheckState{Issue: issue, Repo: repo, Head: head}
	if _, err := pgx.ForEachRow(rows, []any{&state.Check, &state.State, &state.Reason, &state.Roles, &state.CICase, &state.Seq}, func() error {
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
