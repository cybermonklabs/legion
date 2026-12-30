package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const noTotal = -1

type sessionPage struct {
	ids   []string
	total int
	next  string
}

func sessionListServer(t *testing.T, d *listenerDeps) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(v1Routes(t, d))
	t.Cleanup(server.Close)
	return server
}

func getSessions(t *testing.T, server *httptest.Server, target string) *http.Response {
	t.Helper()
	base, err := url.Parse(server.URL + "/v1/sessions")
	if err != nil {
		t.Fatal(err)
	}
	reference, err := url.Parse(target)
	if err != nil {
		t.Fatalf("the target %q does not parse: %v", target, err)
	}
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, base.ResolveReference(reference).String(), nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatalf("GET %s: %v", target, err)
	}
	return response
}

func getSessionsRaw(t *testing.T, server *httptest.Server, rawQuery string) *http.Response {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, server.URL+"/v1/sessions?"+rawQuery, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatalf("GET /v1/sessions?%s: %v", rawQuery, err)
	}
	return response
}

func sessionPageOf(t *testing.T, response *http.Response, target string) sessionPage {
	t.Helper()
	header := response.Header
	rows := readFilteredQuery[[]listenerwire.SessionInfo](t, response, target, http.StatusOK)
	if rows == nil {
		t.Fatalf("GET %s answered null, want an array", target)
	}
	page := sessionPage{ids: make([]string, 0, len(rows)), total: noTotal}
	for _, row := range rows {
		page.ids = append(page.ids, row.SessionID)
	}
	switch totals := header.Values("Envoy-Total"); len(totals) {
	case 0:
	case 1:
		total, err := strconv.Atoi(totals[0])
		if err != nil {
			t.Fatalf("GET %s carries Envoy-Total %q, want a whole number", target, totals[0])
		}
		page.total = total
	default:
		t.Fatalf("GET %s carries Envoy-Total %q, want one value", target, totals)
	}
	switch links := header.Values("Link"); len(links) {
	case 0:
	case 1:
		linked, opened := strings.CutPrefix(links[0], "<")
		linked, closed := strings.CutSuffix(linked, `>; rel="next"`)
		if !opened || !closed || !strings.HasPrefix(linked, "/v1/sessions?") {
			t.Fatalf(`GET %s carries Link %q, want one </v1/sessions?...>; rel="next"`, target, links[0])
		}
		page.next = linked
	default:
		t.Fatalf("GET %s carries Link %q, want one value", target, links)
	}
	return page
}

func readSessionPage(t *testing.T, server *httptest.Server, target string) sessionPage {
	t.Helper()
	return sessionPageOf(t, getSessions(t, server, target), target)
}

func readSessionPages(t *testing.T, server *httptest.Server, first string) []sessionPage {
	t.Helper()
	var pages []sessionPage
	for target := first; target != ""; target = pages[len(pages)-1].next {
		if len(pages) == 20 {
			t.Fatalf("GET %s led past 20 pages", first)
		}
		pages = append(pages, readSessionPage(t, server, target))
	}
	return pages
}

func pageIDs(pages []sessionPage) [][]string {
	ids := make([][]string, 0, len(pages))
	for _, page := range pages {
		ids = append(ids, page.ids)
	}
	return ids
}

func pageTotals(pages []sessionPage) []int {
	totals := make([]int, 0, len(pages))
	for _, page := range pages {
		totals = append(totals, page.total)
	}
	return totals
}

func pageTokenOf(t *testing.T, page sessionPage) string {
	t.Helper()
	next, err := url.Parse(page.next)
	if err != nil || page.next == "" {
		t.Fatalf("the page's next link is %q (%v), want a target", page.next, err)
	}
	token := next.Query().Get("page_token")
	if token == "" {
		t.Fatalf("the next link %q carries no page_token", page.next)
	}
	return token
}

func awaitSessionCopy(t *testing.T, d *listenerDeps, want ...string) {
	t.Helper()
	testwait.Until(t, "the copy to list exactly "+strings.Join(want, ", "), func() (error, bool) {
		entries, err := d.sessions.List(sessionsListing...)
		if err != nil {
			return err, false
		}
		listed := make([]string, 0, len(entries))
		for _, entry := range entries {
			listed = append(listed, entry.SessionID)
		}
		return nil, slices.Equal(listed, want)
	})
}

func refusedSessionsQuery(t *testing.T, response *http.Response, target string, status int, code string, expected ...string) {
	t.Helper()
	answer := readFilteredQuery[listenerwire.APIError](t, response, target, status)
	if answer.Code != code || !slices.Equal(answer.Expected, expected) || answer.Error == "" {
		t.Errorf("GET %s = %+v, want code %q, expected %q and an error", target, answer, code, expected)
	}
}

func TestAPagedSessionListAnswersEachSessionOnceWhileSessionsRegisterAndLeave(t *testing.T) {
	t.Parallel()
	d, now := stalledSessionsRig(t)
	replica := stalledSessionsReplica(t, d.client, now)
	for _, id := range []string{"s5", "s2", "s6", "s1", "s4", "s3"} {
		register(t, d, id, session.SessionEntry{MachineID: "test-machine", Title: "worker " + id})
	}
	awaitSessionCopy(t, replica, "s1", "s2", "s3", "s4", "s5", "s6")
	servers := []*httptest.Server{sessionListServer(t, d), sessionListServer(t, replica)}

	first := readSessionPage(t, servers[0], "/v1/sessions?limit=2")
	register(t, d, "s1a", session.SessionEntry{MachineID: "test-machine", Title: "worker s1a"})
	register(t, d, "s7", session.SessionEntry{MachineID: "test-machine", Title: "worker s7"})
	if err := d.sessions.Delete(testwait.Context(t), "s4"); err != nil {
		t.Fatalf("delete s4: %v", err)
	}
	awaitSessionCopy(t, replica, "s1", "s1a", "s2", "s3", "s5", "s6", "s7")
	second := readSessionPage(t, servers[1], first.next)
	if err := d.sessions.Delete(testwait.Context(t), "s3"); err != nil {
		t.Fatalf("delete s3: %v", err)
	}
	awaitSessionCopy(t, d, "s1", "s1a", "s2", "s5", "s6", "s7")
	third := readSessionPage(t, servers[0], second.next)

	pages := []sessionPage{first, second, third}
	want := [][]string{{"s1", "s2"}, {"s3", "s5"}, {"s6", "s7"}}
	if got := pageIDs(pages); !slices.EqualFunc(got, want, slices.Equal) || first.next == "" || second.next == "" || third.next != "" {
		t.Fatalf("the pages of limit 2, read across two replicas while s1a and s7 registered and s4 and s3 left, are %v with next links %q, %q, %q;"+
			" want %v, with a next link on all but the last page", got, first.next, second.next, third.next, want)
	}
	if totals := pageTotals(pages); !slices.Equal(totals, []int{6, 6, 6}) {
		t.Errorf("the pages carry the totals %v, want 6 on each, the six sessions of the first page's snapshot", totals)
	}
	t.Run("round2LaggingReplica", probeLaggingSessionReplica)
}

func probeLaggingSessionReplica(t *testing.T) {
	d, _ := stalledSessionsRig(t)
	proxy := testnats.StartProxy(t, d.client.Conn.ConnectedUrl())
	replica, _ := stalledSessionsRigOn(t, proxy.URL())
	replica.clock = nil
	for _, id := range []string{"a", "c", "d"} {
		register(t, d, id, session.SessionEntry{MachineID: "test-machine", Title: "worker " + id})
	}
	awaitSessionCopy(t, replica, "a", "c", "d")
	current, lagging := sessionListServer(t, d), sessionListServer(t, replica)
	proxy.FreezeServerReplies()
	defer proxy.Restore()
	replica.sessions.Disconnected()
	register(t, d, "b", session.SessionEntry{MachineID: "test-machine", Title: "worker b"})

	const list = "/v1/sessions"
	currentBefore := readSessionPage(t, current, list)
	laggingBefore := readSessionPage(t, lagging, list)
	if !slices.Equal(currentBefore.ids, []string{"a", "b", "c", "d"}) || !slices.Equal(laggingBefore.ids, []string{"a", "c", "d"}) {
		t.Fatalf("control: current=%v lagging=%v, want [a b c d] and [a c d]", currentBefore.ids, laggingBefore.ids)
	}
	t.Logf("control: current=%v lagging=%v", currentBefore.ids, laggingBefore.ids)
	first := readSessionPage(t, current, list+"?limit=1")
	if !slices.Equal(first.ids, []string{"a"}) || first.total != 4 || first.next == "" {
		t.Fatalf("first page = %+v, want a, total 4 and a next link", first)
	}

	start := time.Now()
	response := getSessions(t, lagging, first.next)
	elapsed := time.Since(start)
	pages, next := []sessionPage{first}, first.next
	switch response.StatusCode {
	case http.StatusServiceUnavailable:
		if retries := response.Header.Values("Retry-After"); !slices.Equal(retries, []string{"5"}) {
			t.Errorf("lagging replica sent Retry-After %q, want one value of 5", retries)
		}
		answer := readFilteredQuery[listenerwire.APIError](t, response, first.next, http.StatusServiceUnavailable)
		if answer.Code != "refilling" || answer.Error != "envoy: the agent list is refilling; try again in a moment" {
			t.Errorf("lagging replica's 503 body = %+v", answer)
		}
		t.Logf("lagging continuation = HTTP 503 after %v, Retry-After=5, code=%s", elapsed, answer.Code)
	case http.StatusOK:
		second := sessionPageOf(t, response, first.next)
		if !slices.Equal(second.ids, []string{"b"}) || second.total != 4 || second.next == "" {
			t.Fatalf("lagging continuation = %+v, want b, total 4 and a next link", second)
		}
		t.Logf("lagging continuation = HTTP 200 after %v, IDs=%v, total=%d", elapsed, second.ids, second.total)
		pages, next = append(pages, second), second.next
	default:
		defer response.Body.Close()
		raw, _ := io.ReadAll(response.Body)
		t.Fatalf("lagging continuation = HTTP %d with %s, want 503 refilling or 200 with b", response.StatusCode, raw)
	}
	pages = append(pages, readSessionPages(t, current, next)...)
	currentAfter := readSessionPage(t, current, list)
	if !slices.Equal(currentAfter.ids, currentBefore.ids) {
		t.Fatalf("control: current membership changed from %v to %v", currentBefore.ids, currentAfter.ids)
	}
	want := [][]string{{"a"}, {"b"}, {"c"}, {"d"}}
	if !slices.EqualFunc(pageIDs(pages), want, slices.Equal) || !slices.Equal(pageTotals(pages), []int{4, 4, 4, 4}) {
		t.Fatalf("walk = %v with totals %v, want %v with total 4 on every page", pageIDs(pages), pageTotals(pages), want)
	}
	t.Logf("walk = %v, totals=%v, current after=%v", pageIDs(pages), pageTotals(pages), currentAfter.ids)
}

func probeLegacySessionBytes(t *testing.T) {
	d, now := stalledSessionsRig(t)
	now.advance(time.Unix(1798000000, 0).Sub(now.Now()))
	register(t, d, "probe-b", session.SessionEntry{MachineID: "box", Host: "host<&", Title: "review <&", Dir: "/tree/b", SelfSubscribed: true})
	register(t, d, "probe-a", session.SessionEntry{MachineID: "box", Dir: "/tree/a"})
	server := sessionListServer(t, d)
	for _, target := range []string{"/v1/sessions", "/v1/sessions?dir=%2Ftree%2Fb", "/v1/sessions?ids="} {
		response := getSessions(t, server, target)
		raw, err := io.ReadAll(response.Body)
		response.Body.Close()
		if err != nil || response.StatusCode != http.StatusOK || len(response.Header.Values("Link")) != 0 || len(response.Header.Values("Envoy-Total")) != 0 {
			t.Fatalf("GET %s: status %d, header %v, read error %v", target, response.StatusCode, response.Header, err)
		}
		t.Logf("legacy body %s %q", target, raw)
	}
}

func probeLegacySelectorsBeforePage(t *testing.T) {
	d, now := stalledSessionsRig(t)
	register(t, d, "g-stalled", session.SessionEntry{MachineID: "box", Dir: "/repo/tree", Title: "worker & review", SelfSubscribed: true})
	now.advance(90 * time.Second)
	for id, entry := range map[string]session.SessionEntry{
		"a-wrong-dir":   {MachineID: "box", Dir: "/other/tree", Title: "worker & review"},
		"b-wrong-title": {MachineID: "box", Dir: "/repo/tree", Title: "worker"},
		"c-not-in-ids":  {MachineID: "box", Dir: "/repo/tree", Title: "worker & review"},
		"e-live":        {MachineID: "box", Dir: "/repo/tree", Title: "worker & review"},
	} {
		register(t, d, id, entry)
	}
	server := sessionListServer(t, d)
	const first = "/v1/sessions?limit=1&ids=g-stalled,e-live,b-wrong-title,a-wrong-dir&dir=%2Frepo&title=%26+review"
	for _, tc := range []struct {
		target string
		ids    [][]string
		totals []int
	}{
		{first, [][]string{{"e-live"}}, []int{1}},
		{first + "&include=unresponsive", [][]string{{"e-live"}, {"g-stalled"}}, []int{2, 2}},
		{"/v1/sessions?ids=&limit=1", [][]string{{}}, []int{0}},
	} {
		pages := readSessionPages(t, server, tc.target)
		if !slices.EqualFunc(pageIDs(pages), tc.ids, slices.Equal) || !slices.Equal(pageTotals(pages), tc.totals) {
			t.Fatalf("GET %s walk = %v, totals=%v; want %v, totals=%v", tc.target, pageIDs(pages), pageTotals(pages), tc.ids, tc.totals)
		}
		t.Logf("GET %s walk = %v, totals=%v", tc.target, pageIDs(pages), pageTotals(pages))
	}
}

func probePagingRefusals(t *testing.T, server *httptest.Server) {
	excluded := make([]string, 201)
	for i := range excluded {
		excluded[i] = "s" + strconv.Itoa(i)
	}
	for _, tc := range []struct{ raw, key, code string }{
		{"limit=", "limit", ""},
		{"page_token=", "page_token", "page_token_invalid"},
		{"page_token=%ZZ", "page_token", "page_token_invalid"},
		{"limit=%ZZ", "limit", ""},
		{"limit=1&limit=1", "limit", ""},
		{"page_token=a&page_token=b", "page_token", "page_token_invalid"},
		{"machine=a&machine=a", "machine", ""},
		{"subagents=false&subagents=false", "subagents", ""},
		{"untitled=false&untitled=false", "untitled", ""},
		{"untitled=maybe", "untitled", ""},
		{"exclude_ids=a&exclude_ids=b", "exclude_ids", ""},
		{"exclude_ids=" + strings.Join(excluded, ","), "exclude_ids", ""},
	} {
		t.Run(tc.raw, func(t *testing.T) {
			response := getSessionsRaw(t, server, tc.raw)
			var answer struct {
				Code     string   `json:"code"`
				Expected []string `json:"expected"`
			}
			defer response.Body.Close()
			if err := json.NewDecoder(response.Body).Decode(&answer); err != nil {
				t.Fatalf("HTTP %d error body: %v", response.StatusCode, err)
			}
			if response.StatusCode != http.StatusBadRequest || answer.Code != tc.code || !slices.Equal(answer.Expected, []string{tc.key}) {
				t.Fatalf("HTTP %d with %+v, want 400, code %q, expected [%s]", response.StatusCode, answer, tc.code, tc.key)
			}
			t.Logf("HTTP %d, code=%q expected=%q", response.StatusCode, answer.Code, answer.Expected)
		})
	}
}

type beforePageReadClock struct {
	afterFirstCancel func()
}

func (c *beforePageReadClock) WithTimeout(ctx context.Context, bound time.Duration) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(ctx, bound)
	return ctx, func() {
		cancel()
		if action := c.afterFirstCancel; action != nil {
			c.afterFirstCancel = nil
			action()
		}
	}
}

func probeRecreatedSessionBucket(t *testing.T) {
	d, _ := stalledSessionsRig(t)
	d.clock = nil
	for _, id := range []string{"a", "b", "c"} {
		register(t, d, id, session.SessionEntry{MachineID: "test-machine", Title: "original " + id})
	}
	const firstTarget = "/v1/sessions?limit=1"
	server := sessionListServer(t, d)
	first := readSessionPage(t, server, firstTarget)
	if !slices.Equal(first.ids, []string{"a"}) || first.total != 3 || first.next == "" {
		t.Fatalf("original first page = %+v", first)
	}
	if second := readSessionPage(t, server, first.next); !slices.Equal(second.ids, []string{"b"}) || second.total != 3 {
		t.Fatalf("control: original continuation = %+v, want b and total 3", second)
	}

	replaced := false
	clk := &beforePageReadClock{afterFirstCancel: func() {
		js := d.client.JS()
		if err := js.DeleteKeyValue(bus.SessionBucket); err != nil {
			t.Fatalf("delete the session bucket: %v", err)
		}
		testnats.RecreateKeyValue(t, js, &natsgo.KeyValueConfig{Bucket: bus.SessionBucket, Replicas: 1, Storage: natsgo.FileStorage, TTL: time.Hour})
		if err := d.sessions.Rewatch(testwait.Context(t), d.client.Conn); err != nil {
			t.Fatalf("rewatch the replaced session bucket: %v", err)
		}
		for _, id := range []string{"c", "d"} {
			register(t, d, id, session.SessionEntry{MachineID: "test-machine", Title: "replacement " + id})
		}
		awaitSessionCopy(t, d, "c", "d")
		replaced = true
	}}
	reply := httptest.NewRecorder()
	request := httptest.NewRequestWithContext(testwait.Context(t), http.MethodGet, first.next, nil)
	sessionsHandler(clk, d.registry, d.sessions, nil, nil).ServeHTTP(reply, request)
	if !replaced {
		t.Fatal("control: the session bucket was not replaced before the page read")
	}
	if newFirst := readSessionPage(t, server, firstTarget); !slices.Equal(newFirst.ids, []string{"c"}) || newFirst.total != 2 {
		t.Fatalf("control: the replacement first page = %+v, want c and total 2", newFirst)
	}
	refusedSessionsQuery(t, getSessions(t, server, first.next), first.next, http.StatusBadRequest, "page_token_invalid", "page_token")
	t.Logf("old continuation after replacement: HTTP 400 page_token_invalid")

	if reply.Code == http.StatusOK {
		rows := sessionPageOf(t, reply.Result(), first.next)
		if slices.Equal(rows.ids, []string{"b"}) && rows.total == 3 && rows.next != "" {
			t.Logf("the in-flight continuation held the original snapshot: IDs=%v, Envoy-Total=%d", rows.ids, rows.total)
			return
		}
		t.Fatalf("the old continuation crossed the replacement: HTTP 200, IDs=%v, Envoy-Total=%d, want HTTP 400 page_token_invalid", rows.ids, rows.total)
	}
	refusedSessionsQuery(t, reply.Result(), first.next, http.StatusBadRequest, "page_token_invalid", "page_token")
}

func TestALaterPageWaitsUntilItsCopyHoldsEverySessionTheFirstPageCounted(t *testing.T) {
	t.Parallel()
	d, _ := stalledSessionsRig(t)
	proxy := testnats.StartProxy(t, d.client.Conn.ConnectedUrl())
	replica, _ := stalledSessionsRigOn(t, proxy.URL())
	replica.clock = nil
	for _, id := range []string{"a", "c", "d"} {
		register(t, d, id, session.SessionEntry{MachineID: "test-machine", Title: "worker " + id})
	}
	awaitSessionCopy(t, replica, "a", "c", "d")
	current, lagging := sessionListServer(t, d), sessionListServer(t, replica)
	proxy.FreezeServerReplies()
	t.Cleanup(proxy.Restore)
	register(t, d, "b", session.SessionEntry{MachineID: "test-machine", Title: "worker b"})
	if ids := readSessionPage(t, lagging, "/v1/sessions").ids; !slices.Equal(ids, []string{"a", "c", "d"}) {
		t.Fatalf("the lagging listener lists %v, want a, c and d: its copy must serve without b", ids)
	}

	first := readSessionPage(t, current, "/v1/sessions?limit=1")
	if !slices.Equal(first.ids, []string{"a"}) || first.total != 4 || first.next == "" {
		t.Fatalf("the first page of 1 holds %v with total %d and next link %q, want a, total 4 and a next link", first.ids, first.total, first.next)
	}
	behind := getSessions(t, lagging, first.next)
	if retry := behind.Header.Get("Retry-After"); retry != "5" {
		t.Errorf("the lagging listener's answer to the second page carries Retry-After %q, want 5", retry)
	}
	refusedSessionsQuery(t, behind, first.next, http.StatusServiceUnavailable, "refilling")
	pages := append([]sessionPage{first}, readSessionPages(t, current, first.next)...)
	if want := [][]string{{"a"}, {"b"}, {"c"}, {"d"}}; !slices.EqualFunc(pageIDs(pages), want, slices.Equal) {
		t.Errorf("the current listener answers the pages %v, want %v", pageIDs(pages), want)
	}

	proxy.Restore()
	if err := replica.sessions.WaitCopyHorizon(testwait.Context(t), d.sessions.CopyHorizon()); err != nil {
		t.Fatalf("wait for the lagging copy to hold the current copy's horizon: %v", err)
	}
	if caught := readSessionPage(t, lagging, first.next); !slices.Equal(caught.ids, []string{"b"}) || caught.total != 4 || caught.next == "" {
		t.Errorf("once its copy holds b, the lagging listener answers the second page with %v, total %d and next link %q; want b, total 4 and a next link",
			caught.ids, caught.total, caught.next)
	}

	proxy.FreezeServerReplies()
	replica.sessions.Disconnected()
	if ids := readSessionPage(t, lagging, "/v1/sessions").ids; !slices.Equal(ids, []string{"a", "b", "c", "d"}) {
		t.Errorf("a listener whose copy lost its stream lists %v without a limit, want a, b, c and d from the copy", ids)
	}
	refusedSessionsQuery(t, getSessions(t, lagging, "/v1/sessions?limit=1"), "/v1/sessions?limit=1", http.StatusServiceUnavailable, "refilling")
}

func TestAFilteredSessionPageLeadsPastTheSessionsItsSelectorsLeaveOut(t *testing.T) {
	t.Parallel()
	d, _ := stalledSessionsRig(t)
	for id, entry := range map[string]session.SessionEntry{
		"a1": {MachineID: "other-machine", Title: "worker"},
		"a2": {MachineID: "test-machine", Title: "build (@Scout subagent)"},
		"a3": {MachineID: "test-machine"},
		"a4": {MachineID: "test-machine", Title: "the caller"},
		"b1": {MachineID: "test-machine", Title: "reviewer"},
		"b2": {MachineID: "other-machine", Title: "reviewer"},
		"b3": {MachineID: "test-machine", Title: "notes (@Scout subagent) kept"},
		"c1": {MachineID: "test-machine", Title: "lead"},
	} {
		register(t, d, id, entry)
	}
	server := sessionListServer(t, d)

	unfiltered := readSessionPage(t, server, "/v1/sessions?limit=3")
	if !slices.Equal(unfiltered.ids, []string{"a1", "a2", "a3"}) || unfiltered.total != 8 || unfiltered.next == "" {
		t.Fatalf("the first unfiltered page of 3 holds %v with total %d and next link %q, want a1, a2 and a3, which the selectors below leave out, total 8 and a next link",
			unfiltered.ids, unfiltered.total, unfiltered.next)
	}
	const first = "/v1/sessions?limit=1&machine=test-machine&subagents=false&untitled=false&exclude_ids=a4"
	pages := readSessionPages(t, server, first)
	want := [][]string{{"b1"}, {"b3"}, {"c1"}}
	if got := pageIDs(pages); !slices.EqualFunc(got, want, slices.Equal) {
		t.Fatalf("GET %s and its next links read %v, want %v", first, got, want)
	}
	if totals := pageTotals(pages); !slices.Equal(totals, []int{3, 3, 3}) {
		t.Errorf("GET %s and its next links carry the totals %v, want 3 on each", first, totals)
	}
	t.Run("round2LegacySelectors", probeLegacySelectorsBeforePage)
}

func TestEachSessionSelectorLeavesOutOnlyTheSessionsItNames(t *testing.T) {
	t.Parallel()
	d, _ := stalledSessionsRig(t)
	for id, entry := range map[string]session.SessionEntry{
		"host":          {MachineID: "listener-1", Host: "box-1", Title: "on box-1 by its host"},
		"machine":       {MachineID: "box-1", Title: "on box-1 by its machine"},
		"other":         {MachineID: "box-2", Title: "on box-2"},
		"subagent":      {MachineID: "box-2", Title: "build (@Scout subagent)"},
		"subagent-word": {MachineID: "box-2", Title: "notes (@Scout subagent) later"},
		"subagent-bare": {MachineID: "box-2", Title: "(subagent)"},
		"untitled":      {MachineID: "box-2"},
	} {
		register(t, d, id, entry)
	}
	all := []string{"host", "machine", "other", "subagent", "subagent-bare", "subagent-word", "untitled"}
	server := sessionListServer(t, d)
	for _, test := range []struct {
		query string
		want  []string
	}{
		{"", all},
		{"machine=box-1", []string{"host", "machine"}},
		{"machine=listener-1", []string{"host"}},
		{"machine=box", []string{}},
		{"subagents=true&untitled=true", all},
		{"subagents=false", []string{"host", "machine", "other", "subagent-bare", "subagent-word", "untitled"}},
		{"untitled=false", []string{"host", "machine", "other", "subagent", "subagent-bare", "subagent-word"}},
		{"exclude_ids=other,unknown,host", []string{"machine", "subagent", "subagent-bare", "subagent-word", "untitled"}},
		{"machine=box-2&subagents=false&untitled=false&exclude_ids=other", []string{"subagent-bare", "subagent-word"}},
		{"dir=x&machine=box-2", []string{}},
	} {
		target := "/v1/sessions?" + test.query
		if page := readSessionPage(t, server, target); !slices.Equal(page.ids, test.want) || page.next != "" || page.total != noTotal {
			t.Errorf("GET %s lists %v with next link %q and total %d, want %v with neither a next link nor a total", target, page.ids, page.next, page.total, test.want)
		}
	}
}

func TestASessionListWithoutALimitAnswersTheWholeArrayAlone(t *testing.T) {
	t.Parallel()
	d, _ := stalledSessionsRig(t)
	for _, id := range []string{"s3", "s1", "s2"} {
		register(t, d, id, session.SessionEntry{MachineID: "test-machine", Title: "worker " + id, Dir: "/test/work"})
	}
	server := sessionListServer(t, d)
	answer := func(target string) ([]byte, http.Header) {
		t.Helper()
		response := getSessions(t, server, target)
		defer response.Body.Close()
		raw, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatalf("read GET %s: %v", target, err)
		}
		if response.StatusCode != http.StatusOK || response.Header.Values("Link") != nil {
			t.Fatalf("GET %s: status %d, Link %q; want 200 and no Link", target, response.StatusCode, response.Header.Values("Link"))
		}
		return raw, response.Header
	}

	whole, header := answer("/v1/sessions")
	if values := header.Values("Envoy-Total"); values != nil {
		t.Errorf("GET /v1/sessions carries Envoy-Total %q, want none", values)
	}
	if page := readSessionPage(t, server, "/v1/sessions"); !slices.Equal(page.ids, []string{"s1", "s2", "s3"}) {
		t.Fatalf("GET /v1/sessions lists %v, want every session in the order of its id", page.ids)
	}
	for _, target := range []string{"/v1/sessions?machine=test-machine", "/v1/sessions?title=%ZZ&dir=%2Ftest"} {
		if filtered, _ := answer(target); !bytes.Equal(filtered, whole) {
			t.Errorf("GET %s answered\n%s\nwant the bytes GET /v1/sessions answers:\n%s", target, filtered, whole)
		}
	}
	for _, target := range []string{"/v1/sessions?limit=3", "/v1/sessions?limit=1000"} {
		page, header := answer(target)
		if !bytes.Equal(page, whole) {
			t.Errorf("GET %s answered\n%s\nwant the bytes GET /v1/sessions answers:\n%s", target, page, whole)
		}
		if totals := header.Values("Envoy-Total"); !slices.Equal(totals, []string{"3"}) {
			t.Errorf("GET %s carries Envoy-Total %q, want 3", target, totals)
		}
	}
	t.Run("round2LegacyBytes", probeLegacySessionBytes)
}

func TestAPageTokenCarriesOnlyTheReadItsSelectorsMade(t *testing.T) {
	t.Parallel()
	d, _ := stalledSessionsRig(t)
	for _, id := range []string{"s1", "s2", "s3", "s4"} {
		register(t, d, id, session.SessionEntry{MachineID: "test-machine", Title: "worker " + id, Dir: "/test/work"})
	}
	server := sessionListServer(t, d)
	token := url.QueryEscape(pageTokenOf(t, readSessionPage(t, server, "/v1/sessions?limit=1&machine=test-machine")))

	for _, test := range []struct {
		query string
		want  []string
		next  bool
	}{
		{"limit=2&machine=test-machine&page_token=" + token, []string{"s2", "s3"}, true},
		{"machine=test-machine&page_token=" + token, []string{"s2", "s3", "s4"}, false},
		{"page_token=" + token + "&subagents=true&untitled=true&machine=test-machine&limit=1", []string{"s2"}, true},
	} {
		target := "/v1/sessions?" + test.query
		if page := readSessionPage(t, server, target); !slices.Equal(page.ids, test.want) || (page.next != "") != test.next || page.total != 4 {
			t.Errorf("GET %s lists %v with total %d and next link %q, want %v, total 4 and a next link %v", target, page.ids, page.total, page.next, test.want, test.next)
		}
	}
	for _, selectors := range []string{
		"",
		"machine=other-machine",
		"machine=test-machine&ids=",
		"machine=test-machine&ids=s2,s3",
		"machine=test-machine&include=unresponsive",
		"machine=test-machine&dir=%2Ftest",
		"machine=test-machine&title=worker",
		"machine=test-machine&subagents=false",
		"machine=test-machine&untitled=false",
		"machine=test-machine&exclude_ids=s9",
	} {
		target := "/v1/sessions?limit=1&" + selectors + "&page_token=" + token
		refusedSessionsQuery(t, getSessions(t, server, target), target, http.StatusBadRequest, "page_token_filters", "page_token")
	}
}

func TestASessionListRefusesAPagingKeyOrTokenItCannotRead(t *testing.T) {
	t.Parallel()
	d, _ := stalledSessionsRig(t)
	for _, id := range []string{"s1", "s2"} {
		register(t, d, id, session.SessionEntry{MachineID: "test-machine", Title: "worker " + id})
	}
	server := sessionListServer(t, d)
	t.Run("round2RawRefusals", func(t *testing.T) { probePagingRefusals(t, server) })
	t.Run("round2RecreatedBucket", probeRecreatedSessionBucket)
	issued := pageTokenOf(t, readSessionPage(t, server, "/v1/sessions?limit=1"))
	raw, err := base64.RawURLEncoding.DecodeString(issued)
	var fields map[string]any
	if err == nil {
		err = json.Unmarshal(raw, &fields)
	}
	if err != nil {
		t.Fatalf("decode the issued page token %q: %v", issued, err)
	}
	fields["stream"] = 1
	replaced, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	encoded := func(token string) string { return base64.RawURLEncoding.EncodeToString([]byte(token)) }

	for _, refused := range []struct {
		query string
		code  string
		key   string
	}{
		{"limit=0", "", "limit"},
		{"limit=1001", "", "limit"},
		{"limit=", "", "limit"},
		{"limit=%ZZ", "", "limit"},
		{"limit=1&limit=2", "", "limit"},
		{"page_token=", "page_token_invalid", "page_token"},
		{"page_token=%ZZ", "page_token_invalid", "page_token"},
		{"page_token=not-a-token%21", "page_token_invalid", "page_token"},
		{"limit=1&page_token=" + issued + "&page_token=" + issued, "page_token_invalid", "page_token"},
		{"page_token=" + encoded(`{"v":2,"after":"s1","selectors":"x","total":2}`), "page_token_invalid", "page_token"},
		{"page_token=" + encoded(`{"v":1,"after":"","selectors":"x","total":2}`), "page_token_invalid", "page_token"},
		{"page_token=" + encoded(`{"v":1,"after":"s1","selectors":"x","total":-1}`), "page_token_invalid", "page_token"},
		{"limit=1&page_token=" + encoded(string(replaced)), "page_token_invalid", "page_token"},
		{"machine=a&machine=b", "", "machine"},
		{"subagents=maybe", "", "subagents"},
		{"subagents=false&subagents=false", "", "subagents"},
		{"untitled=true&untitled=false", "", "untitled"},
	} {
		refusedSessionsQuery(t, getSessionsRaw(t, server, refused.query), "/v1/sessions?"+refused.query, http.StatusBadRequest, refused.code, refused.key)
	}
}

func TestAnEdgeCallersPagesHoldOnlyTheSessionsItMaySee(t *testing.T) {
	t.Parallel()
	d, _ := stalledSessionsRig(t)
	for id, project := range map[string]string{"a": "OUT", "b": "OTHER", "c": "OTHER", "d": "OUT"} {
		register(t, d, id, session.SessionEntry{MachineID: "test-machine", Title: "worker " + id, Projects: []string{project}})
	}
	handler := sessionsHandler(d.clk(), d.registry, d.sessions, nil, nil)
	var pages []sessionPage
	for target := "/v1/sessions?limit=1"; target != ""; target = pages[len(pages)-1].next {
		if len(pages) == 4 {
			t.Fatalf("the edge caller's pages ran past 4: %v", pageIDs(pages))
		}
		pages = append(pages, sessionPageOf(t, filteredQueryAtEdge(t, handler, target, "a", "OUT").Result(), target))
	}
	if want := [][]string{{"a"}, {"d"}}; !slices.EqualFunc(pageIDs(pages), want, slices.Equal) || !slices.Equal(pageTotals(pages), []int{2, 2}) {
		t.Errorf("an edge caller of project OUT read the pages %v with totals %v, want %v with total 2 on each", pageIDs(pages), pageTotals(pages), want)
	}
}

func TestAPrivateProjectsSessionNeitherFillsNorCountsInAPageOfATokenThatDoesNotNameIt(t *testing.T) {
	t.Parallel()
	const service = "ses_service_for_priv"
	rig := newPrivateRig(t)
	_, intruder := rig.ownedPrivRole(t)
	rig.makePrivate(t, "PRIV")
	rig.serviceSession(t, service)
	target := "/v1/sessions?limit=1&ids=" + privOwner + "," + service
	for _, reader := range []struct {
		name  string
		token string
		want  string
		total string
		next  bool
	}{
		{"the INFRA token", intruder, service, "1", false},
		{"a token naming PRIV (control)", rig.personToken("ses_priv_reader", "INFRA", "PRIV"), privOwner, "2", true},
	} {
		answer := rig.call(t, http.MethodGet, reader.token, target, "")
		rows := listed(t, answer)
		if _, shown := rows[reader.want]; len(rows) != 1 || !shown || answer.Header().Get("Envoy-Total") != reader.total || (answer.Header().Get("Link") != "") != reader.next {
			t.Errorf("%s's GET %s lists %d rows (%s shown: %t) with Envoy-Total %q and Link %q; want only %s, total %s and a next link %t",
				reader.name, target, len(rows), reader.want, shown, answer.Header().Get("Envoy-Total"), answer.Header().Get("Link"), reader.want, reader.total, reader.next)
		}
	}
}
