package api

import (
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/logtest"
)

func TestLandingSubscribersRespectTheirRoutesProjectVisibility(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault).
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	listenerURL, _ := newFakeListener(t,
		map[string][]string{"planner": {"notifications.dispatch.>"}},
		[]map[string]any{{"session_id": "planner", "title": "planner", "state": "live", "last_seen": 1800000000000}})
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour, envoyURL: listenerURL})
	key := createTestIssue(t, handler, "HIDE", "A private project's issue")
	document := createProjectDocument(t, handler, "HIDE", "notes.md", "# Private notes\n")
	seedExec(t, database, "the subscriber owners' project made private", `
		update projects set owner = 'alice', visibility = 'private' where key = 'HIDE'
	`)
	personToken := personalTokenHolding(t, database, model.ScopePerson)

	for _, read := range []struct {
		page, landing, route, retained string
		missing                        apicode.Code
	}{
		{
			page: "issue", landing: "/api/v1/landing?page=issue&key=" + key,
			route: "/api/v1/issues/" + key + "/subscribers", retained: "issue", missing: apicode.IssueNotFound,
		},
		{
			page: "document", landing: "/api/v1/landing?" + url.Values{
				"page": {"document"}, "project": {"HIDE"}, "slug": {document.Slug},
			}.Encode(),
			route: "/api/v1/artifacts/" + document.ID + "/subscribers", retained: "artifact", missing: apicode.ArtifactNotFound,
		},
	} {
		t.Run(read.page, func(t *testing.T) {
			refused := agentRequest(t, handler, http.MethodGet, read.route, nil, personToken)
			if code, _ := refusalOf(t, refused); refused.Code != http.StatusNotFound || code != read.missing.V1Name() {
				t.Fatalf("a person-scope token listing no project reads %s: status=%d body=%s, want 404 %s",
					read.route, refused.Code, refused.Body.String(), read.missing.V1Name())
			}

			mark := len(records.Records())
			hidden := landingFrom(t, read.landing, agentRequest(t, handler, http.MethodGet, read.landing, nil, personToken))
			part := hidden.partOf(t, read.page)
			if got := string(part["subscribers"]); got != "null" {
				t.Errorf("a person-scope token listing no project reads %s: page.%s.subscribers = %s, want null because its route answers 404",
					read.landing, read.page, got)
			}
			if got := string(part[read.retained]); got == "" || got == "null" {
				t.Errorf("GET %s left page.%s.%s = %s, want the unrelated route's answer retained", read.landing, read.page, read.retained, got)
			}
			if got := string(hidden.Shell["projects"]); got == "" || got == "null" {
				t.Errorf("GET %s left shell.projects = %s, want the shell retained", read.landing, got)
			}
			if named, _ := landingWarnings(records.Records()[mark:]); len(named) != 0 {
				t.Errorf("GET %s warned of %v, want a silent not-found", read.landing, named)
			}

			visible := dispatchRequest(t, handler, http.MethodGet, read.route, nil, "alice")
			if visible.Code != http.StatusOK {
				t.Fatalf("the project's owner reads %s: status=%d body=%s, want 200", read.route, visible.Code, visible.Body.String())
			}
			if rows := decodeBody[[]subscriber](t, visible); len(rows) != 1 || rows[0].SessionID != "planner" {
				t.Fatalf("the project's owner reads %s: subscribers=%+v, want planner", read.route, rows)
			}
			owner := readLanding(t, handler, read.landing).partOf(t, read.page)
			assertSameJSON(t, "page."+read.page+".subscribers", owner["subscribers"], visible.Body.Bytes())
		})
	}
}
