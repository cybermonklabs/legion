package documents

import (
	"net/url"
	"strconv"
)

// SpecFormQuery selects the version of a document that GET /api/v2/artifacts/{id}/spec-form reads.
// A nil Version sends no version, and Dispatch reads the newest settled version.
type SpecFormQuery struct {
	Version *int `query:"version" min:"1" max:"2147483647"`
}

// Values encodes the version.
func (q SpecFormQuery) Values() url.Values {
	values := make(url.Values)
	if q.Version != nil {
		values.Set("version", strconv.Itoa(*q.Version))
	}
	return values
}

// SpecFormRead is the answer of GET /api/v2/artifacts/{id}/spec-form: the document and version that
// Dispatch read, whether a root of The Spec covers it and why (Scope, Root), the count of each kind
// of text it read, the findings with the total and the lines that word them, the list of terms of
// the root, each approved version under the root that Dispatch could not read, and whether the
// findings refuse an approval request of the document.
type SpecFormRead struct {
	ArtifactID      string            `json:"artifact_id"`
	Name            string            `json:"name"`
	Version         int               `json:"version"`
	InScope         bool              `json:"in_scope"`
	Scope           string            `json:"scope"`
	Plays           string            `json:"plays"`
	Root            *string           `json:"root"`
	Texts           map[string]int    `json:"texts"`
	Findings        []SpecFormFinding `json:"findings"`
	FindingsTotal   int               `json:"findings_total"`
	FindingLines    []string          `json:"finding_lines"`
	Terms           []SpecFormTerm    `json:"terms"`
	Unread          []SpecFormUnread  `json:"unread"`
	RefusesApproval bool              `json:"refuses_approval"`
}

// SpecFormFinding is one text that breaks the form of The Spec: the document, its version, the
// node and kind of the text, where it stands, the rule it breaks, why, and an excerpt of it.
type SpecFormFinding struct {
	Document   string `json:"document"`
	ArtifactID string `json:"artifact_id"`
	Version    int    `json:"version"`
	Node       string `json:"node"`
	Kind       string `json:"kind"`
	Where      string `json:"where"`
	Rule       string `json:"rule"`
	Detail     string `json:"detail"`
	Excerpt    string `json:"excerpt"`
}

// SpecFormTerm is one term of the list of terms of a root of The Spec, with its definition and the
// document, version and issue that define it.
type SpecFormTerm struct {
	Term       string `json:"term"`
	Definition string `json:"definition"`
	Document   string `json:"document"`
	Version    int    `json:"version"`
	Issue      string `json:"issue"`
}

// SpecFormUnread is an approved version of a document under the root that Dispatch could not read,
// with the line that says what that leaves out.
type SpecFormUnread struct {
	Document   string `json:"document"`
	ArtifactID string `json:"artifact_id"`
	Issue      string `json:"issue"`
	Version    int    `json:"version"`
	Line       string `json:"line"`
}
