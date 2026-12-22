package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestGitHubAuthorityHooksReadAndAgeOnlyDurableState(t *testing.T) {
	t.Parallel()
	rig := newSnippetAuthorityRig(t, "PRIVATE")
	rig.connect(t, "alice", 10)
	answer, _ := snippetAnswer(t, rig.response(t, 0, "alice", snippetCommit, "main.go"))
	requireLines(t, answer, snippetCommit, 10, 12)
	read := func(process int, kind string) string {
		t.Helper()
		response := dispatchRequest(t, rig.handlers[process], http.MethodGet, "/api/v1/github/_test/authority?kind="+kind+"&repository="+snippetRepository+"&github_user_id=10", nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("authority %s: %d %s", kind, response.Code, response.Body.String())
		}
		return response.Body.String()
	}
	if generation := read(0, "generation"); !strings.Contains(generation, `"generation":"0"`) {
		t.Fatalf("uninvalidated generation: %s", generation)
	}
	before := read(0, "visibility")
	for _, kind := range []string{"visibility", "proof"} {
		aged := dispatchRequest(t, rig.handlers[0], http.MethodPost, "/api/v1/github/_test/age", map[string]any{
			"kind": kind, "repository": snippetRepository, "github_user_id": "10", "age_ms": 23 * 60 * 60 * 1000,
		}, "alice")
		if aged.Code != http.StatusNoContent {
			t.Fatalf("age %s: %d %s", kind, aged.Code, aged.Body.String())
		}
		if read(0, kind) != read(1, kind) {
			t.Fatal("processes read different durable times")
		}
	}
	if read(1, "visibility") == before {
		t.Fatal("aging left the durable visibility time unchanged")
	}
	for _, input := range []map[string]any{
		{"kind": "token", "github_user_id": "10", "expires_in_ms": -1000},
		{"kind": "pending_link", "person": "alice", "age_ms": 11 * 60 * 1000},
		{"kind": "read_claim", "repository": snippetRepository},
		{"kind": "denial", "repository": snippetRepository, "github_user_id": "20", "age_ms": 61000},
	} {
		// The fixtures write each otherwise unreachable durable state directly.
		switch input["kind"] {
		case "pending_link":
			seedExec(t, rig.database, "pending flow", `insert into github_pending_links (nonce,person,issuer,subject,connection_generation) values ('nonce','alice','issuer','alice',1)`)
		case "read_claim":
			if _, won, err := (store.GitHubSnippets{Pool: rig.database.Pool}).Claim(t.Context(), snippetRepository, "held-test"); err != nil || !won {
				t.Fatalf("claim: %v %v", won, err)
			}
		case "denial":
			seedExec(t, rig.database, "reader denial", `insert into github_reader_proofs values ('issuer','bob',20,1,1,$1,0,false,now())`, snippetRepository)
		}
		aged := dispatchRequest(t, rig.handlers[1], http.MethodPost, "/api/v1/github/_test/age", input, "alice")
		if aged.Code != http.StatusNoContent {
			t.Fatalf("age %v: %d %s", input["kind"], aged.Code, aged.Body.String())
		}
	}
	var expired bool
	if err := rig.database.Pool.QueryRow(t.Context(), `select access_expires_at <= now() from github_connections where github_user_id = 10`).Scan(&expired); err != nil || !expired {
		t.Fatalf("token aging did not reach durable state: %v %v", expired, err)
	}
	missing := dispatchRequest(t, rig.handlers[0], http.MethodPost, "/api/v1/github/_test/age", map[string]any{"kind": "visibility", "repository": "acme/absent", "age_ms": 1000}, "alice")
	if missing.Code != http.StatusNotFound || !strings.Contains(missing.Body.String(), "NOTHING_TO_AGE") {
		t.Fatalf("missing aging: %d %s", missing.Code, missing.Body.String())
	}
	missing = dispatchRequest(t, rig.handlers[0], http.MethodGet, "/api/v1/github/_test/authority?kind=visibility&repository=acme/absent", nil, "alice")
	if missing.Code != http.StatusNotFound {
		t.Fatalf("missing visibility: %d", missing.Code)
	}
}

func TestGitHubAuthorityHooksAreAbsentWithoutTestHooks(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	for _, target := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/github/_test/authority?kind=generation&repository=acme/widgets"},
		{http.MethodPost, "/api/v1/github/_test/age"},
	} {
		response := dispatchRequest(t, handler, target.method, target.path, nil, "alice")
		if response.Code != http.StatusNotFound {
			t.Fatalf("disabled hook %s: %d", target.path, response.Code)
		}
	}
}

func TestGitHubSnippetHeadersOnBothVersionsKeepOriginalValidationTime(t *testing.T) {
	t.Parallel()
	rig := newSnippetAuthorityRig(t, "PUBLIC")
	answer, _ := snippetAnswer(t, rig.response(t, 0, "alice", snippetCommit, "main.go"))
	requireLines(t, answer, snippetCommit, 10, 12)
	seedExec(t, rig.database, "aged visibility", `update github_repository_visibility set validated_at = now() - interval '23 hours'`)
	for _, version := range []string{"v1", "v2"} {
		target := strings.Replace(snippetTarget(snippetRepository, snippetCommit, "main.go", 10, 12), "v2", version, 1)
		response := dispatchRequest(t, rig.handlers[1], http.MethodGet, target, nil, "alice")
		answer, _ := snippetAnswer(t, response)
		requireLines(t, answer, snippetCommit, 10, 12)
		if response.Header().Get("Cache-Control") != "private, no-store" || response.Header().Get("X-Dispatch-Snippet-Repository-ID") != "3130" {
			t.Fatalf("%s headers: %v", version, response.Header())
		}
		var valid int64
		if _, err := fmt.Sscan(response.Header().Get("X-Dispatch-Snippet-Validity-Ms"), &valid); err != nil || valid <= 0 || valid > 3600000 {
			t.Fatalf("%s remaining validity: %d %v", version, valid, err)
		}
		if response.Header().Get("ETag") != "" {
			t.Fatal("snippet response permits conditional reuse")
		}
	}
}

func TestGitHubSnippetBothVersionSchemasDeclareAuthorityHeaders(t *testing.T) {
	t.Parallel()
	eachOpenAPIVersion(t, func(t *testing.T, version apiVersion) {
		var document struct {
			Paths map[string]map[string]struct {
				Responses map[string]struct {
					Headers map[string]any `json:"headers"`
				} `json:"responses"`
			} `json:"paths"`
		}
		if err := json.Unmarshal(renderOpenAPI(t, version), &document); err != nil {
			t.Fatal(err)
		}
		path := fmt.Sprintf("/api/v%d/repositories/{owner}/{repo}/snippet", version)
		headers := document.Paths[path]["get"].Responses["200"].Headers
		for _, name := range []string{"Cache-Control", "X-Dispatch-Snippet-Repository-ID", "X-Dispatch-Snippet-Validity-Ms"} {
			if headers[name] == nil {
				t.Fatalf("%s schema does not declare %s", path, name)
			}
		}
	})
}
