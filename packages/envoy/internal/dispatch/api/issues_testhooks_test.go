//go:build testhooks

package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/xidwindowtest"
)

// A patch setting twenty external links reads their owners in one statement before its first
// write, so the read holds no transaction id (refuseTakenExternalLinks), reads no link by its URL
// on either side of that write, and writes the links in one statement, the batch that carries the
// delete of the links the issue held and the insert of every link it names (writeExternalLinks).
// A read or a write per link after the first write is twenty statements more in the transaction's
// xid window, which this test fails on; so does a patch that reads the owners a link at a time,
// or not before that write.
//
//nolint:paralleltest // the xid rig's Measure refuses a test that runs beside another test of the process (a parallel one fails before it measures).
func TestIssuePatchExternalLinksReadTheirOwnersBeforeTheFirstWrite(t *testing.T) {
	tracer := xidwindowtest.NewXidTracer()
	handler, database, _ := newTestServer(t, testServerOptions{tracer: tracer})
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "CORE", "name": "Core",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{"project": "CORE", "title": "Twenty links"}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create the issue: status=%d body=%s", created.Code, created.Body.String())
	}
	issue := decodeBody[model.Issue](t, created)
	links := make([]map[string]string, 20)
	for index := range links {
		links[index] = map[string]string{"url": fmt.Sprintf("https://github.com/acme/widgets/pull/%d", index+1)}
	}
	marked := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r.WithContext(xidwindowtest.MarkXid(r.Context())))
	})
	var answer *httptest.ResponseRecorder
	report := tracer.Measure(t, database.Pool, func() {
		answer = dispatchRequest(t, marked, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"external_links": links}, "alice")
	})
	if answer.Code != http.StatusOK {
		t.Fatalf("set twenty external links: status=%d body=%s, want 200", answer.Code, answer.Body.String())
	}
	if patched := decodeBody[model.Issue](t, answer); len(patched.ExternalLinks) != len(links) {
		t.Fatalf("the patched issue holds %d external links, want %d", len(patched.ExternalLinks), len(links))
	}

	var transactions []xidwindowtest.XidTransaction
	for _, window := range report.Windows {
		transactions = append(transactions, window.Transaction)
	}
	transactions = append(transactions, report.Unsighted...)
	var appending []xidwindowtest.XidTransaction
	for _, transaction := range transactions {
		if slices.ContainsFunc(transaction.Statements, func(statement xidwindowtest.XidStatement) bool {
			return strings.Contains(statement.SQL, "insert into events")
		}) {
			appending = append(appending, transaction)
		}
	}
	if len(appending) != 1 {
		t.Fatalf("the patch committed %d transactions appending an event, want 1", len(appending))
	}
	statements := make([]string, len(appending[0].Statements))
	for index, statement := range appending[0].Statements {
		statements[index] = strings.Join(strings.Fields(statement.SQL), " ")
	}
	first := slices.IndexFunc(statements, xidTakingStatement.MatchString)
	var listing strings.Builder
	for index, sql := range statements {
		listing.WriteString("\n  ")
		if index == first {
			listing.WriteString("-> ")
		}
		if len(sql) > 160 {
			sql = sql[:160] + "…"
		}
		listing.WriteString(sql)
	}
	if first < 0 {
		t.Fatalf("the event's transaction ran no write:%s", listing.String())
	}
	// Every read of issue_external_links by URL over the whole transaction: the owners read alone,
	// before the first write, and no read of one link on either side of it. The owners read joins
	// each owner's issue for its project, so a link owned by an issue the caller does not see is
	// answered as a link nobody holds.
	var byURL []int
	for index, sql := range statements {
		if strings.Contains(sql, "issue_external_links where url") || strings.Contains(sql, "where l.url") {
			byURL = append(byURL, index)
		}
	}
	switch {
	case len(byURL) != 1:
		t.Errorf("the transaction read issue_external_links by URL in statements %v, want one, the owners read:%s", byURL, listing.String())
	case byURL[0] >= first:
		t.Errorf("the transaction read the links' owners in statement %d, not before its first write in statement %d:%s", byURL[0], first, listing.String())
	case !strings.Contains(statements[byURL[0]], "where l.url = any"):
		t.Errorf("statement %d reads issue_external_links by one URL, want the read of every URL's owner (url = any):%s", byURL[0], listing.String())
	}
	var linkWrites []string
	for _, sql := range statements[first:] {
		if strings.Contains(sql, "delete from issue_external_links") || strings.Contains(sql, "insert into issue_external_links") {
			linkWrites = append(linkWrites, sql)
		}
	}
	if len(linkWrites) != 1 || !strings.Contains(linkWrites[0], "delete from issue_external_links") ||
		!strings.Contains(linkWrites[0], "insert into issue_external_links") {
		t.Errorf("the write phase wrote issue_external_links in %d statements, want 1 carrying its delete and its insert:%s", len(linkWrites), listing.String())
	}
}
