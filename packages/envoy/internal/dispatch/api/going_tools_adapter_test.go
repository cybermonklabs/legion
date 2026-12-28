package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/toolspec"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestGoingRegistryFollowsLiveToolSpec(t *testing.T) {
	// Not parallel: Temporarily replaces the shared issue-update tool arguments.
	for i := range toolspec.DispatchTools {
		spec := &toolspec.DispatchTools[i]
		if spec.Name != "dispatch_issue_update" {
			continue
		}
		original := spec.Arguments
		testcleanup.Add(t, func() { spec.Arguments = original })
		fields := append([]toolspec.ToolField{}, original...)
		spec.Arguments = append(fields, toolspec.ToolField{Name: "planted_field", Kind: toolspec.ToolFieldString})
		tool, ok := goingtools.Lookup(spec.Name)
		if !ok || !reflect.DeepEqual(tool.Spec.Arguments, spec.Arguments) || len(tool.Routes) == 0 {
			t.Fatalf("shared registry lost the live field or its route: %+v", tool)
		}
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

func candidateReadForTest(ctx context.Context, doer GoingDoer, name string, raw json.RawMessage) (agentwire.CallAnswer, error) {
	allowIssue := func(keys []string) (map[string]bool, error) {
		return map[string]bool{"TEST-1": len(keys) == 1 && keys[0] == "TEST-1"}, nil
	}
	return (&server{}).goingReadCandidates(ctx, doer, name, raw, allowIssue, func(string, []string) (bool, error) {
		return false, errors.New("this fixture does not enumerate children")
	})
}

func TestGoingCandidateReadsGrantNoWrite(t *testing.T) {
	t.Parallel()
	var calls int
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
		if _, err := candidateReadForTest(t.Context(), doer, name, json.RawMessage(`{"issue":"TEST-1"}`)); err == nil {
			t.Errorf("%s was admitted as a read", name)
		}
	}
	for _, call := range []struct{ name, args string }{
		{"dispatch_read", `{"ref":"https://untrusted.example/issues/TEST-1"}`},
		{"dispatch_read", `{"issue":"TEST-1","project":"TEST"}`},
		{"dispatch_search", `{"query":"harbour","as_of":"2026-01-01T00:00:00Z"}`},
		{"dispatch_search", `{"query":"harbour","limit":50.5}`},
	} {
		if _, err := candidateReadForTest(t.Context(), doer, call.name, json.RawMessage(call.args)); err == nil {
			t.Errorf("%s admitted %s", call.name, call.args)
		}
	}
	if calls != 0 {
		t.Fatalf("refused reads reached the doer %d times", calls)
	}
	got, err := candidateReadForTest(t.Context(), doer, "dispatch_read", json.RawMessage(`{"issue":"TEST-1"}`))
	if err != nil || calls != 1 || got.Status != http.StatusNotFound || len(got.Body) != 0 {
		t.Fatalf("person's refused read: calls=%d got=%+v err=%v", calls, got, err)
	}
}

func TestGoingCandidateReadsUsePersonRoutes(t *testing.T) {
	t.Parallel()
	const id = "4bba4871-2eb3-4cfc-ac9c-78a6804c5be1"
	want := []string{
		"/api/v2/search-results?kind=issue&kind=document&limit=2&project=TEST&q=harbour",
		"/api/v1/issues/TEST-1/artifacts/notes",
		"/api/v2/artifacts/" + id + "?include=blocks",
		"/api/v1/people",
	}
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
		if got, err := candidateReadForTest(t.Context(), doer, call.name, json.RawMessage(call.args)); err != nil || got.Status != http.StatusOK || got.Cut {
			t.Fatalf("%s: %+v, %v", call.name, got, err)
		}
	}
	got, _, err := (&server{}).goingPeopleCandidates(t.Context(), doer, "Ada", 2)
	if err != nil || got.Cut || !strings.Contains(string(got.Body), "ada@example.test") || !strings.Contains(string(got.Body), "byron@example.test") || strings.Contains(string(got.Body), "grace@example.test") || len(want) != 0 {
		t.Fatalf("people candidates: %+v, %v; remaining reads %v", got, err, want)
	}
}

func TestGoingCandidateReadKeepsThePersonsProjectBoundary(t *testing.T) {
	t.Parallel()
	handler, database, deps, server := newRegisteredTestServer(t, testServerOptions{})
	const title = "Private candidate title not visible to Bob"
	issue := createInteractionIssue(t, handler, "VAULT", title, "Private plan target")
	parent := createInteractionIssue(t, handler, "OPEN", "Public plan parent", "Public plan")
	const visibleTitle = "Public child available to Bob"
	child := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "OPEN", "title": visibleTitle, "parent": parent.Key,
	}, "alice")
	if child.Code != http.StatusCreated {
		t.Fatalf("create visible child: %d %s", child.Code, child.Body)
	}
	move := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"parent": parent.Key}, "alice")
	if move.Code != http.StatusOK {
		t.Fatalf("parent private child: %d %s", move.Code, move.Body)
	}
	seedMember(t, database, deps, "bob", "full", "")
	seedExec(t, database, "make VAULT private", `update projects set owner='alice', visibility='private' where key='VAULT'`)
	var afterRead func()
	readAs := func(login, tool string, arguments map[string]string) agentwire.CallAnswer {
		t.Helper()
		raw, err := json.Marshal(arguments)
		if err != nil {
			t.Fatal(err)
		}
		caller, human, err := server.optionalActor(newDispatchRequest(t, http.MethodGet, "/api/v1/people", nil, login))
		if err != nil || !human {
			t.Fatalf("resolve %s: human=%t err=%v", login, human, err)
		}
		doer := candidateTestDoer(func(r *http.Request) (*http.Response, error) {
			res := dispatchRequest(t, handler, r.Method, r.URL.RequestURI(), nil, login)
			if afterRead != nil {
				afterRead()
			}
			return res.Result(), nil
		})
		ctx := withRequestViewer(server.requestContext(t.Context()), caller)
		got, err := server.goingCandidateRead(ctx, doer, caller, tool, raw)
		if err != nil {
			t.Fatalf("read as %s: %v", login, err)
		}
		return got
	}
	issueArgs := map[string]string{"issue": issue.Key}
	if got := readAs("alice", "dispatch_read", issueArgs); got.Status != http.StatusOK || !strings.Contains(string(got.Body), title) {
		t.Fatalf("owner cannot read the seeded issue: status=%d, body=%s", got.Status, got.Body)
	}
	if got := readAs("bob", "dispatch_read", issueArgs); got.Status != http.StatusNotFound || len(got.Body) != 0 {
		t.Fatalf("nonmember's candidate read: status=%d, body=%s", got.Status, got.Body)
	}
	docArgs := map[string]string{"artifact": issue.PrimaryArtifactID}
	if got := readAs("alice", "dispatch_doc_read", docArgs); got.Status != http.StatusOK || !strings.Contains(string(got.Body), "Private plan target") {
		t.Fatalf("owner cannot read the seeded document: status=%d, body=%s", got.Status, got.Body)
	}
	if got := readAs("bob", "dispatch_doc_read", docArgs); got.Status != http.StatusNotFound || len(got.Body) != 0 {
		t.Fatalf("nonmember's document candidate read: status=%d, body=%s", got.Status, got.Body)
	}
	children := map[string]string{"ref": "dispatch://" + parent.Key + "/children"}
	if got := readAs("alice", "dispatch_read", children); got.Status != http.StatusOK || !got.CompleteChildren || !strings.Contains(string(got.Body), title) {
		t.Fatalf("owner does not see her private child: status=%d, body=%s", got.Status, got.Body)
	}
	got := readAs("bob", "dispatch_read", children)
	var list struct{ Children []map[string]any }
	if got.Status != http.StatusOK || got.CompleteChildren || json.Unmarshal(got.Body, &list) != nil || len(list.Children) != 1 ||
		list.Children[0]["title"] != visibleTitle || len(list.Children[0]) != 3 || strings.Contains(string(got.Body), issue.Key) {
		t.Fatalf("nonmember should see only the public child without its subtree rollup: status=%d, body=%s", got.Status, got.Body)
	}
	afterRead = func() {
		seedExec(t, database, "end read access during the candidate read", `update projects set owner='alice', visibility='private' where key='OPEN'`)
	}
	if got := readAs("bob", "dispatch_read", children); got.Status != http.StatusNotFound || len(got.Body) != 0 || got.CompleteChildren {
		t.Fatalf("losing the parent's project after the detail read must hide the entire answer: %+v", got)
	}
}

func TestGoingCandidateBindingsAreMountedReads(t *testing.T) {
	t.Parallel()
	mounted := map[string]bool{}
	for _, route := range (&server{}).routes() {
		if route.Method == http.MethodGet && route.Read.Writes == readWritesNothing {
			mounted[route.Pattern] = true
		}
	}
	reads := goingtools.Reads()
	if len(reads) != 3 || !mounted[goingtools.People] {
		t.Fatalf("want three candidate tools and the people directory, got %d tools, directory=%t", len(reads), mounted[goingtools.People])
	}
	for _, tool := range reads {
		if len(tool.Routes) == 0 {
			t.Errorf("%s has no candidate route", tool.Spec.Name)
		}
		for _, route := range tool.Routes {
			if route.Method != http.MethodGet || !mounted[route.Pattern] {
				t.Errorf("%s binds %s %s, which is not a mounted read", tool.Spec.Name, route.Method, route.Pattern)
			}
		}
	}
}
