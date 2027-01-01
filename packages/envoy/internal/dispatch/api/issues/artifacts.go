package issues

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
)

const issueDocumentsStatement = `select ` + docs.ArtifactColumns + documentkit.LiveIssueArtifactsWhere + ` and artifacts.kind = 'doc' order by created_at, id`

const issueArtifactCountStatement = `select count(*) ` + documentkit.LiveIssueArtifactsWhere
