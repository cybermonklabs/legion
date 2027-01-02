package documents

import "encoding/json"

// ArtifactEditInput is the body of an edit of a live document: the operations as the caller wrote
// them, in order, then the summary, the precondition, the delete count and the actor.
type ArtifactEditInput[Actor any] struct {
	Ops          []json.RawMessage `json:"ops"`
	Summary      *string           `json:"summary,omitempty"`
	Precondition json.RawMessage   `json:"precondition,omitempty"`
	DeleteCount  *int64            `json:"delete_count,omitempty"`
	Actor        Actor             `json:"actor"`
}

// EditVersion is the version an edit wrote.
type EditVersion struct {
	Number int `json:"number"`
}

// EditBlockGuard names a typed block by its ID and the token it had.
type EditBlockGuard struct {
	ID    string `json:"id"`
	Token string `json:"token"`
}

// ArtifactEditAnswer is what Dispatch answers an edit. LostOps is absent when Dispatch confirmed
// that the edit survived, null when it could not confirm, and the numbers of the lost operations
// otherwise.
type ArtifactEditAnswer struct {
	Applied         int              `json:"applied"`
	Version         *EditVersion     `json:"version"`
	Changed         *bool            `json:"changed,omitempty"`
	UnchangedOps    []int            `json:"unchanged_ops,omitempty"`
	LostOps         json.RawMessage  `json:"lost_ops,omitempty"`
	Written         string           `json:"written,omitempty"`
	UnguardedBlocks []EditBlockGuard `json:"unguarded_blocks,omitempty"`
	Token           *string          `json:"token,omitempty"`
	Advice          json.RawMessage  `json:"advice,omitempty"`
}
