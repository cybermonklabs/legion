package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
)

type IssuerSubject struct {
	Issuer  string
	Subject string
}

func (a IssuerSubject) Recorded() bool { return a.Subject != "" }

const personSubjectLockKey = `hashtextextended('person-subject:' || $1, 0)`

func LockPerson(ctx context.Context, tx pgx.Tx, person string) error {
	_, err := tx.Exec(ctx, `select pg_advisory_xact_lock(`+personSubjectLockKey+`)`, person)
	return err
}

// LockPersonShared takes person's sign-in key for share in tx: it waits for every writer that
// holds the key (LockPerson) and keeps any from taking it until tx ends.
func LockPersonShared(ctx context.Context, tx pgx.Tx, person string) error {
	_, err := tx.Exec(ctx, `select pg_advisory_xact_lock_shared(`+personSubjectLockKey+`)`, person)
	return err
}

// TryLockPersonShared is LockPersonShared without the wait: it answers false, holding nothing,
// where a writer holds person's sign-in key.
func TryLockPersonShared(ctx context.Context, tx pgx.Tx, person string) (bool, error) {
	var locked bool
	err := tx.QueryRow(ctx, `select pg_try_advisory_xact_lock_shared(`+personSubjectLockKey+`)`, person).Scan(&locked)
	return locked, err
}

var ErrSubjectReplaced = errors.New("store: another account holds this person's address now")

func LockPersonAs(ctx context.Context, tx pgx.Tx, person string, account IssuerSubject) error {
	if err := LockPerson(ctx, tx, person); err != nil {
		return err
	}
	if !account.Recorded() {
		return nil
	}
	replaced, err := subjectReplaced(ctx, tx, person, account.Issuer, account.Subject)
	if err != nil {
		return err
	}
	if replaced {
		return ErrSubjectReplaced
	}
	return nil
}

// LiveVerifiedSubject returns the one provider subject a person's live verified sign-ins agree on.
func (s *Store) LiveVerifiedSubject(ctx context.Context, person, issuer string) (string, error) {
	var db oauthstore.Querier = s.Pool
	if tx, ok := oauthstore.TxFrom(ctx); ok {
		db = tx
	}
	var subject string
	err := db.QueryRow(ctx, `select case when count(distinct subject) = 1 then min(subject) else '' end
		from person_signins where person = $1 and issuer = $2 and revoked_at is null`, person, issuer).Scan(&subject)
	return subject, err
}

// PersonSubjectReplaced reads whether the provider account has been replaced under this person.
func (s *Store) PersonSubjectReplaced(ctx context.Context, person, issuer, subject string) (bool, error) {
	if tx, ok := oauthstore.TxFrom(ctx); ok {
		return subjectReplaced(ctx, tx, person, issuer, subject)
	}
	return subjectReplaced(ctx, s.Pool, person, issuer, subject)
}

func subjectReplaced(ctx context.Context, db oauthstore.Querier, person, issuer, subject string) (bool, error) {
	var replaced bool
	err := db.QueryRow(ctx, `select exists (select 1 from replaced_person_subjects
		where person = $1 and issuer = $2 and subject = $3)`, person, issuer, subject).Scan(&replaced)
	return replaced, err
}

func SubjectReplacedWithin(ctx context.Context, tx pgx.Tx, person string, window time.Duration) (bool, error) {
	var replaced bool
	err := tx.QueryRow(ctx, `select exists (select 1 from replaced_person_subjects
		where person = $1 and replaced_at > now() - make_interval(secs => $2))`, person, window.Seconds()).Scan(&replaced)
	return replaced, err
}

func SubjectReplacedAfter(ctx context.Context, tx pgx.Tx, person string, generation int64) (bool, error) {
	var replaced bool
	err := tx.QueryRow(ctx, `select exists (select 1 from replaced_person_subjects where person = $1 and session_generation > $2)`,
		person, generation).Scan(&replaced)
	return replaced, err
}

var ErrSubjectIsHolder = errors.New("store: the replaced account and the holder are one account")

const ReplacedSubjectDeleteSetting = "broker.replaced_subject_delete"

const replacedSubjectDeleteMarkSQL = `select set_config($1, jsonb_build_array(pg_current_xact_id()::text, $2::text, $3::text, $4::text)::text, true)`

func RecordReplacedSubjectTx(ctx context.Context, tx pgx.Tx, person, issuer, subject, holder string, sessionGeneration int64) (supersededBy *int64, err error) {
	if subject == holder {
		return nil, ErrSubjectIsHolder
	}
	var latest int64
	err = tx.QueryRow(ctx, `select session_generation from person_replacement_generations where person = $1`, person).Scan(&latest)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return nil, err
	case sessionGeneration < latest:
		return &latest, nil
	}
	if _, err := tx.Exec(ctx, `insert into replaced_person_subjects (person, issuer, subject, session_generation) values ($1, $2, $3, $4)
		on conflict (person, issuer, subject) do update
		set session_generation = greatest(replaced_person_subjects.session_generation, excluded.session_generation)
		where greatest(replaced_person_subjects.session_generation, excluded.session_generation)
			is distinct from replaced_person_subjects.session_generation`, person, issuer, subject, sessionGeneration); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, replacedSubjectDeleteMarkSQL,
		ReplacedSubjectDeleteSetting, person, issuer, holder); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `delete from replaced_person_subjects where person = $1 and issuer = $2 and subject = $3`,
		person, issuer, holder); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `insert into person_replacement_generations (person, session_generation) values ($1, $2)
		on conflict (person) do update set session_generation = excluded.session_generation
		where excluded.session_generation > person_replacement_generations.session_generation`, person, sessionGeneration); err != nil {
		return nil, err
	}
	return nil, nil
}
