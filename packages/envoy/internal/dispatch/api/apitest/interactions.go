//go:build testhooks

package apitest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func ShutDownAtEnd(t testing.TB, service *docs.Service) {
	t.Helper()
	ctx := testwait.Context(t)
	testcleanup.Add(t, func() {
		if err := docstest.Shutdown(t, ctx, service); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
}

func ReplacementPrecondition(ctx context.Context, documentService docs.API, artifactID string) (*model.EditPrecondition, error) {
	_, token, err := documentService.TextWithToken(ctx, artifactID)
	if errors.Is(err, docs.ErrDocOutsideSchema) || errors.Is(err, docs.ErrDocSchema) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &model.EditPrecondition{Document: token}, nil
}

func ReplaceDocumentText(database *store.Store, documentService docs.API, artifactID, markdown string, actor model.Actor) (string, error) {
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	precondition, err := ReplacementPrecondition(ctx, documentService, artifactID)
	if err != nil {
		return "", err
	}
	joined, ledger := documentService.Join(ctx, tx)
	defer ledger.Discard()
	canonical, err := documentService.ReplaceText(joined, artifactID, markdown, actor, precondition)
	if err != nil {
		return "", err
	}
	return canonical.Markdown, ledger.Commit(ctx)
}

func SessionRequest(t testing.TB, handler http.Handler, method, target string, body any) *httptest.ResponseRecorder {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode session request: %v", err)
	}
	request := httptest.NewRequest(method, target, bytes.NewReader(data))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer agent-token")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func CreateInteractionIssue(t testing.TB, handler http.Handler, project, title, spec string) struct {
	Key               string `json:"key"`
	PrimaryArtifactID string `json:"primary_artifact_id"`
} {
	t.Helper()
	if response := DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": project, "name": project + " project",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	response := DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues", map[string]string{
		"project": project, "title": title, "spec": spec,
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", response.Code, response.Body.String())
	}
	return DecodeBody[struct {
		Key               string `json:"key"`
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}](t, response)
}

func SessionActor() map[string]any {
	return map[string]any{"kind": "session", "id": "session-0123456789abcdef"}
}

type FirstReplaceGate struct {
	docs.API
	FirstEntered  chan struct{}
	ReleaseFirst  chan struct{}
	SecondEntered chan struct{}
	first         sync.Once
	second        sync.Once
}

func (g *FirstReplaceGate) AcceptSuggestion(ctx context.Context, artifactID, commentID, markID, replacement string, actor model.Actor) (docs.AcceptedSuggestion, error) {
	first := false
	g.first.Do(func() {
		first = true
		close(g.FirstEntered)
	})
	if first {
		<-g.ReleaseFirst
	} else {
		g.second.Do(func() { close(g.SecondEntered) })
	}
	return g.API.AcceptSuggestion(ctx, artifactID, commentID, markID, replacement, actor)
}

func WaitForArtifactVersion(t *testing.T, handler http.Handler, artifactID string, number int) {
	t.Helper()
	what, read := artifactVersionRead(t, handler, artifactID, number)
	testwait.Until(t, what, read)
}

func AwaitArtifactVersionOn(t *testing.T, handler http.Handler, artifactID string, number int, clocks ...*clocktest.Fake) {
	t.Helper()
	what, read := artifactVersionRead(t, handler, artifactID, number)
	AwaitSettledOn(t, what, read, clocks...)
}

func artifactVersionRead(t *testing.T, handler http.Handler, artifactID string, number int) (string, func() (int, bool)) {
	what := fmt.Sprintf("artifact version %d of %s to settle (the status of its read)", number, artifactID)
	return what, func() (int, bool) {
		version := DispatchRequest(t, handler, http.MethodGet, fmt.Sprintf("/api/v2/artifacts/%s/versions/%d", artifactID, number), nil, "alice")
		return version.Code, version.Code == http.StatusOK
	}
}

func SettleArmed(t *testing.T, what string, clocks ...*clocktest.Fake) {
	t.Helper()
	AwaitSettledOn(t, what, func() (struct{}, bool) { return struct{}{}, true }, clocks...)
}

func LoadMarkProjection(t *testing.T, database *store.Store, artifactID, markID string) map[string]any {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("mark %q to reach the persisted document %s", markID, artifactID), func() (map[string]any, bool) {
		return FindMarkProjection(t, database, artifactID, markID)
	})
}

func FindMarkProjection(t *testing.T, database *store.Store, artifactID, markID string) (map[string]any, bool) {
	t.Helper()
	loaded, err := docs.NewPgVersioned(database).Load(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("load persisted document: %v", err)
	}
	document := crdt.New()
	if err := crdt.ApplyUpdateV1(document, loaded.Update, nil); err != nil {
		t.Fatalf("decode persisted document: %v", err)
	}
	value, found := document.GetMap("marks").Get(markID)
	if !found {
		return nil, false
	}
	projection, ok := value.(map[string]any)
	if !ok {
		t.Fatalf("mark projection = %#v, want object", value)
	}
	return projection, true
}

func CommentCreatedEventOf(t *testing.T, handler http.Handler, issueKey, id string) model.Event {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issueKey+"/events", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the events of %s: status=%d body=%s", issueKey, response.Code, response.Body.String())
	}
	var found []model.Event
	for _, event := range DecodeBody[[]model.Event](t, response) {
		if payload, _ := event.Payload.(map[string]any); event.Type == "comment.created" && payload["id"] == id {
			found = append(found, event)
		}
	}
	if len(found) != 1 {
		t.Fatalf("the events of %s hold %d comment.created of %s, want one: %s", issueKey, len(found), id, response.Body.String())
	}
	return found[0]
}
