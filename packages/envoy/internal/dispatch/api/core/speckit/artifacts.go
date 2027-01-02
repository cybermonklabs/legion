package speckit

import (
	"github.com/sjawhar/envoy/internal/dispatch/docs"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const ArtifactByIDStatement = `
		select ` + docs.ArtifactColumns + `
		from artifacts` + docs.ArtifactDeletionJoin + ` where id = $1
	`

func DocumentPlays(artifact model.Artifact, role string) bool {
	return artifact.Role == role ||
		(artifact.Role == "" && !artifact.Retired && artifact.IssueKey != nil && artifact.Slug == model.RoleDocumentSlugs[role])
}

func IsSpecDocument(artifact model.Artifact) bool {
	return artifact.Primary && artifact.IssueKey != nil
}
