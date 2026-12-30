package core

import (
	"fmt"

	"time"

	"github.com/sjawhar/envoy/internal/dispatch/deleteflag"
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
	return fmt.Sprintf("artifact %s (%s) was deleted by %s %s at %s",
		refusal.artifact.Slug, refusal.artifact.Name, by.Kind, by.ID,
		refusal.artifact.DeletedAt.UTC().Format(time.RFC3339))
}

func (refusal *ArtifactDeletedRefusal) body(code string, restoreEnabled bool) ArtifactDeletedBody {
	var suffix string
	switch {
	case restoreEnabled:
		suffix = "; dispatch artifact-restore brings it back"
	case refusal.artifact.Project != "":
		suffix = "; " + DocumentDeleteOffReason(refusal.artifact.Project)
	}
	return ArtifactDeletedBody{
		Code: code, DeletedAt: *refusal.artifact.DeletedAt, DeletedBy: refusal.artifact.DeletedBy.Recorded(),
		Error: refusal.Error() + suffix,
	}
}

func DocumentDeleteOffReason(project string) string {
	return "document delete and restore are off for project " + project + " (Dispatch flag document_delete)"
}

func (s *Server) DocumentDeleteFlag() deleteflag.Flag {
	return deleteflag.Read(s.Deps.DocumentDeleteFile)
}
