package documents

import "time"

// ArtifactLookup holds the fields used to resolve a named artifact on an issue.
type ArtifactLookup struct {
	ID        string     `json:"id"`
	Slug      string     `json:"slug"`
	Name      string     `json:"name"`
	Primary   bool       `json:"primary"`
	DeletedAt *time.Time `json:"deleted_at,omitempty"`
}
