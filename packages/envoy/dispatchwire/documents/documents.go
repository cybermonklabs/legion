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

// MarkdownRoundTripV2Input asks what Dispatch would store for a text, or for the bytes of a file.
type MarkdownRoundTripV2Input struct {
	Markdown    *string `json:"markdown" doc:"The text that an inline upload sends as its content. The body names this or file."`
	File        *[]byte `json:"file" doc:"The bytes of a file that an upload sends as its file part. The body names this or markdown."`
	NewDocument bool    `json:"new_document,omitempty"`
}

// MarkdownRoundTripResponse is the markdown that Dispatch would store for a text or a file.
type MarkdownRoundTripResponse struct {
	Markdown string `json:"markdown"`
}
