package issues

import "encoding/json"

// Clearable is a member of a write that sets a value, clears it with JSON null, or stays out of
// the body when Set is false; Value is nil for null. Decoded from an answer, Set says whether the
// server sent the member at all.
type Clearable[T any] struct {
	Set   bool
	Value *T
}

// Keep is the Clearable that sets v.
func Keep[T any](v T) Clearable[T] { return Clearable[T]{Set: true, Value: &v} }

// Cleared is the Clearable that sends JSON null.
func Cleared[T any]() Clearable[T] { return Clearable[T]{Set: true} }

// IsZero reports a member left out, so a field tagged omitzero stays out of the body.
func (c Clearable[T]) IsZero() bool { return !c.Set }

// MarshalJSON writes the value, or null.
func (c Clearable[T]) MarshalJSON() ([]byte, error) {
	if c.Value == nil {
		return []byte("null"), nil
	}
	return json.Marshal(*c.Value)
}

// UnmarshalJSON reads the value, or null, and marks the member as sent.
func (c *Clearable[T]) UnmarshalJSON(data []byte) error {
	c.Set, c.Value = true, nil
	if string(data) == "null" {
		return nil
	}
	var v T
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	c.Value = &v
	return nil
}

// CreateInput is the body of POST /api/v2/issues that dispatch issue create sends. Advances and
// Labels point to an empty list when the caller clears them.
type CreateInput struct {
	Project    string            `json:"project"`
	Title      string            `json:"title"`
	Parent     *string           `json:"parent,omitempty"`
	Needs      []string          `json:"needs,omitempty"`
	Advances   *[]string         `json:"advances,omitempty"`
	External   *string           `json:"external,omitempty"`
	Force      *bool             `json:"force,omitempty"`
	Spec       *string           `json:"spec,omitempty"`
	Priority   *int              `json:"priority,omitempty"`
	Assignee   *string           `json:"assignee,omitempty"`
	Components json.RawMessage   `json:"components,omitempty"`
	Repo       *string           `json:"repo,omitempty"`
	DueDate    Clearable[string] `json:"due_date,omitzero"`
	Labels     *[]string         `json:"labels,omitempty"`
	Actor      *Actor            `json:"actor,omitempty"`
}

// Written is the issue that the answer of a create or an update of an issue holds, in the members
// that dispatch prints. Assignee, Repo and DueDate say whether the server sent the member: a
// server older than repository fields or due dates sends neither.
type Written struct {
	Key           string              `json:"key"`
	Project       string              `json:"project"`
	Title         string              `json:"title"`
	Status        string              `json:"status"`
	Priority      *int                `json:"priority"`
	Labels        []string            `json:"labels"`
	Assignee      Clearable[string]   `json:"assignee"`
	Route         *string             `json:"route"`
	Parent        *string             `json:"parent"`
	Advances      []Advance           `json:"advances"`
	Components    Components          `json:"components"`
	ExternalLinks []IssueExternalLink `json:"external_links"`
	Repo          Clearable[string]   `json:"repo"`
	ResolvedRepo  *string             `json:"resolved_repo"`
	DueDate       Clearable[string]   `json:"due_date"`
}

// Components is how an issue names the parts of its project's architecture that it changes: the
// mode explicit, none or inherit, the component ids, and the reason of none.
type Components struct {
	Mode   string   `json:"mode"`
	IDs    []string `json:"ids"`
	Reason *string  `json:"reason"`
}

// DuplicateCandidate is one open issue that a refused create is a near copy of, as 409
// POSSIBLE_DUPLICATE lists it.
type DuplicateCandidate struct {
	Key         string `json:"key"`
	Title       string `json:"title"`
	Status      string `json:"status"`
	Snippet     string `json:"snippet"`
	SharedTerms int    `json:"shared_terms"`
	Href        string `json:"href"`
}

// ClaimInput is the body of PUT and DELETE /api/v2/issues/{key}/claim.
type ClaimInput struct {
	Actor *Actor `json:"actor,omitempty"`
}

// Claimed is the answer of PUT and DELETE /api/v2/issues/{key}/claim: the issue's status, the claim
// it holds after the write, null after a release, and whether Legion's daemon moves its status.
type Claimed struct {
	Key                 string    `json:"key"`
	Status              string    `json:"status"`
	Claim               *HeldTime `json:"claim"`
	LegionManagedStatus bool      `json:"legion_managed_status"`
}

// HeldTime is when a claim was taken, as the server wrote it.
type HeldTime struct {
	At string `json:"at"`
}
