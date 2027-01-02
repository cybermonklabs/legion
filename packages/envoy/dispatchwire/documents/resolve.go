package documents

import (
	"net/url"
	"strconv"
)

// ArtifactAddress identifies a document and the owner that holds it.
type ArtifactAddress struct {
	ArtifactLookup
	IssueKey      *string `json:"issue_key"`
	Project       string  `json:"project"`
	SessionID     *string `json:"session_id"`
	Role          string  `json:"role,omitempty"`
	Kind          string  `json:"kind"`
	LatestVersion *int    `json:"latest_version"`
}

// AttributedAddress adds to a document's address the actor that deleted it, as the v2 document
// rows carry it beside the address. DeletedBy is nil for a live document.
type AttributedAddress[Actor any] struct {
	ArtifactAddress
	DeletedBy *Actor `json:"deleted_by,omitempty"`
}

// LookupQuery selects an artifact or a page of candidate artifacts.
type LookupQuery struct {
	AsOf, Slug, Issue, Reference string
	IncludeDeleted               bool
	Limit, Offset                int
}

// Values returns the query parameters named by the route.
func (q LookupQuery) Values() url.Values {
	v := make(url.Values)
	if q.AsOf != "" {
		v.Set("as_of", q.AsOf)
	}
	if q.Slug != "" {
		v.Set("slug", q.Slug)
	}
	if q.Reference != "" {
		v.Set("reference", q.Reference)
	}
	if q.IncludeDeleted {
		v.Set("include_deleted", "true")
	}
	if q.Issue != "" {
		v.Set("issue", q.Issue)
	}
	if q.Limit != 0 {
		v.Set("limit", strconv.Itoa(q.Limit))
	}
	if q.Offset != 0 {
		v.Set("offset", strconv.Itoa(q.Offset))
	}
	return v
}
