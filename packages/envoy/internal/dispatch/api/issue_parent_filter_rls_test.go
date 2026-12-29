//go:build testhooks

package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

func TestIssueParentFiltersHideUnseenParentsBeforePaging(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	hidden := rig.issue(t, privateTestProject, "Hidden list parent", nil)
	first := rig.issue(t, brokerTestProject, "First visible child", map[string]any{"parent": hidden})
	second := rig.issue(t, brokerTestProject, "Second visible child", map[string]any{"parent": hidden})
	visible := rig.issue(t, brokerTestProject, "Visible list parent", nil)
	control := rig.issue(t, brokerTestProject, "Authorized parent filter control", map[string]any{"parent": visible})
	cut := databaseCut(t, rig.database)
	rig.makePrivate(t)
	seedMember(t, rig.database, rig.deps, sightRestricted, "restricted", brokerTestProject)

	for _, route := range []struct {
		path string
		rank string
	}{
		{"/api/v1/issues", "order=rank"},
		{"/api/v2/issues", "sort=rank"},
		{"/api/v2/projects/" + brokerTestProject + "/issues", "sort=rank"},
	} {
		for _, historical := range []bool{false, true} {
			for _, ranked := range []bool{false, true} {
				var authorizedKeys []string
				for _, paging := range []struct {
					name   string
					values string
				}{
					{"unpaged", ""}, {"first", "limit=1"}, {"second", "limit=1&offset=1"}, {"past end", "limit=1&offset=2"},
				} {
					t.Run(fmt.Sprintf("%s/history=%t/rank=%t/%s", route.path, historical, ranked, paging.name), func(t *testing.T) {
						path := func(parent string) string {
							values, err := url.ParseQuery(paging.values)
							if err != nil {
								t.Fatal(err)
							}
							values.Set("parent", parent)
							if ranked {
								order, err := url.ParseQuery(route.rank)
								if err != nil {
									t.Fatal(err)
								}
								for key, value := range order {
									values[key] = value
								}
							}
							if historical {
								values.Set("as_of", cut.String())
							}
							return route.path + "?" + values.Encode()
						}
						if historical && !strings.HasPrefix(route.path, "/api/v1/") {
							hiddenAnswer := dispatchRequest(t, rig.handler, http.MethodGet, path(hidden), nil, "bob")
							missingAnswer := dispatchRequest(t, rig.handler, http.MethodGet, path(missingIssue), nil, "bob")
							if hiddenAnswer.Code != http.StatusBadRequest || hiddenAnswer.Code != missingAnswer.Code ||
								hiddenAnswer.Body.String() != missingAnswer.Body.String() ||
								!sightSameHeaders(hiddenAnswer.Header(), sightCall{sent: []string{hidden}}, missingAnswer.Header(), sightCall{sent: []string{missingIssue}}) {
								t.Fatalf("v2 historical refusal differs: hidden=%d %s missing=%d %s", hiddenAnswer.Code, hiddenAnswer.Body, missingAnswer.Code, missingAnswer.Body)
							}
							return
						}
						read := func(response *httptest.ResponseRecorder) ([]displaymodel.IssueSummary, int) {
							t.Helper()
							requireTaken(t, "read parent-filtered issues", response, http.StatusOK)
							if strings.HasPrefix(route.path, "/api/v1/") {
								if paging.values == "" {
									rows := decodeBody[[]displaymodel.IssueSummary](t, response)
									return rows, len(rows)
								}
								answer := decodeBody[displaymodel.IssueSummaryPage](t, response)
								return answer.Issues, answer.Total
							}
							answer := decodeBody[page[displaymodel.IssueSummary]](t, response)
							return answer.Items, answer.Total
						}
						for _, caller := range []struct {
							name string
							send func(string) *httptest.ResponseRecorder
						}{
							{"outsider", func(path string) *httptest.ResponseRecorder {
								return dispatchRequest(t, rig.handler, http.MethodGet, path, nil, "bob")
							}},
							{"restricted", func(path string) *httptest.ResponseRecorder {
								return dispatchRequest(t, rig.handler, http.MethodGet, path, nil, sightRestricted)
							}},
							{"session", func(path string) *httptest.ResponseRecorder {
								return rig.send(t, scopedToken, http.MethodGet, path, nil)
							}},
						} {
							hiddenAnswer, missingAnswer := caller.send(path(hidden)), caller.send(path(missingIssue))
							rows, total := read(hiddenAnswer)
							missingRows, missingTotal := read(missingAnswer)
							if len(rows) != 0 || total != 0 || len(missingRows) != 0 || missingTotal != 0 ||
								hiddenAnswer.Body.String() != missingAnswer.Body.String() ||
								!sightSameHeaders(hiddenAnswer.Header(), sightCall{sent: []string{hidden}}, missingAnswer.Header(), sightCall{sent: []string{missingIssue}}) {
								t.Errorf("%s hidden parent = %d %s %v; missing = %d %s %v", caller.name, hiddenAnswer.Code, hiddenAnswer.Body, hiddenAnswer.Header(), missingAnswer.Code, missingAnswer.Body, missingAnswer.Header())
							}
							controlRows, controlTotal := read(caller.send(path(visible)))
							wantCount := 1
							if paging.name == "second" || paging.name == "past end" {
								wantCount = 0
							}
							if controlTotal != 1 || len(controlRows) != wantCount || wantCount == 1 && controlRows[0].Key != control {
								t.Errorf("%s visible parent control=%+v/%d", caller.name, controlRows, controlTotal)
							}
						}
						rows, total := read(rig.asPerson(t, http.MethodGet, path(hidden), nil))
						wantKeys := []string{first, second}
						if paging.name == "unpaged" {
							for _, row := range rows {
								authorizedKeys = append(authorizedKeys, row.Key)
							}
						} else {
							wantKeys = authorizedKeys
							switch paging.name {
							case "first":
								wantKeys = wantKeys[:min(1, len(wantKeys))]
							case "second":
								wantKeys = wantKeys[min(1, len(wantKeys)):]
							case "past end":
								wantKeys = nil
							}
						}
						var keys []string
						for _, row := range rows {
							keys = append(keys, row.Key)
							if row.Parent == nil || *row.Parent != hidden {
								t.Errorf("authorized row lost parent: %+v", row)
							}
						}
						if paging.name == "unpaged" {
							slices.Sort(keys)
							slices.Sort(wantKeys)
						}
						if total != 2 || !slices.Equal(keys, wantKeys) {
							t.Errorf("authorized parent rows=%v/%d, want %v/2", keys, total, wantKeys)
						}
					})
				}
			}
		}
	}
	anonymous := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/issues?parent="+hidden, nil, "")
	requireTaken(t, "refuse anonymous parent listing", anonymous, http.StatusUnauthorized)
}
