package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestLostEditOnlyNamesVisibleParticipantsToLimitedEditors(t *testing.T) {
	t.Parallel()
	f := newNamedPersonFixture(t)
	created := f.send(t, http.MethodPost, "/api/v1/issues/"+f.issue+"/artifacts",
		map[string]string{"name": "draft.md", "content": "# Draft"}, accessOwner)
	namedPersonStatus(t, "create readable draft", created, http.StatusCreated)
	id := decodeBody[artifactUploadResponse](t, created).Artifact.ID
	silent := namedPersonSilent
	refusal := &docs.ErrEditLost{ArtifactID: id, Ops: []int{0}, Participants: []model.Actor{
		{Kind: "user", ID: namedPersonAuthor},
		{Kind: "user", ID: namedPersonSilent},
		{Kind: "session", ID: "silent-session", Owner: &silent},
	}}
	for _, row := range []struct {
		viewer model.Viewer
		count  int
	}{
		{model.Viewer{Person: accessOwner, Open: true, Sees: []string{namedPersonProject}}, 3},
		{model.Viewer{Person: accessRestricted, Restricted: true, Sees: []string{namedPersonProject}}, 1},
	} {
		r := httptest.NewRequest(http.MethodPost, "/api/v1/artifacts/"+id+"/edits", nil)
		r = r.WithContext(withHeldViewer(t.Context(), row.viewer))
		response := httptest.NewRecorder()
		(&server{deps: f.deps}).writeHandlerError(response, r, refusal)
		namedPersonStatus(t, "concurrent edit refusal", response, http.StatusConflict)
		body := decodeBody[editLostError](t, response)
		if len(body.Participants) != row.count || !strings.Contains(body.Error, namedPersonAuthor) ||
			strings.Contains(body.Error, namedPersonSilent) != row.viewer.Open ||
			strings.Contains(body.Error, "silent-session") != row.viewer.Open {
			t.Errorf("participants as %s: %s", row.viewer.Person, response.Body.String())
		}
	}
	if len(refusal.Participants) != 3 {
		t.Fatal("the limited response mutated the shared error")
	}
}
