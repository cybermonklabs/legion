//go:build testhooks

package routedrives

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

var sightProjectNames = map[string]string{apitest.SightSeen: "Seen", apitest.SightHidden: "Hidden", "EMPTY": "Empty"}

func (f *SightFixture) HiddenMarkers() []string {
	issues, ids := f.hiddenIDs()
	return slices.Concat([]string{apitest.SightHidden}, issues, ids, f.WalkMarkers)
}

func (f *SightFixture) hiddenIDs() (issues, ids []string) {
	for kind, planted := range f.PlantedIDs {
		if kind == "issue" {
			issues = append(issues, planted...)
		} else {
			ids = append(ids, planted...)
		}
	}
	issues = append(issues, f.Hidden.Issue, f.HiddenChild)
	ids = append(ids, f.Hidden.Document, f.Hidden.Ask, f.Hidden.Comment, f.Hidden.Message, f.Hidden.Result, f.HiddenFile, f.HiddenHandoff, f.HiddenSession,
		f.DriveValues["nearCopy"], f.DriveValues["broadcast"], f.DriveValues["definition"])
	unset := func(id string) bool { return id == "" }
	return slices.DeleteFunc(issues, unset), slices.DeleteFunc(ids, unset)
}

func (f *SightFixture) valuesAt(of apitest.ProjectFixture) map[string]string {
	switch of.Key {
	case apitest.SightHidden:
		return f.WalkValues
	case apitest.SightSeen:
		return f.seenValues
	}
	return nil
}

func (f *SightFixture) sightQueryValue(key string, of apitest.ProjectFixture) (string, bool) {
	if set, held := f.valuesAt(of)["?"+key]; held {
		return set, true
	}
	switch key {
	case "project":
		return of.Key, true
	case "issue", "key", "parent", "ref":
		return of.Issue, true
	case "session":
		if of.Key == apitest.SightHidden {
			return f.HiddenSession, true
		}
		return "x", true
	case "q", "query", "words":
		return sightProjectNames[of.Key], true
	case "artifact", "document":
		return of.Document, true
	case "ask":
		return of.Ask, true
	case "comment":
		return of.Comment, true
	case "message":
		return of.Message, true
	}
	return "", false
}

func SightSearch(route core.ApiRouteForTest) bool {
	return slices.Contains([]string{"/api/v1/search", "/api/v1/search/results", "/api/v2/search-results"}, route.Pattern)
}

func (f *SightFixture) kindSearches(route core.ApiRouteForTest, of apitest.ProjectFixture) []apitest.SightCall {
	if !SightSearch(route) {
		return nil
	}
	modes := []string{""}
	if slices.Contains(SightQueryKeys(route), "keywords_only") {
		modes = append(modes, "&keywords_only=true")
	}
	words := sightProjectNames[of.Key]
	var calls []apitest.SightCall
	for _, kind := range slices.Concat(searchkit.SearchIndexedKinds[:], []string{"message"}) {
		query := url.Values{"q": {words}, "kind": {kind}, "limit": {strconv.Itoa(searchkit.SearchMaxLimit)}}.Encode()
		for _, mode := range modes {
			calls = append(calls, apitest.SightCall{Target: f.Path(route, of, false) + "?" + query + mode, Sent: []string{words}})
		}
	}
	return calls
}

func (f *SightFixture) Calls(route core.ApiRouteForTest, of apitest.ProjectFixture) []apitest.SightCall {
	sent := func() []string {
		var values []string
		for _, name := range core.PatternWildcards(route.Pattern) {
			values = append(values, f.Value(route, name, of))
		}
		return values
	}
	path := f.Path(route, of, false)
	calls := []apitest.SightCall{{Target: path, Sent: sent()}}
	if row, held := core.SightRowsForTest[route.ProjectOf]; held && core.SightRowKindForTest(&row) != "" && route.IDs != nil && route.IDs.Kind == core.SightRowKindForTest(&row) {
		values := sent()
		for at, name := range core.PatternWildcards(route.Pattern) {
			if name == "id" {
				values[at] = apitest.SightPrefix(values[at])
			}
		}
		calls = append(calls, apitest.SightCall{Target: f.Path(route, of, true), Sent: values, Short: true})
	}
	var keys []string
	if route.Query != nil {
		keys = testserver.DeclaredQueryKeys(route)
	}
	for _, key := range keys {
		if value, takes := f.sightQueryValue(key, of); takes {
			calls = append(calls, apitest.SightCall{Target: path + "?" + url.Values{key: {value}}.Encode(), Sent: append(sent(), value)})
		}
	}
	for _, query := range f.rowQueries(route, of) {
		values := sent()
		if parsed, err := url.ParseQuery(query); err == nil {
			for _, named := range parsed {
				values = append(values, named...)
				if route.Pattern == "/api/v1/references" || route.Pattern == "/api/v2/references" {
					for _, value := range named {
						values = append(values, strings.TrimPrefix(value, "dispatch://"))
					}
				}
			}
		}
		calls = append(calls, apitest.SightCall{Target: path + "?" + query, Sent: values})
	}
	if strings.HasSuffix(route.Pattern, "/reference-reads") && route.Version == core.ApiV2ForTest {
		for _, single := range []struct{ read, value string }{
			{"/api/v2/asks/", of.Ask},
			{"/api/v2/asks?source=ask:", of.Ask},
			{"/api/v2/comments/", of.Comment},
			{"/api/v2/issues/", of.Issue},
			{"/api/v2/messages/", of.Message},
			{"/api/v2/projects/" + of.Key + "/architecture", ""},
			{"/api/v2/projects/" + of.Key + "/artifacts?issue=none&slug=", f.Lookup(`select slug from artifacts where id = $1::uuid`, of.Document)},
			{"/api/v2/reference-targets?ref=dispatch://", of.Issue},
			{"/api/v2/references?to=dispatch://", of.Issue},
		} {
			read := single.read + single.value
			calls = append(calls, apitest.SightCall{Target: path + "?" + url.Values{"read": {read}}.Encode(), Sent: []string{read, single.value}})
		}
	}
	if route.ProjectOf == core.ProjectPathArtifactForTest && of.Key == apitest.SightHidden && f.HiddenFile != "" && strings.Contains(path, of.Document) {
		file := strings.Replace(path, of.Document, f.HiddenFile, 1)
		values := sent()
		for i, value := range values {
			if value == of.Document {
				values[i] = f.HiddenFile
			}
		}
		calls = append(calls, apitest.SightCall{Target: file, Sent: values, File: true})
	}
	calls = append(calls, f.kindSearches(route, of)...)
	return append(calls, f.plantedCalls(route, of, calls)...)
}

func (f *SightFixture) MissingCall(route core.ApiRouteForTest, call apitest.SightCall) apitest.SightCall {
	held := f.Value(route, core.SightRowValueOfForTest(core.SightRowsForTest[route.ProjectOf]), f.Hidden)
	if call.File {
		held = f.HiddenFile
	}
	if call.Held != "" {
		held = call.Held
	}
	absent := "00000000-0000-4000-8000-0000000000ff"
	switch route.ProjectOf {
	case core.ProjectPathIssueForTest:
		absent = apitest.SightHidden + "-1999999999"
	case core.ProjectPathProjectForTest:
		absent = "ZNOPE"
	}
	missing := apitest.SightCall{Target: strings.Replace(call.Target, held, absent, 1)}
	replaced := false
	for _, sent := range call.Sent {
		if sent == held && !replaced {
			sent, replaced = absent, true
		}
		missing.Sent = append(missing.Sent, sent)
	}
	return missing
}

func (f *SightFixture) rowQueries(route core.ApiRouteForTest, of apitest.ProjectFixture) []string {
	if set, held := f.valuesAt(of)[route.Method+" "+route.Pattern+" ?"]; held {
		return []string{set}
	}
	now := time.Now().UTC().Truncate(time.Second)
	window := url.Values{"from": {now.Add(-time.Hour).Format(time.RFC3339)}, "to": {now.Add(time.Hour).Format(time.RFC3339)}}.Encode()
	switch pattern := route.Pattern; {
	case pattern == "/api/v1/issues/resolve":
		return []string{url.Values{"ref": {of.Issue}}.Encode()}
	case strings.HasSuffix(pattern, "/changes"):
		if core.ApiRouteColumnsForTest(&route) {
			return []string{"version_from=1&version_to=2"}
		}
		return []string{"version_from=1&version_to=2", "from=1&to=2"}
	case strings.HasSuffix(pattern, "/reference-reads"):
		return []string{url.Values{"read": {"/api/v1/comments/" + of.Comment, "/api/v1/issues/" + of.Issue + "/summary"}}.Encode()}
	case strings.HasSuffix(pattern, "/reference-rows"), strings.HasSuffix(pattern, "/reference-row-count"):
		return []string{apitest.ReferenceRowsQuery("dispatch://"+of.Issue, "header").Encode()}
	case pattern == "/api/v1/references", pattern == "/api/v2/references":
		return []string{url.Values{"to": {"dispatch://" + of.Issue}}.Encode(), url.Values{"from": {"dispatch://" + of.Issue}}.Encode()}
	case pattern == "/api/v1/references/questions":
		return []string{url.Values{"kind": {"artifact"}, "id": {of.Document}}.Encode(), url.Values{"kind": {"ask"}, "id": {of.Ask}}.Encode()}
	case strings.HasSuffix(pattern, "/reference-targets"):
		return []string{url.Values{"ref": {"dispatch://" + of.Issue, "dispatch://" + of.Issue + "/comment/" + of.Comment}}.Encode()}
	case pattern == "/api/v2/issues/{key}/nodes":
		return []string{"state=" + graphstore.StateProposed}
	case strings.HasSuffix(pattern, "/block-links"):
		document := "dispatch://" + of.Key + "/artifact/" + f.Lookup(`select slug from artifacts where id::text = $1`, of.Document)
		return []string{url.Values{"from": {document}, "to": {"dispatch://" + of.Issue + "/spec"}}.Encode()}
	case strings.HasSuffix(pattern, "/handoffs/bodies"):
		handoff := uuid.NewString()
		if of.Key == apitest.SightHidden {
			handoff = f.HiddenHandoff
		}
		return []string{"ids=" + handoff}
	case strings.HasSuffix(pattern, "/agents/known"), strings.HasSuffix(pattern, "/known-sessions"), pattern == "/api/v2/agents":
		session, key := "session-of-nobody", "id="
		if of.Key == apitest.SightHidden {
			session = f.HiddenSession
		}
		if pattern == "/api/v2/agents" {
			key = "ids="
		}
		return []string{key + session}
	case strings.HasSuffix(pattern, "/projects/{key}/results"), strings.HasSuffix(pattern, "/spec-check-run-reads"),
		strings.HasSuffix(pattern, "/spec-check-results") && route.Method == http.MethodGet:
		return []string{"commit=" + apitest.HeadCommit}
	case strings.HasSuffix(pattern, "/legion/observations"), strings.HasSuffix(pattern, "/search-records"):
		return []string{window}
	case strings.HasSuffix(pattern, "/search"), strings.HasSuffix(pattern, "/search/results"):
		return []string{url.Values{"q": {sightProjectNames[of.Key]}, "limit": {strconv.Itoa(searchkit.SearchMaxLimit)}}.Encode()}
	case strings.HasSuffix(pattern, "/repositories/{owner}/{repo}/snippet"):
		return []string{url.Values{"blob": {apitest.SightSnippetCommit + "/" + apitest.SightSnippetPath}, "from": {"1"}}.Encode()}
	case strings.HasSuffix(pattern, "/design-gate-changes"):
		return []string{"day=" + apitest.SightDesignGateDay}
	case strings.HasSuffix(pattern, "/workflow-changes"):
		return []string{"day=" + apitest.SightDesignGateDay}
	}
	return nil
}

func (f *SightFixture) Serve(route core.ApiRouteForTest, call apitest.SightCall, login string) *httptest.ResponseRecorder {
	return f.serveWith(route, call, login, nil)
}

func (f *SightFixture) serveWith(route core.ApiRouteForTest, call apitest.SightCall, login string, headers map[string]string) *httptest.ResponseRecorder {
	var request *http.Request
	key := ""
	if route.Method == http.MethodGet {
		request = httptest.NewRequest(route.Method, f.At(route, call.Target, nil).Target, nil)
	} else {
		key = uuid.NewString()
		method, target, body := route.Method, call.Target, testserver.RouteProbeBody(route)
		if route.Ref.Entry {
			asked := f.At(route, call.Target, testserver.RouteProbeBodyValue(route))
			method, target, body = asked.Method, asked.Target, apitest.AsJSON(f.t, asked.Body)
		}
		request = httptest.NewRequest(method, target, strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		request.Header.Set("Prefer", core.RecipientPreference)
	}
	request.Header.Set("X-Dispatch-User", login)
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	response := httptest.NewRecorder()
	f.Rig.Handler.ServeHTTP(response, request)
	if echoed := response.Header().Values(contracts.IdempotencyKeyHeader); key != "" && len(echoed) == 1 && echoed[0] == key {
		response.Header().Set(contracts.IdempotencyKeyHeader, "<the request's own key>")
	}
	return response
}
