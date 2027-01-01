//go:build testhooks

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/routes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	dispatchversions "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/versions"
)

var _ = declareSettingReaderCases(map[string]func(*testing.T){
	"DISPATCH_RERANKER": func(t *testing.T) {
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
			hits := func(rows map[string]string, q, asks string) []string {
				t.Helper()
				request := httptest.NewRequest(http.MethodGet, "/api/v1/search/results?"+url.Values{"q": {q}}.Encode(), nil)
				if asks != "" {
					request.Header.Set("Dispatch-Reranker", asks)
				}
				response := httptest.NewRecorder()
				routerFor(t, resolveWith(t, rows), routes.AppContextOptions{Store: database}).ServeHTTP(response, signedIn(t, request, "alice"))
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
			reverse := map[string]string{"DISPATCH_RERANKER": "reverse", "DISPATCH_RERANK_TIMEOUT": "10s"}
			every := map[string]string{"DISPATCH_RERANKER": "reverse", "DISPATCH_RERANK_TIMEOUT": "10s", "DISPATCH_RERANK_EVERY_SEARCH": "on"}
			for _, q := range []string{"SAIL-1 watch", "SAIL-1"} {
				fused := hits(nil, q, "on")
				if len(fused) != 4 || fused[0] != "SAIL-1" {
					t.Fatalf("%q with no reranker answered %v, want SAIL-1, which the query names, above its three comments", q, fused)
				}
				if got := hits(reverse, q, ""); !slices.Equal(got, fused) {
					t.Errorf("%q with DISPATCH_RERANKER=reverse and no ask answered %v, want the fused %v", q, got, fused)
				}
				want := slices.Clone(fused)
				if q != "SAIL-1" {
					slices.Reverse(want[1:])
				}
				for _, row := range []struct {
					name string
					rows map[string]string
					asks string
				}{{"the request's ask", reverse, "on"}, {"DISPATCH_RERANK_EVERY_SEARCH=on", every, ""}} {
					if got := hits(row.rows, q, row.asks); !slices.Equal(got, want) {
						t.Errorf("%q with DISPATCH_RERANKER=reverse and %s answered %v, want %v: SAIL-1 first, and the rest reversed unless the query is the key alone", q, row.name, got, want)
					}
				}
			}
		})
	},
})

func TestTheTestRerankerReversesThePageAndReadsItsTimeout(t *testing.T) {
	t.Parallel()
	reverse := map[string]string{"DISPATCH_RERANKER": "reverse", "DISPATCH_RERANK_TIMEOUT": "500ms"}
	if got := resolveWith(t, reverse).Reranker; got.Client == nil || got.Client.Identity() != "reverse" || got.Timeout != 500*time.Millisecond {
		t.Errorf("DISPATCH_RERANKER=reverse selects %+v, want the reverse kind with its configured bound", got)
	}
	reverse["DISPATCH_AZURE_RERANK_ENDPOINT"] = "https://example.com"
	refusedWith(t, reverse, "DISPATCH_AZURE_RERANK_ENDPOINT")
	delete(reverse, "DISPATCH_AZURE_RERANK_ENDPOINT")
	delete(reverse, "DISPATCH_RERANK_TIMEOUT")
	refusedWith(t, reverse, "DISPATCH_RERANK_TIMEOUT must be a positive Go duration below 15s")
	reverse["DISPATCH_RERANK_TIMEOUT"] = "15s"
	refusedWith(t, reverse, "DISPATCH_RERANK_TIMEOUT must be a positive Go duration below 15s")
}
