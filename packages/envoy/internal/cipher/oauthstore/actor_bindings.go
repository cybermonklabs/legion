package oauthstore

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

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
	BootstrapRoute               string
	// Credential policy is selected by the broker's authenticated registration path.
	CredentialKind, CredentialPerson string
	CredentialProjects               []string
	ExpiresAt                        *time.Time
	Role                             string
	LauncherGeneration               int64
}

const actorBindingColumns = `id::text, session, actor_uid, generation, registrar, owner, thumbprint, bootstrapped,
	bootstrap_route, credential_kind, credential_person, credential_projects, expires_at, role, launcher_generation`

func readActorBinding(row pgx.Row) (ActorBinding, error) {
	var b ActorBinding
	err := row.Scan(&b.ID, &b.Session, &b.ActorUID, &b.Generation, &b.Registrar, &b.Owner, &b.Thumbprint, &b.Bootstrapped,
		&b.BootstrapRoute, &b.CredentialKind, &b.CredentialPerson, &b.CredentialProjects, &b.ExpiresAt, &b.Role, &b.LauncherGeneration)
	if errors.Is(err, pgx.ErrNoRows) {
		return ActorBinding{}, ErrActorBindingUnavailable
	}
	return b, err
}

func (s *Store) RegisterActorBinding(ctx context.Context, b ActorBinding) (ActorBinding, error) {
	ctx, err := s.BeginTX(ctx)
	if err != nil {
		return ActorBinding{}, err
	}
	defer s.Rollback(ctx)
	if err := s.lockActorLauncher(ctx, b); err != nil {
		return ActorBinding{}, err
	}
	db := s.db(ctx)
	_, err = db.Exec(ctx, `insert into oauth_actor_bindings
		(id, session, actor_uid, generation, registrar, owner, thumbprint, credential_kind, credential_person, credential_projects, expires_at, role, launcher_generation)
		select $1, $2, $3, $4, $5, $6, $7, $8, $9, coalesce($10, '{}'::text[]), $11, $12, $13 where not exists (
			select 1 from oauth_actor_bindings where session = $2 and generation >= $4)
		on conflict do nothing`, uuid.New(), b.Session, b.ActorUID, b.Generation, b.Registrar, b.Owner, b.Thumbprint,
		b.CredentialKind, b.CredentialPerson, b.CredentialProjects, b.ExpiresAt, b.Role, b.LauncherGeneration)
	if err != nil {
		return ActorBinding{}, fmt.Errorf("register actor binding: %w", err)
	}
	// Read the committed row even on a retry. A conflicting write never changes its key.
	stored, err := s.ActorBindingForSession(ctx, b.Session)
	if err != nil {
		return ActorBinding{}, err
	}
	if stored.ActorUID == b.ActorUID && stored.Generation == b.Generation && stored.Registrar == b.Registrar && stored.Owner == b.Owner &&
		stored.Thumbprint == b.Thumbprint && stored.CredentialKind == b.CredentialKind &&
		stored.CredentialPerson == b.CredentialPerson && slices.Equal(stored.CredentialProjects, b.CredentialProjects) &&
		stored.Role == b.Role && stored.LauncherGeneration == b.LauncherGeneration {
		if err := s.Commit(ctx); err != nil {
			return ActorBinding{}, err
		}
		return stored, nil
	}
	return ActorBinding{}, ErrActorBindingUnavailable
}

// A role's mint, registration and cascading end take the parent before the child.
func (s *Store) lockActorLauncher(ctx context.Context, role ActorBinding) error {
	if role.CredentialKind != "role" {
		return nil
	}
	var found bool
	err := s.db(ctx).QueryRow(ctx, `select true from oauth_actor_bindings where
		owner = $1 and actor_uid = $2 and registrar = $3 and generation = $4
		and credential_kind = 'launcher' and bootstrapped and ended_at is null
		and (expires_at is null or expires_at > now()) for update`,
		role.Owner, role.ActorUID, role.Registrar, role.LauncherGeneration).Scan(&found)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrActorBindingUnavailable
	}
	return err
}

// ActorBindingForSession locks the active generation when called in the mint transaction.
func (s *Store) ActorBindingForSession(ctx context.Context, session string) (ActorBinding, error) {
	return readActorBinding(s.db(ctx).QueryRow(ctx, `select `+actorBindingColumns+`
		from oauth_actor_bindings where session = $1 and ended_at is null for update`, session))
}

// ActorBindingForProof locks the active binding of the verified UID and registered key.
func (s *Store) ActorBindingForProof(ctx context.Context, uid, thumbprint string) (ActorBinding, error) {
	return readActorBinding(s.db(ctx).QueryRow(ctx, `select `+actorBindingColumns+`
		from oauth_actor_bindings where actor_uid = $1 and thumbprint = $2 and ended_at is null for update`, uid, thumbprint))
}

// ActorBindingForRenewal locks the generation selected by its ID and leaves proof checking to the caller.
func (s *Store) ActorBindingForRenewal(ctx context.Context, id string) (ActorBinding, error) {
	key, err := uuid.Parse(id)
	if err != nil {
		return ActorBinding{}, ErrActorBindingUnavailable
	}
	query := `select ` + actorBindingColumns + ` from oauth_actor_bindings where id = $1 and ended_at is null`
	b, err := readActorBinding(s.db(ctx).QueryRow(ctx, query, key))
	if err != nil {
		return ActorBinding{}, err
	}
	if err := s.lockActorLauncher(ctx, b); err != nil {
		return ActorBinding{}, err
	}
	return readActorBinding(s.db(ctx).QueryRow(ctx, query+` for update`, key))
}

// TrackActorToken runs in the transaction holding the live binding's row lock.
func (s *Store) TrackActorToken(ctx context.Context, b ActorBinding, signature, route string) error {
	db := s.db(ctx)
	if !b.Bootstrapped {
		if _, err := db.Exec(ctx, `update oauth_actor_bindings set bootstrapped = true, bootstrap_route = $2 where id = $1`, b.ID, route); err != nil {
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
	if _, err := db.Exec(ctx, `insert into oauth_actor_bindings
		(id, session, actor_uid, generation, registrar, owner, thumbprint, ended_at, credential_kind, credential_projects, role, launcher_generation)
		values ($1, $2, $3, $4, $5, $6, '', now(), $7, coalesce($8, '{}'::text[]), $9, $10) on conflict do nothing`,
		uuid.New(), b.Session, b.ActorUID, b.Generation, b.Registrar, b.Owner, b.CredentialKind, b.CredentialProjects,
		b.Role, b.LauncherGeneration); err != nil {
		return err
	}
	var id uuid.UUID
	err = db.QueryRow(ctx, `select id from oauth_actor_bindings where session = $1 and actor_uid = $2
		and generation = $3 and registrar = $4 and owner = $5 and credential_kind = $6
		and role = $7 and launcher_generation = $8 for update`, b.Session, b.ActorUID, b.Generation, b.Registrar, b.Owner,
		b.CredentialKind, b.Role, b.LauncherGeneration).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return s.Commit(ctx)
	}
	if err != nil {
		return err
	}
	rows, err := db.Query(ctx, `update oauth_actor_bindings set ended_at = now()
		where ended_at is null and (id = $1 or ($2 = 'launcher' and credential_kind = 'role'
			and owner = $3 and actor_uid = $4 and launcher_generation = $5 and registrar = $6))
		returning id`, id, b.CredentialKind, b.Owner, b.ActorUID, b.Generation, b.Registrar)
	if err != nil {
		return err
	}
	ended, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return err
	}
	if len(ended) > 0 {
		// This statement sees tokens committed before the row locks above.
		if _, err := db.Exec(ctx, `update oauth_access_tokens set active = false where signature in (
			select signature from oauth_actor_access_tokens where binding_id = any($1)
		)`, ended); err != nil {
			return err
		}
	}
	return s.Commit(ctx)
}
