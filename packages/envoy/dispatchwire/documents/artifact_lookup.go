package documents

import "time"

// ArtifactLookup holds the leading fields shared by Dispatch's artifact responses.
type ArtifactLookup struct {
	ID        string  `json:"id"`
	IssueKey  *string `json:"issue_key"`
	Project   string  `json:"project"`
	SessionID *string `json:"session_id"`
	RefKey    string  `json:"ref_key"`
	Slug      string  `json:"slug"`
	Name      string  `json:"name"`
	Kind      string  `json:"kind"`
	Primary   bool    `json:"primary"`
	Role      string  `json:"role,omitempty"`
}

// ArtifactDeletion is embedded separately so each response can keep deleted_at in its original position.
type ArtifactDeletion struct {
	DeletedAt *time.Time `json:"deleted_at,omitempty"`
}

// ArtifactLookupWithDeletion is the artifact row read when resolving a named plan.
type ArtifactLookupWithDeletion struct {
	ArtifactLookup
	ArtifactDeletion
}
