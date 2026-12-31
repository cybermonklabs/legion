package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// ActorOwnerKind is what an Agent Substrate actor that the daemon owns serves: one issue, or the controller of one
// project.
type ActorOwnerKind string

const (
	ActorOwnerIssue      ActorOwnerKind = "issue"
	ActorOwnerController ActorOwnerKind = "controller"
)

// ActorIntendedState is the state that the owner wants its actor in.
type ActorIntendedState string

const (
	ActorRunning   ActorIntendedState = "running"
	ActorSuspended ActorIntendedState = "suspended"
	ActorDeleted   ActorIntendedState = "deleted"
)

// ActorDeleteReason is why the owner deletes its actor.
type ActorDeleteReason string

const (
	// ActorDeleteCleanup: the cleanup of the actor's tree deletes it.
	ActorDeleteCleanup ActorDeleteReason = "cleanup"
	// ActorDeleteRescued: an operator says that the actor's work is rescued.
	ActorDeleteRescued ActorDeleteReason = "rescued"
)

func (r ActorDeleteReason) known() bool { return r == ActorDeleteCleanup || r == ActorDeleteRescued }

// ActorOwner is the daemon's record of one Agent Substrate actor that it owns, a row of actor_owners. The daemon
// writes the record before each call to Agent Substrate that changes the actor.
//
// Atespace and Name pick the actor before it exists. UID is empty until CreateActor answers, and then never changes.
// Project, Kind and Key name what the actor serves: Key is the issue's key, or the project's key for its controller.
// Tree is the root of the issue's tree, and empty for a controller. At most one record of an owner is live, that is,
// not intended deleted, and a record intended deleted stays so. DeletedAt is set once the actor is gone, or was never
// created: the record is then closed, and nothing changes it.
type ActorOwner struct {
	Atespace string
	Name     string
	UID      string

	Project string
	Kind    ActorOwnerKind
	Key     string

	Tree       string
	Template   string
	Repository string

	IntendedState       ActorIntendedState
	TransitionID        string
	TransitionPhase     string
	TransitionStartedAt *time.Time
	EarliestTimerAt     *time.Time
	SuspendedSince      *time.Time
	SuspendedSeconds    int64
	DeleteReason        ActorDeleteReason
	DeletedAt           *time.Time

	Revision  int64
	CreatedAt time.Time
	UpdatedAt time.Time
}

var ErrNoActorOwner = errors.New("no actor owner record of the project names that actor")

var ErrActorNameTaken = errors.New("another actor owner record holds that actor name in its atespace")

var ErrActorUIDBound = errors.New("the actor owner record already holds another actor UID")

var ErrActorUIDTaken = errors.New("another actor owner record holds that actor UID")

var ErrActorOwnerChanged = errors.New("the actor owner record changed since it was read")

var ErrActorOwnerFixed = errors.New("a change of an actor owner record changes neither the actor it names, what the actor serves, its deletion time, nor its revision and times")

var ErrActorRevived = errors.New("an actor owner record intended deleted stays intended deleted: reserve a new record for the owner")

var ErrActorDeleted = errors.New("the actor owner record is closed: its actor is gone, or was never created")

var ErrActorDeleteReason = errors.New("the actor owner record holds another reason for the actor's deletion")

var ErrUnknownActorDeleteReason = errors.New("the reason for an actor's deletion is neither cleanup nor rescued")

const actorOwnerColumns = `atespace, actor_name, coalesce(actor_uid, ''), project, owner_kind, owner_key, tree, template, repository,
	intended_state, transition_id, transition_phase, transition_started_at, earliest_timer_at, suspended_since, suspended_seconds,
	delete_reason, deleted_at, revision, created_at, updated_at`

const (
	liveActorOwner  = `project = $1 and owner_kind = $2 and owner_key = $3 and intended_state <> 'deleted'`
	namedActorOwner = `project = $1 and atespace = $2 and actor_name = $3`
	actorOwnerOfUID = `project = $1 and actor_uid = $2`
)

const reserveAttempts = 3

func scanActorOwner(row pgx.Row) (ActorOwner, error) {
	var owner ActorOwner
	var kind, state, reason string
	err := row.Scan(&owner.Atespace, &owner.Name, &owner.UID, &owner.Project, &kind, &owner.Key, &owner.Tree, &owner.Template,
		&owner.Repository, &state, &owner.TransitionID, &owner.TransitionPhase, &owner.TransitionStartedAt, &owner.EarliestTimerAt,
		&owner.SuspendedSince, &owner.SuspendedSeconds, &reason, &owner.DeletedAt, &owner.Revision, &owner.CreatedAt, &owner.UpdatedAt)
	owner.Kind, owner.IntendedState, owner.DeleteReason = ActorOwnerKind(kind), ActorIntendedState(state), ActorDeleteReason(reason)
	return owner, err
}

func collectActorOwners(rows pgx.Rows) ([]ActorOwner, error) {
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (ActorOwner, error) { return scanActorOwner(row) })
}

func readActorOwner(ctx context.Context, tx pgx.Tx, where string, args ...any) (ActorOwner, bool, error) {
	owner, err := scanActorOwner(tx.QueryRow(ctx, `select `+actorOwnerColumns+` from actor_owners where `+where, args...))
	if errors.Is(err, pgx.ErrNoRows) {
		return ActorOwner{}, false, nil
	}
	return owner, err == nil, err
}

func (s *Store) readOneActorOwner(ctx context.Context, what, where string, args ...any) (ActorOwner, bool, error) {
	found, err := ReadOnly(ctx, s.pool, what, func(ctx context.Context, tx pgx.Tx) (*ActorOwner, error) {
		owner, ok, err := readActorOwner(ctx, tx, where, args...)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", what, err)
		}
		if !ok {
			return nil, nil
		}
		return &owner, nil
	})
	if err != nil || found == nil {
		return ActorOwner{}, false, err
	}
	return *found, true, nil
}

// ReserveActorOwner records an actor before the daemon asks Agent Substrate to create it, so that the name is the
// daemon's before the actor exists. It writes no UID: BindActorUID writes it once CreateActor answers. Where a live
// record of the owner is there already, it writes nothing and returns that record and false. A name that another
// record of the atespace holds is refused with ErrActorNameTaken.
func (s *Store) ReserveActorOwner(ctx context.Context, owner ActorOwner) (ActorOwner, bool, error) {
	what := fmt.Sprintf("reserve the actor %s/%s for the %s %s of %s", owner.Atespace, owner.Name, owner.Kind, owner.Key, owner.Project)
	switch {
	case owner.Atespace == "" || owner.Name == "":
		return ActorOwner{}, false, fmt.Errorf("%s: the record needs the actor's atespace and name", what)
	case owner.Project == "" || owner.Key == "":
		return ActorOwner{}, false, fmt.Errorf("%s: the record needs the project and the key of what the actor serves", what)
	case owner.UID != "":
		return ActorOwner{}, false, fmt.Errorf("%s: a reservation comes before CreateActor, so it holds no UID; BindActorUID writes the UID %s", what, owner.UID)
	case owner.IntendedState == ActorDeleted:
		return ActorOwner{}, false, fmt.Errorf("%s: a reservation is of an actor the owner wants, so it is not intended deleted", what)
	case owner.Kind == ActorOwnerIssue && owner.Tree == "":
		return ActorOwner{}, false, fmt.Errorf("%s: an issue's actor names the root of the issue's tree", what)
	case owner.Kind == ActorOwnerController && owner.Tree != "":
		return ActorOwner{}, false, fmt.Errorf("%s: a controller's actor serves no tree, so it names none, not %s", what, owner.Tree)
	}
	var reserved ActorOwner
	var inserted bool
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		for range reserveAttempts {
			rows, err := tx.Query(ctx, `insert into actor_owners (atespace, actor_name, project, owner_kind, owner_key, tree, template,
					repository, intended_state, transition_id, transition_phase, transition_started_at, earliest_timer_at)
				values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
				on conflict do nothing
				returning `+actorOwnerColumns,
				owner.Atespace, owner.Name, owner.Project, string(owner.Kind), owner.Key, owner.Tree, owner.Template,
				owner.Repository, string(owner.IntendedState), owner.TransitionID, owner.TransitionPhase, owner.TransitionStartedAt,
				owner.EarliestTimerAt)
			if err != nil {
				return err
			}
			written, err := collectActorOwners(rows)
			if err != nil {
				return err
			}
			if len(written) == 1 {
				reserved, inserted = written[0], true
				return nil
			}
			live, ok, err := readActorOwner(ctx, tx, liveActorOwner, owner.Project, string(owner.Kind), owner.Key)
			if err != nil {
				return err
			}
			if ok {
				reserved = live
				return nil
			}
			_, taken, err := readActorOwner(ctx, tx, `atespace = $1 and actor_name = $2`, owner.Atespace, owner.Name)
			if err != nil {
				return err
			}
			if taken {
				return ErrActorNameTaken
			}
		}
		return fmt.Errorf("each of %d inserts met a record that was gone when the reservation read it", reserveAttempts)
	})
	if err != nil {
		return ActorOwner{}, false, fmt.Errorf("%s: %w", what, err)
	}
	return reserved, inserted, nil
}

// BindActorUID writes the UID that CreateActor gave the actor atespace/name of project to its record. The UID is
// written once: the same UID again changes nothing, and another UID is refused with ErrActorUIDBound. A UID that
// another record holds is refused with ErrActorUIDTaken, and a closed record with ErrActorDeleted.
func (s *Store) BindActorUID(ctx context.Context, project, atespace, name, uid string) (ActorOwner, error) {
	if uid == "" {
		return ActorOwner{}, fmt.Errorf("bind a UID to the actor %s/%s of %s: the UID is empty", atespace, name, project)
	}
	var bound ActorOwner
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		owner, ok, err := readActorOwner(ctx, tx, namedActorOwner+` for update`, project, atespace, name)
		switch {
		case err != nil:
			return err
		case !ok:
			return ErrNoActorOwner
		case owner.DeletedAt != nil:
			return ErrActorDeleted
		case owner.UID == uid:
			bound = owner
			return nil
		case owner.UID != "":
			return fmt.Errorf("%w: %s", ErrActorUIDBound, owner.UID)
		}
		bound, err = scanActorOwner(tx.QueryRow(ctx, `update actor_owners set actor_uid = $4, revision = revision + 1, updated_at = now()
			where `+namedActorOwner+` and actor_uid is null
			returning `+actorOwnerColumns, project, atespace, name, uid))
		if pgErr := (*pgconn.PgError)(nil); errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "actor_owners_actor_uid_key" {
			return ErrActorUIDTaken
		}
		return err
	})
	if err != nil {
		return ActorOwner{}, fmt.Errorf("bind the UID %s to the actor %s/%s of %s: %w", uid, atespace, name, project, err)
	}
	return bound, nil
}

// ActorOwnerByUID reads the record of project that holds the actor UID uid, and false where none does.
func (s *Store) ActorOwnerByUID(ctx context.Context, project, uid string) (ActorOwner, bool, error) {
	return s.readOneActorOwner(ctx, fmt.Sprintf("read the owner record of the actor %s of %s", uid, project), actorOwnerOfUID, project, uid)
}

// LiveActorOwner reads the live record of the actor that serves the owner kind and key of project, and false where
// the owner has none.
func (s *Store) LiveActorOwner(ctx context.Context, project string, kind ActorOwnerKind, key string) (ActorOwner, bool, error) {
	return s.readOneActorOwner(ctx, fmt.Sprintf("read the live actor of the %s %s of %s", kind, key, project),
		liveActorOwner, project, string(kind), key)
}

// ActorOwners reads every record of project whose actor may still exist: every record but the closed ones. A record
// intended deleted whose deletion is not yet confirmed is among them. The records come in the order of their owner
// kind, owner key and creation.
func (s *Store) ActorOwners(ctx context.Context, project string) ([]ActorOwner, error) {
	what := "read the actor owner records of " + project
	return ReadOnly(ctx, s.pool, what, func(ctx context.Context, tx pgx.Tx) ([]ActorOwner, error) {
		rows, err := tx.Query(ctx, `select `+actorOwnerColumns+` from actor_owners where project = $1 and deleted_at is null
			order by owner_kind, owner_key, created_at, atespace, actor_name`, project)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", what, err)
		}
		owners, err := collectActorOwners(rows)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", what, err)
		}
		return owners, nil
	})
}

// ChangeActorOwner applies change to the record of project that holds the actor UID uid, where the record is still at
// revision, and returns the record it wrote, at the next revision. A record at another revision is refused with
// ErrActorOwnerChanged: read it again and decide again. A closed record is refused with ErrActorDeleted.
//
// change runs on a copy of the record inside the write's transaction, and must not call the store. Its error ends
// the write. It may change every field but the actor that the record names (Atespace, Name, UID), what the actor
// serves (Project, Kind, Key), DeletedAt, which a close alone writes, and Revision, CreatedAt and UpdatedAt: a change
// of one of those is refused with ErrActorOwnerFixed. A change that takes a record intended deleted to another state
// is refused with ErrActorRevived, and one that changes the delete reason of a record intended deleted with
// ErrActorDeleteReason. A delete reason that is not empty, cleanup or rescued is refused with
// ErrUnknownActorDeleteReason.
func (s *Store) ChangeActorOwner(ctx context.Context, project, uid string, revision int64, change func(*ActorOwner) error) (ActorOwner, error) {
	var changed ActorOwner
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		prior, ok, err := readActorOwner(ctx, tx, actorOwnerOfUID+` for update`, project, uid)
		switch {
		case err != nil:
			return err
		case !ok:
			return ErrNoActorOwner
		case prior.DeletedAt != nil:
			return ErrActorDeleted
		case prior.Revision != revision:
			return fmt.Errorf("%w: it is at revision %d", ErrActorOwnerChanged, prior.Revision)
		}
		next := prior
		if err := change(&next); err != nil {
			return err
		}
		switch {
		case !actorOwnerFixedFieldsEqual(prior, next):
			return ErrActorOwnerFixed
		case prior.IntendedState == ActorDeleted && next.IntendedState != ActorDeleted:
			return fmt.Errorf("%w: the change wants it %s", ErrActorRevived, next.IntendedState)
		case next.DeleteReason != "" && !next.DeleteReason.known():
			return fmt.Errorf("%w: %q", ErrUnknownActorDeleteReason, next.DeleteReason)
		case prior.IntendedState == ActorDeleted && next.DeleteReason != prior.DeleteReason:
			return fmt.Errorf("%w: it holds %q, and the change wants %q", ErrActorDeleteReason, prior.DeleteReason, next.DeleteReason)
		}
		changed, err = scanActorOwner(tx.QueryRow(ctx, `update actor_owners set tree = $4, template = $5, repository = $6,
				intended_state = $7, transition_id = $8, transition_phase = $9, transition_started_at = $10,
				earliest_timer_at = $11, suspended_since = $12, suspended_seconds = $13, delete_reason = $14,
				revision = revision + 1, updated_at = now()
			where `+actorOwnerOfUID+` and revision = $3
			returning `+actorOwnerColumns,
			project, uid, revision, next.Tree, next.Template, next.Repository, string(next.IntendedState), next.TransitionID,
			next.TransitionPhase, next.TransitionStartedAt, next.EarliestTimerAt, next.SuspendedSince, next.SuspendedSeconds,
			string(next.DeleteReason)))
		return err
	})
	if err != nil {
		return ActorOwner{}, fmt.Errorf("change the owner record of the actor %s of %s at revision %d: %w", uid, project, revision, err)
	}
	return changed, nil
}

func actorOwnerFixedFieldsEqual(prior, next ActorOwner) bool {
	sameTime := func(a, b *time.Time) bool { return a == nil && b == nil || a != nil && b != nil && a.Equal(*b) }
	return prior.Atespace == next.Atespace && prior.Name == next.Name && prior.UID == next.UID &&
		prior.Project == next.Project && prior.Kind == next.Kind && prior.Key == next.Key &&
		sameTime(prior.DeletedAt, next.DeletedAt) && prior.Revision == next.Revision &&
		prior.CreatedAt.Equal(next.CreatedAt) && prior.UpdatedAt.Equal(next.UpdatedAt)
}

// MarkActorDeleted closes the record of project that holds the actor UID uid, once Agent Substrate has deleted the
// actor, for reason. The record becomes intended deleted, with reason, the deletion time, no transition and no timer,
// and the time since SuspendedSince added to SuspendedSeconds. ActorOwners and LiveActorOwner then no longer read it,
// so its owner may have a new actor. Closing it again for the same reason changes nothing. A record that holds
// another reason is refused with ErrActorDeleteReason, and a reason that is neither cleanup nor rescued with
// ErrUnknownActorDeleteReason.
func (s *Store) MarkActorDeleted(ctx context.Context, project, uid string, reason ActorDeleteReason) (ActorOwner, error) {
	closed, err := s.closeActorOwner(ctx, reason, false, actorOwnerOfUID, project, uid)
	if err != nil {
		return ActorOwner{}, fmt.Errorf("mark the actor %s of %s deleted for %s: %w", uid, project, reason, err)
	}
	return closed, nil
}

// CloseUnboundActorOwner closes the record of the actor atespace/name of project that never got a UID, because
// CreateActor never created the actor, for reason, as MarkActorDeleted closes a record. A record that holds a UID is
// refused with ErrActorUIDBound: its actor may exist, so it is closed by MarkActorDeleted once Agent Substrate has
// deleted the actor.
func (s *Store) CloseUnboundActorOwner(ctx context.Context, project, atespace, name string, reason ActorDeleteReason) (ActorOwner, error) {
	closed, err := s.closeActorOwner(ctx, reason, true, namedActorOwner, project, atespace, name)
	if err != nil {
		return ActorOwner{}, fmt.Errorf("close the record of the actor %s/%s of %s that has no UID for %s: %w", atespace, name, project, reason, err)
	}
	return closed, nil
}

func (s *Store) closeActorOwner(ctx context.Context, reason ActorDeleteReason, unbound bool, where string, args ...any) (ActorOwner, error) {
	if !reason.known() {
		return ActorOwner{}, fmt.Errorf("%w: %q", ErrUnknownActorDeleteReason, reason)
	}
	guard := ""
	if unbound {
		guard = ` and actor_uid is null`
	}
	var closed ActorOwner
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		owner, ok, err := readActorOwner(ctx, tx, where+` for update`, args...)
		switch {
		case err != nil:
			return err
		case !ok:
			return ErrNoActorOwner
		case unbound && owner.UID != "":
			return fmt.Errorf("%w: %s", ErrActorUIDBound, owner.UID)
		case owner.DeleteReason != "" && owner.DeleteReason != reason:
			return fmt.Errorf("%w: %s", ErrActorDeleteReason, owner.DeleteReason)
		case owner.DeletedAt != nil:
			closed = owner
			return nil
		}
		closed, err = scanActorOwner(tx.QueryRow(ctx, fmt.Sprintf(`update actor_owners set intended_state = 'deleted', delete_reason = $%d,
				deleted_at = now(), transition_id = '', transition_phase = '', transition_started_at = null, earliest_timer_at = null,
				suspended_seconds = suspended_seconds + greatest(0, coalesce(extract(epoch from now() - suspended_since)::bigint, 0)),
				suspended_since = null, revision = revision + 1, updated_at = now()
			where %s%s
			returning %s`, len(args)+1, where, guard, actorOwnerColumns), append(args, string(reason))...))
		return err
	})
	return closed, err
}
