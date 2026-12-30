package main

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	dispatchversions "github.com/sjawhar/envoy/internal/dispatch/versions"
)

var _ = declareSettingReaderCases(map[string]func(*testing.T){
	"DISPATCH_RERANKER": func(t *testing.T) {
		refusedWith(t, map[string]string{"DISPATCH_RERANKER": "reverse", "DISPATCH_RERANK_TIMEOUT": "500ms"}, "DISPATCH_TEST_HOOKS=1 required with DISPATCH_RERANKER=reverse")
		t.Run("router", func(t *testing.T) {
			database := storetest.Open(t)
			for _, statement := range []string{
				`insert into projects (key, name, default_assignee) values ('SAIL', 'Sailing', 'alice')`,
				`insert into issues (key, project_key, number, title, created_by, rank) values ('SAIL-1', 'SAIL', 1, 'Mariner charts', '{"kind":"user","id":"alice"}', 'U')`,
				`insert into comments (issue_key, author, body)
				select 'SAIL-1', '{"kind":"user","id":"alice"}', 'SAIL-1: the watch, part ' || n from generate_series(1, 3) n`,
			} {
				if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := database.DrainSearchItemsQueue(t.Context(), dispatchversions.HeadForm); err != nil {
				t.Fatal(err)
			}
			hits := func(rows map[string]string, q string) []string {
				t.Helper()
				response := httptest.NewRecorder()
				routerFor(t, resolveWith(t, rows), routes.AppContextOptions{Store: database}).ServeHTTP(response,
					signedIn(t, httptest.NewRequest(http.MethodGet, "/api/v1/search/results?"+url.Values{"q": {q}}.Encode(), nil), "alice"))
				var answer struct {
					RerankFallback string `json:"rerank_fallback"`
					Results        []struct{ ID string }
				}
				if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil || response.Code != http.StatusOK || answer.RerankFallback != "" {
					t.Fatalf("the search answered %d %s: %v", response.Code, response.Body.String(), err)
				}
				ids := make([]string, len(answer.Results))
				for i, result := range answer.Results {
					ids[i] = result.ID
				}
				return ids
			}
			reverse := map[string]string{"DISPATCH_RERANKER": "reverse", "DISPATCH_RERANK_TIMEOUT": "10s", "DISPATCH_TEST_HOOKS": "1"}
			for _, q := range []string{"SAIL-1 watch", "SAIL-1"} {
				want := hits(nil, q)
				if len(want) != 4 || want[0] != "SAIL-1" {
					t.Fatalf("%q with no reranker answered %v, want SAIL-1, which the query names, above its three comments", q, want)
				}
				if q != "SAIL-1" {
					slices.Reverse(want[1:])
				}
				if got := hits(reverse, q); !slices.Equal(got, want) {
					t.Errorf("%q with DISPATCH_RERANKER=reverse answered %v, want %v: SAIL-1 first, and the rest reversed unless the query is the key alone", q, got, want)
				}
			}
		})
	},
	"DISPATCH_AZURE_RERANK_ENDPOINT": func(t *testing.T) {
		refusedWith(t, map[string]string{"DISPATCH_RERANKER": "azure", "DISPATCH_AZURE_RERANK_ENDPOINT": "http://example.com"}, "DISPATCH_AZURE_RERANK_ENDPOINT")
	},
	"DISPATCH_AZURE_RERANK_DEPLOYMENT": func(t *testing.T) {
		refusedWith(t, map[string]string{"DISPATCH_RERANKER": "azure", "DISPATCH_AZURE_RERANK_ENDPOINT": "https://example.com"}, "DISPATCH_AZURE_RERANK_DEPLOYMENT")
	},
	"DISPATCH_RERANK_TIMEOUT": func(t *testing.T) {
		refusedWith(t, map[string]string{"DISPATCH_RERANK_TIMEOUT": "500ms"}, "DISPATCH_RERANKER")
	},
})

func TestRerankerSettingsAndCredentials(t *testing.T) {
	t.Parallel()
	if got := resolveWith(t, nil).Reranker; got.Client != nil || got.Timeout != 0 {
		t.Fatal("unset reranker must be disabled")
	}
	rows := map[string]string{
		"DISPATCH_RERANKER": "azure", "DISPATCH_RERANK_TIMEOUT": "500ms",
		"DISPATCH_AZURE_RERANK_ENDPOINT": "https://example.com", "DISPATCH_AZURE_RERANK_DEPLOYMENT": "example-rerank",
	}
	refusedWith(t, rows, "DISPATCH_RERANKER=azure needs the keyless Azure sign-in ("+azureKeylessNames+")")
	keyed := map[string]string{
		"DISPATCH_EMBEDDER": "azure", "DISPATCH_AZURE_EMBED_ENDPOINT": "https://embed.example.com",
		"DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE": "300000", "DISPATCH_AZURE_EMBED_KEY": "an-embedding-key",
	}
	if got := resolveWith(t, keyed).Embedder; got.Place != embed.PlaceAzure {
		t.Fatalf("control: the embedding key alone configures %+v, want the azure embedder", got)
	}
	maps.Copy(keyed, rows)
	refusedWith(t, keyed, "DISPATCH_RERANKER=azure needs the keyless Azure sign-in ("+azureKeylessNames+")")
	rows["DISPATCH_AZURE_TENANT_ID"] = "a1b2c3d4-aaaa-bbbb-cccc-112233445566"
	refusedWith(t, rows, "DISPATCH_AZURE_TENANT_ID set, DISPATCH_AZURE_CLIENT_ID, DISPATCH_AZURE_FEDERATED_TOKEN_FILE missing")
	rows["DISPATCH_AZURE_CLIENT_ID"] = "a1b2c3d4-aaaa-bbbb-cccc-112233445577"
	rows["DISPATCH_AZURE_FEDERATED_TOKEN_FILE"] = "/run/oidc/token"
	if got := resolveWith(t, rows).Reranker; got.Client == nil || got.Timeout != 500*time.Millisecond {
		t.Fatal("complete Azure reranker must select a client with its configured bound")
	}
	reverse := map[string]string{"DISPATCH_RERANKER": "reverse", "DISPATCH_RERANK_TIMEOUT": "500ms"}
	refusedWith(t, reverse, "DISPATCH_TEST_HOOKS=1 required with DISPATCH_RERANKER=reverse")
	reverse["DISPATCH_TEST_HOOKS"] = "1"
	if got := resolveWith(t, reverse).Reranker; got.Client == nil || got.Client.Identity() != "reverse" || got.Timeout != 500*time.Millisecond {
		t.Errorf("DISPATCH_RERANKER=reverse with DISPATCH_TEST_HOOKS=1 selects %+v, want the reverse kind with its configured bound", got)
	}
	reverse["DISPATCH_AZURE_RERANK_ENDPOINT"] = "https://example.com"
	refusedWith(t, reverse, "DISPATCH_AZURE_RERANK_ENDPOINT")
	delete(reverse, "DISPATCH_AZURE_RERANK_ENDPOINT")
	delete(reverse, "DISPATCH_RERANK_TIMEOUT")
	refusedWith(t, reverse, "DISPATCH_RERANK_TIMEOUT must be a positive Go duration below 15s")
	reverse["DISPATCH_RERANK_TIMEOUT"] = "15s"
	refusedWith(t, reverse, "DISPATCH_RERANK_TIMEOUT must be a positive Go duration below 15s")
}
