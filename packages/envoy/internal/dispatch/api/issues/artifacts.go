package issues

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

const issueDocumentsStatement = `select ` + docs.ArtifactColumns + documentkit.LiveIssueArtifactsWhere + ` and artifacts.kind = 'doc' order by created_at, id`

const issueArtifactCountStatement = `select count(*) ` + documentkit.LiveIssueArtifactsWhere
