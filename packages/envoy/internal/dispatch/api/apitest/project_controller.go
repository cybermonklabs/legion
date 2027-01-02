//go:build testhooks

package apitest

import (
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const OtherControllerProject = "OTH"

func ControllerAPIPath(project string) string { return "/api/v1/projects/" + project + "/controller" }

// PublishControllers stores a published controller record for each project. Dispatch writes a
// project's feeds whether or not it has one.
func PublishControllers(t *testing.T, database *store.Store, projects ...string) {
	t.Helper()
	for revision, project := range projects {
		if _, err := database.Pool.Exec(t.Context(), `
			insert into project_controllers (project_key, session, written_at, publication_revision, published_session)
			values ($1, null, now(), $2, null)`, project, revision+1); err != nil {
			t.Fatalf("publish the controller record of %s: %v", project, err)
		}
	}
}

func ControllerReadPath(project string) string { return "/api/v2/projects/" + project + "/controller" }

type ControllerAPIRecord struct {
	Session       *string    `json:"session"`
	StatusSession *string    `json:"status_session"`
	WrittenAt     *time.Time `json:"written_at"`
	Revision      *int64     `json:"revision"`
}

type ControllerAPIPayload struct {
	model.Issue
	P0Role string `json:"p0_role"`
}

func ControllerIssueBody(project, title string, fields map[string]any) map[string]any {
	body := map[string]any{"project": project, "title": title, "force": true}
	for key, value := range fields {
		body[key] = value
	}
	return body
}

type ControllerP0Case struct {
	Name, Key string
	Body      map[string]any
	Own       *int
	Parent    *string
}

func (c ControllerP0Case) Request() (method, path string) {
	if c.Key == "" {
		return http.MethodPost, "/api/v2/issues"
	}
	return http.MethodPatch, "/api/v2/issues/" + c.Key
}
