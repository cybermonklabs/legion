package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/accesscount"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
)

// keepMemberKindSQL lets only a kind that says the person is no restricted member take a restricted away.
const keepMemberKindSQL = `insert into person_member_kind (person, member_kind, as_of) values ($1, nullif($2, ''), $3)
	on conflict (person) do update set as_of = excluded.as_of, member_kind = case
		when person_member_kind.member_kind = 'restricted' and excluded.member_kind in ('full', 'none') is not true then 'restricted'
		else excluded.member_kind end
	where person_member_kind.as_of < excluded.as_of`

const keepPersonStandingSQL = `insert into person_standing (person, held, answered_at, not_held_until) values ($1, $2, $3, $4)
	on conflict (person) do update set held = excluded.held, answered_at = excluded.answered_at, not_held_until = excluded.not_held_until
	where person_standing.answered_at < excluded.answered_at`

// AccessCounts are the counts of names at this moment (accesscount.Read).
func (s *Store) AccessCounts(ctx context.Context, names []accesscount.Name) (accesscount.Counts, error) {
	return accesscount.Read(ctx, s.Pool, names...)
}

// KeepPersonAnswer keeps the independently dated member kind and hold from a Dispatch answer.
// It keeps what the answer allows only while the person's count still matches count.
// Where it leaves a part out, it returns accesscount.ErrMoved after committing the rest.
func (s *Store) KeepPersonAnswer(ctx context.Context, person, memberKind string, kindAsOf time.Time, held *bool, asOf time.Time, notHeldUntil *time.Time, count int64) (bool, error) {
	var overtaken, kindWritten bool
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		name := accesscount.Person(person)
		now, err := accesscount.Share(ctx, tx, []accesscount.Name{name})
		if err != nil {
			return err
		}
		moved := now[name] != count
		if moved && memberKind != "restricted" {
			overtaken = true
		} else {
			tag, err := tx.Exec(ctx, keepMemberKindSQL, person, memberKind, kindAsOf)
			if err != nil {
				return err
			}
			kindWritten = tag.RowsAffected() != 0
		}
		if held == nil {
			return nil
		}
		if moved && !*held {
			overtaken = true
			return nil
		}
		_, err = tx.Exec(ctx, keepPersonStandingSQL, person, *held, asOf, notHeldUntil)
		return err
	})
	if err == nil && overtaken {
		return kindWritten, accesscount.ErrMoved
	}
	return err == nil && kindWritten, err
}

// ForgetMemberKind clears the kept kind when the current answer has no date.
// A kept restriction waits for a dated answer that clears it. The person's count must still match.
func (s *Store) ForgetMemberKind(ctx context.Context, person string, count int64) error {
	return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		name := accesscount.Person(person)
		now, err := accesscount.Share(ctx, tx, []accesscount.Name{name})
		if err != nil {
			return err
		}
		if now[name] != count {
			return accesscount.ErrMoved
		}
		_, err = tx.Exec(ctx, `delete from person_member_kind where person = $1 and member_kind is distinct from 'restricted'`, person)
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
