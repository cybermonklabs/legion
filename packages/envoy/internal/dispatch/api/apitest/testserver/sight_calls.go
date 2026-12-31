//go:build testhooks

package testserver

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func (f *SightFixture) HiddenMarkers() []string {
	markers := []string{apitest.SightHidden, f.Hidden.Document, f.Hidden.Ask, f.Hidden.Comment, f.Hidden.Message, f.Hidden.Result,
		f.HiddenSession, f.HiddenFile}
	if f.HiddenHandoff != "" {
		markers = append(markers, f.HiddenHandoff)
	}
	return append(markers, f.WalkMarkers...)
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
		return f.Lookup(`select name from projects where key = $1`, of.Key), true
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

func (f *SightFixture) Calls(route core.ApiRouteForTest, of apitest.ProjectFixture) []apitest.SightCall {
	sent := func(path string) []string {
		var values []string
		for _, name := range core.PatternWildcards(route.Pattern) {
			values = append(values, f.Value(route, name, of))
		}
		return values
	}
	path := f.Path(route, of, false)
	calls := []apitest.SightCall{{Target: path, Sent: sent(path)}}
	if row, held := core.SightRowsForTest[route.ProjectOf]; held && core.SightRowKindForTest(&row) != "" && route.IDs != nil && route.IDs.Kind == core.SightRowKindForTest(&row) {
		short := f.Path(route, of, true)
		calls = append(calls, apitest.SightCall{Target: short, Sent: append(sent(short), apitest.SightPrefix(f.Value(route, "id", of))), Short: true})
	}
	var keys []string
	if route.Query != nil {
		keys = DeclaredQueryKeys(route)
	}
	for _, key := range keys {
		if value, takes := f.sightQueryValue(key, of); takes {
			calls = append(calls, apitest.SightCall{Target: path + "?" + url.Values{key: {value}}.Encode(), Sent: append(sent(path), value)})
		}
	}
	for _, query := range f.rowQueries(route, of) {
		values := sent(path)
		if parsed, err := url.ParseQuery(query); err == nil {
			for _, named := range parsed {
				values = append(values, named...)
				if slices.Contains([]string{"/api/v1/references", "/api/v2/references", "/api/v2/reference-node"}, route.Pattern) {
					for _, value := range named {
						values = append(values, strings.TrimPrefix(value, "dispatch://"))
						if _, id, inIssue := strings.Cut(value, "/comment/"); inIssue {
							values = append(values, id)
						}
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
		values := sent(path)
		for i, value := range values {
			if value == of.Document {
				values[i] = f.HiddenFile
			}
		}
		calls = append(calls, apitest.SightCall{Target: file, Sent: values, File: true})
	}
	return calls
}

func (f *SightFixture) MissingCall(route core.ApiRouteForTest, call apitest.SightCall) apitest.SightCall {
	held := f.Value(route, core.SightRowValueOfForTest(core.SightRowsForTest[route.ProjectOf]), f.Hidden)
	if call.File {
		held = f.HiddenFile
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
	case pattern == "/api/v1/near-copy-checks":
		return []string{"project=" + of.Key}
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
	case pattern == "/api/v2/reference-node":
		return []string{url.Values{"to": {"dispatch://" + of.Issue}}.Encode(), url.Values{"to": {"dispatch://" + of.Issue + "/comment/" + of.Comment}}.Encode()}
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
	case strings.HasSuffix(pattern, "/agents/known"), strings.HasSuffix(pattern, "/known-sessions"):
		session := "session-of-nobody"
		if of.Key == apitest.SightHidden {
			session = f.HiddenSession
		}
		return []string{"id=" + session}
	case strings.HasSuffix(pattern, "/projects/{key}/results"), strings.HasSuffix(pattern, "/spec-check-run-reads"),
		strings.HasSuffix(pattern, "/spec-check-results") && route.Method == http.MethodGet:
		return []string{"commit=" + apitest.HeadCommit}
	case strings.HasSuffix(pattern, "/projects/{key}/related"):
		return []string{url.Values{"title": {f.Lookup(`select name from projects where key = $1`, of.Key) + " work"}, "text": {"A passage."}}.Encode()}
	case strings.HasSuffix(pattern, "/legion/observations"), strings.HasSuffix(pattern, "/search-records"):
		return []string{window}
	case strings.HasSuffix(pattern, "/search"), strings.HasSuffix(pattern, "/search/results"), strings.HasSuffix(pattern, "/search/coverage"):
		return []string{url.Values{"q": {f.Lookup(`select name from projects where key = $1`, of.Key)}}.Encode()}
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
	var request *http.Request
	key := ""
	if route.Method == http.MethodGet {
		request = httptest.NewRequest(route.Method, call.Target, nil)
	} else {
		key = uuid.NewString()
		request = httptest.NewRequest(route.Method, call.Target, strings.NewReader(RouteProbeBody(route)))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	request.Header.Set("X-Dispatch-User", login)
	response := httptest.NewRecorder()
	f.Rig.Handler.ServeHTTP(response, request)
	if echoed := response.Header().Values(contracts.IdempotencyKeyHeader); key != "" && len(echoed) == 1 && echoed[0] == key {
		response.Header().Set(contracts.IdempotencyKeyHeader, "<the request's own key>")
	}
	return response
}

func (f *SightFixture) AsEmpty(body string) string {
	return strings.NewReplacer(
		f.Hidden.Issue, f.Empty.Issue, f.Hidden.Document, f.Empty.Document, f.Hidden.Ask, f.Empty.Ask,
		f.Hidden.Comment, f.Empty.Comment, f.Hidden.Message, f.Empty.Message, f.Hidden.Result, f.Empty.Result,
		apitest.SightHidden, f.Empty.Key, "Hidden", "Empty",
	).Replace(body)
}
