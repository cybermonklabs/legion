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

type deletedDocument bool

const (
	readsDeleted   deletedDocument = false
	refusesDeleted deletedDocument = true
)

func (s *server) documentOwnerFromRequest(ctx context.Context, q queryer, r *http.Request, deleted deletedDocument) (model.Artifact, owner, error) {
	return s.documentOwnerOf(ctx, q, r.PathValue("id"), requestAPIVersion(r), deleted)
}

// documentOwnerOf is the project document id names and the owner its asks, comments, events and
// subscribers hang from, read on q, a deleted document answered as deleted says: an issue's
// document is 400 ARTIFACT_LINKED, since what hangs on it is the issue's, and a file of an agent's
// conversation 400 ARTIFACT_AGENT_OWNED, each worded for version (refuseNoProjectDocument).
func (s *server) documentOwnerOf(ctx context.Context, q queryer, id string, version apiVersion, deleted deletedDocument) (model.Artifact, owner, error) {
	artifact, err := s.loadArtifact(ctx, q, id)
	if err != nil {
		return model.Artifact{}, owner{}, err
	}
	if deleted == refusesDeleted {
		if err := artifactDeletedError(artifact); err != nil {
			return model.Artifact{}, owner{}, err
		}
	}
	if err := refuseNoProjectDocument(version, artifact); err != nil {
		return model.Artifact{}, owner{}, err
	}
	return artifact, documentOwner(artifact.ID), nil
}

func refuseNoProjectDocument(version apiVersion, artifact model.Artifact) error {
	if artifact.IssueKey != nil {
		return errorf(
			apicode.ArtifactLinked,
			"artifact belongs to issue %s; use %s/issues/%s/...",
			*artifact.IssueKey,
			versionPrefix(version),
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
	return errorf(apicode.OwnerInvalid, "owner requires exactly one issue or artifact")
}

type ownerRead func(ctx context.Context, owner store.Owner, statement ownerStatement, args []any, dest ...any) error

type ownerStatement int

const (
	issueStatusStatement ownerStatement = iota
	unlinkedArtifactStatement
)

func lockedOwnerRead(tx pgx.Tx) ownerRead {
	return func(ctx context.Context, owner store.Owner, statement ownerStatement, args []any, dest ...any) error {
		if statement == issueStatusStatement {
			return store.LockOwnerAndRead(ctx, tx, owner, issueStatusRead, args, dest...)
		}
		return store.LockOwnerAndRead(ctx, tx, owner, unlinkedArtifactRead, args, dest...)
	}
}

func pooledOwnerRead(q queryer) ownerRead {
	return func(ctx context.Context, _ store.Owner, statement ownerStatement, args []any, dest ...any) error {
		if statement == issueStatusStatement {
			return q.QueryRow(ctx, issueStatusRead, args...).Scan(dest...)
		}
		return q.QueryRow(ctx, unlinkedArtifactRead, args...).Scan(dest...)
	}
}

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
	if err := refuseMissingArtifact(read(ctx, store.ArtifactOwner(*owner.ArtifactID), unlinkedArtifactStatement,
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

func refuseMissingArtifact(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return errorf(apicode.ArtifactNotFound, "artifact not found")
	}
	return err
}

func (s *server) refuseOwnerBeforeResolving(ctx context.Context, owner owner, write closedWrite) error {
	if s.deps.Store == nil || s.deps.Store.Pool == nil {
		return errorf(apicode.DatabaseUnavailable, "database unavailable")
	}
	return openOwnerRefusal(ctx, s.deps.Store.Pool, owner, write)
}

// openOwnerRefusal is the refusal lockOwnerForWrite makes of owner for write, read on q with no
// lock (pooledOwnerRead): an owner ownerStatus refuses, a deleted project document among them,
// and a closed issue where write is refusedWhenClosed (refuseClosed). refuseOwnerBeforeResolving
// asks it on the pool, and a capability check of a write that takes the owner's lock on the
// check's transaction.
func openOwnerRefusal(ctx context.Context, q queryer, owner owner, write closedWrite) error {
	_, open, err := ownerStatus(ctx, owner, pooledOwnerRead(q), refusesDeleted)
	if err != nil {
		return err
	}
	return refuseClosed(open, write)
}
