package dispatch

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch/dispatchtest"
)

func TestTheClientReadsTheLinksOfAnIssueFromItsDetail(t *testing.T) {
	t.Parallel()
	detail, err := os.ReadFile(filepath.Join("testdata", "links", "detail-acme-5768.json"))
	if err != nil {
		t.Fatalf("read detail-acme-5768.json: %v", err)
	}
	const linked = `"external_links": [
    {
      "url": "https://github.com/acme/widgets/pull/5481",
      "kind": "url"
    },
    {
      "url": "https://github.com/acme/deploy/pull/6990",
      "kind": "url"
    }
  ],
`
	if !bytes.Contains(detail, []byte(linked)) {
		t.Fatal("detail-acme-5768.json holds no external_links member of the two links to replace")
	}
	withLinks := func(links string) []byte {
		return bytes.Replace(detail, []byte(linked), []byte(links), 1)
	}
	for _, tc := range []struct {
		name  string
		body  []byte
		links []IssueLink
		known bool
	}{
		{name: "the captured detail", body: detail, known: true, links: []IssueLink{
			{URL: "https://github.com/acme/widgets/pull/5481", Kind: "url"}, {URL: "https://github.com/acme/deploy/pull/6990", Kind: "url"}}},
		{name: "no links", body: withLinks(`"external_links": [],` + "\n"), links: []IssueLink{}, known: true},
		{name: "no external_links member", body: withLinks("")},
		{name: "a null external_links", body: withLinks(`"external_links": null,` + "\n")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assertBearer(t, r)
				if r.Method != http.MethodGet || r.URL.Path != "/api/v2/issues/ACME-5768" || r.URL.RawQuery != "exclude=artifacts" {
					t.Errorf("request = %s %s?%s, want GET /api/v2/issues/ACME-5768?exclude=artifacts", r.Method, r.URL.Path, r.URL.RawQuery)
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write(tc.body)
			}))
			defer server.Close()

			got, err := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil)).IssueRow(context.Background(), "ACME-5768")
			if err != nil {
				t.Fatalf("read ACME-5768: %v", err)
			}
			if got.Key != "ACME-5768" || !reflect.DeepEqual(got.Links, tc.links) || got.LinksKnown != tc.known {
				t.Fatalf("ACME-5768 is %s with the links %+v, known %t; want the links %+v, known %t", got.Key, got.Links, got.LinksKnown, tc.links, tc.known)
			}
		})
	}
}

func TestIssueRowKeepsItsLinks(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assertBearer(t, r)
		if r.Method != http.MethodGet || r.URL.Path != "/api/v2/issues/ACME-1" || r.URL.RawQuery != "exclude=artifacts" {
			t.Fatalf("request = %s %s?%s, want GET /api/v2/issues/ACME-1?exclude=artifacts", r.Method, r.URL.Path, r.URL.RawQuery)
		}
		writeJSON(t, w, map[string]any{"key": "ACME-1", "external_links": []map[string]any{{"url": "https://github.com/acme/widgets/pull/70", "kind": "github_pr"}, {"url": "https://tracker.example/ACME-1"}}})
	}))
	defer server.Close()
	issue, err := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil)).IssueRow(context.Background(), "ACME-1")
	if err != nil {
		t.Fatalf("read the issue: %v", err)
	}
	want := []IssueLink{{URL: "https://github.com/acme/widgets/pull/70", Kind: "github_pr"}, {URL: "https://tracker.example/ACME-1"}}
	if !reflect.DeepEqual(issue.Links, want) {
		t.Fatalf("the links = %+v, want %+v", issue.Links, want)
	}
}
