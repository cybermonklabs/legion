package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/toolspec"
)

func TestGoingRegistryFollowsLiveToolSpec(t *testing.T) {
	for i := range toolspec.DispatchTools {
		spec := &toolspec.DispatchTools[i]
		if spec.Name != "dispatch_issue_update" {
			continue
		}
		original := spec.Arguments
		t.Cleanup(func() { spec.Arguments = original })
		fields := append([]toolspec.ToolField{}, original...)
		spec.Arguments = append(fields, toolspec.ToolField{Name: "planted_field", Kind: toolspec.ToolFieldString})
		catalogue, err := buildGoingCatalogue((&server{}).routes(), apiV2)
		if err != nil {
			t.Fatal(err)
		}
		action, ok := catalogue.Lookup(spec.Name)
		if !ok || !reflect.DeepEqual(action.Request, spec.Arguments) {
			t.Fatalf("served catalogue lost the planted field: %+v", action)
		}
		return
	}
	t.Fatal("generated tool inventory does not contain dispatch_issue_update")
}

type candidateTestDoer func(*http.Request) (*http.Response, error)

func (d candidateTestDoer) Do(r *http.Request) (*http.Response, error) { return d(r) }

func candidateReadsForTest(t *testing.T) interface {
	goingCandidateRead(context.Context, GoingDoer, string, json.RawMessage) (agentwire.CallAnswer, error)
	goingPeopleCandidates(context.Context, GoingDoer, string, int) (agentwire.CallAnswer, error)
} {
	t.Helper()
	// Keep this control compilable on the base so a missing port fails the assertion.
	reader, ok := any(&server{}).(interface {
		goingCandidateRead(context.Context, GoingDoer, string, json.RawMessage) (agentwire.CallAnswer, error)
		goingPeopleCandidates(context.Context, GoingDoer, string, int) (agentwire.CallAnswer, error)
	})
	if !ok {
		t.Fatal("the server has no person-bound candidate read port")
	}
	return reader
}

func TestGoingCandidateReadsGrantNoWrite(t *testing.T) {
	var calls int
	reader := candidateReadsForTest(t)
	doer := candidateTestDoer(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Method != http.MethodGet || r.URL.Path != "/api/v2/issues/TEST-1" || r.URL.Query().Get("exclude") != "artifacts" {
			t.Fatalf("candidate read sent %s %s", r.Method, r.URL)
		}
		w := httptest.NewRecorder()
		http.NotFound(w, r)
		return w.Result(), nil
	})
	for _, name := range []string{"dispatch_issue_update", "GET /api/v2/issues/TEST-1", "dispatch_people"} {
		if _, err := reader.goingCandidateRead(t.Context(), doer, name, json.RawMessage(`{"issue":"TEST-1"}`)); err == nil {
			t.Errorf("%s was admitted as a read", name)
		}
	}
	if calls != 0 {
		t.Fatalf("refused reads reached the doer %d times", calls)
	}
	got, err := reader.goingCandidateRead(t.Context(), doer, "dispatch_read", json.RawMessage(`{"issue":"TEST-1"}`))
	if err != nil || calls != 1 || got.Status != http.StatusNotFound || len(got.Body) != 0 {
		t.Fatalf("person's refused read: calls=%d got=%+v err=%v", calls, got, err)
	}
}

func TestGoingCandidateReadsUsePersonRoutes(t *testing.T) {
	const id = "4bba4871-2eb3-4cfc-ac9c-78a6804c5be1"
	want := []string{
		"/api/v2/search-results?kind=issue&kind=document&limit=2&project=TEST&q=harbour",
		"/api/v1/issues/TEST-1/artifacts/notes",
		"/api/v2/artifacts/" + id + "?include=blocks",
		"/api/v1/people",
	}
	reader := candidateReadsForTest(t)
	doer := candidateTestDoer(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodGet || len(want) == 0 || r.URL.RequestURI() != want[0] {
			t.Fatalf("got %s %s; remaining reads %v", r.Method, r.URL.RequestURI(), want)
		}
		want = want[1:]
		w := httptest.NewRecorder()
		w.Header().Set("Content-Type", "application/json")
		body := `{"id":"` + id + `","kind":"doc"}`
		if strings.HasSuffix(r.URL.Path, "/people") {
			body = `[{"name":"Ada Lovelace","email":"ada@example.test"},{"name":"Ada Byron","email":"byron@example.test"},{"name":"Grace Hopper","email":"grace@example.test"}]`
		}
		_, _ = w.WriteString(body)
		return w.Result(), nil
	})
	for _, call := range []struct{ name, args string }{
		{"dispatch_search", `{"query":"harbour","limit":2,"kind":["issue","document"],"project":"TEST"}`},
		{"dispatch_doc_read", `{"issue":"TEST-1","artifact":"notes","blocks":true}`},
	} {
		if got, err := reader.goingCandidateRead(t.Context(), doer, call.name, json.RawMessage(call.args)); err != nil || got.Status != http.StatusOK || got.Cut {
			t.Fatalf("%s: %+v, %v", call.name, got, err)
		}
	}
	got, err := reader.goingPeopleCandidates(t.Context(), doer, "Ada", 2)
	if err != nil || got.Cut || !strings.Contains(string(got.Body), "ada@example.test") || !strings.Contains(string(got.Body), "byron@example.test") || strings.Contains(string(got.Body), "grace@example.test") || len(want) != 0 {
		t.Fatalf("people candidates: %+v, %v; remaining reads %v", got, err, want)
	}
}
