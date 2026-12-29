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
// the same transaction, including on an exact retry. It returns any displaced live holder. It
// first takes the name's hold lock (lockSessionHold), so a pane's registration of the name that
// holds the lock commits first, and one that waits for it reads this binding and its hold.
//
// Every registration names holder on the row it writes, so a reservation pass can tell the hold
// this registration took from one another principal took after it (ReserveSessions). It reads
// the row under its row lock and holds that lock to the end of the transaction, so an end of the
// binding (EndActorBinding) either waits for the whole registration or ends the binding before
// this read, which answers ErrActorBindingUnavailable: an end that committed between the read and
// the claim would leave the claim no live binding to refuse it, and the registration would hold
// the name with no expiry under a binding that has ended and answer its caller that binding's id.
//
// It never re-points a holder another registration recorded: a registration of the same grant
// through a replica configured for another account would otherwise take the name for that
// account, so instead the claim below refuses it and the name moves only after the binding ends.
// A row an earlier build registered names no holder, and an empty holder column names no account,
// so it is no warrant to write any account there: an exact retry through a replica configured for
// another account is the same request as the registrar's own, and whichever arrives first would
// take the name for its own account for good. The one account such a row is evidence for is the
// one the name's hold already names, which that row's registration took the name for, so the
// repair names holder only there. A hold another account took before this release, and a name
// whose hold the sweep deleted, leave the row no evidence at all: the claim then refuses the
// registration, and the registrar ends the generation and registers the next one to move the name.
func (s *Store) RegisterActorBinding(ctx context.Context, b ActorBinding, holder string) (ActorBinding, string, error) {
	ctx, err := s.BeginTX(ctx)
	if err != nil {
		return ActorBinding{}, "", fmt.Errorf("register actor binding: %w", err)
	}
	defer s.Rollback(ctx)
	if err := s.lockSessionHold(ctx, b.Session); err != nil {
		return ActorBinding{}, "", fmt.Errorf("register actor binding: %w", err)
	}
	// The live-session index serializes simultaneous registrations, including the first one.
	db := s.db(ctx)
	_, err = db.Exec(ctx, `insert into oauth_actor_bindings (id, session, actor_uid, generation, registrar, owner, thumbprint, person, project_scope, projects, holder)
		select $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11 where not exists (
			select 1 from oauth_actor_bindings where session = $2 and generation >= $4)
		on conflict do nothing`, uuid.New(), b.Session, b.ActorUID, b.Generation, b.Registrar, b.Owner, b.Thumbprint,
		b.Person, b.ProjectScope, b.Projects, holder)
	if err != nil {
		return ActorBinding{}, "", fmt.Errorf("register actor binding: %w", err)
	}
	// Read and compare the row even on a retry. A conflicting write never changes its key or grant.
	stored, err := s.lockedActorBindingForSession(ctx, b.Session)
	if err != nil {
		return ActorBinding{}, "", err
	}
	if stored.ActorUID != b.ActorUID || stored.Generation != b.Generation || stored.Registrar != b.Registrar || stored.Owner != b.Owner ||
		stored.Thumbprint != b.Thumbprint || stored.Person != b.Person || stored.ProjectScope != b.ProjectScope || !slices.Equal(stored.Projects, b.Projects) {
		return ActorBinding{}, "", ErrActorBindingUnavailable
	}
	if _, err := db.Exec(ctx, `update oauth_actor_bindings set holder = $2 where id = $1 and holder is null
		and exists (select 1 from oauth_session_bindings hold where hold.session = $3 and hold.principal = $2)`,
		stored.ID, holder, b.Session); err != nil {
		return ActorBinding{}, "", fmt.Errorf("register actor binding: name the holder of the session name: %w", err)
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

// lockedActorBindingForSession reads the session's live binding under its row lock, which the
// transaction holds to its end, as EndActorBinding's own write of the row takes it.
func (s *Store) lockedActorBindingForSession(ctx context.Context, session string) (ActorBinding, error) {
	return readActorBinding(s.db(ctx).QueryRow(ctx, `select `+actorBindingColumns+`
		from oauth_actor_bindings where session = $1 and ended_at is null for update`, session))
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
// It is one read-committed transaction of its own: after it waits on a mint's lock, its sweep
// must see the token that mint committed, which a snapshot from before the wait does not hold. So
// a ctx already carrying a transaction is refused; no caller passes one.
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
	// An ended row also fences a first registration that has not committed or has not arrived.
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
	// This statement starts after the lock, so it sees tokens a concurrent mint committed.
	if _, err := db.Exec(ctx, `update oauth_access_tokens set active = false where signature in (
		select signature from oauth_actor_access_tokens where binding_id = $1
	)`, id); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
