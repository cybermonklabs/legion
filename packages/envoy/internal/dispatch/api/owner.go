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

type owner struct {
	IssueKey   *string
	ArtifactID *string
	ProjectKey *string
	SessionID  *string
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

func sessionOwner(session string) owner {
	return owner{SessionID: new(session)}
}

func ownerOf(issueKey, artifactID *string) owner {
	return owner{IssueKey: issueKey, ArtifactID: artifactID}
}

func commentOwner(comment model.Comment) owner {
	return owner{IssueKey: comment.IssueKey, ArtifactID: comment.ArtifactID, SessionID: comment.DirectSessionID}
}

func lockDirectPost(ctx context.Context, tx pgx.Tx, id string) error {
	if err := store.ExecLockWait(ctx, tx, `select 1 from comments where id = $1 for no key update`, id); err != nil {
		return fmt.Errorf("lock the direct post %s: %w", id, err)
	}
	return nil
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

type deletedDocument bool

const (
	readsDeleted   deletedDocument = false
	refusesDeleted deletedDocument = true
)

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
	// kept for one release: check-narrowings
	project.GatedSteps = gatedStepsWithout(project.GatedSteps)
	return project, nil
}

func errProjectNotFound() error {
	return errorf(apicode.ProjectNotFound, "project not found")
}

func (s *server) requireOpenOwner(ctx context.Context, tx pgx.Tx, owner owner) error {
	_, err := s.requireOpenOwnerStatus(ctx, tx, owner)
	return err
}

func (s *server) requireOpenOwnerStatus(ctx context.Context, tx pgx.Tx, owner owner) (*string, error) {
	return s.lockOwnerForWrite(ctx, tx, owner, refusedWhenClosed)
}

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
	return errorf(apicode.OwnerInvalid, "owner requires exactly one issue, artifact or session")
}

type ownerRead func(ctx context.Context, owner store.Owner, sql string, args []any, dest ...any) error

func lockedOwnerRead(tx pgx.Tx) ownerRead {
	return func(ctx context.Context, owner store.Owner, sql string, args []any, dest ...any) error {
		return store.LockOwnerAndRead(ctx, tx, owner, sql, args, dest...)
	}
}

func pooledOwnerRead(q queryer) ownerRead {
	return func(ctx context.Context, _ store.Owner, sql string, args []any, dest ...any) error {
		return q.QueryRow(ctx, sql, args...).Scan(dest...)
	}
}

func ownerStatus(ctx context.Context, owner owner, read ownerRead, deleted deletedDocument) (*string, bool, error) {
	named := 0
	for _, id := range []*string{owner.IssueKey, owner.ArtifactID, owner.SessionID} {
		if id != nil {
			named++
		}
	}
	if named != 1 {
		return nil, false, ownerInvalid()
	}
	if owner.SessionID != nil {
		return nil, true, nil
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

const unlinkedArtifactRead = `select a.slug, a.name, d.deleted_at, d.deleted_by
	from artifacts a left join artifact_deletions d on d.artifact_id = a.id where a.id = $1 and a.issue_key is null`

// refuseMissingArtifact is the refusal of unlinkedArtifactRead's answer err: a document that does
func refuseMissingArtifact(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return errorf(apicode.ArtifactNotFound, "artifact not found")
	}
	return err
}

// refuseOwnerBeforeResolving answers, from the pool and locking nothing, the refusal the locked
// is spooled (refuseUploadToAClosedIssue). The locked check still decides; this one only spares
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

const issueHeldQuery = `select exists (select 1 from issues where key = $1)`

func refuseMissingIssue(ctx context.Context, q queryer, key string) error {
	var found bool
	if err := q.QueryRow(ctx, issueHeldQuery, key).Scan(&found); err != nil {
		return fmt.Errorf("read whether %s exists: %w", key, err)
	}
	if !found {
		return pgx.ErrNoRows
	}
	return nil
}

func (s *server) refuseMissingIssueOnPool(ctx context.Context, key string) error {
	pool, err := s.readyPool()
	if err != nil {
		return err
	}
	return refuseMissingIssue(ctx, pool, key)
}

func lockFoundIssueAndRead(ctx context.Context, tx pgx.Tx, key, read string, dest ...any) error {
	if err := refuseMissingIssue(ctx, tx, key); err != nil {
		return err
	}
	return store.LockOwnerAndRead(ctx, tx, store.IssueOwner(key), read, []any{key}, dest...)
}

func issueNotFoundOf(err error, key string) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return issueNotFoundV2(key)
	}
	return err
}
