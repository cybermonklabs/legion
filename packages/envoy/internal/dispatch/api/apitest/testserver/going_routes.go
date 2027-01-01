//go:build testhooks

package testserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type GoingRoutesRig struct {
	Handler  http.Handler
	Server   *api.ServerForTest
	Database *store.Store
}

func (rig GoingRoutesRig) Ask(t *testing.T, login string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/going-requests", body, login)
}

func (rig GoingRoutesRig) Stream(t *testing.T, id, login, lastEventID string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, "/api/v2/going-requests/"+id+"/stream", nil)
	if login != "" {
		request.Header.Set("X-Dispatch-User", login)
	}
	if lastEventID != "" {
		request.Header.Set("Last-Event-ID", lastEventID)
	}
	response := httptest.NewRecorder()
	rig.Handler.ServeHTTP(response, request)
	return response
}

func (rig GoingRoutesRig) AskUnder(t *testing.T, token string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.AgentRequest(t, rig.Handler, http.MethodPost, "/api/v2/going-requests", body, token)
}

func (rig GoingRoutesRig) StreamUnder(t *testing.T, id, token string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, "/api/v2/going-requests/"+id+"/stream", nil)
	request.Header.Set("Authorization", "Bearer "+token)
	response := httptest.NewRecorder()
	rig.Handler.ServeHTTP(response, request)
	return response
}

func (rig GoingRoutesRig) AwaitTerminal(t *testing.T, id string) []string {
	t.Helper()
	var stored []core.GoingEventForTest
	testwait.Until(t, "the run to store its ending (the frames it holds)", func() (int, bool) {
		var err error
		stored, _, err = api.ServerReadGoingStreamForTest(rig.Server, context.Background(), id, 0)
		if err != nil {
			t.Fatalf("read the run's frames: %v", err)
		}
		return len(stored), len(stored) > 0 && stored[len(stored)-1].Event.Terminal()
	})
	rendered := make([]string, 0, len(stored))
	for _, frame := range stored {
		data, err := json.Marshal(frame.Event.Data)
		if err != nil {
			t.Fatalf("marshal frame %d: %v", frame.Sequence, err)
		}
		rendered = append(rendered, fmt.Sprintf("%d %s %s", frame.Sequence, frame.Event.Name, data))
	}
	return rendered
}

func SeedGoingProject(t *testing.T, handler http.Handler, project string) (string, string) {
	t.Helper()
	if created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]any{
		"key": project, "name": project + " project",
	}, "alice"); created.Code != http.StatusCreated {
		t.Fatalf("create project %s: status=%d body=%s", project, created.Code, created.Body.String())
	}
	const title = "The pelican migration"
	issue := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues", map[string]any{
		"project": project, "title": title, "spec": "# Spec\n\nThe pelicans arrive in spring.",
	}, "alice")
	if issue.Code != http.StatusCreated {
		t.Fatalf("create an issue in %s: status=%d body=%s", project, issue.Code, issue.Body.String())
	}
	return apitest.DecodeBody[struct {
		Key string `json:"key"`
	}](t, issue).Key, title
}
