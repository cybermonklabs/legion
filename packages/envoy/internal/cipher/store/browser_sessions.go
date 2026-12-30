package store

import (
	"context"
	"crypto/sha256"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

var ErrBrowserSessionEnded = errors.New("store: the approval-page session has ended")

type BrowserSessionRef struct {
	Hash  [sha256.Size]byte
	Login string
}

type BrowserSignIn struct {
	Hash     [sha256.Size]byte
	Login    string
	Account  IssuerSubject
	Expires  time.Time
	Previous *[sha256.Size]byte
}

func (s *Store) CreateBrowserSession(ctx context.Context, in BrowserSignIn) error {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := LockPersonAs(ctx, tx, in.Login, in.Account); err != nil {
		return err
	}
	if in.Previous != nil {
		if _, err := tx.Exec(ctx, `delete from browser_sessions where secret_hash = $1`, in.Previous[:]); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `insert into browser_sessions (secret_hash, login, issuer, subject, expires_at)
		values ($1, $2, $3, $4, $5)`, in.Hash[:], in.Login, in.Account.Issuer, in.Account.Subject, in.Expires); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Store) BrowserSession(ctx context.Context, hash [sha256.Size]byte, now time.Time) (login string, err error) {
	err = s.Pool.QueryRow(ctx, `select login from browser_sessions where secret_hash = $1 and expires_at > $2`,
		hash[:], now).Scan(&login)
	return login, err
}

func (s *Store) DeleteBrowserSession(ctx context.Context, hash [sha256.Size]byte) error {
	_, err := s.Pool.Exec(ctx, `delete from browser_sessions where secret_hash = $1`, hash[:])
	return err
}

func (s *Store) DeleteExpiredBrowserSessions(ctx context.Context, now time.Time) (int64, error) {
	tag, err := s.Pool.Exec(ctx, `delete from browser_sessions where expires_at <= $1`, now)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

func (s *Store) DeleteBrowserSessionsForLogin(ctx context.Context, login string) (int64, error) {
	tag, err := s.Pool.Exec(ctx, `delete from browser_sessions where login = $1`, login)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

func DeleteSubjectBrowserSessionsTx(ctx context.Context, tx pgx.Tx, person string, account IssuerSubject) (int, error) {
	tag, err := tx.Exec(ctx, `delete from browser_sessions
		where login = $1 and (subject is null or (issuer, subject) = ($2, $3))`, person, account.Issuer, account.Subject)
	if err != nil {
		return 0, err
	}
	return int(tag.RowsAffected()), nil
}

// DeleteAllBrowserSessionsTx signs every browser out in tx.
func DeleteAllBrowserSessionsTx(ctx context.Context, tx pgx.Tx) (int, error) {
	tag, err := tx.Exec(ctx, `delete from browser_sessions`)
	return int(tag.RowsAffected()), err
}

func HoldBrowserSessionTx(ctx context.Context, tx pgx.Tx, session BrowserSessionRef, now time.Time) error {
	if err := LockPerson(ctx, tx, session.Login); err != nil {
		return err
	}
	var live bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from browser_sessions
		where secret_hash = $1 and login = $2 and expires_at > $3)`, session.Hash[:], session.Login, now).Scan(&live); err != nil {
		return err
	}
	if !live {
		return ErrBrowserSessionEnded
	}
	return nil
}
