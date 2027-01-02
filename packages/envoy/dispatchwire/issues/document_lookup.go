package issues

// IssueAddress identifies an issue in a reference lookup.
type IssueAddress struct {
	Key string `json:"key"`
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
