package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// The broker keeps each answer of Dispatch's person route that it fetches in two rows, which one
// write keeps together (KeepPersonAnswer): the member kind the answer named in person_member_kind,
// so that while Dispatch cannot be asked its member-kind read (projectaccess.Client.MemberKind)
// serves a person last answered a full member as one; and whether Dispatch holds the person in
// person_standing, with the deadline an IAP deployment's Dispatch puts on a not-held answer
// (not_held_until), so that the hold gate (internal/cipher/hold) answers from it: a person last
// answered held stays held, and a restart or a second broker process answers as this one does.
// Each row keeps the latest fact by its own database time: member_kind_as_of for the kind and
// as_of for the hold. The two reads can observe changes in a different order.

const keepMemberKindSQL = `insert into person_member_kind (person, member_kind, as_of) values ($1, nullif($2, ''), $3)
	on conflict (person) do update set member_kind = excluded.member_kind, as_of = excluded.as_of
	where person_member_kind.as_of < excluded.as_of`

const keepPersonStandingSQL = `insert into person_standing (person, held, answered_at, not_held_until) values ($1, $2, $3, $4)
	on conflict (person) do update set held = excluded.held, answered_at = excluded.answered_at, not_held_until = excluded.not_held_until
	where person_standing.answered_at < excluded.answered_at`

// KeepPersonAnswer writes memberKind to person_member_kind by kindAsOf and, where held is not
// nil, the hold and its deadline to person_standing by asOf. Each row keeps its first answer at
// equal times. A missing hold leaves the previous hold in place.
// The transaction rolls back both writes on failure, though either row can already hold a
// later answer. Both tables require person to be a canonical login.
// The result reports whether the kind row changed and the write committed.
func (s *Store) KeepPersonAnswer(ctx context.Context, person, memberKind string, kindAsOf time.Time, held *bool, asOf time.Time, notHeldUntil *time.Time) (bool, error) {
	if held == nil {
		tag, err := s.Pool.Exec(ctx, keepMemberKindSQL, person, memberKind, kindAsOf)
		return err == nil && tag.RowsAffected() != 0, err
	}
	var kindWritten bool
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, keepMemberKindSQL, person, memberKind, kindAsOf)
		if err != nil {
			return err
		}
		kindWritten = tag.RowsAffected() != 0
		_, err = tx.Exec(ctx, keepPersonStandingSQL, person, *held, asOf, notHeldUntil)
		return err
	})
	return err == nil && kindWritten, err
}

// ForgetMemberKind removes only the kept kind, so an older Dispatch's answer cannot
// leave a cached full classification usable during an outage.
func (s *Store) ForgetMemberKind(ctx context.Context, person string) error {
	_, err := s.Pool.Exec(ctx, `delete from person_member_kind where person = $1`, person)
	return err
}

// MemberKind is the member kind Dispatch named for a person and the time its answer rests on.
type MemberKind struct {
	// Kind is Dispatch's member kind, or "" for an answer that named none.
	Kind string
	// AsOf is the database time of the member-kind read (member_kind_as_of).
	AsOf time.Time
}

// KeptMemberKind is the member kind kept for person. found is false when no kind is kept, which is
// no error.
func (s *Store) KeptMemberKind(ctx context.Context, person string) (member MemberKind, found bool, err error) {
	err = s.Pool.QueryRow(ctx, `select coalesce(member_kind, ''), as_of from person_member_kind where person = $1`, person).
		Scan(&member.Kind, &member.AsOf)
	if errors.Is(err, pgx.ErrNoRows) {
		return MemberKind{}, false, nil
	}
	if err != nil {
		return MemberKind{}, false, err
	}
	return member, true, nil
}

// Standing is an answer of whether Dispatch holds a person, as person_standing keeps it.
type Standing struct {
	// Held is whether Dispatch held the person.
	Held bool
	// AsOf is the time the answer rests on (its as_of).
	AsOf time.Time
	// NotHeldUntil is the deadline the answer named (its not_held_until), nil for none.
	NotHeldUntil *time.Time
}

// PersonStanding is the last answer kept for person of whether Dispatch held them. found is false
// when no answer is kept, which is no error.
func (s *Store) PersonStanding(ctx context.Context, person string) (standing Standing, found bool, err error) {
	err = s.Pool.QueryRow(ctx, `select held, answered_at, not_held_until from person_standing where person = $1`, person).
		Scan(&standing.Held, &standing.AsOf, &standing.NotHeldUntil)
	if errors.Is(err, pgx.ErrNoRows) {
		return Standing{}, false, nil
	}
	if err != nil {
		return Standing{}, false, err
	}
	return standing, true, nil
}
