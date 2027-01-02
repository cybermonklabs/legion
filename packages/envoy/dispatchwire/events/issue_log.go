package events

import (
	"encoding/json"

	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/dispatchwire/posts"
)

// IssueLogPayload holds the members of the payloads of the events that an issue's log prints: of an
// ask, a comment, a suggestion and a message, of a document, of a changed node, of an issue's
// status and of a pull request's attribution. Each event writes the members of its type, and a
// member it does not write is left at its zero value.
type IssueLogPayload struct {
	ID             string              `json:"id"`
	Under          string              `json:"under"`
	Body           *string             `json:"body"`
	Question       string              `json:"question"`
	Answer         *posts.AskAnswer    `json:"answer"`
	PreviousAnswer *posts.AskAnswer    `json:"previous_answer"`
	AskedOf        *string             `json:"asked_of"`
	EditedAt       *string             `json:"edited_at"`
	DeletedAt      *string             `json:"deleted_at"`
	DeletedBy      *issues.Actor       `json:"deleted_by"`
	Name           string              `json:"name"`
	Version        *ArtifactVersion    `json:"version"`
	Kind           string              `json:"kind"`
	Reason         string              `json:"reason"`
	FromVersion    *int                `json:"from_version"`
	ToVersion      *int                `json:"to_version"`
	Editors        []string            `json:"editors"`
	Artifact       *ArtifactName       `json:"artifact"`
	Nodes          []ChangedNode       `json:"nodes"`
	Status         string              `json:"status"`
	Forced         *IssueForced        `json:"forced"`
	Close          *IssueCloseDecision `json:"close"`
	Repo           string              `json:"repo"`
	Number         int                 `json:"number"`
	From           *string             `json:"from"`
	To             *string             `json:"to"`
	Source         string              `json:"source"`
}

// ArtifactVersion is the version that a document's event names: a number alone, as a review's
// event writes it, or the number with the version's summary, as artifact.version writes it.
type ArtifactVersion struct {
	Number  int     `json:"number"`
	Summary *string `json:"summary"`
}

// UnmarshalJSON reads a version written as a number or as an object.
func (v *ArtifactVersion) UnmarshalJSON(data []byte) error {
	if err := json.Unmarshal(data, &v.Number); err == nil {
		return nil
	}
	type object ArtifactVersion
	return json.Unmarshal(data, (*object)(v))
}

// ArtifactName names the document that a document's removal or restoration changed.
type ArtifactName struct {
	Name string `json:"name"`
}

// ChangedNode is one node of the issue's conversation tree that node.changed names: its address,
// kind and act, the node it stands under and the fields the change wrote.
type ChangedNode struct {
	Address string            `json:"address"`
	Kind    string            `json:"kind"`
	Act     string            `json:"act"`
	Under   string            `json:"under"`
	Fields  map[string]string `json:"fields"`
}

// IssueForced names the near copies that the create of an issue was forced past, none where the
// near-copy check did not answer.
type IssueForced struct {
	Past []string `json:"past"`
}

// IssueCloseDecision is how an issue was closed: its disposition, the issue it was folded into and
// the reason.
type IssueCloseDecision struct {
	Disposition string `json:"disposition"`
	FoldedInto  string `json:"folded_into"`
	Reason      string `json:"reason"`
}
