package oauthstore

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

var ErrSessionHeld = errors.New("oauthstore: another identity holds this session name")

type SessionHeldError struct {
	Session, Holder string
	Fixed           bool
	DeclaredFrom    string
}

func (e *SessionHeldError) Error() string {
	return ErrSessionHeld.Error() + ": " + e.Session
}

func (e *SessionHeldError) Unwrap() error { return ErrSessionHeld }

const SessionRetention = 90 * 24 * time.Hour

const heldByConfiguration = "'infinity'::timestamptz"

func (s *Store) BindSession(ctx context.Context, session, principal string, fixed bool, expires time.Time) (string, error) {
	take, err := s.BindExchangeSession(ctx, ExchangeClaim{Session: session, Principal: principal, Fixed: fixed, Expires: expires})
	return take.From, err
}

type ExchangeClaim struct {
	Session, Principal string
	Fixed              bool
	Expires            time.Time
	Registrar          string
	Actor              string
	Key, KeyHolder     string
	// MoveFrom is the one legacy account a verified person's pod may take Session from.
	MoveFrom string
}

func (s *Store) SessionHolder(ctx context.Context, session string) (string, error) {
	var principal string
	err := s.db(ctx).QueryRow(ctx, `select principal from oauth_session_bindings where session = $1`, session).Scan(&principal)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read the holder of the session name: %w", err)
	}
	return principal, nil
}

type SessionHandover struct {
	Session, From, To, Registrar string
}

type SessionTake struct {
	From       string
	HandedOver bool
	Moved      bool
	Holder     string
	Enrollment string
}

func (s *Store) BindExchangeSession(ctx context.Context, claim ExchangeClaim) (SessionTake, error) {
	ctx, err := s.BeginTX(ctx)
	if err != nil {
		return SessionTake{}, fmt.Errorf("bind session name: %w", err)
	}
	defer s.Rollback(ctx)
	take, err := s.bindSession(ctx, claim)
	if err != nil {
		return SessionTake{}, err
	}
	if err := s.Commit(ctx); err != nil {
		return SessionTake{}, fmt.Errorf("bind session name: %w", err)
	}
	return take, nil
}

func (s *Store) bindSession(ctx context.Context, claim ExchangeClaim) (SessionTake, error) {
	session, principal, fixed := claim.Session, claim.Principal, claim.Fixed
	db, until := s.db(ctx), claim.Expires.Add(SessionRetention)
	reservedFor, reserved := s.Reserved[session]
	// A reserved name can still have an ordinary row if an earlier claim blocked reservation.
	if claim.MoveFrom != "" && reserved && reservedFor != principal {
		return SessionTake{}, &SessionHeldError{Session: session, Holder: reservedFor, Fixed: true}
	}
	handover, listed := s.sessionHandovers[session]
	declared := listed && claim.Registrar != "" && !fixed && handover.To == principal && handover.Registrar == claim.Registrar
	from := ""
	if declared {
		from = handover.From
	} else if !fixed {
		from = claim.MoveFrom
	}
	var holder string
	var live, held bool
	for {
		err := db.QueryRow(ctx, `select principal, expires_at > now(), expires_at = `+heldByConfiguration+` from oauth_session_bindings where session = $1 for update`,
			session).Scan(&holder, &live, &held)
		if err == nil {
			break
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return SessionTake{}, fmt.Errorf("bind session name: %w", err)
		}
		inserted, err := db.Exec(ctx, `insert into oauth_session_bindings (session, principal, expires_at)
			values ($1, $2, case when $4 then `+heldByConfiguration+` else $3 end)
			on conflict (session) do nothing`, session, principal, until, fixed)
		if err != nil {
			return SessionTake{}, fmt.Errorf("bind session name: %w", err)
		}
		if inserted.RowsAffected() == 1 {
			return SessionTake{}, nil
		}
	}
	if claim.Actor != "" && !fixed && holder == claim.Actor && holder != principal && live && !held && !reserved {
		if _, err := db.Exec(ctx, `update oauth_session_bindings set expires_at = greatest(expires_at, $2) where session = $1`, session, until); err != nil {
			return SessionTake{}, fmt.Errorf("bind session name: %w", err)
		}
		return SessionTake{}, nil
	}
	if claim.Key != "" && holder == claim.KeyHolder && holder != principal && !fixed && !reserved {
		enrollment, err := s.HolderEnrollment(ctx, session, holder, claim.Key)
		if err != nil {
			return SessionTake{}, err
		}
		if enrollment != "" {
			extended, err := db.Exec(ctx, `update oauth_session_bindings set expires_at = greatest(expires_at, $2)
				where session = $1 and expires_at <> `+heldByConfiguration, session, until)
			if err != nil {
				return SessionTake{}, fmt.Errorf("bind session name: %w", err)
			}
			if extended.RowsAffected() == 1 {
				return SessionTake{Holder: holder, Enrollment: enrollment}, nil
			}
		}
	}
	updated, err := db.Exec(ctx, `update oauth_session_bindings set principal = $2,
			expires_at = case when $4 then `+heldByConfiguration+` when principal = $2 then greatest(expires_at, $3) else $3 end
		where session = $1 and ($4 or principal = $2 or expires_at <= now()
			or ((principal = any($5::text[]) or ($7 <> '' and principal = $7)) and expires_at <> `+heldByConfiguration+` and not $6))`,
		session, principal, until, fixed, s.PairedWith(principal), reserved, from)
	if err != nil {
		return SessionTake{}, fmt.Errorf("bind session name: %w", err)
	}
	if updated.RowsAffected() == 0 {
		refused := &SessionHeldError{Session: session, Holder: holder, Fixed: held || reserved}
		if declared && holder != handover.From {
			refused.DeclaredFrom = handover.From
		}
		return SessionTake{}, refused
	}
	if live && holder != principal {
		return SessionTake{From: holder, HandedOver: declared && holder == from, Moved: !declared && from != "" && from == holder}, nil
	}
	return SessionTake{}, nil
}

func (s *Store) AdmittingHolder(ctx context.Context, session string) (string, error) {
	if _, reserved := s.Reserved[session]; reserved {
		return "", nil
	}
	var holder string
	err := s.db(ctx).QueryRow(ctx, `select principal from oauth_session_bindings
		where session = $1 and expires_at > now() and expires_at <> `+heldByConfiguration, session).Scan(&holder)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read the holder of a session name: %w", err)
	}
	return holder, nil
}

func (s *Store) HolderEnrollment(ctx context.Context, session, holder, thumbprint string) (string, error) {
	if thumbprint == "" {
		return "", nil
	}
	var enrollment string
	err := s.db(ctx).QueryRow(ctx, `select id::text from enrollments
		where kind = 'session' and session_id = $1 and carry_principal = $2 and thumbprint = $3
			and revoked_at is null and enrollment_lease_live(lease_expires_at)
		order by created_at desc, id limit 1`, session, holder, thumbprint).Scan(&enrollment)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("bind session name: read the holder's enrollment of the name: %w", err)
	}
	return enrollment, nil
}

func (s *Store) SetSessionHandovers(handovers []SessionHandover) {
	declared := make(map[string]SessionHandover, len(handovers))
	for _, handover := range handovers {
		declared[handover.Session] = handover
	}
	s.sessionHandovers = declared
}

func (s *Store) SetSessionPairs(pairs [][2]string) {
	paired := make(map[string][]string, 2*len(pairs))
	for _, pair := range pairs {
		paired[pair[0]] = append(paired[pair[0]], pair[1])
		paired[pair[1]] = append(paired[pair[1]], pair[0])
	}
	s.sessionPairs = paired
}

func (s *Store) PairedWith(principal string) []string {
	return s.sessionPairs[principal]
}

func (s *Store) ReserveSessions(ctx context.Context, reserved map[string]string) (map[string]string, error) {
	sessions, principals := make([]string, 0, len(reserved)), make([]string, 0, len(reserved))
	for session, principal := range reserved {
		sessions, principals = append(sessions, session), append(principals, principal)
	}
	rows, err := s.db(ctx).Query(ctx, `with released as (
			update oauth_session_bindings set expires_at = $3
			where expires_at = `+heldByConfiguration+` and session <> all($1)
		), held as (
			insert into oauth_session_bindings (session, principal, expires_at)
			select session, principal, `+heldByConfiguration+` from unnest($1::text[], $2::text[]) as r (session, principal)
			on conflict (session) do update set principal = excluded.principal, expires_at = excluded.expires_at
			where oauth_session_bindings.principal = excluded.principal or oauth_session_bindings.expires_at <= now()
			returning session
		)
		select session, principal from oauth_session_bindings
		where session = any($1) and session not in (select session from held)`,
		sessions, principals, time.Now().Add(SessionRetention))
	if err != nil {
		return nil, fmt.Errorf("reserve the session names the configuration fixes: %w", err)
	}
	defer rows.Close()
	left := map[string]string{}
	for rows.Next() {
		var session, holder string
		if err := rows.Scan(&session, &holder); err != nil {
			return nil, fmt.Errorf("reserve the session names the configuration fixes: %w", err)
		}
		left[session] = holder
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reserve the session names the configuration fixes: %w", err)
	}
	return left, nil
}
