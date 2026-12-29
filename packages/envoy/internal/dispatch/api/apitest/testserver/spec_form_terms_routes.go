//go:build testhooks

package testserver

import (
	"net/http"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func RequireTerms(t *testing.T, handler http.Handler, artifactID string, want ...api.SpecFormTermForTest) {
	t.Helper()
	if want == nil {
		want = []api.SpecFormTermForTest{}
	}
	if got := SpecFormReadOf(t, handler, artifactID).Terms; !reflect.DeepEqual(got, want) {
		t.Fatalf("the list of terms of the read of %s = %#v, want %#v", artifactID, got, want)
	}
}

func ApproveRevisionThrough(t *testing.T, tree SpecFormTree, handler http.Handler, issue apitest.FormIssue, find, with string, number int) {
	t.Helper()
	apitest.ReviseDocument(t, tree.Handler, issue.PrimaryArtifactID, find, with, number)
	AwaitSettled(t, tree.Database, issue.PrimaryArtifactID)
	apitest.ApproveFormDocument(t, handler, issue.PrimaryArtifactID)
}

func ListedOf(t *testing.T, handler http.Handler, artifactID, term string) (api.SpecFormTermForTest, int) {
	t.Helper()
	var found api.SpecFormTermForTest
	count := 0
	for _, listed := range SpecFormReadOf(t, handler, artifactID).Terms {
		if listed.Term == term {
			found = listed
			count++
		}
	}
	return found, count
}
