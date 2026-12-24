package oauthstore

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

var ErrActorBindingUnavailable = errors.New("actor binding is absent, ended or conflicts with a registered generation")

// ActorBinding is the registrar's immutable registration of the first key for one generation.
type ActorBinding struct {
	ID, Session, ActorUID        string
	Generation                   int64
	Registrar, Owner, Thumbprint string
	Bootstrapped                 bool
}

const actorBindingColumns = `id::text, session, actor_uid, generation, registrar, owner, thumbprint, bootstrapped`

func readActorBinding(row pgx.Row) (ActorBinding, error) {
	var b ActorBinding
	err := row.Scan(&b.ID, &b.Session, &b.ActorUID, &b.Generation, &b.Registrar, &b.Owner, &b.Thumbprint, &b.Bootstrapped)
	if errors.Is(err, pgx.ErrNoRows) {
		return ActorBinding{}, ErrActorBindingUnavailable
	}
	return b, err
}

// RegisterActorBinding also holds the binding's session name for holder with no expiry, taking it
// from any other identity. It returns the identity whose live claim it took, if any; tokens issued
// to that identity keep their own expiry.
func (s *Store) RegisterActorBinding(ctx context.Context, b ActorBinding, holder string) (ActorBinding, string, error) {
	ctx, err := s.BeginTX(ctx)
	if err != nil {
		return ActorBinding{}, "", fmt.Errorf("register actor binding: %w", err)
	}
	defer s.Rollback(ctx)
	// The live-session index serializes simultaneous registrations, including the first one.
	db := s.db(ctx)
	_, err = db.Exec(ctx, `insert into oauth_actor_bindings (id, session, actor_uid, generation, registrar, owner, thumbprint)
		select $1, $2, $3, $4, $5, $6, $7 where not exists (
			select 1 from oauth_actor_bindings where session = $2 and generation >= $4)
		on conflict do nothing`, uuid.New(), b.Session, b.ActorUID, b.Generation, b.Registrar, b.Owner, b.Thumbprint)
	if err != nil {
		return ActorBinding{}, "", fmt.Errorf("register actor binding: %w", err)
	}
	// Read the committed row even on a retry. A conflicting write never changes its key.
	stored, err := s.ActorBindingForSession(ctx, b.Session)
	if err != nil {
		return ActorBinding{}, "", err
	}
	if stored.ActorUID != b.ActorUID || stored.Generation != b.Generation || stored.Registrar != b.Registrar || stored.Owner != b.Owner || stored.Thumbprint != b.Thumbprint {
		return ActorBinding{}, "", ErrActorBindingUnavailable
	}
	var from string
	err = db.QueryRow(ctx, `select principal from oauth_session_bindings
		where session = $1 and principal <> $2 and expires_at > now() for update`, b.Session, holder).Scan(&from)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return ActorBinding{}, "", fmt.Errorf("register actor binding: read the session name's holder: %w", err)
	}
	if _, err := db.Exec(ctx, `insert into oauth_session_bindings (session, principal, expires_at)
		values ($1, $2, `+heldByConfiguration+`)
		on conflict (session) do update set principal = excluded.principal, expires_at = excluded.expires_at`, b.Session, holder); err != nil {
		return ActorBinding{}, "", fmt.Errorf("register actor binding: hold the session name: %w", err)
	}
	if err := s.Commit(ctx); err != nil {
		return ActorBinding{}, "", fmt.Errorf("register actor binding: %w", err)
	}
	return stored, from, nil
}

// ActorBindingForSession locks the active generation when called in the mint transaction.
func (s *Store) ActorBindingForSession(ctx context.Context, session string) (ActorBinding, error) {
	return readActorBinding(s.db(ctx).QueryRow(ctx, `select `+actorBindingColumns+`
		from oauth_actor_bindings where session = $1 and ended_at is null for update`, session))
}

// TrackActorToken runs in the transaction holding the live binding's row lock.
func (s *Store) TrackActorToken(ctx context.Context, b ActorBinding, signature string) error {
	db := s.db(ctx)
	if !b.Bootstrapped {
		if _, err := db.Exec(ctx, `update oauth_actor_bindings set bootstrapped = true where id = $1`, b.ID); err != nil {
			return fmt.Errorf("record actor bootstrap: %w", err)
		}
	}
	_, err := db.Exec(ctx, `insert into oauth_actor_access_tokens (binding_id, signature) values ($1, $2)`, b.ID, signature)
	return err
}

// EndActorBinding takes the same lock as issuance and turns off the token rows older readers use.
func (s *Store) EndActorBinding(ctx context.Context, b ActorBinding) error {
	ctx, err := s.BeginTX(ctx)
	if err != nil {
		return err
	}
	defer s.Rollback(ctx)
	db := s.db(ctx)
	// An ended row also fences a first registration that has not committed or has not arrived.
	if _, err := db.Exec(ctx, `insert into oauth_actor_bindings (id, session, actor_uid, generation, registrar, owner, thumbprint, ended_at)
		values ($1, $2, $3, $4, $5, $6, '', now()) on conflict (session, generation) do nothing`,
		uuid.New(), b.Session, b.ActorUID, b.Generation, b.Registrar, b.Owner); err != nil {
		return err
	}
	var id string
	err = db.QueryRow(ctx, `update oauth_actor_bindings set ended_at = now() where session = $1 and actor_uid = $2
		and generation = $3 and registrar = $4 and owner = $5 and ended_at is null returning id::text`,
		b.Session, b.ActorUID, b.Generation, b.Registrar, b.Owner).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return s.Commit(ctx)
	}
	if err != nil {
		return err
	}
	// This statement starts after the lock, so it sees tokens a concurrent mint committed.
	if _, err := db.Exec(ctx, `update oauth_access_tokens set active = false where signature in (
		select signature from oauth_actor_access_tokens where binding_id = $1
	)`, id); err != nil {
		return err
	}
	return s.Commit(ctx)
}
