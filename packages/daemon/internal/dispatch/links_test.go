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

	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
)

// The client reads an issue's links from Dispatch's answer for the issue (HTTPClient.IssueRow):
// each link's URL and kind, in Dispatch's order, and that the answer named its links (Issue.Links,
// Issue.LinksKnown), which the boot's read of a running issue's links takes (intake.DetailLinks).
// testdata/links/detail-acme-5768.json is the captured detail of ACME-5768, which links two pull
// requests, acme/widgets#5481 in its own repository and acme/deploy#6990 in another
// (testdata/links/README.md). The same answer with an empty list names no links; with no
// external_links, as a Dispatch release that serves none answers, or with a null, it says nothing
// of them.
//
// The faults it catches: a client that reads no external_links, under which the detail names no
// links and says nothing of them; one that drops or reorders a link; and one that reads an answer
// with no links named as one that names none.
func TestTheClientReadsTheLinksOfAnIssueFromItsDetail(t *testing.T) {
	t.Parallel()
	detail, err := os.ReadFile(filepath.Join("testdata", "links", "detail-acme-5768.json"))
	if err != nil {
		t.Fatalf("read detail-acme-5768.json: %v", err)
	}
	// linked is the captured member of the two links, which each row below but the capture
	// replaces; withLinks is the capture with that member replaced by links, "" for none.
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
