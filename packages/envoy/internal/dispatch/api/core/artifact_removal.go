package core

import (
	"fmt"

	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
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

func (refusal *ArtifactDeletedRefusal) body(code string) ArtifactDeletedBody {
	return ArtifactDeletedBody{
		Code: code, DeletedAt: *refusal.artifact.DeletedAt, DeletedBy: refusal.artifact.DeletedBy.Recorded(),
		Error: refusal.Error(),
	}
}
