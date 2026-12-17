package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// owner identifies the issue, unlinked artifact, or project that owns collaboration.
type owner struct {
	IssueKey   *string
	ArtifactID *string
	ProjectKey *string
}

func issueOwner(key string) owner {
	return owner{IssueKey: new(key)}
}

func documentOwner(artifactID string) owner {
	return owner{ArtifactID: new(artifactID)}
}

func projectOwner(key string) owner {
	return owner{ProjectKey: new(key)}
}

func ownerOf(issueKey, artifactID *string) owner {
	return owner{IssueKey: issueKey, ArtifactID: artifactID}
}

func (o owner) storeOwner() store.Owner {
	if locked := store.OwnerOf(o.IssueKey, o.ArtifactID); locked != nil {
		return *locked
	}
	if o.ProjectKey != nil {
		return store.ProjectOwner(*o.ProjectKey)
	}
	return store.Owner{}
}

func (o owner) hold() store.HoldStep {
	if locked := o.storeOwner(); locked.Kind != "" {
		return store.HoldOwners(locked)
	}
	return store.HoldOwners()
}

func holdIssueOwners(keys ...string) store.HoldStep {
	owners := make([]store.Owner, len(keys))
	for index, key := range keys {
		owners[index] = store.IssueOwner(key)
	}
	return store.HoldOwners(owners...)
}

func (o owner) holdShared() store.HoldStep {
	return store.HoldOwnersShared(o.storeOwner())
}

func (o owner) event(eventType string, actor model.Actor, payload any) model.Event {
	return model.Event{
		IssueKey: o.IssueKey, ArtifactID: o.ArtifactID, ProjectKey: o.ProjectKey,
		Type: eventType, Actor: actor, Payload: payload,
	}
}

func ownerForArtifact(artifact model.Artifact) owner {
	if artifact.IssueKey != nil {
		return issueOwner(*artifact.IssueKey)
	}
	return documentOwner(artifact.ID)
}

// deletedDocument is how a route that names a project document by its {id} answers a document its
// delete marked (documentOwnerFromRequest): a read of what hangs on the document - its asks,
// comments and events - answers it as it answers a live one, and a write on the document, or a
// read of its subscribers, refuses it 410 ARTIFACT_DELETED (artifactDeletedError), before the
// refusal of an issue's document, so an issue's deleted document is refused for its delete
// first.
type deletedDocument bool

const (
	readsDeleted   deletedDocument = false
	refusesDeleted deletedDocument = true
)

// documentOwnerFromRequest is the project document the path's {id} names and the owner its asks,
// comments, events and subscribers hang from, a deleted document answered as deleted says: an
// issue's document is 400 ARTIFACT_LINKED, since what hangs on it is the issue's, and a file of an
// agent's conversation 400 ARTIFACT_AGENT_OWNED.
func (s *server) documentOwnerFromRequest(ctx context.Context, q queryer, r *http.Request, deleted deletedDocument) (model.Artifact, owner, error) {
	artifact, err := s.loadArtifact(ctx, q, r.PathValue("id"))
	if err == nil && deleted == refusesDeleted {
		err = artifactDeletedError(artifact)
	}
	if err != nil {
		return model.Artifact{}, owner{}, err
	}
	if err := refuseNoProjectDocument(r, artifact); err != nil {
		return model.Artifact{}, owner{}, err
	}
	return artifact, documentOwner(artifact.ID), nil
}

// refuseNoProjectDocument answers the refusal of an artifact that is no project document, and nil
// for one that is: an issue's document is 400 ARTIFACT_LINKED naming its issue, and a file of an
// agent's conversation 400 ARTIFACT_AGENT_OWNED naming its session. documentOwnerFromRequest asks it
// of the artifact it loads, and the subscriber lists and removals of the artifact they read
// (pathDocument). Each of those reads answers a document hidden from its caller as one that does not
// exist (withinSeenDocument), so an issue's key reaches no caller there that does not see the
// issue's project.
func refuseNoProjectDocument(r *http.Request, artifact model.Artifact) error {
	if artifact.IssueKey != nil {
		return errorf(
			apicode.ArtifactLinked,
			"artifact belongs to issue %s; use %s/issues/%s/...",
			*artifact.IssueKey,
			versionPrefix(requestAPIVersion(r)),
			*artifact.IssueKey,
		)
	}
	if artifact.SessionID != nil {
		return errorf(
			apicode.ArtifactAgentOwned,
			"artifact belongs to agent %s's conversation, which holds files and images only: it has no comments, asks, events or subscribers, which belong to an issue's or a project's documents",
			*artifact.SessionID,
		)
	}
	return nil
}

// loadProject reads the project row, every column model.Project carries but the open-ask count,
// which only the project list reads, and the rank revision, which a project event's append stamps
// as it stores the event (events.Broker.QueueAppend) and which a read at a cut, where this runs
// too, could read only outside the shadows. A project.updated event carries what this answers, so
// its payload is the whole row a reader of the project list sees, and a stored list of gated steps
// is read without the retired `decisions` step here as the list reads it (scanListedProject). An
// unknown key is 404 PROJECT_NOT_FOUND (errProjectNotFound).
func (s *server) loadProject(ctx context.Context, q queryer, key string) (model.Project, error) {
	var project model.Project
	if err := q.QueryRow(ctx, `
		select p.key, p.name, p.gated_steps, p.default_repo, p.proven_sessions, p.created_at,
			`+deliveryrank.SettingColumn+`
		from projects p`+deliveryrank.SettingJoin+`
		where p.key = $1
	`, key).Scan(
		&project.Key,
		&project.Name,
		&project.GatedSteps,
		&project.DefaultRepo,
		&project.ProvenSessions,
		&project.CreatedAt,
		&project.RankOrder,
	); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return model.Project{}, errorf(apicode.ProjectNotFound, "project not found")
		}
		return model.Project{}, err
	}
	// A stored list may hold the retired `decisions` step until the decisions step rewrites it,
	// and the database's check still admits it.
	// kept for one release: check-narrowings
	project.GatedSteps = gatedStepsWithout(project.GatedSteps)
	return project, nil
}

// errProjectNotFound is the 404 PROJECT_NOT_FOUND of a project key that no project holds, which
// the project routes answer (loadProject). The going POST answers it too, to a caller whose
// credential names one project, for a private project that the credential does not name
// (createGoingRequest), so the two answers are one.
func errProjectNotFound() error {
	return errorf(apicode.ProjectNotFound, "project not found")
}

// requireOpenOwner locks the owner before its collaboration rows are changed, refusing a closed
// issue and a deleted project document.
func (s *server) requireOpenOwner(ctx context.Context, tx pgx.Tx, owner owner) error {
	_, err := s.requireOpenOwnerStatus(ctx, tx, owner)
	return err
}

// requireOpenOwnerStatus also returns the lifecycle status for an issue owner.
// Project documents have no issue status and return nil. It takes the owner's lock first and
// reads the owner in the next statement, never in the same one: a statement's snapshot is taken
// before it waits, so a read combined with the lock would miss a close or a delete committed while
// it waited (store.LockOwner), and the write it guards would land on a closed issue or a deleted
// document. The two go in one round trip (store.LockOwnerAndRead).
func (s *server) requireOpenOwnerStatus(ctx context.Context, tx pgx.Tx, owner owner) (*string, error) {
	return s.lockOwnerForWrite(ctx, tx, owner, refusedWhenClosed)
}

// lockOwnerForWrite locks the owner, refuses a deleted project document 410 ARTIFACT_DELETED,
// and refuses a closed issue when write says so. Every writer of an issue's or project
// document's own rows - asks, comments, versions, reviews - calls this (through
// requireOpenOwnerStatus or lockCommentOwner) so a delete that committed before the lock is
// refused under it; a change to an existing comment that writes no document text (resolve,
// reopen, edit, delete, delivery) calls ownerStatus with readsDeleted itself (lockOwnerOfComment)
// and refuses the document only when an action writes it (accept, reject).
func (s *server) lockOwnerForWrite(
	ctx context.Context, tx pgx.Tx, owner owner, write closedWrite,
) (*string, error) {
	status, open, err := ownerStatus(ctx, owner, lockedOwnerRead(tx), refusesDeleted)
	if err != nil {
		return nil, err
	}
	if err := refuseClosed(open, write); err != nil {
		return nil, err
	}
	return status, nil
}

func ownerInvalid() error {
	return errorf(apicode.OwnerInvalid, "owner requires exactly one issue or artifact")
}

// ownerRead makes the read an owner check decides on: the statement, the arguments it takes and
// the destinations its one row is scanned into, for the owner named. The check that guards a
// write takes that owner's lock ahead of it (lockedOwnerRead); the one that only spares work
// takes no lock (pooledOwnerRead).
type ownerRead func(ctx context.Context, owner store.Owner, sql string, args []any, dest ...any) error

// lockedOwnerRead reads under the owner's lock in tx: the lock first and the read in the next
// statement, never in the same one, the two in one round trip (store.LockOwnerAndRead).
func lockedOwnerRead(tx pgx.Tx) ownerRead {
	return func(ctx context.Context, owner store.Owner, sql string, args []any, dest ...any) error {
		return store.LockOwnerAndRead(ctx, tx, owner, sql, args, dest...)
	}
}

// pooledOwnerRead reads through q and takes no lock: the pool, for a check made before any
// transaction opens, so a write on a busy owner waits for that lock once rather than twice, or a
// hold's connection once the hold has the owner's lock (removalRoomHold).
func pooledOwnerRead(q store.Queryer) ownerRead {
	return func(ctx context.Context, _ store.Owner, sql string, args []any, dest ...any) error {
		return q.QueryRow(ctx, sql, args...).Scan(dest...)
	}
}

// ownerStatus is the refusal table an owner gets, spelled once for both the check that decides
// and the one that only spares work: an owner naming neither an issue nor a document, a document
// that does not exist, or, when deleted is refusesDeleted, a project document its delete marked
// (410 ARTIFACT_DELETED, artifactDeletedError). It answers an issue owner's status and whether
// that issue is open - a project document is always open - and leaves refusing a closed issue to
// each write that does. The check that decides reads under the owner's lock (lockedOwnerRead),
// the one made before any transaction opens reads through the pool (pooledOwnerRead); the two
// differ in read alone, so both refuse exactly the same.
func ownerStatus(ctx context.Context, owner owner, read ownerRead, deleted deletedDocument) (*string, bool, error) {
	if (owner.IssueKey == nil) == (owner.ArtifactID == nil) {
		return nil, false, ownerInvalid()
	}
	if owner.IssueKey != nil {
		status, open, err := issueStatus(ctx, *owner.IssueKey, read)
		if err != nil {
			return nil, false, err
		}
		return &status, open, nil
	}
	var slug, name string
	var deletedAt *time.Time
	var deletedBy []byte
	if err := refuseMissingArtifact(read(ctx, store.ArtifactOwner(*owner.ArtifactID), unlinkedArtifactRead,
		[]any{*owner.ArtifactID}, &slug, &name, &deletedAt, &deletedBy)); err != nil {
		return nil, false, err
	}
	if deleted == refusesDeleted {
		at, by, err := model.DeletedPostMark(deletedAt, deletedBy)
		if err != nil {
			return nil, false, fmt.Errorf("decode deleted mark of artifact %s: %w", *owner.ArtifactID, err)
		}
		if refusal := artifactDeletedError(model.Artifact{Slug: slug, Name: name, DeletedAt: at, DeletedBy: by}); refusal != nil {
			return nil, false, refusal
		}
	}
	return nil, true, nil
}

// unlinkedArtifactRead reads the row and the deleted mark of a document no issue owns, the mark
// its row of artifact_deletions holds.
const unlinkedArtifactRead = `select a.slug, a.name, d.deleted_at, d.deleted_by
	from artifacts a left join artifact_deletions d on d.artifact_id = a.id where a.id = $1 and a.issue_key is null`

// refuseMissingArtifact is the refusal of unlinkedArtifactRead's answer err: a document that does
// not exist is ARTIFACT_NOT_FOUND, any other failure err itself.
func refuseMissingArtifact(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return errorf(apicode.ArtifactNotFound, "artifact not found")
	}
	return err
}

// refuseOwnerBeforeResolving answers, from the pool and locking nothing, the refusal the locked
// owner check will make (lockCommentOwner, requireOpenOwnerStatus). A comment that mentions
// anyone resolves every mention against the Envoy listener before its transaction opens, and an
// owner that does not exist - or, for a write a closed issue refuses, is already closed, or a
// project document that is deleted - refuses the write whatever the listener says, so a request
// that cannot be written costs no listener call at all; an upload to an issue is refused so
// before its body is spooled (refuseUploadToAClosedIssue). The locked check still decides; this
// one only spares the work, and takes no lock of its own so a write on a busy owner waits for
// that lock once rather than twice.
func (s *server) refuseOwnerBeforeResolving(ctx context.Context, owner owner, write closedWrite) error {
	if s.deps.Store == nil || s.deps.Store.Pool == nil {
		return errorf(apicode.DatabaseUnavailable, "database unavailable")
	}
	_, open, err := ownerStatus(ctx, owner, pooledOwnerRead(s.deps.Store.Pool), refusesDeleted)
	if err != nil {
		return err
	}
	return refuseClosed(open, write)
}

// These rows never move between owners. Resolving the owner on the pool before beginning puts the
// owner's wait outside the write's transaction; each write keeps its own read under the owner
// lock as its existence and permission check. An id that is no uuid, or that no row holds, takes
// no hold, and that check refuses it where it always has.
func (s *server) beginCommentHolding(ctx context.Context, id string) (pgx.Tx, error) {
	return s.beginOwnerReadHolding(ctx, `select issue_key, artifact_id::text from comments where id = $1`, id)
}

// beginCommentDeleteHolding is beginCommentHolding for the delete of the comment, which deletes
// its windows and so runs their vector trigger: last, it holds them (refs.OwnerWindowsHold).
func (s *server) beginCommentDeleteHolding(ctx context.Context, id string) (pgx.Tx, error) {
	return s.beginOwnerReadHolding(ctx, `select issue_key, artifact_id::text from comments where id = $1`, id, refs.ItemComment)
}

func (s *server) beginAskHolding(ctx context.Context, id string) (pgx.Tx, error) {
	return s.beginOwnerReadHolding(ctx, `select issue_key, artifact_id::text from asks where id = $1`, id)
}

// askClosingRead reads, for the ask closeAsk closes, its owner; for a block ask on a project's
// document, that project, whose copy lock the close takes when it settles the ask's copies
// (docs.SettleCopiesOf; no issue's document takes one, docs.ProjectCopiesKey); and for a block ask,
// the document that holds its block, which the close writes the ask's state into
// (docs.KeepAskBlockInStep).
const askClosingRead = `
	select a.issue_key, a.artifact_id::text,
		case when d.issue_key is null then coalesce(d.project_key, '') else '' end, coalesce(d.id::text, '')
	from asks a
	left join artifacts d on d.id = a.block_artifact_id and a.block_id is not null
	where a.id = $1`

// askClosing is what the close of an ask holds before its transaction begins (beginAskClosing),
// each part empty where the close takes none: the ask's owner, the project whose copy lock it
// takes, and the document whose block it writes. An ask never moves to another owner, nor a
// block's document to another owner or project; an ask's block can move to another document of its
// issue, which the close's transaction refuses (errAskBlockMoved) for closeAsk to read it again.
type askClosing struct {
	owner    owner
	project  string
	document string
}

// readAskClosing reads the askClosing of the ask id names on the pool. An id that is no uuid, or
// that no row holds, holds nothing, and the transaction's own read refuses it.
func (s *server) readAskClosing(ctx context.Context, id string) (askClosing, error) {
	pool, err := s.readyPool()
	if err != nil {
		return askClosing{}, err
	}
	var closing askClosing
	if parsed, err := uuid.Parse(id); err == nil {
		err = pool.QueryRow(ctx, askClosingRead, parsed.String()).Scan(
			&closing.owner.IssueKey, &closing.owner.ArtifactID, &closing.project, &closing.document)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return askClosing{}, err
		}
	}
	return closing, nil
}

// beginAskClosing begins the transaction that answers, resolves or declines an ask
// (closeAskPrepared), holding before it begins what that transaction takes, in its order: the
// ask's owner, as beginAskHolding holds it; for a block ask on a project's document, that
// project's copy lock, which the close takes next as it settles the ask's copies
// (docs.SettleCopiesOf); and for a block ask, reservation's steps, the flush, the writer slot, the
// room and the carry's lock of the live write that then writes the ask's state into its block
// (docs.KeepAskBlockInStep, docs.LiveWriteReservation). The transaction's own takes of them are
// then granted at once, and no transaction stays open while it waits for any of them.
func (s *server) beginAskClosing(ctx context.Context, closing askClosing, reservation *docs.LiveWriteReservation) (pgx.Tx, error) {
	steps := []store.HoldStep{closing.owner.hold()}
	if closing.project != "" {
		steps = append(steps, store.HoldKeys(docs.ProjectCopiesKey(closing.project)))
	}
	reserved, err := reservation.Steps(ctx)
	if err != nil {
		return nil, err
	}
	return s.beginHolding(ctx, append(steps, reserved...)...)
}

func (s *server) beginMessageHolding(ctx context.Context, id string) (pgx.Tx, error) {
	return s.beginOwnerReadHolding(ctx, `select issue_key, null::text from messages where id = $1`, id)
}

// beginMessageDeleteHolding is beginMessageHolding for the delete of the message, which deletes
// its windows and so runs their vector trigger: last, it holds them (refs.OwnerWindowsHold).
func (s *server) beginMessageDeleteHolding(ctx context.Context, id string) (pgx.Tx, error) {
	return s.beginOwnerReadHolding(ctx, `select issue_key, null::text from messages where id = $1`, id, refs.ItemMessage)
}

// beginArtifactHolding holds the owner ownerForArtifact names: the issue, or the document itself
// for a project document. A document ctx marks as one its request's caller does not read
// (hidesDocument) is read nothing of here either: the transaction begins holding nothing, and the
// handler's own read by id answers it as a document Dispatch does not hold (loadArtifactRowByID).
func (s *server) beginArtifactHolding(ctx context.Context, id string) (pgx.Tx, error) {
	if parsed, err := uuid.Parse(id); err == nil && hidesDocument(ctx, parsed.String()) {
		return s.beginHolding(ctx, owner{}.hold())
	}
	return s.beginOwnerReadHolding(ctx, `
		select issue_key, case when issue_key is null then id::text end from artifacts where id = $1`, id)
}

func (s *server) beginResultHolding(ctx context.Context, id string) (pgx.Tx, error) {
	return s.beginOwnerReadHolding(ctx, `select check_issue_key, null::text from check_results where id = $1`, id)
}

// beginOwnerReadHolding holds the owner statement reads of the row id names, and then, for each
// kind of windowed, the windows that row's delete deletes (refs.OwnerWindowsHold).
func (s *server) beginOwnerReadHolding(ctx context.Context, statement, id string, windowed ...refs.ItemKind) (pgx.Tx, error) {
	pool, err := s.readyPool()
	if err != nil {
		return nil, err
	}
	var own owner
	steps := []store.HoldStep{{}}
	if parsed, err := uuid.Parse(id); err == nil {
		err = pool.QueryRow(ctx, statement, parsed.String()).Scan(&own.IssueKey, &own.ArtifactID)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
		for _, kind := range windowed {
			steps = append(steps, refs.OwnerWindowsHold(kind.WindowKind(), kind.WindowOwnerKey(parsed.String())))
		}
	}
	steps[0] = own.hold()
	return s.beginHolding(ctx, steps...)
}

// rowsHeldRewrite is the line a request write logs at INFO each time its write found a row its hold
// waited for taken again and it writes again (writeIssueAgainOnStale, deleteCommentAs,
// deleteMessageAs), with writer naming the write, owner the issue key or the post's id, and error.
const rowsHeldRewrite = "dispatch: a write found its rows held; writing it again"
