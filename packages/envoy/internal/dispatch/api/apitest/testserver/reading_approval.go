//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
)

func RequireSupersededByTheWrite(t *testing.T, handler http.Handler, fixture apitest.ReadingFixture, advice *TestWriteAdvice, what string) {
	t.Helper()
	approved := fixture.Approval.Version
	got := apitest.ReadApproval(t, handler, fixture.ArtifactID)
	if got.Approval == nil {
		t.Fatalf("%s: GET /api/v1/artifacts/%s answers no approval state at all", what, fixture.ArtifactID)
	}
	if got.Approval.State == "approved" && got.Approval.Version != nil && *got.Approval.Version == got.Approval.LatestVersion {
		t.Fatalf("%s: GET /api/v1/artifacts/%s answers the latest version %d approved, want no approval of it: the write changed more than a reading",
			what, fixture.ArtifactID, got.Approval.LatestVersion)
	}
	if superseded := advice.SupersededApproval; superseded == nil || superseded.ApprovedVersion != approved || superseded.Version != approved+1 || superseded.ApprovedBy != "alice" {
		t.Fatalf("%s: the write's advice reports the superseded approval %+v, want alice's approval of version %d superseded by version %d",
			what, advice.SupersededApproval, approved, approved+1)
	}
}
