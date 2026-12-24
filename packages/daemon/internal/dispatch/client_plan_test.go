package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

func versionBlocksFixture(t *testing.T, name string) []byte {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "fixtures", "dispatch-version-blocks", name))
	if err != nil {
		t.Fatalf("read the fixture %s: %v", name, err)
	}
	return body
}

func fixtureAttribute(t *testing.T, body []byte, name string) map[string]string {
	t.Helper()
	var served struct {
		Blocks []struct {
			ID         string `json:"id"`
			Attributes []struct{ Name, Value, Kind string }
		} `json:"blocks"`
	}
	if err := json.Unmarshal(body, &served); err != nil {
		t.Fatalf("decode the fixture: %v", err)
	}
	found := map[string]string{}
	for _, block := range served.Blocks {
		for _, attribute := range block.Attributes {
			if attribute.Name == name {
				found[block.ID] = attribute.Kind + " " + attribute.Value
			}
		}
	}
	return found
}

func servingVersion(t *testing.T, status int, body []byte) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assertBearer(t, r)
		switch r.URL.Path + "?" + r.URL.RawQuery {
		case "/api/v1/artifacts/plan-1/versions/1?blocks=true&task-identities=true":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = w.Write(body)
		case "/api/v1/artifacts/plan-1?":
			writeJSON(t, w, map[string]any{"id": "plan-1", "issue_key": "ACME-1", "slug": "plan-md"})
		default:
			t.Fatalf("request = %s %s?%s", r.Method, r.URL.Path, r.URL.RawQuery)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

func TestPlanDocumentReadsTheParentOfATaskBlock(t *testing.T) {
	body := versionBlocksFixture(t, "plan-with-parent.json")
	const parent = "dispatch://ACME-1/artifact/plan-md#b-default"
	kinds := fixtureAttribute(t, body, "parent")
	if want := map[string]string{"t1": "block[] " + parent, "t2": "block[] " + parent, "t3": "block[] " + parent}; !reflect.DeepEqual(kinds, want) {
		t.Fatalf("the fixture's parent attributes = %v, want %v", kinds, want)
	}

	document, err := New(servingVersion(t, http.StatusOK, body).URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil)).PlanDocument(context.Background(), "plan-1", 1)
	if err != nil {
		t.Fatalf("read the plan at version 1: %v", err)
	}
	if document.IssueKey != "ACME-1" || document.Version != 1 {
		t.Fatalf("plan document = %+v, want version 1 of ACME-1's plan", document)
	}
	got := map[string]string{}
	texts := map[string]string{}
	for _, block := range document.Blocks {
		if value, ok := block.Attributes["parent"]; ok {
			got[block.ID] = value
		}
		texts[block.ID] = block.Text
	}
	if want := map[string]string{"t1": parent, "t2": parent, "t3": parent}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the parent of each task block = %v, want %v: default names none", got, want)
	}
	if want := map[string]string{"default": "Ship the parser.", "t1": "Read the grammar.", "t2": "Write the parser.", "t3": "Test the parser."}; !reflect.DeepEqual(texts, want) {
		t.Fatalf("the text of each task block = %v, want %v", texts, want)
	}
}

func TestPlanDocumentReadsTheOwnerOfATaskBlock(t *testing.T) {
	body := versionBlocksFixture(t, "plan-with-owner.json")
	owners := fixtureAttribute(t, body, "owner")
	if want := map[string]string{"f": "string architect"}; !reflect.DeepEqual(owners, want) {
		t.Fatalf("the fixture's owner attributes = %v, want %v", owners, want)
	}

	document, err := New(servingVersion(t, http.StatusOK, body).URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil)).PlanDocument(context.Background(), "plan-1", 1)
	if err != nil {
		t.Fatalf("read the plan at version 1: %v", err)
	}
	blocks := make([]plan.Block, len(document.Blocks))
	for i, block := range document.Blocks {
		blocks[i] = plan.Block(block)
	}
	read, err := plan.FromBlocks("plan-1", DocumentRef(document.IssueKey, false, "plan-md"), document.Version, blocks)
	if err != nil {
		t.Fatalf("read the plan from its blocks: %v", err)
	}
	tasks := map[string]plan.Task{}
	for _, task := range read.Tasks {
		tasks[task.ID] = task
	}
	if owner := tasks["f"].Owner; owner != "architect" {
		t.Errorf("f.Owner = %q, want architect (tasks %+v, elements %+v)", owner, read.Tasks, read.Elements)
	}
	for _, part := range []string{"f1", "f2"} {
		if of := tasks[part].PartOf; of != "f" {
			t.Errorf("%s.PartOf = %q, want f (tasks %+v, elements %+v)", part, of, read.Tasks, read.Elements)
		}
	}
}

func TestPlanDocumentAnswersAnOlderBuildsRefusal(t *testing.T) {
	body := versionBlocksFixture(t, "older-build-newer-content.json")
	var refused struct{ Code, Error string }
	if err := json.Unmarshal(body, &refused); err != nil || refused.Code != "DOC_NEWER_CONTENT" || refused.Error == "" {
		t.Fatalf("the fixture = %s (%v), want a DOC_NEWER_CONTENT refusal with its message", body, err)
	}
	_, err := New(servingVersion(t, http.StatusConflict, body).URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil)).PlanDocument(context.Background(), "plan-1", 1)
	var refusal *Error
	if !errors.As(err, &refusal) || refusal.Status != http.StatusConflict || refusal.Code != "DOC_NEWER_CONTENT" || refusal.Message != refused.Error {
		t.Fatalf("PlanDocument = %v, want Dispatch's 409 DOC_NEWER_CONTENT with its message %q", err, refused.Error)
	}
	if errors.Is(err, ErrNoBlocks) || Missing(err) {
		t.Fatalf("PlanDocument = %v, want neither ErrNoBlocks nor a missing version", err)
	}
}

func TestPlanDocumentReadsTheBlocksOfThatVersion(t *testing.T) {
	const markdown = "Intro.\n\n:::plan_task{#a steps=\"implementer reviewer\"}\nDo the change.\n\nThen check it.\n:::\n\n:::plan_task{#b}\nAnother task.\n:::\n"
	first := strings.Index(markdown, ":::plan_task{#a")
	firstEnd := strings.Index(markdown, ":::\n\n:::plan_task{#b") + len(":::")
	second := strings.Index(markdown, ":::plan_task{#b")
	secondEnd := len(markdown) - 1
	blocks := []map[string]any{
		{"id": "a", "block_id": "LEGION-12/plan-md#a@2", "type": "plan_task", "from": first, "to": firstEnd, "token": "sha256:a", "references": map[string]int{"comments": 0, "asks": 0},
			"attributes": []map[string]string{{"name": "steps", "value": "implementer reviewer", "kind": "string"}}},
		{"id": "b", "type": "plan_task", "from": second, "to": secondEnd, "token": "sha256:b", "references": map[string]int{"comments": 0, "asks": 0}},
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assertBearer(t, r)
		if r.Method != http.MethodGet {
			t.Fatalf("request = %s %s, want GET", r.Method, r.URL.Path)
		}
		switch r.URL.Path + "?" + r.URL.RawQuery {
		case "/api/v1/artifacts/plan-1/versions/3?blocks=true&task-identities=true", "/api/v1/artifacts/plan-2/versions/3?blocks=true&task-identities=true", "/api/v1/artifacts/plan-3/versions/3?blocks=true&task-identities=true":
			writeJSON(t, w, map[string]any{"markdown": markdown, "number": 3, "named": false, "blocks": blocks})
		case "/api/v1/artifacts/plan-1/versions/4?blocks=true&task-identities=true":
			writeJSON(t, w, map[string]any{"markdown": markdown, "number": 4, "named": false})
		case "/api/v1/artifacts/plan-1/versions/5?blocks=true&task-identities=true":
			writeJSON(t, w, map[string]any{"markdown": markdown, "number": 5, "blocks": []map[string]any{
				{"id": "a", "type": "plan_task", "from": first, "to": len(markdown) + 1, "token": "sha256:a"},
			}})
		case "/api/v1/artifacts/plan-1/versions/6?blocks=true&task-identities=true":
			writeJSON(t, w, map[string]any{"markdown": markdown, "number": 7, "blocks": blocks})
		case "/api/v1/artifacts/plan-1?":
			writeJSON(t, w, map[string]any{"id": "plan-1", "issue_key": "LEGION-12", "slug": "plan-md"})
		case "/api/v1/artifacts/plan-2?":
			writeJSON(t, w, map[string]any{"id": "plan-2", "issue_key": "LEGION-12", "slug": "plan-md", "role": "plan", "approval": map[string]any{
				"state": "approved", "latest_version": 3, "version": 3, "by": map[string]string{"kind": "session", "id": "ses_planner"},
				"kind": "plan_review", "carries_version": 2}})
		case "/api/v1/artifacts/plan-3?":
			writeJSON(t, w, map[string]any{"id": "plan-3", "issue_key": "LEGION-12", "slug": "plan-md", "role": "plan", "approval": map[string]any{
				"state": "approved", "latest_version": 3, "version": 3, "by": map[string]string{"kind": "session", "id": "ses_planner"},
				"kind": "plan_review", "carries_version": "x"}})
		case "/api/v1/artifacts/plan-1/versions/9?blocks=true&task-identities=true":
			writeJSONStatus(t, w, http.StatusNotFound, map[string]any{"code": "VERSION_NOT_FOUND", "error": "no version 9"})
		case "/api/v1/artifacts/plan-1/versions/10?blocks=true&task-identities=true":
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Content-Disposition", `attachment; filename="plan-v10.md"; filename*=UTF-8''plan-v10.md`)
			_, _ = w.Write([]byte(`{"markdown":"","number":10,"version":{"number":10},"blocks":[]}`))
		default:
			t.Fatalf("request = %s %s?%s", r.Method, r.URL.Path, r.URL.RawQuery)
		}
	}))
	defer server.Close()
	client := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil))

	document, err := client.PlanDocument(context.Background(), "plan-1", 3)
	if err != nil {
		t.Fatalf("read the plan at version 3: %v", err)
	}
	if document.ArtifactID != "plan-1" || document.IssueKey != "LEGION-12" || document.Version != 3 || len(document.Blocks) != 2 {
		t.Fatalf("plan document = %+v, want plan-1 of LEGION-12 at version 3 with two blocks", document)
	}
	task := document.Blocks[0]
	if task.ID != "a" || task.BlockID != "LEGION-12/plan-md#a@2" || task.Type != "plan_task" || task.Attributes["steps"] != "implementer reviewer" || len(task.Attributes) != 1 {
		t.Fatalf("block 0 = %+v, want plan_task a from version 2 with steps implementer reviewer", task)
	}
	if task.Text != "Do the change.\n\nThen check it." {
		t.Fatalf("block 0's text = %q, want its body", task.Text)
	}
	if other := document.Blocks[1]; other.ID != "b" || other.BlockID != "" || other.Text != "Another task." || len(other.Attributes) != 0 {
		t.Fatalf("block 1 = %+v, want plan_task b with no attributes and its body", other)
	}

	if _, err := client.PlanDocument(context.Background(), "plan-1", 4); !errors.Is(err, ErrNoBlocks) {
		t.Fatalf("a version answered with no blocks key = %v, want ErrNoBlocks", err)
	}
	if _, err := client.PlanDocument(context.Background(), "plan-1", 5); err == nil || errors.Is(err, ErrNoBlocks) || !strings.Contains(err.Error(), "block a") {
		t.Fatalf("a block outside its markdown = %v, want an error naming block a", err)
	}
	if _, err := client.PlanDocument(context.Background(), "plan-1", 6); err == nil || !strings.Contains(err.Error(), "version 7") {
		t.Fatalf("an answer of version 7 for version 6 = %v, want an error naming both", err)
	}
	if _, err := client.PlanDocument(context.Background(), "plan-1", 9); !Missing(err) {
		t.Fatalf("a version Dispatch does not have = %v, want its 404", err)
	}
	if document, err := client.PlanDocument(context.Background(), "plan-1", 10); !errors.Is(err, ErrStoredFile) {
		t.Fatalf("a file saved as JSON = %+v, %v; want ErrStoredFile, never a plan", document, err)
	}
	if _, err := client.PlanDocument(context.Background(), "plan-1", 0); err == nil {
		t.Fatal("version 0 was read, want a refusal before any request")
	}

	for _, row := range []struct{ name, artifact string }{
		{name: "an approval of kind plan_review that carries version 2", artifact: "plan-2"},
		{name: `an approval whose carries_version is "x"`, artifact: "plan-3"},
	} {
		t.Run(row.name, func(t *testing.T) {
			document, err := client.PlanDocument(context.Background(), row.artifact, 3)
			if err != nil {
				t.Fatalf("read the plan %s at version 3: %v, want it read whatever approval its artifact read carries", row.artifact, err)
			}
			if document.IssueKey != "LEGION-12" || len(document.Blocks) != 2 || document.Blocks[0].ID != "a" || document.Blocks[1].ID != "b" {
				t.Fatalf("plan document = %+v, want %s of LEGION-12 with its two blocks a and b", document, row.artifact)
			}
		})
	}
}

func TestPlanDocumentReadsANumericAttributeValue(t *testing.T) {
	const markdown = ":::plan_task{#a steps=\"implementer\" size=\"90\"}\nDo the change.\n:::\n"
	block := func(size any) map[string]any {
		return map[string]any{
			"id": "a", "type": "plan_task", "from": 0, "to": len(markdown) - 1, "token": "sha256:a",
			"references": map[string]int{"comments": 0, "asks": 0},
			"attributes": []map[string]any{
				{"name": "steps", "value": "implementer", "kind": "string"},
				{"name": "size", "value": size, "kind": "minutes"},
			},
		}
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assertBearer(t, r)
		switch r.URL.Path + "?" + r.URL.RawQuery {
		case "/api/v1/artifacts/plan-1/versions/1?blocks=true&task-identities=true":
			writeJSON(t, w, map[string]any{"markdown": markdown, "number": 1, "blocks": []map[string]any{block(90)}})
		case "/api/v1/artifacts/plan-1/versions/2?blocks=true&task-identities=true":
			writeJSON(t, w, map[string]any{"markdown": markdown, "number": 2, "blocks": []map[string]any{block(true)}})
		case "/api/v1/artifacts/plan-1?":
			writeJSON(t, w, map[string]any{"id": "plan-1", "issue_key": "LEGION-12", "slug": "plan-md"})
		default:
			t.Fatalf("request = %s %s?%s", r.Method, r.URL.Path, r.URL.RawQuery)
		}
	}))
	defer server.Close()
	client := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil))

	document, err := client.PlanDocument(context.Background(), "plan-1", 1)
	if err != nil {
		t.Fatalf("read a plan whose task carries a numeric size: %v", err)
	}
	if len(document.Blocks) != 1 {
		t.Fatalf("plan document = %+v, want its one task block", document)
	}
	task := document.Blocks[0]
	if want := map[string]string{"steps": "implementer", "size": "90"}; !reflect.DeepEqual(task.Attributes, want) {
		t.Fatalf("task attributes = %v, want %v: the size as its decimal text", task.Attributes, want)
	}
	if task.Text != "Do the change." {
		t.Fatalf("task text = %q, want its body", task.Text)
	}
	if _, err := client.PlanDocument(context.Background(), "plan-1", 2); err == nil || !strings.Contains(err.Error(), "neither a JSON string nor a JSON number") {
		t.Fatalf("a size served as true = %v, want a refusal naming it", err)
	}
}

func versionQueries(t *testing.T) (*HTTPClient, *[]string) {
	t.Helper()
	const markdown = ":::plan_task{#a steps=\"implementer\"}\nDo the change.\n:::\n"
	var queries []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assertBearer(t, r)
		switch r.URL.Path {
		case "/api/v1/artifacts/plan-1/versions/1":
			queries = append(queries, r.URL.RawQuery)
			writeJSON(t, w, map[string]any{"markdown": markdown, "number": 1, "blocks": []map[string]any{
				{"id": "a", "type": "plan_task", "from": 0, "to": len(markdown) - 1, "token": "sha256:a"},
			}})
		case "/api/v1/artifacts/plan-1":
			writeJSON(t, w, map[string]any{"id": "plan-1", "issue_key": "LEGION-12", "slug": "plan-md"})
		default:
			t.Fatalf("request = %s %s?%s", r.Method, r.URL.Path, r.URL.RawQuery)
		}
	}))
	t.Cleanup(server.Close)
	return New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil)), &queries
}

func TestTheGatesVersionReadAsksForNoTaskIdentities(t *testing.T) {
	client, queries := versionQueries(t)
	if _, err := client.VersionBlocks(context.Background(), "plan-1", 1); err != nil {
		t.Fatalf("the gate's read of version 1: %v", err)
	}
	if want := []string{"blocks=true"}; !reflect.DeepEqual(*queries, want) {
		t.Fatalf("the gate's version read asked %q, want %q", *queries, want)
	}
}

func TestThePlanReadAsksForTaskIdentities(t *testing.T) {
	client, queries := versionQueries(t)
	if _, err := client.PlanDocument(context.Background(), "plan-1", 1); err != nil {
		t.Fatalf("the plan read of version 1: %v", err)
	}
	if want := []string{"blocks=true&task-identities=true"}; !reflect.DeepEqual(*queries, want) {
		t.Fatalf("the plan read asked %q, want %q", *queries, want)
	}
}

// The plan read's version request waits planReadTimeout, where every other request waits
// requestTimeout (INFRA-9925). Dispatch stores the task starts of the version below each one this
// read asks for, but the first read of a long plan after it starts storing them walks the whole run
// and stores nothing until the walk ends: 3.1 s for 288 versions of 720 KB with 8 parsers on 16
// processors, so requestTimeout covers only about 800 such versions. The read of the plan's artifact
// and the gate's version read keep requestTimeout, and the shared client's timeout stays as it was.
func TestThePlanReadWaitsLongerThanAnyOtherRead(t *testing.T) {
	const markdown = ":::plan_task{#a steps=\"implementer\"}\nDo the change.\n:::\n"
	deadlines := map[string]time.Duration{}
	transport := BearerTransport(dispatchToken, roundTripFunc(func(r *http.Request) (*http.Response, error) {
		assertBearer(t, r)
		deadline, bounded := r.Context().Deadline()
		if !bounded {
			t.Fatalf("%s?%s carried no deadline", r.URL.Path, r.URL.RawQuery)
		}
		deadlines[r.URL.Path+"?"+r.URL.RawQuery] = time.Until(deadline)
		answer := map[string]any{"id": "plan-1", "issue_key": "LEGION-12", "slug": "plan-md"}
		if strings.HasSuffix(r.URL.Path, "/versions/1") {
			answer = map[string]any{"markdown": markdown, "number": 1, "blocks": []map[string]any{
				{"id": "a", "type": "plan_task", "from": 0, "to": len(markdown) - 1, "token": "sha256:a"},
			}}
		}
		body, err := json.Marshal(answer)
		if err != nil {
			t.Fatal(err)
		}
		return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Header: http.Header{"Content-Type": []string{"application/json"}},
			Body: io.NopCloser(strings.NewReader(string(body))), Request: r}, nil
	}))
	client := New("http://dispatch.example", dispatchtest.Contract, transport)
	if _, err := client.PlanDocument(context.Background(), "plan-1", 1); err != nil {
		t.Fatalf("the plan read: %v", err)
	}
	if _, err := client.VersionBlocks(context.Background(), "plan-1", 1); err != nil {
		t.Fatalf("the gate's version read: %v", err)
	}
	if client.timeout != requestTimeout {
		t.Fatalf("the shared client's timeout is %v after the plan read, want %v", client.timeout, requestTimeout)
	}
	planWaits := deadlines["/api/v1/artifacts/plan-1/versions/1?blocks=true&task-identities=true"]
	if planWaits <= planReadTimeout-2*time.Second || planWaits > planReadTimeout {
		t.Errorf("the plan read's version request waits %v, want about %v", planWaits, planReadTimeout)
	}
	for _, other := range []string{"/api/v1/artifacts/plan-1?", "/api/v1/artifacts/plan-1/versions/1?blocks=true"} {
		if waits, read := deadlines[other]; !read || waits > requestTimeout {
			t.Errorf("%s waits %v (sent: %t), want at most %v", other, waits, read, requestTimeout)
		}
	}
}
