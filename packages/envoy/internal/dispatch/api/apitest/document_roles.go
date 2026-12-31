//go:build testhooks

package apitest

import (
	"net/http"
	"testing"
)

type issueRoleDocuments struct {
	PrimaryArtifactID      string `json:"primary_artifact_id"`
	VerificationArtifactID string `json:"verification_artifact_id"`
	PlanArtifactID         string `json:"plan_artifact_id"`
	DecisionsArtifactID    string `json:"decisions_artifact_id"`
}

func ReadIssueRoleDocuments(t *testing.T, handler http.Handler, key string) issueRoleDocuments {
	t.Helper()
	read := DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key, nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("read the issue %s: status=%d body=%s", key, read.Code, read.Body.String())
	}
	return DecodeBody[issueRoleDocuments](t, read)
}
