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
	// ActorDeleteUnbound: CreateActor never made the actor. CloseUnboundActorOwner alone writes this reason.
	ActorDeleteUnbound ActorDeleteReason = "unbound"
)

// known answers whether the owner can give r as the reason why it deletes its actor: cleanup or rescued.
func (r ActorDeleteReason) known() bool { return r == ActorDeleteCleanup || r == ActorDeleteRescued }

// ActorOwnerState holds the fields of an actor owner record that ChangeActorOwner can change.
//
// A record is intended deleted exactly when it holds a DeleteReason. EarliestTimerAt is one deadline for the actor:
// the earliest timer deadline over the actor's sessions. The owner resumes the actor 60 to 75 seconds before it, as the
// INFRA-9380 spec (v131, line 241) says: "the owner resumes the actor 60 to 75 seconds before the earliest deadline that
// PID 1 handed it". A deadline of a session that has since ended causes only an early, harmless wake.
//
// Saved, ActorVersion, Worker, Restarts, SnapshotTemplate, RestartOwed, UpdateTarget and TemplateUIDs are what the
// owner records for the actor's recovery and its moves (migration actor_owner_recovery): whether its latest save is
// confirmed, its metadata version from the latest answer to a lifecycle call, the worker of its latest activation as a
// JSON object, its restart records as a JSON array, the template its latest completed save was taken on, the cause of
// a cold restart that a move made owed until an activation starts, the template of an update whose outcome the owner
// does not know yet, and the template UID that a save on each template named, as a JSON object. An empty Worker,
// Restarts or TemplateUIDs is written as an empty object, array or object.
type ActorOwnerState struct {
	Template string

	IntendedState       ActorIntendedState
	TransitionID        string
	TransitionPhase     string
	TransitionStartedAt *time.Time
	EarliestTimerAt     *time.Time
	SuspendedSince      *time.Time
	SuspendedSeconds    int64
	DeleteReason        ActorDeleteReason

	// ActivationUID and Volumes are what the last lifecycle response of the actor said of it: the UID of its
	// current activation, empty once it is SUSPENDED or CRASHED, and the names of its volumes, which Agent Substrate
	// names at the actor's first resume. The owner reads no actor's state from Agent Substrate, so the record holds
	// them.
	ActivationUID string
	Volumes       []string

	// Opens names the agents, by their claim tokens, whose turn admission a quiet suspend closed and that the owner
	// still has to open once the actor runs. ResumeOwed says that a wake came while the record held the actor
	// suspended or in a transition (OweActorResume).
	Opens      []string
	ResumeOwed bool

	Saved            bool
	ActorVersion     int64
	Worker           []byte
	Restarts         []byte
	SnapshotTemplate string
	RestartOwed      string
	UpdateTarget     string
	TemplateUIDs     []byte
}

// ActorOwner is the daemon's record of one Agent Substrate actor that it owns, a row of actor_owners. The daemon
// writes the record before each call to Agent Substrate that changes the actor.
//
// Atespace and Name pick the actor before it exists. UID is empty until CreateActor answers, and then never changes.
// CreateRequestID is the request ID of the create of the actor, a UUID that the reservation writes before the call and
// that never changes: the owner sends the same create, with the same ID, until a response carries the UID.
// Project, Kind and Key name what the actor serves: Key is the issue's key, or the project's key for its controller.
// A record is live until DeletedAt is set, that is, until the actor is recorded gone, or recorded as never made: the
// record is then closed, and nothing changes it. At most one record of an owner is live, so an owner's next actor
// waits until its old actor is recorded gone. A record intended deleted stays so.
type ActorOwner struct {
	Atespace        string
	Name            string
	UID             string
	CreateRequestID string

	Project string
	Kind    ActorOwnerKind
	Key     string

	ActorOwnerState

	DeletedAt *time.Time

	Revision  int64
	CreatedAt time.Time
	UpdatedAt time.Time
}

var ErrNoActorOwner = errors.New("no actor owner record of the project names that actor")

var ErrActorNameTaken = errors.New("another actor owner record holds that actor name in its atespace")

var ErrActorOwnerDeleting = errors.New("the owner's live actor is intended deleted and not yet recorded gone: reserve the next actor after MarkActorDeleted closes that record")

var ErrActorIssueNotInProject = errors.New("the key of an issue's actor names no issue of the project")

var ErrActorControllerKey = errors.New("a controller's actor serves its project, so its key is the project's key")

var ErrActorUIDBound = errors.New("the actor owner record already holds another actor UID")

var ErrActorUIDTaken = errors.New("another actor owner record holds that actor UID")

var ErrActorOwnerChanged = errors.New("the actor owner record changed since it was read")

var ErrActorRevived = errors.New("an actor owner record intended deleted stays intended deleted: reserve a new record for the owner")

var ErrActorDeleteNoReason = errors.New("an actor owner record intended deleted holds the reason for the deletion")

var ErrActorReasonNotDeleted = errors.New("only an actor owner record intended deleted holds a delete reason")

var ErrActorNotIntendedDeleted = errors.New("the actor owner record is not intended deleted: record the deletion with ChangeActorOwner before the call to Agent Substrate")

var ErrActorDeleted = errors.New("the actor owner record is closed: its actor is gone, or was never created")

var ErrActorDeleteReason = errors.New("the actor owner record holds another reason for the actor's deletion")

var ErrUnknownActorDeleteReason = errors.New("the reason for an actor's deletion is neither cleanup nor rescued")

const actorOwnerColumns = `atespace, actor_name, coalesce(actor_uid, ''), coalesce(create_request_id::text, ''), project,
	owner_kind, owner_key, template, intended_state, transition_id, transition_phase, transition_started_at, earliest_timer_at,
	suspended_since, suspended_seconds, delete_reason, activation_uid, volumes, opens, resume_owed, deleted_at, revision, created_at,
	updated_at, saved, actor_version, worker, restarts, snapshot_template, restart_owed, update_target, template_uids`

const (
	liveActorOwner  = `project = $1 and owner_kind = $2 and owner_key = $3 and deleted_at is null`
	namedActorOwner = `project = $1 and atespace = $2 and actor_name = $3`
	actorOwnerOfUID = `project = $1 and actor_uid = $2`
)

const reserveAttempts = 3

func jsonOr(value []byte, empty string) string {
	if len(value) == 0 {
		return empty
	}
	return string(value)
}

func scanActorOwner(row pgx.Row) (ActorOwner, error) {
	var owner ActorOwner
	var kind, state, reason string
	err := row.Scan(&owner.Atespace, &owner.Name, &owner.UID, &owner.CreateRequestID, &owner.Project, &kind, &owner.Key,
		&owner.Template, &state, &owner.TransitionID, &owner.TransitionPhase, &owner.TransitionStartedAt, &owner.EarliestTimerAt,
		&owner.SuspendedSince, &owner.SuspendedSeconds, &reason, &owner.ActivationUID, &owner.Volumes, &owner.Opens, &owner.ResumeOwed,
		&owner.DeletedAt, &owner.Revision, &owner.CreatedAt, &owner.UpdatedAt, &owner.Saved, &owner.ActorVersion, &owner.Worker, &owner.Restarts,
		&owner.SnapshotTemplate, &owner.RestartOwed, &owner.UpdateTarget, &owner.TemplateUIDs)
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

// ReserveActorOwner records an actor before the daemon asks Agent Substrate to create it, so that the name and the
// request ID of the create are the daemon's before the actor exists. It writes no UID: BindActorUID writes it once
// CreateActor answers.
//
// It checks in this order. First the record as given: it needs the atespace, the name, the project, the key and the
// create's request ID, and no UID, no activation, no volumes, no intent to delete and no delete reason; a controller's key that is not its project is refused with
// ErrActorControllerKey. Next, the key of an issue's actor must name an issue of the project in issues, or the call
// is refused with ErrActorIssueNotInProject. The refusal is the same for an issue of another project as for a key that
// no issue has, so it tells nothing of another project. Then the owner's live record comes before the name: where the
// owner has one, the call writes nothing and returns that record and false, whatever name it holds, or refuses with
// ErrActorOwnerDeleting where that record is intended deleted, because the owner's next actor waits until the old
// one is recorded gone. Only where the owner has no live record is a name that another record of the atespace holds
// refused with ErrActorNameTaken. That check reads only whether the name is taken, and nothing of the record that holds
// it, which can be another project's.
//
// Inside a fact, the reservation joins the fact's transaction and commits only with it. Call CreateActor only after
// that commit: an actor made before it can lose its record to a rollback.
func (s *Store) ReserveActorOwner(ctx context.Context, owner ActorOwner) (ActorOwner, bool, error) {
	what := fmt.Sprintf("reserve the actor %s/%s for the %s %s of %s", owner.Atespace, owner.Name, owner.Kind, owner.Key, owner.Project)
	switch {
	case owner.Atespace == "" || owner.Name == "":
		return ActorOwner{}, false, fmt.Errorf("%s: the record needs the actor's atespace and name", what)
	case owner.Project == "" || owner.Key == "":
		return ActorOwner{}, false, fmt.Errorf("%s: the record needs the project and the key of what the actor serves", what)
	case owner.CreateRequestID == "":
		return ActorOwner{}, false, fmt.Errorf("%s: the record needs the request ID that the actor's CreateActor sends", what)
	case owner.ActivationUID != "" || len(owner.Volumes) > 0:
		return ActorOwner{}, false, fmt.Errorf("%s: a reservation comes before CreateActor, so it holds no activation and no volume", what)
	case owner.UID != "":
		return ActorOwner{}, false, fmt.Errorf("%s: a reservation comes before CreateActor, so it holds no UID; BindActorUID writes the UID %s", what, owner.UID)
	case owner.IntendedState == ActorDeleted:
		return ActorOwner{}, false, fmt.Errorf("%s: a reservation is of an actor the owner wants, so it is not intended deleted", what)
	case owner.DeleteReason != "":
		return ActorOwner{}, false, fmt.Errorf("%s: %w: the reservation holds %q", what, ErrActorReasonNotDeleted, owner.DeleteReason)
	case owner.Kind == ActorOwnerController && owner.Key != owner.Project:
		return ActorOwner{}, false, fmt.Errorf("%s: %w", what, ErrActorControllerKey)
	}
	var reserved ActorOwner
	var inserted bool
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		if owner.Kind == ActorOwnerIssue {
			var found bool
			if err := tx.QueryRow(ctx, `select exists (select 1 from issues where key = $1 and project = $2)`, owner.Key, owner.Project).Scan(&found); err != nil {
				return fmt.Errorf("read the issue %s of %s: %w", owner.Key, owner.Project, err)
			}
			if !found {
				return ErrActorIssueNotInProject
			}
		}
		for range reserveAttempts {
			rows, err := tx.Query(ctx, `insert into actor_owners (atespace, actor_name, project, owner_kind, owner_key, template,
					intended_state, transition_id, transition_phase, transition_started_at, earliest_timer_at,
					suspended_since, suspended_seconds, create_request_id)
				values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)
				on conflict do nothing
				returning `+actorOwnerColumns,
				owner.Atespace, owner.Name, owner.Project, string(owner.Kind), owner.Key, owner.Template,
				string(owner.IntendedState), owner.TransitionID, owner.TransitionPhase, owner.TransitionStartedAt,
				owner.EarliestTimerAt, owner.SuspendedSince, owner.SuspendedSeconds, owner.CreateRequestID)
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
			// The name first, and then the owner's live record. A record that holds the name when the first read
			// runs and is the owner's live record is either found by the second read, or closed before it, and then
			// the name is no longer the owner's own. In the other order, another reservation of the owner could take
			// the name between the two reads, and the call would refuse the name of the owner's own live record.
			var taken bool
			if err := tx.QueryRow(ctx, `select exists (select 1 from actor_owners where atespace = $1 and actor_name = $2)`,
				owner.Atespace, owner.Name).Scan(&taken); err != nil {
				return err
			}
			live, ok, err := readActorOwner(ctx, tx, liveActorOwner, owner.Project, string(owner.Kind), owner.Key)
			switch {
			case err != nil:
				return err
			case ok && live.IntendedState == ActorDeleted:
				return fmt.Errorf("%w: the live record is %s/%s", ErrActorOwnerDeleting, live.Atespace, live.Name)
			case ok:
				reserved = live
				return nil
			case taken:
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
		bound, err = scanActorOwner(tx.QueryRow(ctx, `update actor_owners set actor_uid = $4, revision = revision + 1,
				updated_at = clock_timestamp()
			where `+namedActorOwner+`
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

// LiveActorOwner reads the live record of the owner kind and key of project, and false where the owner has none. The
// live record is the one that is not closed. It can be intended deleted, while its actor's deletion is not yet
// confirmed.
func (s *Store) LiveActorOwner(ctx context.Context, project string, kind ActorOwnerKind, key string) (ActorOwner, bool, error) {
	return s.readOneActorOwner(ctx, fmt.Sprintf("read the live actor of the %s %s of %s", kind, key, project),
		liveActorOwner, project, string(kind), key)
}

// ActorOwners reads every record of project whose actor may still exist: every live record, one for each owner at
// most. A record intended deleted whose deletion is not yet confirmed is among them. The records come in the order
// of their owner kind and owner key.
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

// TreeActorOwners reads the live records of project's issue actors whose issue is of tree: the actors a cleanup of the
// tree deletes. A record intended deleted whose deletion is not yet confirmed is among them. The records come in the
// order of their issue keys.
func (s *Store) TreeActorOwners(ctx context.Context, project, tree string) ([]ActorOwner, error) {
	what := fmt.Sprintf("read the issue actors of tree %s of %s", tree, project)
	return ReadOnly(ctx, s.pool, what, func(ctx context.Context, tx pgx.Tx) ([]ActorOwner, error) {
		rows, err := tx.Query(ctx, `select `+actorOwnerColumns+` from actor_owners
			where project = $1 and owner_kind = 'issue' and deleted_at is null
				and owner_key in (select key from issues where project = $1 and tree = $2)
			order by owner_key, created_at, atespace, actor_name`, project, tree)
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
// revision, and returns the record it wrote, at the next revision. change gets the fields that a change can write and
// returns them as the record is to hold them; the actor that the record names, what the actor serves, the deletion
// time, the revision and the times stay as they are. A record at another revision is refused with
// ErrActorOwnerChanged: read it again and decide again. A closed record is refused with ErrActorDeleted.
//
// change runs inside the write's transaction, after the record is locked, and must not call the store. It can run
// more than once: inside a fact that holds tree keys, the write fence refuses the write, and the fact runs again
// under the exclusive barrier, the project's lock, which runs change again. So change must have no side effect: it
// only computes the fields. Its error ends the write. Inside a fact, the change commits only with the fact's
// transaction: make the call to Agent Substrate that the change records only after that commit.
//
// A record is intended deleted exactly when it holds a delete reason, cleanup or rescued. A change to deleted with no
// reason is refused with ErrActorDeleteNoReason, and a reason on a record not intended deleted with
// ErrActorReasonNotDeleted. A change that takes a record intended deleted to another state is refused with
// ErrActorRevived, and one that changes its delete reason with ErrActorDeleteReason. A reason that is neither cleanup
// nor rescued is refused with ErrUnknownActorDeleteReason.
func (s *Store) ChangeActorOwner(ctx context.Context, project, uid string, revision int64,
	change func(ActorOwnerState) (ActorOwnerState, error)) (ActorOwner, error) {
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
		next, err := change(prior.ActorOwnerState)
		if err != nil {
			return err
		}
		switch {
		case prior.IntendedState == ActorDeleted && next.IntendedState != ActorDeleted:
			return fmt.Errorf("%w: the change wants it %s", ErrActorRevived, next.IntendedState)
		case next.DeleteReason != "" && !next.DeleteReason.known():
			return fmt.Errorf("%w: %q", ErrUnknownActorDeleteReason, next.DeleteReason)
		case prior.IntendedState == ActorDeleted && next.DeleteReason != prior.DeleteReason:
			return fmt.Errorf("%w: it holds %q, and the change wants %q", ErrActorDeleteReason, prior.DeleteReason, next.DeleteReason)
		case next.IntendedState == ActorDeleted && next.DeleteReason == "":
			return ErrActorDeleteNoReason
		case next.IntendedState != ActorDeleted && next.DeleteReason != "":
			return fmt.Errorf("%w: the change wants it %s for %q", ErrActorReasonNotDeleted, next.IntendedState, next.DeleteReason)
		}
		volumes, opens := next.Volumes, next.Opens
		if volumes == nil {
			volumes = []string{}
		}
		if opens == nil {
			opens = []string{}
		}
		changed, err = scanActorOwner(tx.QueryRow(ctx, `update actor_owners set template = $3,
				intended_state = $4, transition_id = $5, transition_phase = $6, transition_started_at = $7,
				earliest_timer_at = $8, suspended_since = $9, suspended_seconds = $10, delete_reason = $11,
				activation_uid = $12, volumes = $13, opens = $14, resume_owed = $15, saved = $16, actor_version = $17, worker = $18,
				restarts = $19, snapshot_template = $20, restart_owed = $21, update_target = $22, template_uids = $23,
				revision = revision + 1, updated_at = clock_timestamp()
			where `+actorOwnerOfUID+`
			returning `+actorOwnerColumns,
			project, uid, next.Template, string(next.IntendedState), next.TransitionID, next.TransitionPhase,
			next.TransitionStartedAt, next.EarliestTimerAt, next.SuspendedSince, next.SuspendedSeconds, string(next.DeleteReason),
			next.ActivationUID, volumes, opens, next.ResumeOwed, next.Saved, next.ActorVersion, jsonOr(next.Worker, "{}"), jsonOr(next.Restarts, "[]"),
			next.SnapshotTemplate, next.RestartOwed, next.UpdateTarget, jsonOr(next.TemplateUIDs, "{}")))
		return err
	})
	if err != nil {
		return ActorOwner{}, fmt.Errorf("change the owner record of the actor %s of %s at revision %d: %w", uid, project, revision, err)
	}
	return changed, nil
}

// OweActorResume writes a wake into the live record of the owner, in the wake's transaction tx: when the record holds
// the actor suspended or in a transition, it sets resume_owed and moves the revision on, so that a transition that
// read the record before sees the wake at its next write, and the owner resumes the actor once the transition ends.
// It answers whether it set it. A record that holds the actor running with no transition, and an owner with no live
// record, are not written: the actor runs, and the wake needs no resume.
func (s *Store) OweActorResume(ctx context.Context, tx pgx.Tx, project string, kind ActorOwnerKind, key string) (bool, error) {
	tag, err := tx.Exec(ctx, `update actor_owners set resume_owed = true, revision = revision + 1, updated_at = clock_timestamp()
		where `+liveActorOwner+` and (intended_state = 'suspended' or transition_id <> '')`, project, string(kind), key)
	if err != nil {
		return false, fmt.Errorf("owe the resume of the actor of %s %s of %s: %w", kind, key, project, err)
	}
	return tag.RowsAffected() > 0, nil
}

// MarkActorDeleted closes the record of project that holds the actor UID uid, once Agent Substrate has deleted the
// actor, for the reason that the record holds. The record must be intended deleted already: ChangeActorOwner records
// the deletion and its reason before the call to Agent Substrate. A record not intended deleted is refused with
// ErrActorNotIntendedDeleted, and a UID that no record of project holds with ErrNoActorOwner. The closed record holds
// the deletion time, no transition, no timer and no activation, and the time since SuspendedSince added to SuspendedSeconds; both
// times are read from the database's clock when the record is closed. The owner's next actor can then be reserved.
// Closing it again changes nothing.
func (s *Store) MarkActorDeleted(ctx context.Context, project, uid string) (ActorOwner, error) {
	closed, err := s.closeActorOwner(ctx, false, actorOwnerOfUID, project, uid)
	if err != nil {
		return ActorOwner{}, fmt.Errorf("mark the actor %s of %s deleted: %w", uid, project, err)
	}
	return closed, nil
}

// CloseUnboundActorOwner closes the record of the actor atespace/name of project that never got a UID, because
// CreateActor never created the actor, for the reason unbound, as MarkActorDeleted closes a record. A record that
// holds a UID is refused with ErrActorUIDBound: its actor may exist, so it is closed by MarkActorDeleted once Agent
// Substrate has deleted the actor. So it never writes over the reason cleanup or rescued: only a record that holds a
// UID holds either one (the table's constraint actor_owners_bound). An actor that no record of project names is
// refused with ErrNoActorOwner. Closing it again changes nothing. A NotFound from Agent Substrate alone does not show
// that CreateActor never created the actor, because its insert can still commit after the call ended: the caller must
// know that no create of the actor can still commit, as step 3 of the way back of the actor_owners migration shows.
func (s *Store) CloseUnboundActorOwner(ctx context.Context, project, atespace, name string) (ActorOwner, error) {
	closed, err := s.closeActorOwner(ctx, true, namedActorOwner, project, atespace, name)
	if err != nil {
		return ActorOwner{}, fmt.Errorf("close the record of the actor %s/%s of %s that has no UID: %w", atespace, name, project, err)
	}
	return closed, nil
}

// closeActorOwner closes the record that where picks: for the reason unbound where unbound, else for the reason that
// the record holds.
func (s *Store) closeActorOwner(ctx context.Context, unbound bool, where string, args ...any) (ActorOwner, error) {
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
		case !unbound && owner.IntendedState != ActorDeleted:
			return fmt.Errorf("%w: it is %s", ErrActorNotIntendedDeleted, owner.IntendedState)
		case owner.DeletedAt != nil:
			closed = owner
			return nil
		}
		reason := owner.DeleteReason
		if unbound {
			reason = ActorDeleteUnbound
		}
		// One reading of the clock, not now(), which is the time the transaction began: a close inside a longer
		// transaction records the time of the close, and the deletion time and the suspended time agree.
		var at time.Time
		if err := tx.QueryRow(ctx, `select clock_timestamp()`).Scan(&at); err != nil {
			return fmt.Errorf("read the database's clock: %w", err)
		}
		closed, err = scanActorOwner(tx.QueryRow(ctx, fmt.Sprintf(`update actor_owners set intended_state = 'deleted', delete_reason = $%[1]d,
				deleted_at = $%[2]d, transition_id = '', transition_phase = '', transition_started_at = null, earliest_timer_at = null,
				activation_uid = '', opens = '{}', resume_owed = false,
				suspended_seconds = suspended_seconds + greatest(0, coalesce(extract(epoch from $%[2]d::timestamptz - suspended_since)::bigint, 0)),
				suspended_since = null, revision = revision + 1, updated_at = $%[2]d
			where %[3]s
			returning %[4]s`, len(args)+1, len(args)+2, where, actorOwnerColumns), append(args, string(reason), at)...))
		return err
	})
	return closed, err
}
