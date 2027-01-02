//go:build testhooks

package github_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	dispatchgithub "github.com/cybermonklabs/legion/dispatch/internal/github"
)

func TestGitHubAuthorityHooksAreAbsentWithoutTestHooks(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	for _, target := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/github/_test/authority?kind=generation&repository=acme/widgets"},
		{http.MethodPost, "/api/v1/github/_test/age"},
	} {
		response := apitest.DispatchRequest(t, handler, target.method, target.path, nil, "alice")
		if response.Code != http.StatusNotFound {
			t.Fatalf("disabled hook %s: %d", target.path, response.Code)
		}
	}
}

func TestTheReadClaimHookEndsEachClaimOnce(t *testing.T) {
	t.Parallel()
	rig := newSnippetAuthorityRig(t, "PUBLIC")
	if _, won, err := dispatchgithub.Claim(t.Context(), rig.database.Pool, apitest.SnippetRepository, "file"); err != nil || !won {
		t.Fatalf("claim a read: %t %v", won, err)
	}
	for _, want := range []int{http.StatusNoContent, http.StatusNotFound} {
		response := apitest.DispatchRequest(t, rig.handlers[0], http.MethodPost, "/api/v1/github/_test/age", map[string]string{"kind": "read_claim"}, "alice")
		if response.Code != want {
			t.Errorf("the hook that ends the claims answers %d %s, want %d", response.Code, response.Body, want)
		}
	}
}

func TestGitHubSnippetHeadersOnBothVersionsKeepOriginalValidationTime(t *testing.T) {
	t.Parallel()
	rig := newSnippetAuthorityRig(t, "PUBLIC")
	answer, _ := testserver.SnippetAnswer(t, rig.response(t, 0, "alice", apitest.SnippetCommit, "main.go"))
	requireLines(t, answer, apitest.SnippetCommit, 10, 12)
	apitest.SeedExec(t, rig.database, "aged visibility", `update github_repository_visibility set validated_at = now() - interval '23 hours'`)
	ofRepository := apitest.SnippetTarget(apitest.SnippetRepository, apitest.SnippetCommit, "main.go", 10, 12)
	for _, target := range []string{
		strings.Replace(ofRepository, "v2", "v1", 1), ofRepository, apitest.SnippetsTarget(apitest.SnippetRepository, apitest.SnippetCommit, "main.go", 10, 12),
	} {
		response := apitest.DispatchRequest(t, rig.handlers[1], http.MethodGet, target, nil, "alice")
		answer, _ := testserver.SnippetAnswer(t, response)
		requireLines(t, answer, apitest.SnippetCommit, 10, 12)
		if response.Header().Get("Cache-Control") != "private, no-store" || response.Header().Get("X-Dispatch-Snippet-Repository-ID") != "3130" {
			t.Fatalf("%s headers: %v", target, response.Header())
		}
		var valid int64
		if _, err := fmt.Sscan(response.Header().Get("X-Dispatch-Snippet-Validity-Ms"), &valid); err != nil || valid <= 0 || valid > 3600000 {
			t.Fatalf("%s remaining validity: %d %v", target, valid, err)
		}
		if response.Header().Get("ETag") != "" {
			t.Fatal("snippet response permits conditional reuse")
		}
	}
}

func TestGitHubSnippetBothVersionSchemasDeclareAuthorityHeaders(t *testing.T) {
	t.Parallel()
	testserver.EachOpenAPIVersion(t, func(t *testing.T, version core.ApiVersionForTest) {
		var document struct {
			Paths map[string]map[string]struct {
				Responses map[string]struct {
					Headers map[string]any `json:"headers"`
				} `json:"responses"`
			} `json:"paths"`
		}
		if err := json.Unmarshal(testserver.RenderOpenAPI(t, version), &document); err != nil {
			t.Fatal(err)
		}
		paths := []string{fmt.Sprintf("/api/v%d/repositories/{owner}/{repo}/snippet", version)}
		if version == core.ApiV2ForTest {
			paths = append(paths, "/api/v2/snippets")
		}
		for _, path := range paths {
			headers := document.Paths[path]["get"].Responses["200"].Headers
			for _, name := range []string{"Cache-Control", "X-Dispatch-Snippet-Repository-ID", "X-Dispatch-Snippet-Validity-Ms"} {
				if headers[name] == nil {
					t.Fatalf("%s schema does not declare %s", path, name)
				}
			}
		}
	})
}
