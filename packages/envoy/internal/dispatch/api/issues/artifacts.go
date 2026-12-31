package issues

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
)

const issueDocumentsStatement = `select ` + docs.ArtifactColumns + core.LiveIssueArtifactsWhere + ` and artifacts.kind = 'doc' order by created_at, id`

const issueArtifactCountStatement = `select count(*) ` + core.LiveIssueArtifactsWhere
