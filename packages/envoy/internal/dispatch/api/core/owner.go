package core

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func SessionOwner(session string) Owner {
	return Owner{SessionID: new(session)}
}

func CommentOwner(comment model.Comment) Owner {
	return Owner{IssueKey: comment.IssueKey, ArtifactID: comment.ArtifactID, SessionID: comment.DirectSessionID}
}

// LockedDirectPosts is the transaction of a write in a direct conversation: a post of the thread that
// the write loads through it is locked before it is read. A check of what the write would answer loads
// the same posts through a plain Queryer and locks none.
type LockedDirectPosts struct {
	pgx.Tx `dispatch:"private"`
}

// Unwrapped is the transaction whose turn and role the write has (store.WrappedTx).
func (t LockedDirectPosts) Unwrapped() pgx.Tx { return t.Tx }

func LockDirectPost(ctx context.Context, tx pgx.Tx, id string) error {
	if err := store.ExecLockWait(ctx, tx, `select 1 from comments where id = $1 for no key update`, id); err != nil {
		return fmt.Errorf("lock the direct post %s: %w", id, err)
	}
	return nil
}

func (s *Server) DocumentOwnerOf(ctx context.Context, q Queryer, id string, version ApiVersion, deleted DeletedDocument) (model.Artifact, Owner, error) {
	artifact, err := LoadArtifactRowByID(ctx, q, id)
	if err == nil && deleted == RefusesDeleted {
		err = ArtifactDeletedError(artifact)
	}
	if err != nil {
		return model.Artifact{}, Owner{}, err
	}
	if err := RefuseNoProjectDocument(version, artifact); err != nil {
		return model.Artifact{}, Owner{}, err
	}
	return artifact, DocumentOwner(artifact.ID), nil
}

func (s *Server) LoadProject(ctx context.Context, q Queryer, key string) (model.Project, error) {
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
			return model.Project{}, Errorf(apicode.ProjectNotFound, "project not found")
		}
		return model.Project{}, err
	}
	// kept for one release: check-narrowings
	project.GatedSteps = GatedStepsWithout(project.GatedSteps)
	return project, nil
}

func (s *Server) RequireOpenOwner(ctx context.Context, tx pgx.Tx, owner Owner) error {
	_, err := s.RequireOpenOwnerStatus(ctx, tx, owner)
	return err
}

func (s *Server) RequireOpenOwnerStatus(ctx context.Context, tx pgx.Tx, owner Owner) (*string, error) {
	return s.LockOwnerForWrite(ctx, tx, owner, RefusedWhenClosed)
}

func (s *Server) LockOwnerForWrite(
	ctx context.Context, tx pgx.Tx, owner Owner, write ClosedWrite,
) (*string, error) {
	_, status, err := HoldOwnerForWrite(ctx, tx, owner, write)
	return status, err
}

// refuseOwnerBeforeLocking answers, from the pool and locking nothing, the refusal that the locked
// check would give, before a comment's mentions are resolved or an upload's file is stored. The
// locked check still decides, since the owner can close in between.
func (s *Server) RefuseOwnerBeforeLocking(ctx context.Context, owner Owner, write ClosedWrite) error {
	pool, err := s.ReadyPool()
	if err != nil {
		return err
	}
	return OpenOwnerRefusal(ctx, pool, owner, write)
}

func (s *Server) RefuseMissingIssueOnPool(ctx context.Context, key string) error {
	pool, err := s.ReadyPool()
	if err != nil {
		return err
	}
	return RefuseMissingIssue(ctx, pool, key)
}

func (s *Server) DocumentOwnerFromRequest(ctx context.Context, q Queryer, r *http.Request, deleted DeletedDocument) (model.Artifact, Owner, error) {
	return s.DocumentOwnerOf(ctx, q, r.PathValue("id"), RequestAPIVersion(r), deleted)
}
