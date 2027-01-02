package actors

import (
	"context"
	"errors"
	"time"
)

// OwnerKind is what an actor serves: one issue, or its project's controller.
type OwnerKind string

const (
	OwnerIssue      OwnerKind = "issue"
	OwnerController OwnerKind = "controller"
)

// DeleteReason is why the daemon deletes an actor.
type DeleteReason string

const (
	// DeleteCleanup: the cleanup of the actor's tree deletes it.
	DeleteCleanup DeleteReason = "cleanup"
	// DeleteRescued: an operator says that the actor's work is rescued.
	DeleteRescued DeleteReason = "rescued"
)

// Owner is the daemon's record of one actor it owns, in the daemon's project. RequestID is the
// request ID of the actor's create, which the record holds before the create is sent: the owner
// sends the same create, with that ID, until a response carries the UID, which stays empty until
// then. Activation, Volumes and WorkerPool are what the lifecycle responses said of the actor (see
// Answer). The owner reads them from its record, never from Agent Substrate. DeleteReason is set
// once the daemon means to delete the actor; the record then stays so. Revision changes with each
// write.
type Owner struct {
	Atespace  string
	Name      string
	UID       string
	RequestID string

	Kind     OwnerKind
	Key      string
	Template string

	Activation string
	Volumes    []string
	WorkerPool string

	DeleteReason DeleteReason
	Revision     int64
	CreatedAt    time.Time
}

// Deleting says whether the daemon means to delete the owner's actor.
func (o Owner) Deleting() bool { return o.DeleteReason != "" }

// Answer is what the record holds of an actor from Agent Substrate's lifecycle responses: the UID
// of its activation, empty once it is suspended or crashed; the names of its volumes, which Agent
// Substrate names at the actor's first resume and keeps until its delete; and the WorkerPool of the
// last worker it ran on, whose worker class places a rescue pod.
type Answer struct {
	Activation string
	Volumes    []string
	WorkerPool string
}

// Owners is the daemon's store of its owner records, in its one project. Only live records are
// read: a record is closed once its actor is recorded gone, and nothing changes it after that.
//
// Reserve records a new actor, with the request ID of its create, before CreateActor: it returns
// the owner's live record and false where the owner has one, whatever name it holds, and is
// ErrOwnerDeleting where that record is intended deleted. An issue owner's key must name an issue
// of the project (ErrIssueNotInProject), and a name another record of the atespace holds is
// ErrNameTaken. Bind writes the UID that CreateActor gave the named actor, once: ErrUIDBound for
// another UID on the record, ErrUIDTaken for a UID on another record, ErrOwnerClosed for a closed
// record. ByUID and Live read one record; List reads every live record, and Tree the live issue
// records of the issues of one tree. MarkDeleting records, at revision, that the daemon deletes the
// actor for reason (ErrOwnerChanged for another revision, ErrDeleteReason for another reason
// already recorded), and MarkDeleted closes the record, for the reason its MarkDeleting recorded,
// once Agent Substrate has deleted the actor. RecordActor writes, at revision, what the record is
// to hold of the actor's lifecycle responses (ErrOwnerChanged for another revision). CloseUnbound closes a record that holds no UID, whose name holds no actor (ErrUIDBound
// for a record with a UID).
type Owners interface {
	Reserve(ctx context.Context, owner Owner) (Owner, bool, error)
	Bind(ctx context.Context, atespace, name, uid string) (Owner, error)
	ByUID(ctx context.Context, uid string) (Owner, bool, error)
	Live(ctx context.Context, kind OwnerKind, key string) (Owner, bool, error)
	List(ctx context.Context) ([]Owner, error)
	Tree(ctx context.Context, tree string) ([]Owner, error)
	MarkDeleting(ctx context.Context, uid string, revision int64, reason DeleteReason) (Owner, error)
	MarkDeleted(ctx context.Context, uid string, reason DeleteReason) (Owner, error)
	RecordActor(ctx context.Context, uid string, revision int64, answer Answer) (Owner, error)
	CloseUnbound(ctx context.Context, atespace, name string) (Owner, error)
}

// The refusals of Owners, which a store adapter maps its own errors onto.
var (
	ErrNoOwner           = errors.New("no actor owner record names that actor")
	ErrNameTaken         = errors.New("another actor owner record holds that actor name in its atespace")
	ErrOwnerDeleting     = errors.New("the owner's live actor is intended deleted and not yet recorded gone")
	ErrIssueNotInProject = errors.New("the key of an issue's actor names no issue of the project")
	ErrUIDBound          = errors.New("the actor owner record already holds another actor UID")
	ErrUIDTaken          = errors.New("another actor owner record holds that actor UID")
	ErrOwnerChanged      = errors.New("the actor owner record changed since it was read")
	ErrOwnerClosed       = errors.New("the actor owner record is closed: its actor is gone, or was never created")
	ErrDeleteReason      = errors.New("the actor owner record holds another reason for the actor's deletion")
	ErrNotDeleting       = errors.New("the actor owner record is not intended deleted, so it cannot be closed as deleted")
)
