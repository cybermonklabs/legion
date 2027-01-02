package issues

import "github.com/sjawhar/envoy/dispatchwire/documents"

// PrimaryArtifact identifies the issue's primary document.
type PrimaryArtifact struct {
	PrimaryArtifactID string `json:"primary_artifact_id"`
}

// IssueArtifacts lists an issue's artifacts in the row type of the response.
type IssueArtifacts[Artifact any] struct {
	Artifacts []Artifact `json:"artifacts,omitzero"`
}

// PlanLookup holds the fields the named plan lookup reads from a v2 issue response.
type PlanLookup struct {
	PrimaryArtifact
	IssueArtifacts[documents.ArtifactLookupWithDeletion]
}
