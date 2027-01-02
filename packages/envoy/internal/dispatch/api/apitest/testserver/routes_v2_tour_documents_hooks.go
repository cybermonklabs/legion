//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
)

func (tour *RouteTour) IssueDocument(t *testing.T, key, name, content string) model.Artifact {
	t.Helper()
	created := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v1/issues/"+key+"/artifacts", map[string]string{
		"name": name, "content": content,
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("upload %s to %s: %d %s", name, key, created.Code, created.Body.String())
	}
	document := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, created).Artifact
	AwaitSettled(t, tour.Database, document.ID)
	return document
}

func (tour *RouteTour) IssueFile(t *testing.T, key string) model.Artifact {
	t.Helper()
	created := apitest.MultipartRequest(t, tour.Handler, "/api/v1/issues/"+key+"/artifacts", map[string]string{"name": "tour-log.txt"},
		"tour-log.txt", "text/plain", []byte("A file the tour keeps.\n"), "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("upload a file to %s: %d %s", key, created.Code, created.Body.String())
	}
	return apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, created).Artifact
}

func (tour *RouteTour) AgentFile(t *testing.T, session string) model.Artifact {
	t.Helper()
	created := apitest.MultipartRequest(t, tour.Handler, "/api/v1/agents/"+session+"/artifacts", map[string]string{"name": "tour-report.txt"},
		"tour-report.txt", "text/plain", []byte("A report the tour hands an agent.\n"), "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("upload a file to %s: %d %s", session, created.Code, created.Body.String())
	}
	return apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, created).Artifact
}

func (tour *RouteTour) DocumentAsk(t *testing.T, document string) string {
	t.Helper()
	created := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v1/artifacts/"+document+"/asks", map[string]any{
		"question": "Which way does the document go?",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("ask on %s: %d %s", document, created.Code, created.Body.String())
	}
	return apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, created).ID
}

func (tour *RouteTour) DocumentComment(t *testing.T, document string) {
	t.Helper()
	created := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v1/artifacts/"+document+"/comments", map[string]any{
		"body": "A comment the tour reads back.",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("comment on %s: %d %s", document, created.Code, created.Body.String())
	}
}

func (tour *RouteTour) LatestVersion(t *testing.T, artifact string) int {
	t.Helper()
	var number int
	if err := tour.Database.Pool.QueryRow(t.Context(), `select max(number) from artifact_versions where artifact_id = $1`, artifact).Scan(&number); err != nil {
		t.Fatalf("read the newest version of %s: %v", artifact, err)
	}
	return number
}

func (tour *RouteTour) SlugOf(t *testing.T, artifact string) string {
	t.Helper()
	var slug string
	if err := tour.Database.Pool.QueryRow(t.Context(), `select slug from artifacts where id = $1`, artifact).Scan(&slug); err != nil {
		t.Fatalf("read the slug of %s: %v", artifact, err)
	}
	return slug
}

func (tour *RouteTour) FirstBlock(t *testing.T, document string) string {
	t.Helper()
	read := apitest.DispatchRequest(t, tour.Handler, http.MethodGet, "/api/v1/artifacts/"+document+"/blocks", nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("read the blocks of %s: %d %s", document, read.Code, read.Body.String())
	}
	blocks := apitest.DecodeBody[[]model.ArtifactBlock](t, read)
	if len(blocks) == 0 {
		t.Fatalf("the document %s holds no block", document)
	}
	return blocks[0].ID
}

func (tour *RouteTour) SubscribeToDocument(t *testing.T, document string) string {
	t.Helper()
	var project, slug string
	if err := tour.Database.Pool.QueryRow(t.Context(), `select project_key, slug from artifacts where id = $1`, document).Scan(&project, &slug); err != nil {
		t.Fatalf("read the document %s: %v", document, err)
	}
	return tour.subscriber(t, project, contracts.DispatchDocumentSubject(project, slug, ">"))
}

func (tour *RouteTour) UnloadableDocument(t *testing.T) string {
	t.Helper()
	document := tour.Document(t)
	AwaitSettled(t, tour.Database, document)
	tour.Set(t, sidebyside.State{Evicted: document})
	apitest.BreakHistory(t, tour.Database, document)
	return document
}
