package projects

import (
	"net/url"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/dispatchwire/issues"
)

// ArchitectureSource is a repository whose .dispatch/architecture/ files define a project's
// components, as GET /api/v2/projects/{key}/architecture-sources lists it and
// POST /api/v2/projects/{key}/architecture-syncs answers it. The times keep the text Dispatch
// writes. LastSyncAt, LastCommit and LastError are null until an import records them.
type ArchitectureSource struct {
	Project    string       `json:"project"`
	Repo       string       `json:"repo"`
	Branch     string       `json:"branch"`
	Enabled    bool         `json:"enabled"`
	CreatedBy  issues.Actor `json:"created_by"`
	CreatedAt  string       `json:"created_at"`
	LastSyncAt *string      `json:"last_sync_at"`
	LastCommit *string      `json:"last_commit"`
	LastError  *string      `json:"last_error"`
	Components int          `json:"components"`
}

// ArchitectureSourceListQuery selects one page of GET /api/v2/projects/{key}/architecture-sources.
type ArchitectureSourceListQuery struct {
	dispatchwire.PageQuery `dispatch:"private"`
}

// Values encodes the limit, and the offset where the page does not start at the first source.
func (q ArchitectureSourceListQuery) Values() url.Values { return pageValues(q.PageQuery) }

// ArchitectureSyncInput is the body of POST /api/v2/projects/{key}/architecture-syncs: the
// sources to import, each owner/name. A sync without this body imports every source of the
// project.
type ArchitectureSyncInput struct {
	Repos []string `json:"repos"`
}
