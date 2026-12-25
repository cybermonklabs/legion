package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

type SignInStatus struct {
	ClientCheckState       *string
	ClientCheckedAt        *time.Time
	LastSignInAt           *time.Time
	LastFailedSignInAt     *time.Time
	LastFailedSignInReason *string
	LastDecisionAt         *time.Time
}

func (s *Store) SignInStatus(ctx context.Context) (SignInStatus, error) {
	var status SignInStatus
	err := s.Pool.QueryRow(ctx, `select client_check_state, client_checked_at, last_sign_in_at,
		last_failed_sign_in_at, last_failed_sign_in_reason, last_decision_at from signin_status`).
		Scan(&status.ClientCheckState, &status.ClientCheckedAt, &status.LastSignInAt,
			&status.LastFailedSignInAt, &status.LastFailedSignInReason, &status.LastDecisionAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return SignInStatus{}, nil
	}
	if err != nil {
		return SignInStatus{}, err
	}
	return status, nil
}

func (s *Store) RecordClientCheck(ctx context.Context, state string, at time.Time) error {
	_, err := s.Pool.Exec(ctx, `insert into signin_status (only_row, client_check_state, client_checked_at)
		values (true, $1, $2)
		on conflict (only_row) do update set client_check_state = excluded.client_check_state,
			client_checked_at = excluded.client_checked_at`, state, at)
	return err
}

func (s *Store) RecordSignIn(ctx context.Context, at time.Time) error {
	_, err := s.Pool.Exec(ctx, `insert into signin_status (only_row, last_sign_in_at) values (true, $1)
		on conflict (only_row) do update set last_sign_in_at = excluded.last_sign_in_at`, at)
	return err
}

func (s *Store) RecordFailedSignIn(ctx context.Context, reason string, at time.Time) error {
	_, err := s.Pool.Exec(ctx, `insert into signin_status (only_row, last_failed_sign_in_at, last_failed_sign_in_reason)
		values (true, $1, $2)
		on conflict (only_row) do update set last_failed_sign_in_at = excluded.last_failed_sign_in_at,
			last_failed_sign_in_reason = excluded.last_failed_sign_in_reason`, at, reason)
	return err
}

func (s *Store) RecordDecision(ctx context.Context, at time.Time) error {
	_, err := s.Pool.Exec(ctx, `insert into signin_status (only_row, last_decision_at) values (true, $1)
		on conflict (only_row) do update set last_decision_at = excluded.last_decision_at`, at)
	return err
}
