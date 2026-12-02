package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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

// deletedDocument is how a route that names a project document or file by its {id} answers an
// artifact its delete took (documentOwnerFromRequest), and how a write's owner lock reads one
// (ownerStatus). A read of what hangs on the artifact - its asks, comments and events - answers it
// as it answers a live one (readsDeleted). A write on a document refuses a deleted document 410
// ARTIFACT_DELETED (artifactDeletedError), before the refusal of an issue's document, so an
// issue's deleted document is refused for its delete first (refusesDeleted); such a write takes a
// deleted file, whose mark is its newest version's, as a reply to a comment or an ask that already
// hangs on it and an upload under its name do. A write keyed by the artifact alone - a new ask, a
// comment that replies to nothing - and a read of its subscribers refuse a deleted file as well,
// 410 ARTIFACT_DELETED (fileDeletedError), after the refusals a live file gets there, an issue's
// file's and a conversation's (refusesAnyDeleted).
type deletedDocument int

const (
	readsDeleted deletedDocument = iota
	refusesDeleted
	refusesAnyDeleted
)

// documentOwnerFromRequest is the project document the path's {id} names and the owner its asks,
// comments, events and subscribers hang from, a deleted document or file answered as deleted says:
// an issue's document is 400 ARTIFACT_LINKED, since what hangs on it is the issue's, and a file of
// an agent's conversation 400 ARTIFACT_AGENT_OWNED.
func (s *server) documentOwnerFromRequest(ctx context.Context, q queryer, r *http.Request, deleted deletedDocument) (model.Artifact, owner, error) {
	artifact, err := s.loadArtifact(ctx, q, r.PathValue("id"))
	if err == nil && deleted != readsDeleted {
		err = artifactDeletedError(artifact)
	}
	if err != nil {
		return model.Artifact{}, owner{}, err
	}
	if artifact.IssueKey != nil {
		return model.Artifact{}, owner{}, errorf(
			apicode.ArtifactLinked,
			"artifact belongs to issue %s; use %s/issues/%s/...",
			*artifact.IssueKey,
			versionPrefix(requestAPIVersion(r)),
			*artifact.IssueKey,
		)
	}
	if artifact.SessionID != nil {
		return model.Artifact{}, owner{}, errorf(
			apicode.ArtifactAgentOwned,
			"artifact belongs to agent %s's conversation, which holds files and images only: it has no comments, asks, events or subscribers, which belong to an issue's or a project's documents",
			*artifact.SessionID,
		)
	}
	if deleted == refusesAnyDeleted {
		if refusal := fileDeletedError(artifact); refusal != nil {
			return model.Artifact{}, owner{}, refusal
		}
	}
	return artifact, documentOwner(artifact.ID), nil
}

// loadProject reads the project row, every column model.Project carries but the open-ask count,
// which only the project list reads. A project.updated event carries what this answers, so its
// payload is the whole row a reader of the project list sees. An unknown key is 404
// PROJECT_NOT_FOUND (errProjectNotFound).
func (s *server) loadProject(ctx context.Context, q queryer, key string) (model.Project, error) {
	var project model.Project
	if err := q.QueryRow(ctx, `
		select key, name, gated_steps, default_repo, proven_sessions, created_at from projects where key = $1
	`, key).Scan(
		&project.Key,
		&project.Name,
		&project.GatedSteps,
		&project.DefaultRepo,
		&project.ProvenSessions,
		&project.CreatedAt,
	); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return model.Project{}, errorf(apicode.ProjectNotFound, "project not found")
		}
		return model.Project{}, err
	}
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
	return s.lockOwnerForWrite(ctx, tx, owner, refusedWhenClosed, refusesDeleted)
}

// lockOwnerForWrite locks the owner, refuses a deleted project document 410 ARTIFACT_DELETED,
// and a deleted project file too where deleted is refusesAnyDeleted, and refuses a closed issue
// when write says so. Every writer of an issue's or project document's own rows - asks, comments,
// versions, reviews - calls this (through requireOpenOwnerStatus or lockCommentOwner) so a delete
// that committed before the lock is refused under it; the creates of an ask and of a comment that
// replies to nothing on a project artifact, keyed by the artifact alone, pass refusesAnyDeleted
// (openAsk, writeComment). A change to an existing comment that writes no document text (resolve,
// reopen, edit, delete, delivery) calls ownerStatus with readsDeleted itself (lockOwnerOfComment)
// and refuses the document only when an action writes it (accept, reject).
func (s *server) lockOwnerForWrite(
	ctx context.Context, tx pgx.Tx, owner owner, write closedWrite, deleted deletedDocument,
) (*string, error) {
	status, open, err := ownerStatus(ctx, owner, lockedOwnerRead(tx), deleted)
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

// pooledOwnerRead reads through q, the pool, for a check made before any transaction opens. It
// locks nothing, so a write on a busy owner waits for that lock once rather than twice.
func pooledOwnerRead(q queryer) ownerRead {
	return func(ctx context.Context, _ store.Owner, sql string, args []any, dest ...any) error {
		return q.QueryRow(ctx, sql, args...).Scan(dest...)
	}
}

// ownerStatus is the refusal table an owner gets, spelled once for both the check that decides
// and the one that only spares work: an owner naming neither an issue nor a document, a document
// that does not exist, or, when deleted is refusesDeleted or refusesAnyDeleted, a project document
// its delete marked (410 ARTIFACT_DELETED, artifactDeletedError), and, when it is
// refusesAnyDeleted, a project file or image whose newest version a delete took (fileDeletedError).
// It answers an issue owner's status and whether that issue is open - a project document is always
// open - and leaves refusing a closed issue to each write that does. The check that decides reads
// under the owner's lock (lockedOwnerRead), the one made before any transaction opens reads
// through the pool (pooledOwnerRead); the two differ in read alone, so both refuse exactly the
// same.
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
	statement := unlinkedArtifactRead
	if deleted == refusesAnyDeleted {
		statement = unlinkedArtifactMarkRead
	}
	var slug, name, kind string
	var deletedAt *time.Time
	var deletedBy []byte
	if err := refuseMissingArtifact(read(ctx, store.ArtifactOwner(*owner.ArtifactID), statement,
		[]any{*owner.ArtifactID}, &slug, &name, &kind, &deletedAt, &deletedBy)); err != nil {
		return nil, false, err
	}
	if deleted != readsDeleted {
		at, by, err := model.DeletedPostMark(deletedAt, deletedBy)
		if err != nil {
			return nil, false, fmt.Errorf("decode deleted mark of artifact %s: %w", *owner.ArtifactID, err)
		}
		artifact := model.Artifact{Slug: slug, Name: name, Kind: kind, DeletedAt: at, DeletedBy: by}
		// Under refusesDeleted the mark is the row's own, a deleted document's alone: a project
		// file's is its newest version's (docs.ArtifactColumnsOf), which unlinkedArtifactRead does
		// not take, and its row never carries one. So a project document its delete marked is
		// refused here as it always was, and a deleted project file is not: an upload under its
		// name makes its next version (storeArtifact), and a write keyed by an ask or a comment
		// that already hangs on it (an answer, a decline, a reword, a resolution, a reply) is
		// taken, since its delete changes no record that links to it. Under refusesAnyDeleted the
		// mark is the file's too (unlinkedArtifactMarkRead), for a write keyed by the file alone.
		if refusal := artifactDeletedError(artifact); refusal != nil {
			return nil, false, refusal
		}
		if deleted == refusesAnyDeleted {
			if refusal := fileDeletedError(artifact); refusal != nil {
				return nil, false, refusal
			}
		}
	}
	return nil, true, nil
}

// unlinkedArtifactRead reads the row, the kind and the row's own deleted mark of an artifact no
// issue owns: a project document's mark, which a project file's row never carries.
const unlinkedArtifactRead = `select slug, name, kind, deleted_at, deleted_by from artifacts where id = $1 and issue_key is null`

// unlinkedArtifactMarkRead is unlinkedArtifactRead with the artifact's deleted mark as every read
// of an artifact row reads it (model.ArtifactMarkOf): a project document's own, and a project
// file's or image's newest version's, which a write keyed by the file alone refuses.
var unlinkedArtifactMarkRead = `select slug, name, kind, ` + model.ArtifactMarkOf("artifacts", "deleted_at") + `, ` +
	model.ArtifactMarkOf("artifacts", "deleted_by") + ` from artifacts where id = $1 and issue_key is null`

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
