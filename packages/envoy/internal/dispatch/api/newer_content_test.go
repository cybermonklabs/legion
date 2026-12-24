package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const newerContentWarning = "dispatch: API document holds an element this build cannot read"

func TestTheNewerContentHookWritesAnElementThisBuildDoesNotKnow(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{testHooks: false})
	issue := createArtifactIssue(t, handler)
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
		"name": "newer.md", "content": "before\n",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create document: status=%d body=%s", created.Code, created.Body.String())
	}
	base := "/api/v1/artifacts/" + decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, created).Artifact.ID
	hook := dispatchRequest(t, handler, http.MethodPost, base+"/_test/newer-content", nil, "alice")
	text := dispatchRequest(t, handler, http.MethodGet, base+"/text", nil, "alice")
	if hook.Code != http.StatusNotFound || text.Code != http.StatusOK {
		t.Fatalf("without the test hooks: the hook answered %d %s and /text %d %s, want 404 and the document unchanged", hook.Code, hook.Body.String(), text.Code, text.Body.String())
	}
}
