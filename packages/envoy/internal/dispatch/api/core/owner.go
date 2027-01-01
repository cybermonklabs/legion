package core

import (
	"context"
	"errors"
	"fmt"

	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"net/http"
)

type Owner struct {
	IssueKey   *string
	ArtifactID *string
	ProjectKey *string
	SessionID  *string
}

func IssueOwner(key string) Owner {
	return Owner{IssueKey: new(key)}
}

func DocumentOwner(artifactID string) Owner {
	return Owner{ArtifactID: new(artifactID)}
}

func ProjectOwner(key string) Owner {
	return Owner{ProjectKey: new(key)}
}

func SessionOwner(session string) Owner {
	return Owner{SessionID: new(session)}
}

func OwnerOf(issueKey, artifactID *string) Owner {
	return Owner{IssueKey: issueKey, ArtifactID: artifactID}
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

func LockDirectPost(ctx context.Context, tx pgx.Tx, id string) error {
	if err := store.ExecLockWait(ctx, tx, `select 1 from comments where id = $1 for no key update`, id); err != nil {
		return fmt.Errorf("lock the direct post %s: %w", id, err)
	}
	return nil
}

func (o Owner) Event(actor model.Actor) model.Event {
	return model.Event{IssueKey: o.IssueKey, ArtifactID: o.ArtifactID, ProjectKey: o.ProjectKey, Actor: actor}
}

func OwnerForArtifact(artifact model.Artifact) Owner {
	if artifact.IssueKey != nil {
		return IssueOwner(*artifact.IssueKey)
	}
	return DocumentOwner(artifact.ID)
}

// ClaimDocument claims artifact for a write that changes it, in the write's opening (store.ClaimDocument).
func ClaimDocument(tx pgx.Tx, artifact model.Artifact) error {
	return store.ClaimDocument(tx, *store.OwnerOf(artifact.IssueKey, &artifact.ID), artifact.ID)
}

// ClaimCommented is ClaimDocument for the document that comment stands in, if it stands in one.
func ClaimCommented(tx pgx.Tx, comment model.Comment) error {
	if comment.Anchor == nil {
		return nil
	}
	return store.ClaimDocument(tx, *store.OwnerOf(comment.IssueKey, comment.ArtifactID), comment.Anchor.ArtifactID)
}

type DeletedDocument bool

const (
	ReadsDeleted   DeletedDocument = false
	RefusesDeleted DeletedDocument = true
)

func (s *Server) DocumentOwnerOf(ctx context.Context, q Queryer, id string, version ApiVersion, deleted DeletedDocument) (model.Artifact, Owner, error) {
	artifact, err := s.LoadArtifact(ctx, q, id)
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

// refuseNoProjectDocument answers the refusal of an artifact that is no project document, and nil
func RefuseNoProjectDocument(version ApiVersion, artifact model.Artifact) error {
	if artifact.IssueKey != nil {
		return Errorf(
			apicode.ArtifactLinked,
			"artifact belongs to issue %s; use %s/issues/%s/...",
			*artifact.IssueKey,
			VersionPrefix(version),
			*artifact.IssueKey,
		)
	}
	if artifact.SessionID != nil {
		return Errorf(
			apicode.ArtifactAgentOwned,
			"artifact belongs to agent %s's conversation, which holds files and images only: it has no comments, asks, events or subscribers, which belong to an issue's or a project's documents",
			*artifact.SessionID,
		)
	}
	return nil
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

func ErrProjectNotFound() error {
	return Errorf(apicode.ProjectNotFound, "project not found")
}

func (s *Server) RequireOpenOwner(ctx context.Context, tx pgx.Tx, owner Owner) error {
	_, err := s.requireOpenOwnerStatus(ctx, tx, owner)
	return err
}

func (s *Server) requireOpenOwnerStatus(ctx context.Context, tx pgx.Tx, owner Owner) (*string, error) {
	return s.LockOwnerForWrite(ctx, tx, owner, RefusedWhenClosed)
}

func (s *Server) LockOwnerForWrite(
	ctx context.Context, tx pgx.Tx, owner Owner, write closedWrite,
) (*string, error) {
	_, status, err := HoldOwnerForWrite(ctx, tx, owner, write)
	return status, err
}

func HoldOwnerForWrite(ctx context.Context, tx pgx.Tx, owner Owner, write closedWrite) (store.OwnerLock, *string, error) {
	lock, status, open, err := HoldOwner(ctx, tx, owner, RefusesDeleted)
	if err != nil {
		return store.OwnerLock{}, nil, err
	}
	if err := RefuseClosed(open, write); err != nil {
		return store.OwnerLock{}, nil, err
	}
	return lock, status, nil
}

func HoldOwner(ctx context.Context, tx pgx.Tx, owner Owner, deleted DeletedDocument) (store.OwnerLock, *string, bool, error) {
	var lock store.OwnerLock
	status, open, err := OwnerStatus(ctx, owner, func(ctx context.Context, owner store.Owner, sql string, args []any, dest ...any) (err error) {
		lock, err = store.HoldOwnerAndRead(ctx, tx, owner, sql, args, dest...)
		return err
	}, deleted)
	return lock, status, open, err
}

func OwnerInvalid() error {
	return Errorf(apicode.OwnerInvalid, "owner requires exactly one issue, artifact or session")
}

type OwnerRead func(ctx context.Context, owner store.Owner, sql string, args []any, dest ...any) error

func LockedOwnerRead(tx pgx.Tx) OwnerRead {
	return func(ctx context.Context, owner store.Owner, sql string, args []any, dest ...any) error {
		return store.LockOwnerAndRead(ctx, tx, owner, sql, args, dest...)
	}
}

func PooledOwnerRead(q Queryer) OwnerRead {
	return func(ctx context.Context, _ store.Owner, sql string, args []any, dest ...any) error {
		return q.QueryRow(ctx, sql, args...).Scan(dest...)
	}
}

func OwnerStatus(ctx context.Context, owner Owner, read OwnerRead, deleted DeletedDocument) (*string, bool, error) {
	named := 0
	for _, id := range []*string{owner.IssueKey, owner.ArtifactID, owner.SessionID} {
		if id != nil {
			named++
		}
	}
	if named != 1 {
		return nil, false, OwnerInvalid()
	}
	if owner.SessionID != nil {
		return nil, true, nil
	}
	if owner.IssueKey != nil {
		status, open, err := IssueStatus(ctx, *owner.IssueKey, read)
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
	if deleted == RefusesDeleted {
		at, by, err := model.DeletedPostMark(deletedAt, deletedBy)
		if err != nil {
			return nil, false, fmt.Errorf("decode deleted mark of artifact %s: %w", *owner.ArtifactID, err)
		}
		if refusal := ArtifactDeletedError(model.Artifact{Slug: slug, Name: name, DeletedAt: at, DeletedBy: by}); refusal != nil {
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
		return Errorf(apicode.ArtifactNotFound, "artifact not found")
	}
	return err
}

// refuseOwnerBeforeLocking answers, from the pool and locking nothing, the refusal that the locked
// check would give, before a comment's mentions are resolved or an upload's file is stored. The
// locked check still decides, since the owner can close in between.
func (s *Server) refuseOwnerBeforeLocking(ctx context.Context, owner Owner, write closedWrite) error {
	pool, err := s.ReadyPool()
	if err != nil {
		return err
	}
	return OpenOwnerRefusal(ctx, pool, owner, write)
}

func OpenOwnerRefusal(ctx context.Context, q Queryer, owner Owner, write closedWrite) error {
	_, open, err := OwnerStatus(ctx, owner, PooledOwnerRead(q), RefusesDeleted)
	if err != nil {
		return err
	}
	return RefuseClosed(open, write)
}

const IssueHeldQuery = `select exists (select 1 from issues where key = $1)`

func RefuseMissingIssue(ctx context.Context, q Queryer, key string) error {
	var found bool
	if err := q.QueryRow(ctx, IssueHeldQuery, key).Scan(&found); err != nil {
		return fmt.Errorf("read whether %s exists: %w", key, err)
	}
	if !found {
		return pgx.ErrNoRows
	}
	return nil
}

func (s *Server) RefuseMissingIssueOnPool(ctx context.Context, key string) error {
	pool, err := s.ReadyPool()
	if err != nil {
		return err
	}
	return RefuseMissingIssue(ctx, pool, key)
}

func IssueNotFoundOf(err error, key string) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return IssueNotFoundV2(key)
	}
	return err
}

func (s *Server) DocumentOwnerFromRequest(ctx context.Context, q Queryer, r *http.Request, deleted DeletedDocument) (model.Artifact, Owner, error) {
	return s.DocumentOwnerOf(ctx, q, r.PathValue("id"), RequestAPIVersion(r), deleted)
}
