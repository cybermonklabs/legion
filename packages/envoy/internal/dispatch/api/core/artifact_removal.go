package core

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func ArtifactDeletedError(artifact model.Artifact) error {
	if artifact.DeletedAt == nil || artifact.DeletedBy == nil {
		return nil
	}
	return &ArtifactDeletedRefusal{artifact: artifact}
}

func LiveArtifact(artifact model.Artifact, err error) (model.Artifact, error) {
	if err == nil {
		err = ArtifactDeletedError(artifact)
	}
	if err != nil {
		return model.Artifact{}, err
	}
	return artifact, nil
}

type ArtifactDeletedRefusal struct {
	artifact model.Artifact
}

type ArtifactDeletedBody struct {
	Code      string      `json:"code"`
	DeletedAt time.Time   `json:"deleted_at"`
	DeletedBy model.Actor `json:"deleted_by"`
	Error     string      `json:"error"`
}

func (refusal *ArtifactDeletedRefusal) Error() string {
	by := refusal.artifact.DeletedBy
	return fmt.Sprintf("artifact %s (%s) was deleted by %s %s at %s; this Dispatch does not restore documents yet",
		refusal.artifact.Slug, refusal.artifact.Name, by.Kind, by.ID,
		refusal.artifact.DeletedAt.UTC().Format(time.RFC3339))
}

func (s *Server) deletedArtifactBody(ctx context.Context, refusal *ArtifactDeletedRefusal, code string) ArtifactDeletedBody {
	by, err := s.NamedActor(ctx, *refusal.artifact.DeletedBy)
	if err != nil {
		s.Log().Warn("dispatch: read whether the caller sees who deleted a document", "error", err)
		by = model.Actor{Kind: "system", ID: contracts.DispatchHiddenWorkflowActorID}
	}
	shown := *refusal
	shown.artifact.DeletedBy = &by
	return ArtifactDeletedBody{
		Code: code, DeletedAt: *shown.artifact.DeletedAt, DeletedBy: by.Recorded(), Error: shown.Error(),
	}
}
