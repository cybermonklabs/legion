//go:build testhooks

package issuelists_test

import (
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/api/continuation"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core/requestkit"
	"github.com/cybermonklabs/legion/dispatch/internal/api/issues"
	"github.com/cybermonklabs/legion/dispatch/internal/api/issues/lists"
	"github.com/cybermonklabs/legion/dispatch/internal/apptest"
	"github.com/cybermonklabs/legion/dispatch/internal/asof"
)

const (
	issueListPatternV2        = "/api/v2/issues"
	projectIssueListPatternV2 = "/api/v2/projects/{key}/issues"
)

func issueListRoutesV2(t *testing.T) map[string]core.ApiRouteForTest {
	t.Helper()
	routes := map[string]core.ApiRouteForTest{}
	for _, route := range requestkit.ServedAtForTest(core.ApiV2ForTest, apptest.Table(false)) {
		if route.Method == http.MethodGet && (route.Pattern == issueListPatternV2 || route.Pattern == projectIssueListPatternV2) {
			routes[route.Pattern] = route
		}
	}
	if len(routes) != 2 {
		t.Fatalf("the table mounts %d of GET %s and GET %s, want both", len(routes), issueListPatternV2, projectIssueListPatternV2)
	}
	return routes
}

func decodedIssueListRequest(t *testing.T, route core.ApiRouteForTest, target string) *http.Request {
	t.Helper()
	request, err := api.DecodeV2RequestForTest(httptest.NewRequest(http.MethodGet, target, nil), route)
	if err != nil {
		t.Fatalf("GET %s: the decoder refused it: %v", target, err)
	}
	return request
}

var testPageToken = continuation.Token{
	ID: uuid.MustParse("0d6f2b8e-4c1a-4f3e-9b7d-2a5c8e1f4b60"), Place: 2,
	Expires: time.Date(2026, 12, 4, 1, 37, 51, 123456000, time.UTC),
}.Encode()

var earlierPageToken = continuation.Token{
	ID: uuid.MustParse("0d6f2b8e-4c1a-4f3e-9b7d-2a5c8e1f4b60"), Place: 1,
	Expires: time.Date(2026, 12, 4, 1, 37, 51, 123456000, time.UTC),
}.Encode()

// The target of a page's rel="next" link is the request's path as it was sent, then its query as
// the decoder accepted it without offset, continuation and page_token, encoded with its keys in
// sorted order and each key's values in the order sent (url.Values.Encode), then
// page_token=<token> last, on both lists: a repeated key keeps its values' order, a later page's
// offset, continuation and old page_token are gone, the session is kept, and an escaped project
// key stays escaped. The link is the target in angle brackets with rel="next". Each target is
// followed as a reader follows it, through the same decoder: it decodes, its page_token is the
// token, and it reads the same filters and limit, so the continuation's filter digest and the
// request's agree. The decoder's own record of the query is left as the request sent it.
func TestTheNextLinkKeepsTheQueryButItsPagingKeys(t *testing.T) {
	t.Parallel()
	routes := issueListRoutesV2(t)
	rows := []struct {
		name, pattern, sent, want string
	}{
		{
			name: "the spec's example", pattern: issueListPatternV2,
			sent: "/api/v2/issues?status=done&project=P&limit=2&continuation=true&status=todo",
			want: "/api/v2/issues?limit=2&project=P&status=done&status=todo&page_token=" + testPageToken,
		},
		{
			name: "the spec's example on one project's list", pattern: projectIssueListPatternV2,
			sent: "/api/v2/projects/P/issues?status=done&limit=2&continuation=true&status=todo",
			want: "/api/v2/projects/P/issues?limit=2&status=done&status=todo&page_token=" + testPageToken,
		},
		{
			name: "a repeated key keeps its values' order", pattern: issueListPatternV2,
			sent: "/api/v2/issues?label=b&key=P-9&label=a&key=P-1&continuation=true",
			want: "/api/v2/issues?key=P-9&key=P-1&label=b&label=a&page_token=" + testPageToken,
		},
		{
			name: "a later page's continuation and old page_token are gone", pattern: issueListPatternV2,
			sent: "/api/v2/issues?page_token=" + earlierPageToken + "&continuation=false&moved=true&session=s-1",
			want: "/api/v2/issues?moved=true&session=s-1&page_token=" + testPageToken,
		},
		{
			name: "the offset of a first page is gone", pattern: issueListPatternV2,
			sent: "/api/v2/issues?offset=250&continuation=true&moved=true&session=s-1",
			want: "/api/v2/issues?moved=true&session=s-1&page_token=" + testPageToken,
		},
		{
			name: "the same on one project's list", pattern: projectIssueListPatternV2,
			sent: "/api/v2/projects/P/issues?page_token=" + earlierPageToken + "&continuation=true&open=true",
			want: "/api/v2/projects/P/issues?open=true&page_token=" + testPageToken,
		},
		{
			name: "an escaped project key stays escaped", pattern: projectIssueListPatternV2,
			sent: "/api/v2/projects/A%2FB/issues?limit=2&continuation=true",
			want: "/api/v2/projects/A%2FB/issues?limit=2&page_token=" + testPageToken,
		},
		{
			name: "a value is escaped as the query encodes it", pattern: issueListPatternV2,
			sent: "/api/v2/issues?updated_from=2026-11-17T09:00:00%2B01:00&ref=owner%2Frepo%235&continuation=true",
			want: "/api/v2/issues?ref=owner%2Frepo%235&updated_from=2026-11-17T09%3A00%3A00%2B01%3A00&page_token=" + testPageToken,
		},
		{
			name: "a query of paging keys alone", pattern: issueListPatternV2,
			sent: "/api/v2/issues?continuation=true",
			want: "/api/v2/issues?page_token=" + testPageToken,
		},
	}
	for _, row := range rows {
		route := routes[row.pattern]
		request := decodedIssueListRequest(t, route, row.sent)
		values := issues.V2QueryValues(request)
		sentValues := cloneQueryValues(values)
		target := continuation.NextTarget(request.URL.EscapedPath(), values, testPageToken)
		if target != row.want {
			t.Errorf("%s: GET %s links its next page at\n%s\nwant\n%s", row.name, row.sent, target, row.want)
			continue
		}
		if link, want := continuation.NextLink(request.URL.EscapedPath(), values, testPageToken), "<"+row.want+`>; rel="next"`; link != want {
			t.Errorf("%s: GET %s answers the Link value %s, want %s", row.name, row.sent, link, want)
		}
		if !maps.EqualFunc(values, sentValues, slices.Equal[[]string]) {
			t.Errorf("%s: building the link changed the decoder's record of the query from %v to %v", row.name, sentValues, values)
		}
		followed := issues.V2QueryValues(decodedIssueListRequest(t, route, target))
		_, offset := followed["offset"]
		_, continued := followed["continuation"]
		if offset || continued || !slices.Equal(followed["page_token"], []string{testPageToken}) ||
			!slices.Equal(followed["limit"], values["limit"]) {
			t.Errorf("%s: the followed link %s reads %v: want no offset and no continuation, the page token and the limit %v", row.name, target, followed, values["limit"])
		}
		if first, later := continuation.FilterDigest(values), continuation.FilterDigest(followed); first != later {
			t.Errorf("%s: the followed link %s digests its filters as %s, and its first page %s as %s", row.name, target, later, row.sent, first)
		}
	}
}

var digestFilterValues = map[string][2]string{
	"status":        {"todo", "done"},
	"parent":        {"P-1", "P-2"},
	"label":         {"a", "b"},
	"priority":      {"0", "none"},
	"advances":      {"any", "none"},
	"own":           {"true", "false"},
	"route_status":  {"live", "no_holder"},
	"open":          {"true", "false"},
	"moved":         {"true", "false"},
	"pinned":        {"true", "false"},
	"updated_from":  {"2026-11-17T09:00:00Z", "2026-11-18T09:00:00Z"},
	"updated_to":    {"2026-11-19T09:00:00Z", "2026-11-20T09:00:00Z"},
	"closed_from":   {"2026-11-17T09:00:00Z", "2026-11-18T09:00:00Z"},
	"closed_to":     {"2026-11-19T09:00:00Z", "2026-11-20T09:00:00Z"},
	"ancestor":      {"P-1", "P-2"},
	"key":           {"P-1", "P-2"},
	"changed_after": {"0", "5"},
	"project":       {"P", "Q"},
	"ref":           {"P-1", "owner/repo#5"},
	"sort":          {"status", "rank"},
	"q":             {"cursor", "stream"},
	"open_asks":     {"true", "false"},
	"unread":        {"true", "false"},
	"claim":         {"takeable", "unclaimed"},
	"roots":         {"true", "false"},
	"include":       {"billing_owner_email", "steps"},
	"check_in":      {"session-one", "session-two"},
}

func queryFieldsOf(route core.ApiRouteForTest) map[string]core.QueryField {
	schema, err := core.CompileV2Query(route.Query)
	if err != nil {
		return nil
	}
	fields := map[string]core.QueryField{}
	for _, field := range schema.Fields {
		fields[field.Key] = field
	}
	return fields
}

var digestPagingKeys = []string{"limit", "offset", "continuation", "page_token"}

const digestRefusedKey = "as_of"

// The filter digest is the SHA-256, in lower-case hex, of the request's query as the decoder
// accepted it without limit, offset, continuation and page_token, encoded as the link encodes it.
// Over both lists, through their decoders: two queries that differ only in a paging key, or in
// the order of two keys, digest alike; a changed value of each filter the row's query type
// declares, the response options moved and include among them, and a filter sent or left out,
// digest otherwise, and so does one key's two values in another order and another session, which
// the decoder reads beside every route and so belongs to the request's decoded query. The filters are
// the keys each row's query type declares, read from its query tags (queryFieldsOf), so a filter
// a later change adds without a row in digestFilterValues fails here. as_of is no such filter: a
// list at a past time refuses continuation=true and the page_token of a continued list, so no
// continuation is ever of one.
func TestTheFilterDigestCoversEveryFilterAndMovedAndNoPagingKey(t *testing.T) {
	t.Parallel()
	routes := issueListRoutesV2(t)
	digest := func(route core.ApiRouteForTest, query string) string {
		t.Helper()
		path := "/api/v2/issues"
		if route.Pattern == projectIssueListPatternV2 {
			path = "/api/v2/projects/P/issues"
		}
		return continuation.FilterDigest(issues.V2QueryValues(decodedIssueListRequest(t, route, path+"?"+query)))
	}

	sent := "status=done&project=P&limit=2&continuation=true&status=todo"
	want := sha256.Sum256([]byte("project=P&status=done&status=todo"))
	if got := digest(routes[issueListPatternV2], sent); got != hex.EncodeToString(want[:]) {
		t.Errorf("GET /api/v2/issues?%s digests its filters as %s, want the lower-case hex SHA-256 of project=P&status=done&status=todo, %x", sent, got, want)
	}

	declared := map[string]bool{}
	for _, pattern := range []string{issueListPatternV2, projectIssueListPatternV2} {
		route := routes[pattern]
		fields := queryFieldsOf(route)
		var filters []string
		for _, key := range slices.Sorted(maps.Keys(fields)) {
			declared[key] = true
			if key != digestRefusedKey && !slices.Contains(digestPagingKeys, key) {
				filters = append(filters, key)
			}
		}
		if len(filters) == 0 {
			t.Fatalf("GET %s declares no filter", pattern)
		}
		for _, key := range digestPagingKeys {
			if _, paged := fields[key]; !paged {
				t.Errorf("GET %s declares no %s, a paging key the digest leaves out", pattern, key)
			}
		}
		if _, dated := fields[digestRefusedKey]; !dated {
			t.Errorf("GET %s declares no %s, a key a continued list refuses", pattern, digestRefusedKey)
		}
		for _, key := range filters {
			values, covered := digestFilterValues[key]
			if !covered {
				t.Errorf("GET %s declares the filter %s, which digestFilterValues holds no values of: the digest must cover it", pattern, key)
				continue
			}
			base := "limit=3&status=blocked"
			first, second := url.Values{key: {values[0]}}.Encode(), url.Values{key: {values[1]}}.Encode()
			left, right, absent := digest(route, base+"&"+first), digest(route, base+"&"+second), digest(route, base)
			if left == right || left == absent || right == absent {
				t.Errorf("GET %s: %s, %s and no %s digest as %s, %s and %s; want three digests", pattern, first, second, key, left, right, absent)
			}
		}

		alike := [][]string{
			{"status=todo&label=a&limit=10", "status=todo&label=a&limit=200", "status=todo&label=a"},
			{"status=todo&label=a&offset=0", "status=todo&label=a&offset=250", "status=todo&label=a"},
			{"status=todo&label=a&continuation=true", "status=todo&label=a&continuation=false", "status=todo&label=a"},
			{"status=todo&label=a&page_token=" + testPageToken, "status=todo&label=a"},
			{"label=a&status=todo", "status=todo&label=a", "status=todo&continuation=true&label=a&offset=5&limit=7"},
		}
		for _, queries := range alike {
			for _, query := range queries[1:] {
				if left, right := digest(route, queries[0]), digest(route, query); left != right {
					t.Errorf("GET %s: %s digests as %s and %s as %s; want one digest: they differ only in paging keys or in the order of different keys", pattern, queries[0], left, query, right)
				}
			}
		}
		apart := [][2]string{
			{"status=todo&status=done", "status=done&status=todo"},
			{"status=todo&session=s-1", "status=todo&session=s-2"},
		}
		for _, queries := range apart {
			if left, right := digest(route, queries[0]), digest(route, queries[1]); left == right {
				t.Errorf("GET %s: %s and %s both digest as %s; want two digests", pattern, queries[0], queries[1], left)
			}
		}
	}
	for key := range digestFilterValues {
		if !declared[key] {
			t.Errorf("digestFilterValues holds %s, which neither list declares", key)
		}
	}
	past := asof.CutAt(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	for form, filters := range map[string]lists.IssueFiltersV2{
		"continuation=true": {Continuation: true}, "page_token=" + testPageToken: {PageToken: new(testPageToken)},
	} {
		answer := httptest.NewRecorder()
		request := decodedIssueListRequest(t, routes[issueListPatternV2], "/api/v2/issues?"+form)
		refused := lists.RefuseIssueListAtCut(answer, request.WithContext(asof.WithCut(request.Context(), past)), filters)
		if !refused || answer.Code != http.StatusBadRequest || !strings.Contains(answer.Body.String(), apicode.AsOfNotServed.Name()) {
			t.Errorf("a list with %s and %s answers %d %s, want 400 %s: the digest covers no %s", digestRefusedKey, form, answer.Code, answer.Body, apicode.AsOfNotServed.Name(), digestRefusedKey)
		}
	}
}

func cloneQueryValues(values url.Values) url.Values {
	clone := make(url.Values, len(values))
	for key, list := range values {
		clone[key] = slices.Clone(list)
	}
	return clone
}
