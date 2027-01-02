// Package documents holds the public JSON shapes of Dispatch's documents.
package documents

// ArtifactUpload is the part of an upload of a document's text that Legion's daemon sends, without
// the member actor, which names its writer.
type ArtifactUpload struct {
	Name    string  `json:"name" required:"true"`
	Content *string `json:"content"`
}

// ArtifactChanges names what differs between two versions of a document.
type ArtifactChanges struct {
	ArtifactID   string                  `json:"artifact_id"`
	From         int                     `json:"from"`
	To           int                     `json:"to"`
	DecisionOnly bool                    `json:"decision_only"`
	Unchanged    bool                    `json:"unchanged"`
	Sections     []ArtifactSectionChange `json:"sections"`
	Blocks       []ArtifactBlockChange   `json:"blocks"`
}

// A section or a block changed, was added, was removed or, a section alone, moved.
const (
	ChangeChanged = "changed"
	ChangeAdded   = "added"
	ChangeRemoved = "removed"
	ChangeMoved   = "moved"
)

// A section that differs stands before the first section or after another one.
const (
	PlaceBeforeFirstSection = "before_first_section"
	PlaceAfterSection       = "after_section"
)

// RebuildFrom is where the text of a rebuilt document came from.
type RebuildFrom string

// A rebuild takes the text from the stored updates, the latest saved version or the markdown it was given.
const (
	FromStoredUpdates RebuildFrom = "stored_updates"
	FromSavedVersion  RebuildFrom = "saved_version"
	FromMarkdown      RebuildFrom = "markdown"
)

// ArtifactRebuildReport says what a rebuild of a document's history removed and where its text came from.
type ArtifactRebuildReport struct {
	Head               int64       `json:"head"`
	RemovedCheckpoints int64       `json:"removed_checkpoints"`
	RemovedSnapshots   int64       `json:"removed_snapshots"`
	RemovedUpdates     int64       `json:"removed_updates"`
	Source             RebuildFrom `json:"source" enum:"stored_updates,saved_version,markdown"`
	SourceVersion      int         `json:"source_version"`
	ValidationError    string      `json:"validation_error"`
}

// ArtifactSectionChange names a section that differs, by its heading and which section of that
// heading it is.
type ArtifactSectionChange struct {
	Heading         string  `json:"heading"`
	Occurrence      int     `json:"occurrence"`
	Change          string  `json:"change" enum:"changed,added,removed,moved"`
	Place           string  `json:"place,omitempty" enum:"before_first_section,after_section"`
	AfterHeading    *string `json:"after_heading,omitempty"`
	AfterOccurrence *int    `json:"after_occurrence,omitempty"`
}

// ArtifactBlockChange names a block that differs.
type ArtifactBlockChange struct {
	ID     string `json:"id"`
	Type   string `json:"type"`
	Change string `json:"change" enum:"changed,added,removed"`
}
