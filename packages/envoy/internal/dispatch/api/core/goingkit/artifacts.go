package goingkit

import (
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func ArtifactIssueKey(artifact model.Artifact) string {
	if artifact.IssueKey == nil {
		return ""
	}
	return *artifact.IssueKey
}
