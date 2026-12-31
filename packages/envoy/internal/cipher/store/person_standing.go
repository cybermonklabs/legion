package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
)

const keepMemberKindSQL = `insert into person_member_kind (person, member_kind, as_of) values ($1, nullif($2, ''), $3)
	on conflict (person) do update set member_kind = excluded.member_kind, as_of = excluded.as_of
	where person_member_kind.as_of < excluded.as_of`

const keepPersonStandingSQL = `insert into person_standing (person, held, answered_at, not_held_until) values ($1, $2, $3, $4)
	on conflict (person) do update set held = excluded.held, answered_at = excluded.answered_at, not_held_until = excluded.not_held_until
	where person_standing.answered_at < excluded.answered_at`

func (s *Store) KeepPersonAnswer(ctx context.Context, person, memberKind string, held *bool, asOf time.Time, notHeldUntil *time.Time) error {
	if held == nil {
		_, err := s.Pool.Exec(ctx, keepMemberKindSQL, person, memberKind, asOf)
		return err
	}
	return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, keepMemberKindSQL, person, memberKind, asOf); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, keepPersonStandingSQL, person, *held, asOf, notHeldUntil)
		return err
	})
}

type MemberKind struct {
	Kind string
	AsOf time.Time
}

func (s *Store) KeptMemberKind(ctx context.Context, person string) (member MemberKind, found bool, err error) {
	err = oauthstore.ReadByKey(ctx, s.Pool, `select coalesce(member_kind, ''), as_of from person_member_kind where person = $1`, person,
		&member.Kind, &member.AsOf)
	if errors.Is(err, pgx.ErrNoRows) {
		return MemberKind{}, false, nil
	}
	if err != nil {
		return MemberKind{}, false, err
	}
	return member, true, nil
}

type Standing struct {
	Held         bool
	AsOf         time.Time
	NotHeldUntil *time.Time
}

func (s *Store) PersonStanding(ctx context.Context, person string) (standing Standing, found bool, err error) {
	err = oauthstore.ReadByKey(ctx, s.Pool, `select held, answered_at, not_held_until from person_standing where person = $1`, person,
		&standing.Held, &standing.AsOf, &standing.NotHeldUntil)
	if errors.Is(err, pgx.ErrNoRows) {
		return Standing{}, false, nil
	}
	if err != nil {
		return Standing{}, false, err
	}
	return standing, true, nil
}
