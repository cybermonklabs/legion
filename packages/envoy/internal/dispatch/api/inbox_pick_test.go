package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// inboxOpenRowEntry is one entry of testdata/inbox-open-row.json: an Inbox address, the folds a
// browser keeps and the rows its two reads answer, the landing query the dashboard sends for them,
// and the row the Inbox opens there. The search and the folds are the dashboard's to read, which
// web/src/features/inbox/inbox-open-row.test.ts holds to the query; this side reads the query.
type inboxOpenRowEntry struct {
	Name    string                     `json:"name"`
	Viewer  string                     `json:"viewer"`
	Now     time.Time                  `json:"now"`
	Asks    []inboxAsk                 `json:"asks"`
	Threads []displaymodel.MyReplyRow  `json:"threads"`
	Query   map[string]json.RawMessage `json:"query"`
	Opened  *string                    `json:"opened"`
}

// The Inbox picks the row its reading column opens for itself, from the rows its two reads
// answer (inboxColumnPick over the bands of features/inbox/inbox-list.ts), and the landing names
// that row before the page draws (inboxOpenRow), so the two are one rule written twice. Both are
// held to the one table: the dashboard's test reads each entry's address and folds, and holds the
// landing query it sends and the row its own pick opens to the entry; this one parses that query
// as the landing parses it, and holds the server's pick to the same row.
func TestInboxOpenRowMatchesTheSharedTable(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("testdata/inbox-open-row.json")
	if err != nil {
		t.Fatalf("read table: %v", err)
	}
	var entries []inboxOpenRowEntry
	if err := json.Unmarshal(raw, &entries); err != nil {
		t.Fatalf("parse table: %v", err)
	}
	if len(entries) == 0 {
		t.Fatal("the shared Inbox open-row table is empty")
	}
	for _, entry := range entries {
		t.Run(entry.Name, func(t *testing.T) {
			query := url.Values{}
			for name, value := range entry.Query {
				var one string
				if json.Unmarshal(value, &one) == nil {
					query.Set(name, one)
					continue
				}
				var many []string
				if err := json.Unmarshal(value, &many); err != nil {
					t.Fatalf("query %s is %s, want a string or a list of strings", name, value)
				}
				query[name] = many
			}
			target := "/api/v1/landing?" + query.Encode()
			response := httptest.NewRecorder()
			read, ok := parseLandingRequest(response, httptest.NewRequest(http.MethodGet, target, nil))
			if !ok {
				t.Fatalf("GET %s refused: %d %s", target, response.Code, response.Body.String())
			}
			if read.page != landingPageInbox {
				t.Fatalf("GET %s read page %q, want %q", target, read.page, landingPageInbox)
			}
			if !read.inbox.column {
				t.Fatalf("GET %s did not set column=1", target)
			}
			want := ""
			if entry.Opened != nil {
				want = *entry.Opened
			}
			if got := inboxOpenRow(entry.Viewer, entry.Now, entry.Asks, entry.Threads, read.inbox).id; got != want {
				t.Errorf("GET %s opens %q, want %q", target, got, want)
			}
		})
	}
}

// The landing of the Inbox names the row its reading column opens, picked from the rows the
// landing itself read: the Inbox page's asks, and the threads of the list the address shows. Two
// asks on one issue that resolves no priority stand in one band, newest first, so the newer opens
// unless the address names the older; a list the address narrows to nothing opens none, and so
// does the Dismissed view of a reader who has dismissed nothing, which reads its own threads.
func TestLandingNamesTheRowTheInboxOpens(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	createTestProject(t, handler, "LAND")
	issue := createSpecIssue(t, handler, "LAND", "# Spec\n\nAn issue the Inbox lists asks of.\n")
	ask := func(question string) string {
		t.Helper()
		asked := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks",
			map[string]any{"question": question, "actor": sessionActor()})
		if asked.Code != http.StatusCreated {
			t.Fatalf("ask on %s: status=%d body=%s", issue.Key, asked.Code, asked.Body.String())
		}
		return decodeBody[model.Ask](t, asked).ID
	}
	older := ask("Which branch does the landing read?")
	newer := ask("Which release carries the landing?")
	session, _ := sessionActor()["id"].(string)
	for _, row := range []struct {
		name   string
		query  url.Values
		opened *string
	}{
		{"every person's asks open the newest", url.Values{"assignee": {"everyone"}, "column": {"1"}}, &newer},
		{"the address's item opens the row it names", url.Values{"assignee": {"everyone"}, "item": {older}, "column": {"1"}}, &older},
		{"an agent's asks open the newest of them", url.Values{"assignee": {"everyone"}, "agent": {session}, "column": {"1"}}, &newer},
		{"another agent's asks open none", url.Values{"assignee": {"everyone"}, "agent": {"session-fedcba9876543210"}, "column": {"1"}}, nil},
		{"the Dismissed view of a reader who dismissed nothing opens none", url.Values{"assignee": {"everyone"}, "show": {"dismissed"}, "column": {"1"}}, nil},
		{"without column=1 the landing runs no pick", url.Values{"assignee": {"everyone"}}, nil},
		{"without column=1 even an address with item opens nothing", url.Values{"assignee": {"everyone"}, "item": {older}}, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			row.query.Set("page", landingPageInbox)
			target := "/api/v1/landing?" + row.query.Encode()
			inbox := membersOf(t, "page.inbox", readLanding(t, handler, target).Page["inbox"])
			opened := inbox["opened"]
			want, err := json.Marshal(row.opened)
			if err != nil {
				t.Fatalf("encode the row %v: %v", row.opened, err)
			}
			if string(opened) != string(want) {
				t.Errorf("GET %s: page.inbox.opened = %s, want %s", target, opened, want)
			}
			if row.opened == nil && string(inbox["opened_reads"]) != "null" {
				t.Errorf("GET %s: page.inbox.opened_reads = %s, want null", target, inbox["opened_reads"])
			}
		})
	}
}
