package oauthstore

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

var ErrActorBindingUnavailable = errors.New("actor binding is absent, ended or conflicts with a registered generation")

// ActorBinding is one grant: the registrar's immutable registration of the first key for one
// generation, and the person, project scope and projects it granted that key.
type ActorBinding struct {
	ID, Session, ActorUID        string
	Generation                   int64
	Registrar, Owner, Thumbprint string
	Person, ProjectScope         string
	Projects                     []string
	Bootstrapped                 bool
}

const actorBindingColumns = `id::text, session, actor_uid, generation, registrar, owner, thumbprint, person, project_scope, projects, bootstrapped`

func readActorBinding(row pgx.Row) (ActorBinding, error) {
	var b ActorBinding
	err := row.Scan(&b.ID, &b.Session, &b.ActorUID, &b.Generation, &b.Registrar, &b.Owner, &b.Thumbprint,
		&b.Person, &b.ProjectScope, &b.Projects, &b.Bootstrapped)
	if errors.Is(err, pgx.ErrNoRows) {
		return ActorBinding{}, ErrActorBindingUnavailable
	}
	return b, err
}

// RegisterActorBinding stores the registrar's grant and takes the session name for holder in
// the same transaction, including on an exact retry. Every call, a retry whose insert wrote nothing
// among them, then reads the session's live binding and compares it with b: when there is none, or
// it differs in actor, generation, registrar, owner, thumbprint, person, project scope or projects,
// the call is refused ErrActorBindingUnavailable and takes no name. The live-session index
// serializes simultaneous registrations, the first one included. It returns the stored binding and
// any displaced live holder.
func (s *Store) RegisterActorBinding(ctx context.Context, b ActorBinding, holder string) (ActorBinding, string, error) {
	ctx, err := s.BeginTX(ctx)
	if err != nil {
		return ActorBinding{}, "", fmt.Errorf("register actor binding: %w", err)
	}
	defer s.Rollback(ctx)
	db := s.db(ctx)
	_, err = db.Exec(ctx, `insert into oauth_actor_bindings (id, session, actor_uid, generation, registrar, owner, thumbprint, person, project_scope, projects)
		select $1, $2, $3, $4, $5, $6, $7, $8, $9, $10 where not exists (
			select 1 from oauth_actor_bindings where session = $2 and generation >= $4)
		on conflict do nothing`, uuid.New(), b.Session, b.ActorUID, b.Generation, b.Registrar, b.Owner, b.Thumbprint,
		b.Person, b.ProjectScope, b.Projects)
	if err != nil {
		return ActorBinding{}, "", fmt.Errorf("register actor binding: %w", err)
	}
	stored, err := s.ActorBindingForSession(ctx, b.Session)
	if err != nil {
		return ActorBinding{}, "", err
	}
	if stored.ActorUID != b.ActorUID || stored.Generation != b.Generation || stored.Registrar != b.Registrar || stored.Owner != b.Owner ||
		stored.Thumbprint != b.Thumbprint || stored.Person != b.Person || stored.ProjectScope != b.ProjectScope || !slices.Equal(stored.Projects, b.Projects) {
		return ActorBinding{}, "", ErrActorBindingUnavailable
	}
	take, err := s.bindSession(ctx, ExchangeClaim{Session: b.Session, Principal: holder, Fixed: true})
	if err != nil {
		return ActorBinding{}, "", fmt.Errorf("register actor binding: hold the session name: %w", err)
	}
	if err := s.Commit(ctx); err != nil {
		return ActorBinding{}, "", fmt.Errorf("register actor binding: %w", err)
	}
	return stored, take.From, nil
}

// ActorBindingForSession reads the session's live binding and takes no lock.
func (s *Store) ActorBindingForSession(ctx context.Context, session string) (ActorBinding, error) {
	return readActorBinding(s.db(ctx).QueryRow(ctx, `select `+actorBindingColumns+`
		from oauth_actor_bindings where session = $1 and ended_at is null`, session))
}

// CountLiveActorBindings counts bindings that still match the pilot or hold an active access token.
// A zero pilot counts only issued tokens. The configured person and project do not replace a binding's grant.
func (s *Store) CountLiveActorBindings(ctx context.Context, person string, pilot ActorBinding) (int, error) {
	var count int
	err := s.db(ctx).QueryRow(ctx, `
		select count(*)
		from oauth_actor_bindings b
		where b.person = $1 and b.ended_at is null and b.thumbprint <> ''
			and (($2 <> '' and b.session = $2 and b.actor_uid = $3 and b.registrar = $4 and b.owner = $5)
				or exists (
					select 1 from oauth_actor_access_tokens issued
					join oauth_access_tokens token on token.signature = issued.signature
					where issued.binding_id = b.id and token.active and token.expires_at > clock_timestamp()
				))`,
		person, pilot.Session, pilot.ActorUID, pilot.Registrar, pilot.Owner).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("count live actor bindings: %w", err)
	}
	return count, nil
}

// LiveActorBinding reads the live binding id names and takes no lock.
func (s *Store) LiveActorBinding(ctx context.Context, id string) (ActorBinding, error) {
	return s.liveActorBinding(ctx, id, "")
}

// LockActorBinding locks the live binding id names, in the mint transaction, as EndActorBinding
// does, so an end either waits for the mint and then turns its token off, or ends the binding
// before the mint reads it.
func (s *Store) LockActorBinding(ctx context.Context, id string) (ActorBinding, error) {
	return s.liveActorBinding(ctx, id, " for update")
}

func (s *Store) liveActorBinding(ctx context.Context, id, lock string) (ActorBinding, error) {
	parsed, err := uuid.Parse(id)
	if err != nil {
		return ActorBinding{}, ErrActorBindingUnavailable
	}
	return readActorBinding(s.db(ctx).QueryRow(ctx, `select `+actorBindingColumns+`
		from oauth_actor_bindings where id = $1 and ended_at is null`+lock, parsed))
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
// It first stores an ended row of the binding's generation where none is stored: an ended row also
// fences a first registration that has not committed or has not arrived. It is one read-committed
// transaction of its own: after it waits on a mint's lock, its sweep is a statement that starts
// after the wait, and must see the token that mint committed, which a snapshot from before the
// wait does not hold. So a ctx already carrying a transaction is refused; no caller passes one.
func (s *Store) EndActorBinding(ctx context.Context, b ActorBinding) error {
	if _, joined := TxFrom(ctx); joined {
		return errors.New("end the actor binding: the end opens a read-committed transaction of its own, and the context already carries one")
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return fmt.Errorf("end the actor binding: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	db := tx
	if _, err := db.Exec(ctx, `insert into oauth_actor_bindings (id, session, actor_uid, generation, registrar, owner, thumbprint, person, project_scope, projects, ended_at)
		values ($1, $2, $3, $4, $5, $6, '', '', '', '{}', now()) on conflict (session, generation) do nothing`,
		uuid.New(), b.Session, b.ActorUID, b.Generation, b.Registrar, b.Owner); err != nil {
		return err
	}
	var id string
	err = db.QueryRow(ctx, `update oauth_actor_bindings set ended_at = now() where session = $1 and actor_uid = $2
		and generation = $3 and registrar = $4 and owner = $5 and ended_at is null returning id::text`,
		b.Session, b.ActorUID, b.Generation, b.Registrar, b.Owner).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return tx.Commit(ctx)
	}
	if err != nil {
		return err
	}
	if _, err := db.Exec(ctx, EndTokensSQL(`signature in (
		select signature from oauth_actor_access_tokens where binding_id = $1
	)`), id); err != nil {
		return err
	}
	if err := writeEndedRight(ctx, db, "binding", id, "binding_ended"); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
