package issues

import (
	"net/url"
	"strconv"
)

// IssueAddress identifies an issue in a reference lookup.
type IssueAddress struct {
	Key string `json:"key"`
}

// IssueRefQuery asks the issue list for the issues linked to an external repository reference,
// as the list stood at AsOf when it is set, and at most Limit of them when it is not zero.
type IssueRefQuery struct {
	Ref, AsOf string
	Limit     int
}

// Values encodes the reference, the cut and the page size.
func (q IssueRefQuery) Values() url.Values {
	values := url.Values{"ref": {q.Ref}}
	if q.AsOf != "" {
		values.Set("as_of", q.AsOf)
	}
	if q.Limit != 0 {
		values.Set("limit", strconv.Itoa(q.Limit))
	}
	return values
}

// PlanArtifact identifies the issue's plan document.
type PlanArtifact struct {
	PlanArtifactID string `json:"plan_artifact_id"`
}

// DocumentLookup holds the document IDs of an issue.
type DocumentLookup struct {
	PrimaryArtifact
	PlanArtifact
}
