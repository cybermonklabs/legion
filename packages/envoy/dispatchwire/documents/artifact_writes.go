package documents

import "encoding/json"

// UploadPrecondition names the version token that an upload replaces.
type UploadPrecondition struct {
	Document string `json:"document"`
}

// ArtifactUploadInput is the JSON body of an upload of a document's text or of an empty document,
// with the writer in Actor.
type ArtifactUploadInput[Actor any] struct {
	Name         string              `json:"name"`
	Summary      *string             `json:"summary,omitempty"`
	Precondition *UploadPrecondition `json:"precondition,omitempty"`
	Actor        Actor               `json:"actor"`
	DeleteCount  *int64              `json:"delete_count,omitempty"`
	Content      *string             `json:"content,omitempty"`
}

// MarkdownRoundTripInput asks for the text that Dispatch would store for markdown. NewDocument
// applies the checks of a new document.
type MarkdownRoundTripInput struct {
	Markdown    string `json:"markdown"`
	NewDocument bool   `json:"new_document,omitempty"`
}

// FileRoundTripInput asks whether Dispatch accepts the Markdown file whose bytes File holds in
// standard base64.
type FileRoundTripInput struct {
	File        string `json:"file"`
	NewDocument bool   `json:"new_document,omitempty"`
}

// MarkdownRoundTrip is the text that Dispatch would store.
type MarkdownRoundTrip struct {
	Markdown string `json:"markdown"`
}

// LimitSet is the file bound of a Dispatch deployment and the words it refuses a larger file with.
type LimitSet struct {
	FileBytes    int64  `json:"file_bytes"`
	FileTooLarge string `json:"file_too_large"`
}

// ArtifactActor is who wrote an artifact or one of its versions, with the service a session acts
// as when it acts as one.
type ArtifactActor struct {
	Kind    string          `json:"kind"`
	ID      string          `json:"id"`
	Service string          `json:"service,omitempty"`
	Act     json.RawMessage `json:"act,omitempty"`
}

// ArtifactRow is an artifact as an upload, a rename, a restore or a list names it.
type ArtifactRow struct {
	ArtifactAddress
	CreatedBy ArtifactActor `json:"created_by"`
	Token     *string       `json:"token,omitempty"`
}

// ArtifactVersionRow is what Dispatch recorded of one version.
type ArtifactVersionRow struct {
	Number  int             `json:"number"`
	Authors []ArtifactActor `json:"authors"`
	Token   *string         `json:"token,omitempty"`
}

// ArtifactVersionRead is one artifact with the version that the read selected.
type ArtifactVersionRead struct {
	ArtifactRow
	SelectedVersion *ArtifactVersionRow `json:"selected_version,omitempty"`
}

// ArtifactUploadAnswer is the answer of an upload: the artifact, the version written and the
// write's advice, left undecoded for the caller's advice type.
type ArtifactUploadAnswer struct {
	Artifact ArtifactRow        `json:"artifact"`
	Version  ArtifactVersionRow `json:"version"`
	Advice   json.RawMessage    `json:"advice,omitempty"`
}

// LiveTextCount is the delete count of a document's live text.
type LiveTextCount struct {
	DeleteCount *int64 `json:"delete_count"`
}

// ArtifactActorInput is a body that names only its writer.
type ArtifactActorInput[Actor any] struct {
	Actor Actor `json:"actor"`
}

// ArtifactRenameInput is the body of a rename.
type ArtifactRenameInput[Actor any] struct {
	Name  string `json:"name"`
	Actor Actor  `json:"actor"`
}
