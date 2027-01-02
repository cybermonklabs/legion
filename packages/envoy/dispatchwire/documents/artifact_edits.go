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
	LostOps         EditLostOps      `json:"lost_ops,omitzero"`
	Written         string           `json:"written,omitempty"`
	UnguardedBlocks []EditBlockGuard `json:"unguarded_blocks,omitempty"`
	Token           *string          `json:"token,omitempty"`
	Advice          json.RawMessage  `json:"advice,omitempty"`
}

// EditLostOps is the lost_ops member of an edit answer. Present is false when the answer left it
// out; Ops is nil when the answer held null and the numbers of the lost operations otherwise.
type EditLostOps struct {
	Present bool
	Ops     []int
}

// UnmarshalJSON reads null or an array of operation numbers.
func (l *EditLostOps) UnmarshalJSON(data []byte) error {
	*l = EditLostOps{Present: true}
	if string(data) == "null" {
		return nil
	}
	return json.Unmarshal(data, &l.Ops)
}

// MarshalJSON writes null when Ops is nil and the array of operation numbers otherwise.
func (l EditLostOps) MarshalJSON() ([]byte, error) {
	if l.Ops == nil {
		return []byte("null"), nil
	}
	return json.Marshal(l.Ops)
}

// IsZero reports that the answer left lost_ops out.
func (l EditLostOps) IsZero() bool { return !l.Present }
