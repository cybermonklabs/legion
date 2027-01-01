package issues

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

const issueDocumentsStatement = `select ` + docs.ArtifactColumns + core.LiveIssueArtifactsWhere + ` and artifacts.kind = 'doc' order by created_at, id`

const issueArtifactCountStatement = `select count(*) ` + core.LiveIssueArtifactsWhere
