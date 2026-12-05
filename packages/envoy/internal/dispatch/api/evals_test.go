package api

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliveryseed"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverytest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/measures"
	"github.com/sjawhar/envoy/internal/dispatch/evals"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/legion/legionseed"
	"github.com/sjawhar/envoy/internal/dispatch/legion/legiontest"
	"github.com/sjawhar/envoy/internal/dispatch/legion/metrics"
	"github.com/sjawhar/envoy/internal/dispatch/legionfacts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The eval routes' tests, and the helpers they, the items route's tests (evals_items_test.go) and
// the live evals view's (delivery_live_evals_test.go) read the eval registry through: the
// histories they read, the day rows the refresher writes of them, the registry's own writes and
// reads where a test reads the registry beneath its routes, and an eval route's refusal.

// testServerBuild is the build every test server runs as (newTestServer's Deps.Build): the build
// the day rows an eval readings write makes record as their writer (eval_days.built_by), and the
// one the items tests' own writes record too.
const testServerBuild = "api-test-build"

// evalAuthor is the person the items tests write the registry as.
var evalAuthor = model.Actor{Kind: "user", ID: "alice"}

// evalRequest sends body to target as alice, under key where key is not empty.
func evalRequest(t *testing.T, handler http.Handler, method, target string, body any, key string) *httptest.ResponseRecorder {
	t.Helper()
	return keyedRequest(t, handler, method, target, body, "alice", key)
}

// evalGet reads target as alice and decodes its 200 answer as T.
func evalGet[T any](t *testing.T, handler http.Handler, target string) T {
	t.Helper()
	response := evalRequest(t, handler, http.MethodGet, target, nil, "")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status %d, body %s", target, response.Code, response.Body.String())
	}
	return decodeBody[T](t, response)
}

// evalRefusal is a refusal of an eval route: its code, its message and, for a readings write, the
// refused rows.
type evalRefusal struct {
	Code        string           `json:"code"`
	Error       string           `json:"error"`
	Field       string           `json:"field"`
	Rows        []evals.RowError `json:"rows"`
	RowsOmitted int              `json:"rows_omitted"`
}

// evalEnvelope is the four members every eval route answers (R7).
var evalEnvelope = []string{"items", "limit", "offset", "total"}

// checkEvalEnvelope fails unless body is the envelope: a JSON object holding items, an array, and
// total, limit and offset, each a whole number; it answers how many items the page holds.
func checkEvalEnvelope(t *testing.T, what string, body []byte) int {
	t.Helper()
	var members map[string]json.RawMessage
	if err := json.Unmarshal(body, &members); err != nil {
		t.Errorf("%s answers %.120s, which is no JSON object: %v", what, body, err)
		return 0
	}
	for _, member := range evalEnvelope {
		if _, held := members[member]; !held {
			t.Errorf("%s answers no %q among %v", what, member, slices.Sorted(maps.Keys(members)))
		}
	}
	var items []json.RawMessage
	if err := json.Unmarshal(members["items"], &items); err != nil || items == nil {
		t.Errorf("%s answers items %.80s, which is no array: %v", what, members["items"], err)
	}
	for _, member := range []string{"total", "limit", "offset"} {
		var number int
		if err := json.Unmarshal(members[member], &number); err != nil {
			t.Errorf("%s answers %s %.40s, which is no whole number: %v", what, member, members[member], err)
		}
	}
	return len(items)
}

// findEval is the item of slug among a list read's items, failing where there is not exactly one.
func findEval(t *testing.T, items []evalListItem, project, slug string) evalItem {
	t.Helper()
	var found []evalItem
	for _, item := range items {
		if item.Definition.ProjectKey == project && item.Definition.Slug == slug {
			found = append(found, item.evalItem)
		}
	}
	if len(found) != 1 {
		t.Fatalf("%d items hold %s/%s, want one", len(found), project, slug)
	}
	return found[0]
}

// seriesValues is the series name of values, failing where they state none.
func seriesValues(t *testing.T, values []evals.SeriesValues, name string) evals.SeriesValues {
	t.Helper()
	for _, series := range values {
		if series.Series.Series == name {
			return series
		}
	}
	t.Fatalf("the values state no series %s", name)
	return evals.SeriesValues{}
}

// reading is one row of a readings write.
func reading(series string, value float64, at time.Time) map[string]any {
	return map[string]any{"series": series, "row_kind": "sample", "row_key": "run-" + fmt.Sprint(value), "value": value, "measured_at": at.Format(time.RFC3339Nano)}
}

// readingRows is rows, each a reading, as the rows of a readings write (evals.Batch).
func readingRows(t *testing.T, rows []any) []json.RawMessage {
	t.Helper()
	encoded := make([]json.RawMessage, len(rows))
	for index, row := range rows {
		encoded[index] = json.RawMessage(mustJSON(t, row))
	}
	return encoded
}

// TestEveryEvalRouteAnswersTheEnvelope: each of the four reads, with a window, a compare
// range, a limit and an offset, and each of the two writes answers {items, total, limit, offset},
// and a page of the reads holds the row the writes made.
func TestEveryEvalRouteAnswersTheEnvelope(t *testing.T) {
	t.Parallel()
	handler, _ := newTestHandlerWithStore(t)
	createTestProject(t, handler, "EVL")
	now := time.Now().UTC()
	written := evalRequest(t, handler, http.MethodPost, "/api/v1/projects/EVL/evals/pr-size/readings",
		map[string]any{"readings": []any{reading("lines", 120, now.Add(-time.Hour))}}, "envelope-readings")
	if written.Code != http.StatusCreated {
		t.Fatalf("log a reading: status %d, body %s", written.Code, written.Body.String())
	}
	registered := evalRequest(t, handler, http.MethodPost, "/api/v1/projects/EVL/evals",
		map[string]any{"slug": "pr-size", "name": "PR size", "unit": "lines"}, "envelope-register")
	if registered.Code != http.StatusCreated {
		t.Fatalf("register: status %d, body %s", registered.Code, registered.Body.String())
	}
	query := url.Values{
		"from": {now.Add(-24 * time.Hour).Format(time.RFC3339)}, "to": {now.Add(time.Hour).Format(time.RFC3339)},
		"compare_from": {now.Add(-72 * time.Hour).Format(time.RFC3339)}, "compare_to": {now.Add(-48 * time.Hour).Format(time.RFC3339)},
		"limit": {"50"}, "offset": {"0"},
	}.Encode()
	answers := map[string][]byte{
		"POST readings": written.Body.Bytes(),
		"POST register": registered.Body.Bytes(),
	}
	for _, path := range []string{
		"/api/v1/projects/EVL/evals?" + query,
		"/api/v1/evals?project=EVL&" + query,
		"/api/v1/projects/EVL/evals/pr-size?" + query,
		"/api/v1/projects/EVL/evals/pr-size/items?" + query,
	} {
		response := evalRequest(t, handler, http.MethodGet, path, nil, "")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status %d, body %s", path, response.Code, response.Body.String())
		}
		answers["GET "+path] = response.Body.Bytes()
	}
	for _, what := range slices.Sorted(maps.Keys(answers)) {
		held := checkEvalEnvelope(t, what, answers[what])
		if !holdsPRSize(t, answers[what]) {
			t.Errorf("%s holds no item of pr-size, want the eval or the reading the writes made", what)
		}
		t.Logf("%s: the envelope, %d items", what, held)
	}
}

// pageItem is what holdsPRSize reads of an item of any eval route's page: an eval's definition, or
// a row's key.
type pageItem struct {
	Definition *struct {
		Slug string `json:"slug"`
	} `json:"definition"`
	RowKey string `json:"row_key"`
}

// holdsPRSize reports whether an eval route's page holds an item of the pr-size eval the envelope
// check writes: an eval whose definition is pr-size's, or its reading, row run-120.
func holdsPRSize(t *testing.T, body []byte) bool {
	t.Helper()
	var page struct {
		Items []pageItem `json:"items"`
	}
	if err := json.Unmarshal(body, &page); err != nil {
		t.Fatalf("decode a page: %v", err)
	}
	return slices.ContainsFunc(page.Items, func(item pageItem) bool {
		return (item.Definition != nil && item.Definition.Slug == "pr-size") || item.RowKey == "run-120"
	})
}

// TestEveryEvalRouteAnswersTheSameAtV1AndV2: each of the eight eval routes, one row of the
// INFRA-979 tree that one declaration serves at /api/v1 and at /api/v2
// (TestEveryEvalRouteIsOneRowOfTheINFRA979TreeAtBothVersions), answers one good request and one it
// refuses the same at both, the request sent at /api/v1 and then at /api/v2 with nothing written
// between: the same status and the same body. Two members are set aside: a read's refresher age
// (freshness.refresher_age_seconds), which the clock moves between two reads, and the id and
// recorded_at of the reading a readings write stores, which each write mints anew. The register
// write's good request names what the eval already holds, so each version answers it 200 with the
// version that stands. A reading's PUT and DELETE refuse every request: their good request names a
// stored reading (405 READING_APPEND_ONLY), and the other names no caller (401).
func TestEveryEvalRouteAnswersTheSameAtV1AndV2(t *testing.T) {
	t.Parallel()
	handler, _ := newTestHandlerWithStore(t)
	createTestProject(t, handler, "EVL")
	now := time.Now().UTC()
	readings := "/projects/EVL/evals/pr-size/readings"
	registration := map[string]any{"slug": "pr-size", "name": "PR size", "unit": "lines"}
	logged := evalRequest(t, handler, http.MethodPost, "/api/v1"+readings,
		map[string]any{"readings": []any{reading("lines", 120, now.Add(-time.Hour))}}, "same-first-reading")
	if logged.Code != http.StatusCreated {
		t.Fatalf("log the first reading: status %d, body %s", logged.Code, logged.Body.String())
	}
	registered := evalRequest(t, handler, http.MethodPost, "/api/v1/projects/EVL/evals", registration, "same-registration")
	if registered.Code != http.StatusCreated {
		t.Fatalf("register: status %d, body %s", registered.Code, registered.Body.String())
	}
	first := decodeBody[evalReadingsResponse](t, logged)
	if len(first.Items) != 1 {
		t.Fatalf("the first reading's write lists %d readings, want it", len(first.Items))
	}
	stored := readings + "/" + first.Items[0].ID
	query := url.Values{
		"from": {now.Add(-24 * time.Hour).Format(time.RFC3339)}, "to": {now.Add(time.Hour).Format(time.RFC3339)},
		"compare_from": {now.Add(-72 * time.Hour).Format(time.RFC3339)}, "compare_to": {now.Add(-48 * time.Hour).Format(time.RFC3339)},
	}.Encode()
	batch := map[string]any{"readings": []any{reading("lines", 80, now.Add(-2*time.Hour))}}
	age := []string{"freshness.refresher_age_seconds"}
	cases := []struct {
		name string
		// method and path are the request's, path below the version prefix.
		method, path string
		body         any
		// login is the caller, none where it is empty; keyed sends an Idempotency-Key, one of its
		// own at each version.
		login  string
		keyed  bool
		status int
		// aside are the members set aside before the two bodies are compared (setAside).
		aside []string
		// holds is a good answer that holds pr-size or its first reading (holdsPRSize).
		holds bool
	}{
		{name: "the cross-project list", method: http.MethodGet, path: "/evals?project=EVL&" + query, login: "alice", status: http.StatusOK, aside: age, holds: true},
		{name: "the cross-project list of a project no row holds", method: http.MethodGet, path: "/evals?project=NONE", login: "alice", status: http.StatusNotFound},
		{name: "the project's list", method: http.MethodGet, path: "/projects/EVL/evals?" + query, login: "alice", status: http.StatusOK, aside: age, holds: true},
		{name: "the project's list over a window that is no time", method: http.MethodGet, path: "/projects/EVL/evals?from=yesterday", login: "alice", status: http.StatusBadRequest},
		{name: "a register write that changes nothing", method: http.MethodPost, path: "/projects/EVL/evals", body: registration, login: "alice", keyed: true, status: http.StatusOK, holds: true},
		{name: "a register write naming its slug twice", method: http.MethodPost, path: "/projects/EVL/evals", body: json.RawMessage(`{"slug": "pr-size", "name": "PR size", "slug": "pr-ci"}`), login: "alice", keyed: true, status: http.StatusBadRequest},
		{name: "the eval's versions", method: http.MethodGet, path: "/projects/EVL/evals/pr-size?" + query, login: "alice", status: http.StatusOK, aside: age, holds: true},
		{name: "the versions of a slug no eval holds", method: http.MethodGet, path: "/projects/EVL/evals/no-such-eval", login: "alice", status: http.StatusNotFound},
		{name: "the eval's items", method: http.MethodGet, path: "/projects/EVL/evals/pr-size/items?" + query, login: "alice", status: http.StatusOK, holds: true},
		{name: "the items in a sort no table has", method: http.MethodGet, path: "/projects/EVL/evals/pr-size/items?sort=fastest", login: "alice", status: http.StatusBadRequest},
		{name: "a readings write", method: http.MethodPost, path: readings, body: batch, login: "alice", keyed: true, status: http.StatusCreated, aside: []string{"items[].id", "items[].recorded_at"}},
		{name: "a readings write with no Idempotency-Key", method: http.MethodPost, path: readings, body: batch, login: "alice", status: http.StatusBadRequest},
		{name: "a PUT of a stored reading", method: http.MethodPut, path: stored, body: reading("lines", 90, now.Add(-time.Hour)), login: "alice", status: http.StatusMethodNotAllowed},
		{name: "a PUT of a stored reading with no caller", method: http.MethodPut, path: stored, body: reading("lines", 90, now.Add(-time.Hour)), status: http.StatusUnauthorized},
		{name: "a DELETE of a stored reading", method: http.MethodDelete, path: stored, login: "alice", status: http.StatusMethodNotAllowed},
		{name: "a DELETE of a stored reading with no caller", method: http.MethodDelete, path: stored, status: http.StatusUnauthorized},
	}
	for index, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var answers [2][]byte
			for at, prefix := range []string{versionPrefix(apiV1), versionPrefix(apiV2)} {
				key := ""
				if c.keyed {
					key = fmt.Sprintf("same-%d-%d", index, at)
				}
				response := keyedRequest(t, handler, c.method, prefix+c.path, c.body, c.login, key)
				if response.Code != c.status {
					t.Fatalf("%s %s: status %d, body %s, want %d", c.method, prefix+c.path, response.Code, response.Body.String(), c.status)
				}
				if c.holds && !holdsPRSize(t, response.Body.Bytes()) {
					t.Errorf("%s %s holds no item of pr-size: %.300s", c.method, prefix+c.path, response.Body.String())
				}
				answers[at] = setAside(t, response.Body.Bytes(), c.aside)
			}
			if v1, v2 := answers[0], answers[1]; string(v1) != string(v2) {
				at := firstByteDifference(v1, v2)
				t.Errorf("%s %s answered %d at both versions, but differently from byte %d:\n/api/v1 %.300s\n/api/v2 %.300s",
					c.method, c.path, c.status, at, v1[at:], v2[at:])
			}
			t.Logf("%s %s: %d, %d bytes at both versions (%v set aside)", c.method, c.path, c.status, len(answers[0]), c.aside)
		})
	}
}

// setAside is body with the members paths name taken out, each path the names of its members
// joined by dots, a name ending in [] standing for every element of that array ("items[].id"),
// failing where the body holds none of a path's members; with no path it is body as sent.
func setAside(t *testing.T, body []byte, paths []string) []byte {
	t.Helper()
	if len(paths) == 0 {
		return body
	}
	var answer any
	if err := json.Unmarshal(body, &answer); err != nil {
		t.Fatalf("decode %.120s: %v", body, err)
	}
	for _, path := range paths {
		if dropMembers(answer, strings.Split(path, ".")) == 0 {
			t.Fatalf("the answer holds no %s to set aside: %.300s", path, body)
		}
	}
	return []byte(mustJSON(t, answer))
}

// dropMembers takes the member path names out of value wherever value holds it, and answers how
// many it took out.
func dropMembers(value any, path []string) int {
	object, ok := value.(map[string]any)
	if !ok || len(path) == 0 {
		return 0
	}
	name, each := strings.CutSuffix(path[0], "[]")
	member, held := object[name]
	switch {
	case !held:
		return 0
	case len(path) == 1 && !each:
		delete(object, name)
		return 1
	case each:
		elements, _ := member.([]any)
		dropped := 0
		for _, element := range elements {
			dropped += dropMembers(element, path[1:])
		}
		return dropped
	default:
		return dropMembers(member, path[1:])
	}
}

// TestTheEvalRoutesRefuseWithStableCodes: each bad request is refused with its stable
// code, a readings write refused for a row lists that row by its index, row 0 among them, and every
// other refusal lists no row, and no refused write stores a reading or a version. A register write
// of 1,000 series, and a readings write of 1,000 readings each of a series of its own, are each
// refused EVAL_SERIES_LIMIT naming the most series an eval holds (evals.MaxEvalSeries), the readings
// write at its one row past that bound. Each of the four reads refuses a query key its route shape
// does not declare, naming it (the old `scope` among them, and a key another eval route takes), and
// so do both writes, which refuse the session parameter named twice too; each of the six carrying
// the global session parameter alone is accepted. Both writes refuse a body that names one key twice
// in one object, at the top level, one level down, in a reading's row and in its attributes,
// naming the key and where it stands, and the register write takes a body naming one key in two
// objects. A target outside its range (evals.CheckTarget) is refused EVAL_FIELD_INVALID naming
// target: its eval's unit's, or the range of each judge a delivery eval's target names, so
// deploy-run-success, in ratio, refuses 300 judged by runs.rate, alone or beside runs.concluded,
// takes 300 judged by runs.concluded with the version it stores, and then refuses a write of
// runs.rate alone, which would leave that 300 judged by a share, and stores nothing for it.
func TestTheEvalRoutesRefuseWithStableCodes(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	createTestProject(t, handler, "EVL")
	at := time.Now().UTC().Add(-time.Hour)
	good := reading("minutes", 12, at)
	withKey := func(extra map[string]any) map[string]any {
		row := maps.Clone(good)
		maps.Copy(row, extra)
		return row
	}
	readings := "/api/v1/projects/EVL/evals/review-time/readings"
	// manySeries and manyReadings are 1,000 series of their own: a register write's, and a reading of each.
	var manySeries, manyReadings []any
	for index := range 1000 {
		series := fmt.Sprintf("s%04d", index)
		manySeries = append(manySeries, map[string]any{"series": series})
		manyReadings = append(manyReadings, withKey(map[string]any{"series": series}))
	}
	seriesLimit := fmt.Sprintf("at most %d series", evals.MaxEvalSeries)
	cases := []struct {
		name         string
		method, path string
		body         any
		key          string
		status       int
		code         string
		names        string
		// field is the field the refusal names in its field member, none where it names none.
		field string
		// rows is the index of each row the refusal lists, none for a refusal of no row.
		rows []int
	}{
		{name: "a window that is no RFC3339 time", method: http.MethodGet, path: "/api/v1/projects/EVL/evals?from=yesterday", status: 400, code: "INVALID_QUERY", names: "from"},
		{name: "a compare range given by half", method: http.MethodGet, path: "/api/v1/projects/EVL/evals?compare_from=2026-11-01T00:00:00Z", status: 400, code: "INVALID_QUERY", names: "compare_to"},
		{name: "a window over 84 days", method: http.MethodGet, path: "/api/v1/projects/EVL/evals?from=2026-01-01T00:00:00Z&to=2026-11-01T00:00:00Z", status: 400, code: "INVALID_QUERY", names: "84 days"},
		{name: "a compare range over 84 days", method: http.MethodGet, path: "/api/v1/evals?compare_from=2026-01-01T00:00:00Z&compare_to=2026-11-01T00:00:00Z", status: 400, code: "INVALID_QUERY", names: "compare_from"},
		{name: "a kind no eval has", method: http.MethodGet, path: "/api/v1/projects/EVL/evals?kind=weather", status: 400, code: "INVALID_QUERY", names: "weather"},
		{name: "a project no row holds", method: http.MethodGet, path: "/api/v1/projects/NONE/evals", status: 404, code: "PROJECT_NOT_FOUND"},
		{name: "a project filter no row holds", method: http.MethodGet, path: "/api/v1/evals?project=EVL&project=NONE", status: 404, code: "PROJECT_NOT_FOUND", names: "NONE"},
		{name: "an unknown slug's versions", method: http.MethodGet, path: "/api/v1/projects/EVL/evals/no-such-eval", status: 404, code: apicode.EvalNotFound.V1Name()},
		{name: "an unknown slug's items", method: http.MethodGet, path: "/api/v1/projects/EVL/evals/no-such-eval/items", status: 404, code: apicode.EvalNotFound.V1Name()},
		{name: "a sort no table has", method: http.MethodGet, path: "/api/v1/projects/EVL/evals/pr-ci/items?sort=fastest", status: 400, code: "INVALID_QUERY", names: "fastest"},
		{name: "a list read with an undeclared key", method: http.MethodGet, path: "/api/v1/projects/EVL/evals?scope=roots", status: 400, code: "INVALID_QUERY", names: `"scope"`},
		{name: "a list read naming a project", method: http.MethodGet, path: "/api/v1/projects/EVL/evals?project=EVL", status: 400, code: "INVALID_QUERY", names: `"project"`},
		{name: "a cross-project read with an undeclared key", method: http.MethodGet, path: "/api/v1/evals?project=EVL&scope=roots", status: 400, code: "INVALID_QUERY", names: `"scope"`},
		{name: "a cross-project read with an items filter", method: http.MethodGet, path: "/api/v1/evals?series=hours", status: 400, code: "INVALID_QUERY", names: `"series"`},
		{name: "an eval's versions with an undeclared key", method: http.MethodGet, path: "/api/v1/projects/EVL/evals/pr-ci?scope=roots", status: 400, code: "INVALID_QUERY", names: `"scope"`},
		{name: "an eval's versions with a kind", method: http.MethodGet, path: "/api/v1/projects/EVL/evals/pr-ci?kind=ci", status: 400, code: "INVALID_QUERY", names: `"kind"`},
		{name: "an eval's items with an undeclared key", method: http.MethodGet, path: "/api/v1/projects/EVL/evals/pr-ci/items?scope=roots", status: 400, code: "INVALID_QUERY", names: `"scope"`},
		{name: "an eval's items with a kind", method: http.MethodGet, path: "/api/v1/projects/EVL/evals/pr-ci/items?kind=ci", status: 400, code: "INVALID_QUERY", names: `"kind"`},
		{name: "a list read with two kinds", method: http.MethodGet, path: "/api/v1/projects/EVL/evals?kind=legion&kind=ci", status: 400, code: "INVALID_QUERY", names: `"kind"`},
		{name: "a cross-project read with two window ends", method: http.MethodGet, path: "/api/v1/evals?project=EVL&to=2026-11-02T00:00:00Z&to=2026-11-03T00:00:00Z", status: 400, code: "INVALID_QUERY", names: `"to"`},
		{name: "an eval's versions with two compare starts", method: http.MethodGet, path: "/api/v1/projects/EVL/evals/pr-ci?compare_from=2026-10-01T00:00:00Z&compare_from=2026-10-02T00:00:00Z&compare_to=2026-10-03T00:00:00Z", status: 400, code: "INVALID_QUERY", names: `"compare_from"`},
		{name: "an eval's items with two sorts", method: http.MethodGet, path: "/api/v1/projects/EVL/evals/pr-ci/items?sort=median&sort=failures", status: 400, code: "INVALID_QUERY", names: `"sort"`},
		{name: "an eval's items with two series", method: http.MethodGet, path: "/api/v1/projects/EVL/evals/pr-ci/items?series=jobs&series=minutes", status: 400, code: "INVALID_QUERY", names: `"series"`},
		{name: "an eval's items with two rows", method: http.MethodGet, path: "/api/v1/projects/EVL/evals/pr-ci/items?row_kind=job&row=a&row=b", status: 400, code: "INVALID_QUERY", names: `"row"`},
		{name: "a readings write with a window", method: http.MethodPost, path: readings + "?from=2026-11-01T00:00:00Z", body: map[string]any{"readings": []any{good}}, key: "r-query", status: 400, code: "INVALID_QUERY", names: `"from"`},
		{name: "a readings write naming its session twice", method: http.MethodPost, path: readings + "?session=s-1&session=s-2", body: map[string]any{"readings": []any{good}}, key: "r-sessions", status: 400, code: "INVALID_QUERY", names: `"session"`},
		{name: "a register write with a window", method: http.MethodPost, path: "/api/v1/projects/EVL/evals?from=x", body: map[string]any{"slug": "query-keys", "name": "Query keys"}, key: "g-query", status: 400, code: "INVALID_QUERY", names: `"from"`},
		{name: "a register write naming its session twice", method: http.MethodPost, path: "/api/v1/projects/EVL/evals?session=s-1&session=s-2", body: map[string]any{"slug": "query-keys", "name": "Query keys"}, key: "g-sessions", status: 400, code: "INVALID_QUERY", names: `"session"`},
		{name: "a register write with a null body at v1", method: http.MethodPost, path: "/api/v1/projects/EVL/evals", body: json.RawMessage(`null`), key: "g-null-v1", status: 400, code: "INVALID_JSON"},
		{name: "a readings write with a null body at v1", method: http.MethodPost, path: readings, body: json.RawMessage(`null`), key: "r-null-v1", status: 400, code: "INVALID_JSON"},
		{name: "a register write with a null body at v2", method: http.MethodPost, path: "/api/v2/projects/EVL/evals", body: json.RawMessage(`null`), key: "g-null-v2", status: 400, code: "INVALID_JSON"},
		{name: "a readings write with a null body at v2", method: http.MethodPost, path: "/api/v2/projects/EVL/evals/review-time/readings", body: json.RawMessage(`null`), key: "r-null-v2", status: 400, code: "INVALID_JSON"},
		{name: "a register write naming its slug twice", method: http.MethodPost, path: "/api/v1/projects/EVL/evals", body: json.RawMessage(`{"slug": "review-time", "name": "Review time", "slug": "pr-ci"}`), key: "g-twice-slug", status: 400, code: "INVALID_JSON", names: `the body holds the key "slug" twice`},
		{name: "a register write naming a series' min_n twice", method: http.MethodPost, path: "/api/v1/projects/EVL/evals", body: json.RawMessage(`{"slug": "pr-ci", "series": [{"series": "job:*", "min_n": 3, "min_n": 4}]}`), key: "g-twice-min-n", status: 400, code: "INVALID_JSON", names: `series[0] holds the key "min_n" twice`},
		{name: "a register write naming a link's rel twice", method: http.MethodPost, path: "/api/v1/projects/EVL/evals", body: json.RawMessage(`{"slug": "review-time", "links": [{"rel": "describedby", "href": "https://example.com/method", "rel": "via"}]}`), key: "g-twice-rel", status: 400, code: "INVALID_JSON", names: `links[0] holds the key "rel" twice`},
		{name: "a readings write naming its readings twice", method: http.MethodPost, path: readings, body: json.RawMessage(`{"readings": [` + mustJSON(t, good) + `], "readings": []}`), key: "r-twice-readings", status: 400, code: "INVALID_JSON", names: `the body holds the key "readings" twice`},
		{name: "a readings write naming its actor's id twice", method: http.MethodPost, path: readings, body: json.RawMessage(`{"actor": {"kind": "session", "id": "s-1", "id": "s-2"}, "readings": [` + mustJSON(t, good) + `]}`), key: "r-twice-actor", status: 400, code: "INVALID_JSON", names: `actor holds the key "id" twice`},
		{name: "a reading naming its series twice", method: http.MethodPost, path: readings, body: json.RawMessage(`{"readings": [{"series": "minutes", "row_kind": "sample", "value": 1, "measured_at": "` + at.Format(time.RFC3339Nano) + `", "series": "hours"}]}`), key: "r-twice-series", status: 400, code: "INVALID_JSON", names: `readings[0] holds the key "series" twice`},
		{name: "a reading naming an attribute twice", method: http.MethodPost, path: readings, body: json.RawMessage(`{"readings": [{"series": "minutes", "row_kind": "sample", "value": 1, "measured_at": "` + at.Format(time.RFC3339Nano) + `", "attributes": {"repo": "acme/widgets", "repo": "acme/gadgets"}}]}`), key: "r-twice-attribute", status: 400, code: "INVALID_JSON", names: `readings[0].attributes holds the key "repo" twice`},
		{name: "a target past 1 on a ratio eval", method: http.MethodPost, path: "/api/v1/projects/EVL/evals", body: map[string]any{"slug": evals.SlugDeployRunSuccess, "target": 7}, key: "g-target-ratio", status: 400, code: evals.CodeFieldInvalid, names: "target 7", field: "target"},
		{name: "a target below 0 on an eval of deploys a day", method: http.MethodPost, path: "/api/v1/projects/EVL/evals", body: map[string]any{"slug": evals.SlugDeployFrequency, "target": -3}, key: "g-target-count", status: 400, code: evals.CodeFieldInvalid, names: "target -3", field: "target"},
		{name: "a target of 300 judged by runs.rate on a ratio eval", method: http.MethodPost, path: "/api/v1/projects/EVL/evals", body: map[string]any{"slug": evals.SlugDeployRunSuccess, "target": 300, "target_judges": []string{"runs.rate"}}, key: "g-target-rate", status: 400, code: evals.CodeFieldInvalid, names: "runs.rate", field: "target"},
		{name: "a target of 300 judged by runs.concluded and runs.rate", method: http.MethodPost, path: "/api/v1/projects/EVL/evals", body: map[string]any{"slug": evals.SlugDeployRunSuccess, "target": 300, "target_judges": []string{"runs.concluded", "runs.rate"}}, key: "g-target-both", status: 400, code: evals.CodeFieldInvalid, names: "runs.rate", field: "target"},
		{name: "a readings write with no Idempotency-Key", method: http.MethodPost, path: readings, body: map[string]any{"readings": []any{good}}, status: 400, code: apicode.IdempotencyKeyRequired.V1Name()},
		{name: "a reading carrying recorded_by", method: http.MethodPost, path: readings, body: map[string]any{"readings": []any{withKey(map[string]any{"recorded_by": map[string]any{"kind": "user", "id": "mallory"}})}}, key: "r-by", status: 400, code: evals.CodeFieldServerSet, names: "recorded_by", rows: []int{0}},
		{name: "a reading carrying recorded_at", method: http.MethodPost, path: readings, body: map[string]any{"readings": []any{withKey(map[string]any{"recorded_at": at.Format(time.RFC3339)})}}, key: "r-at", status: 400, code: evals.CodeFieldServerSet, names: "recorded_at", rows: []int{0}},
		{name: "a batch whose second row has no value", method: http.MethodPost, path: readings, body: map[string]any{"readings": []any{good, map[string]any{"series": "minutes", "row_kind": "sample", "measured_at": at.Format(time.RFC3339)}}}, key: "r-row", status: 400, code: evals.CodeValueOrReason, rows: []int{1}},
		{name: "a reading's link with a relative href", method: http.MethodPost, path: readings, body: map[string]any{"readings": []any{withKey(map[string]any{"links": []any{map[string]any{"rel": "via", "href": "/runs/1"}}})}}, key: "r-link", status: 400, code: evals.CodeLinkHrefNotAbsolute, rows: []int{0}},
		{name: "a register write's link with a relative href", method: http.MethodPost, path: "/api/v1/projects/EVL/evals", body: map[string]any{"slug": "review-time", "links": []any{map[string]any{"rel": "describedby", "href": "docs/method.md"}}}, key: "g-link", status: 400, code: evals.CodeLinkHrefNotAbsolute},
		{name: "a reading's link to a javascript: URL", method: http.MethodPost, path: readings, body: map[string]any{"readings": []any{withKey(map[string]any{"links": []any{map[string]any{"rel": "via", "href": "javascript:alert(1)"}}})}}, key: "r-scheme", status: 400, code: evals.CodeLinkHrefNotHTTP, names: "links[0].href", rows: []int{0}},
		{name: "a register write's link to a mailto: URL", method: http.MethodPost, path: "/api/v1/projects/EVL/evals", body: map[string]any{"slug": "review-time", "links": []any{map[string]any{"rel": "author", "href": "mailto:alice@example.com"}}}, key: "g-scheme", status: 400, code: evals.CodeLinkHrefNotHTTP, names: "links[0]"},
		{name: "a reading measured before 2025", method: http.MethodPost, path: readings, body: map[string]any{"readings": []any{withKey(map[string]any{"measured_at": "2024-12-31T23:59:59Z"})}}, key: "r-early", status: 400, code: evals.CodeMeasuredAtOutOfRange, names: "measured_at", rows: []int{0}},
		{name: "a reading whose row_key no index entry holds", method: http.MethodPost, path: readings, body: map[string]any{"readings": []any{withKey(map[string]any{"row_key": strings.Repeat("k", 513)})}}, key: "r-long", status: 400, code: evals.CodeKeyTooLong, names: "row_key", rows: []int{0}},
		{name: "a register write naming a computed eval's unit", method: http.MethodPost, path: "/api/v1/projects/EVL/evals", body: map[string]any{"slug": "pr-ci", "unit": "mins"}, key: "g-unit", status: 400, code: evals.CodeFieldComputed, names: "unit"},
		{name: "a register write naming a computed eval's series fold", method: http.MethodPost, path: "/api/v1/projects/EVL/evals", body: map[string]any{"slug": "pr-ci", "series": []any{map[string]any{"series": evals.SeriesJobs, "agg": "max"}}}, key: "g-agg", status: 400, code: evals.CodeFieldComputed, names: "series[0].agg"},
		{name: "a register write naming the target in another case", method: http.MethodPost, path: "/api/v1/projects/EVL/evals", body: map[string]any{"slug": "pr-ci", "Target": 10}, key: "g-case-target", status: 400, code: "INVALID_JSON", names: `"Target"`},
		{name: "a register write naming a series' min_n in another case", method: http.MethodPost, path: "/api/v1/projects/EVL/evals", body: map[string]any{"slug": "pr-ci", "series": []any{map[string]any{"series": evals.SeriesJobs, "Min_N": 3}}}, key: "g-case-min-n", status: 400, code: "INVALID_JSON", names: `series[0] holds the key "Min_N"`},
		{name: "a register write naming a link's rel in another case", method: http.MethodPost, path: "/api/v1/projects/EVL/evals", body: map[string]any{"slug": "pr-ci", "links": []any{map[string]any{"Rel": "describedby", "href": "https://example.com/method"}}}, key: "g-case-rel", status: 400, code: "INVALID_JSON", names: `links[0] holds the key "Rel"`},
		{name: "a register write naming a failure mode in another case", method: http.MethodPost, path: "/api/v1/projects/EVL/evals", body: map[string]any{"slug": "review-time", "failure_modes": []any{map[string]any{"Mode": "a slow reviewer", "guard": "a second reviewer"}}}, key: "g-case-mode", status: 400, code: "INVALID_JSON", names: `failure_modes[0] holds the key "Mode"`},
		{name: "a readings write naming its readings in another case", method: http.MethodPost, path: readings, body: map[string]any{"Readings": []any{good}}, key: "r-case-readings", status: 400, code: "INVALID_JSON", names: `"Readings"`},
		{name: "a reading naming its series in another case", method: http.MethodPost, path: readings, body: map[string]any{"readings": []any{withKey(map[string]any{"Series": "hours"})}}, key: "r-case-series", status: 400, code: evals.CodeReadingInvalid, names: `"Series"`, rows: []int{0}},
		{name: "a reading's link naming its rel in another case", method: http.MethodPost, path: readings, body: map[string]any{"readings": []any{withKey(map[string]any{"links": []any{map[string]any{"Rel": "via", "href": "https://example.com/run"}}})}}, key: "r-case-rel", status: 400, code: evals.CodeReadingInvalid, names: "links[0].Rel", rows: []int{0}},
		{name: "a PUT of a reading", method: http.MethodPut, path: readings + "/5d4a3b2c-1e0f-4a9b-8c7d-6e5f4a3b2c1d", body: good, status: 405, code: apicode.ReadingAppendOnly.V1Name()},
		{name: "a DELETE of a reading", method: http.MethodDelete, path: readings + "/5d4a3b2c-1e0f-4a9b-8c7d-6e5f4a3b2c1d", status: 405, code: apicode.ReadingAppendOnly.V1Name()},
		{name: "a register write of more series than an eval holds", method: http.MethodPost, path: "/api/v1/projects/EVL/evals", body: map[string]any{"slug": "review-time", "series": manySeries}, key: "g-series-limit", status: 400, code: evals.CodeSeriesLimit, names: seriesLimit},
		{name: "a readings write of more new series than an eval holds", method: http.MethodPost, path: readings, body: map[string]any{"readings": manyReadings}, key: "r-series-limit", status: 400, code: evals.CodeSeriesLimit, names: seriesLimit, rows: []int{evals.MaxEvalSeries}},
	}
	countReadings := `select count(*) from eval_readings where eval_id like 'EVL/%'`
	countVersions := `select count(*) from eval_versions where project_key = 'EVL'`
	readingsBefore, versionsBefore := countRows(t, database, countReadings), countRows(t, database, countVersions)
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			response := evalRequest(t, handler, c.method, c.path, c.body, c.key)
			refusal := decodeBody[evalRefusal](t, response)
			if response.Code != c.status || refusal.Code != c.code {
				t.Fatalf("%s %s: %d %s, want %d %s", c.method, c.path, response.Code, response.Body.String(), c.status, c.code)
			}
			// A row's refusal names its field in the row (rows[i].field); every other refusal in
			// its message.
			named := refusal.Error
			for _, row := range refusal.Rows {
				named += " " + row.Field + " " + row.Message
			}
			if c.names != "" && !strings.Contains(named, c.names) {
				t.Errorf("the refusal %q, rows %+v, does not name %s", refusal.Error, refusal.Rows, c.names)
			}
			if c.field != "" && refusal.Field != c.field {
				t.Errorf("the refusal names the field %q, want %q", refusal.Field, c.field)
			}
			listed := make([]int, len(refusal.Rows))
			for index, row := range refusal.Rows {
				listed[index] = row.Index
				if row.Code != c.code {
					t.Errorf("the refusal lists row %d with code %s, want %s", row.Index, row.Code, c.code)
				}
			}
			if !slices.Equal(listed, c.rows) {
				t.Errorf("the refusal lists the rows %v (%+v), want %v", listed, refusal.Rows, c.rows)
			}
			t.Logf("%s %s: %d %s %q rows %+v", c.method, c.path, response.Code, refusal.Code, refusal.Error, refusal.Rows)
		})
	}
	readingsAfter, versionsAfter := countRows(t, database, countReadings), countRows(t, database, countVersions)
	if readingsAfter != readingsBefore || versionsAfter != versionsBefore {
		t.Errorf("the refused requests changed the readings %d -> %d and the versions %d -> %d, want neither moved",
			readingsBefore, readingsAfter, versionsBefore, versionsAfter)
	}
	t.Logf("%d refusals; readings %d -> %d, versions %d -> %d", len(cases), readingsBefore, readingsAfter, versionsBefore, versionsAfter)

	// The global session parameter is the one query key each write takes.
	accepted := evalRequest(t, handler, http.MethodPost, readings+"?session=s-1", map[string]any{"readings": []any{good}}, "r-session")
	if accepted.Code != http.StatusCreated {
		t.Fatalf("a readings write carrying ?session= alone: status %d, body %s, want 201", accepted.Code, accepted.Body.String())
	}
	if got := countRows(t, database, countReadings); got != readingsAfter+1 {
		t.Errorf("the write with ?session= stored %d readings, want 1", got-readingsAfter)
	}
	// A register write carrying it, whose body names `series` at the top and in each series, and
	// `unit` in two series: one key in two objects, which the body takes.
	versionsBefore = countRows(t, database, countVersions)
	registered := evalRequest(t, handler, http.MethodPost, "/api/v1/projects/EVL/evals?session=s-1", json.RawMessage(
		`{"slug": "query-keys", "name": "Query keys", "unit": "issues", "series": [{"series": "open", "unit": "issues"}, {"series": "closed", "unit": "issues"}]}`,
	), "g-session")
	if registered.Code != http.StatusCreated {
		t.Fatalf("a register write carrying ?session= alone: status %d, body %s, want 201", registered.Code, registered.Body.String())
	}
	if got := countRows(t, database, countVersions); got != versionsBefore+1 {
		t.Errorf("the register write with ?session= stored %d versions, want 1", got-versionsBefore)
	}
	// And each read takes it beside the keys its shape declares, and takes project and repo, the
	// two it reads every value of, more than once.
	for _, path := range []string{
		"/api/v1/projects/EVL/evals?session=s-1",
		"/api/v1/evals?project=EVL&session=s-1",
		"/api/v1/projects/EVL/evals/review-time?session=s-1",
		"/api/v1/projects/EVL/evals/review-time/items?session=s-1",
		"/api/v1/evals?project=EVL&project=EVL&repo=acme/widgets&repo=acme/gadgets",
		"/api/v1/projects/EVL/evals/review-time/items?repo=acme/widgets&repo=acme/gadgets",
	} {
		if read := evalRequest(t, handler, http.MethodGet, path, nil, ""); read.Code != http.StatusOK {
			t.Errorf("GET %s: status %d, body %s, want 200", path, read.Code, read.Body.String())
		}
	}
	// deploy-run-success, in ratio, takes 300 judged by runs.concluded, a count, and stores it; a
	// write of runs.rate alone then would leave that 300 judged by a share, and is refused.
	versionsBefore = countRows(t, database, countVersions)
	counted := evalRequest(t, handler, http.MethodPost, "/api/v1/projects/EVL/evals",
		map[string]any{"slug": evals.SlugDeployRunSuccess, "target": 300, "target_judges": []string{"runs.concluded"}}, "g-target-concluded")
	stored := decodeBody[evalRegisterResponse](t, counted)
	if counted.Code != http.StatusCreated || len(stored.Items) != 1 || !stored.Items[0].Wrote || stored.Items[0].Definition.Target == nil ||
		*stored.Items[0].Definition.Target != 300 || !slices.Equal(stored.Items[0].Definition.TargetJudges, []string{"runs.concluded"}) {
		t.Fatalf("300 judged by runs.concluded on %s: status %d, body %s; want 201 with the version holding 300 judged by runs.concluded",
			evals.SlugDeployRunSuccess, counted.Code, counted.Body.String())
	}
	if got := countRows(t, database, countVersions); got != versionsBefore+1 {
		t.Errorf("300 judged by runs.concluded stored %d versions, want 1", got-versionsBefore)
	}
	judgeOnly := evalRequest(t, handler, http.MethodPost, "/api/v1/projects/EVL/evals",
		map[string]any{"slug": evals.SlugDeployRunSuccess, "target_judges": []string{"runs.rate"}}, "g-target-judge-only")
	if refusal := decodeBody[evalRefusal](t, judgeOnly); judgeOnly.Code != http.StatusBadRequest || refusal.Code != evals.CodeFieldInvalid ||
		refusal.Field != "target" || !strings.Contains(refusal.Error, "runs.rate") {
		t.Errorf("runs.rate alone on 300 judged by runs.concluded: status %d, body %s; want 400 %s naming target and runs.rate",
			judgeOnly.Code, judgeOnly.Body.String(), evals.CodeFieldInvalid)
	}
	if got := countRows(t, database, countVersions); got != versionsBefore+1 {
		t.Errorf("the refused write of runs.rate alone stored %d versions, want none", got-versionsBefore-1)
	}
}

// TestAMegabyteOfBadRowsIsRefusedWithABoundedKeptAnswer: a readings body of nearly a megabyte,
// the most the route takes, of small rows that each lack a value, is refused 400
// READING_VALUE_OR_REASON listing the first evals.MaxRefusedRows refused rows by index and counting
// the rest in rows_omitted, the two together every row sent; that answer takes at most
// evals.MaxAnswerBytes and is the one its idempotency key keeps (request_keys.response), and the
// same body again under the key is answered it byte for byte, replayed (checkKeptReplay), storing
// no reading either time.
func TestAMegabyteOfBadRowsIsRefusedWithABoundedKeptAnswer(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	createTestProject(t, handler, "EVL")
	at := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	var rows []any
	for size := 0; ; {
		next := map[string]any{"series": "s", "row_kind": "r", "row_key": fmt.Sprint(len(rows)), "measured_at": at}
		encoded, err := json.Marshal(next)
		if err != nil {
			t.Fatalf("encode a row: %v", err)
		}
		if size+len(encoded)+1 > 1<<20-512 {
			break
		}
		rows, size = append(rows, next), size+len(encoded)+1
	}
	const key = "bad-rows-megabyte"
	path, body := "/api/v1/projects/EVL/evals/bad-rows/readings", map[string]any{"readings": rows}
	response := evalRequest(t, handler, http.MethodPost, path, body, key)
	refusal := decodeBody[evalRefusal](t, response)
	if response.Code != http.StatusBadRequest || refusal.Code != evals.CodeValueOrReason || len(refusal.Rows) != evals.MaxRefusedRows ||
		refusal.Rows[0].Index != 0 || refusal.Rows[len(refusal.Rows)-1].Index != evals.MaxRefusedRows-1 || len(refusal.Rows)+refusal.RowsOmitted != len(rows) {
		t.Fatalf("a body of %d rows lacking a value was answered %d %s listing %d rows and counting %d more, want 400 %s listing rows 0 to %d and counting the other %d",
			len(rows), response.Code, refusal.Code, len(refusal.Rows), refusal.RowsOmitted, evals.CodeValueOrReason, evals.MaxRefusedRows-1, len(rows)-evals.MaxRefusedRows)
	}
	repeat := evalRequest(t, handler, http.MethodPost, path, body, key)
	checkKeptReplay(t, database, key, response, repeat)
	if stored := countRows(t, database, `select count(*) from eval_readings where eval_id = 'EVL/bad-rows'`); stored != 0 {
		t.Errorf("the refused body stored %d readings", stored)
	}
	t.Logf("%d rows refused: %d listed, %d counted; an answer of %d bytes, kept and replayed: %s", len(rows), len(refusal.Rows), refusal.RowsOmitted,
		response.Body.Len(), refusal.Error)
}

// showKept is the size of a kept answer as a failure names it, "none" where the key keeps none.
func showKept(kept *int64) string {
	if kept == nil {
		return "none"
	}
	return fmt.Sprint(*kept)
}

// keptAnswer is the size of the answer the idempotency key key keeps (request_keys.response), nil
// where it keeps none.
func keptAnswer(t *testing.T, database *store.Store, key string) *int64 {
	t.Helper()
	var kept *int64
	if err := database.Pool.QueryRow(t.Context(), `select octet_length(response) from request_keys where idempotency_key = $1`, key).Scan(&kept); err != nil {
		t.Fatalf("read the answer the key %s keeps: %v", key, err)
	}
	return kept
}

// checkKeptReplay fails unless first, an eval write's answer, takes at most evals.MaxAnswerBytes
// and is the answer its key keeps, and repeat, the same request again under that key, is answered
// it byte for byte and marked replayed: not ANSWER_NOT_KEPT, which a key answers whose first
// answer was past what it keeps.
func checkKeptReplay(t *testing.T, database *store.Store, key string, first, repeat *httptest.ResponseRecorder) {
	t.Helper()
	kept := keptAnswer(t, database, key)
	if first.Body.Len() > evals.MaxAnswerBytes || kept == nil || *kept != int64(first.Body.Len()) {
		t.Errorf("the write answered %d bytes and its key keeps %s, want the answer kept whole, within %d", first.Body.Len(), showKept(kept), evals.MaxAnswerBytes)
	}
	if repeat.Code != first.Code || repeat.Header().Get(contracts.IdempotencyReplayedHeader) == "" || repeat.Body.String() != first.Body.String() {
		var refusal evalRefusal
		_ = json.Unmarshal(repeat.Body.Bytes(), &refusal)
		t.Errorf("the repeat under the key answered %d %s (%s %q), %d bytes; want the first answer, %d and %d bytes, replayed",
			repeat.Code, refusal.Code, contracts.IdempotencyReplayedHeader, repeat.Header().Get(contracts.IdempotencyReplayedHeader),
			repeat.Body.Len(), first.Code, first.Body.Len())
	}
}

// TestAMegabyteOfGoodReadingsIsAnsweredWithABoundedKeptAnswer: a readings body of nearly a
// megabyte, the most the route takes, of small good readings stores every one of them and is
// answered 201 counting them all in total and listing the first of them in the batch's order,
// fewer than total, limit counting those; that answer takes at most evals.MaxAnswerBytes and is
// the one its idempotency key keeps; and the same request again under the key is answered it
// byte for byte, replayed, storing no second reading. A reading the answer leaves out is read
// back with its id from the eval's items.
func TestAMegabyteOfGoodReadingsIsAnsweredWithABoundedKeptAnswer(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	createTestProject(t, handler, "EVL")
	at := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	var rows []any
	for size := 0; ; {
		next := map[string]any{"series": "s", "row_kind": "r", "row_key": fmt.Sprint(len(rows)), "value": 1, "measured_at": at}
		encoded, err := json.Marshal(next)
		if err != nil {
			t.Fatalf("encode a row: %v", err)
		}
		if size+len(encoded)+1 > 1<<20-512 {
			break
		}
		rows, size = append(rows, next), size+len(encoded)+1
	}
	const key = "good-rows-megabyte"
	path, body := "/api/v1/projects/EVL/evals/good-rows/readings", map[string]any{"readings": rows}
	count := func() int64 {
		return countRows(t, database, `select count(*) from eval_readings where eval_id = 'EVL/good-rows'`)
	}
	first := evalRequest(t, handler, http.MethodPost, path, body, key)
	if first.Code != http.StatusCreated {
		t.Fatalf("a body of %d good readings: status %d, %.300s", len(rows), first.Code, first.Body.String())
	}
	answer := decodeBody[evalReadingsResponse](t, first)
	ordered := true
	for index, item := range answer.Items {
		ordered = ordered && item.RowKey == fmt.Sprint(index)
	}
	if answer.Total != len(rows) || answer.Limit != len(answer.Items) || answer.Offset != 0 || len(answer.Items) == 0 || len(answer.Items) >= len(rows) || !ordered {
		t.Errorf("a body of %d readings was answered total %d, limit %d, offset %d, %d items in the batch's order %t; want total %d and fewer items, the first, counted by limit",
			len(rows), answer.Total, answer.Limit, answer.Offset, len(answer.Items), ordered, len(rows))
	}
	stored := count()
	repeat := evalRequest(t, handler, http.MethodPost, path, body, key)
	checkKeptReplay(t, database, key, first, repeat)
	if again := count(); stored != int64(len(rows)) || again != stored {
		t.Errorf("the body stored %d readings and its repeat left %d, want %d both times", stored, again, len(rows))
	}
	last := fmt.Sprint(len(rows) - 1)
	items := evalGet[evalItemsResponse](t, handler, "/api/v1/projects/EVL/evals/good-rows/items?row_kind=r&row="+last)
	if len(items.Items) != 1 || items.Items[0].Cols["id"] == nil || items.Items[0].Cols["id"] == "" {
		t.Errorf("the items of row %s answer %+v, want the one reading with its id", last, items.Items)
	}
	t.Logf("%d readings stored: %d listed in an answer of %d bytes, kept and replayed", len(rows), len(answer.Items), first.Body.Len())
}

// TestTheMostSeriesAtTheLargestNamesAreAnsweredWithABoundedKeptAnswer: a register write of
// evals.MaxEvalSeries series under a slug and names of the most bytes a key holds (512), which
// all listed would pass the answer's bound, is answered 201 with series_total
// evals.MaxEvalSeries and the first of the eval's series by name, fewer than all; that answer takes
// at most evals.MaxAnswerBytes and is the one its idempotency key keeps; and the same request
// again under the key is answered it byte for byte, replayed, storing no second version.
func TestTheMostSeriesAtTheLargestNamesAreAnsweredWithABoundedKeptAnswer(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	createTestProject(t, handler, "EVL")
	const keyBytes = 512
	slug := strings.Repeat("a", keyBytes)
	names := make([]string, evals.MaxEvalSeries)
	var series []any
	for index := range names {
		head := fmt.Sprintf("s%03d-", index)
		names[index] = head + strings.Repeat("x", keyBytes-len(head))
		series = append(series, map[string]any{"series": names[index]})
	}
	const key = "most-series"
	path, body := "/api/v1/projects/EVL/evals", map[string]any{"slug": slug, "series": series}
	versions := func() [2]int64 {
		return [2]int64{
			countRows(t, database, `select count(*) from eval_versions where eval_id = $1`, "EVL/"+slug),
			countRows(t, database, `select count(*) from eval_series where eval_id = $1`, "EVL/"+slug),
		}
	}
	first := evalRequest(t, handler, http.MethodPost, path, body, key)
	if first.Code != http.StatusCreated {
		t.Fatalf("a register write of %d series: status %d, %.300s", len(names), first.Code, first.Body.String())
	}
	answer := decodeBody[evalRegisterResponse](t, first)
	if len(answer.Items) != 1 {
		t.Fatalf("the register write answered %d items, want 1", len(answer.Items))
	}
	registered := answer.Items[0]
	listed := make([]string, len(registered.Series))
	for index, one := range registered.Series {
		listed[index] = one.Series
	}
	if registered.SeriesTotal != evals.MaxEvalSeries || len(listed) == 0 || len(listed) >= evals.MaxEvalSeries || !slices.Equal(listed, names[:len(listed)]) {
		t.Errorf("the register write of %d series answered series_total %d and %d series, the first by name %t; want %d and fewer, the first by name",
			len(names), registered.SeriesTotal, len(listed), slices.Equal(listed, names[:min(len(listed), len(names))]), evals.MaxEvalSeries)
	}
	stored := versions()
	repeat := evalRequest(t, handler, http.MethodPost, path, body, key)
	checkKeptReplay(t, database, key, first, repeat)
	if again := versions(); stored != [2]int64{1, int64(evals.MaxEvalSeries)} || again != stored {
		t.Errorf("the write stored %v versions of the definition and of series, and its repeat left %v; want 1 and %d both times", stored, again, evals.MaxEvalSeries)
	}
	t.Logf("%d series registered: %d listed in an answer of %d bytes, kept and replayed", registered.SeriesTotal, len(listed), first.Body.Len())
}

// TestAReadingsBatchRepeatedUnderItsKeyIsWrittenOnce: a batch of three under one key stores
// three readings; the repeat under that key stores none and is answered the first answer, marked
// replayed; the same batch under a fresh key stores three more, the negative control; and a
// correction stores a new reading and leaves the one it replaces stored, superseded, and out of the
// items read.
func TestAReadingsBatchRepeatedUnderItsKeyIsWrittenOnce(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	createTestProject(t, handler, "EVL")
	at := time.Now().UTC().Add(-time.Hour)
	batch := map[string]any{"readings": []any{reading("minutes", 10, at), reading("minutes", 15, at), reading("minutes", 40, at)}}
	path := "/api/v1/projects/EVL/evals/review-time/readings"
	count := func() int64 {
		return countRows(t, database, `select count(*) from eval_readings where eval_id = 'EVL/review-time'`)
	}

	first := evalRequest(t, handler, http.MethodPost, path, batch, "batch-1")
	if first.Code != http.StatusCreated {
		t.Fatalf("the batch: status %d, body %s", first.Code, first.Body.String())
	}
	afterFirst := count()
	repeat := evalRequest(t, handler, http.MethodPost, path, batch, "batch-1")
	afterRepeat := count()
	if repeat.Code != http.StatusCreated || repeat.Header().Get(contracts.IdempotencyReplayedHeader) == "" {
		t.Fatalf("the repeat: status %d, %s %q, want 201 replayed", repeat.Code, contracts.IdempotencyReplayedHeader,
			repeat.Header().Get(contracts.IdempotencyReplayedHeader))
	}
	if repeat.Body.String() != first.Body.String() {
		t.Errorf("the repeat answered %s, want the first answer %s", repeat.Body.String(), first.Body.String())
	}
	fresh := evalRequest(t, handler, http.MethodPost, path, batch, "batch-2")
	afterFresh := count()
	if fresh.Code != http.StatusCreated || afterFirst != 3 || afterRepeat != 3 || afterFresh != 6 {
		t.Fatalf("readings after the batch %d, after its repeat %d, after the batch under a fresh key %d (status %d); want 3, 3, 6",
			afterFirst, afterRepeat, afterFresh, fresh.Code)
	}

	written := decodeBody[evalReadingsResponse](t, first)
	replaced := written.Items[2].ID
	correction := evalRequest(t, handler, http.MethodPost, path, map[string]any{"readings": []any{
		map[string]any{"series": "minutes", "row_kind": "sample", "row_key": "run-40", "value": 4, "measured_at": at.Format(time.RFC3339Nano), "replaces": replaced},
	}}, "correction-1")
	if correction.Code != http.StatusCreated {
		t.Fatalf("the correction: status %d, body %s", correction.Code, correction.Body.String())
	}
	superseded := countRows(t, database, `select count(*) from eval_readings where id = $1 and superseded_at is not null`, replaced)
	// run-40 stands twice: the fresh batch's own reading, and the correction of the first batch's.
	items := evalGet[evalItemsResponse](t, handler, "/api/v1/projects/EVL/evals/review-time/items?row_kind=sample&row=run-40")
	if count() != 7 || superseded != 1 || items.Total != 2 {
		t.Errorf("after the correction %d readings, the replaced one superseded %d, %d standing under run-40 (items %+v); want 7, 1, 2",
			count(), superseded, items.Total, items.Items)
	}
	t.Logf("readings: %d after the batch, %d after its repeat (replayed), %d after a fresh key, %d after a correction; the replaced reading superseded",
		afterFirst, afterRepeat, afterFresh, count())
}

// TestAReadingUnderAnUnknownSlugRegistersItsEvalOnce: readings under a slug no eval holds
// register exactly one eval with the caller as owner, no target and state active; the register
// write then adds the target, whether it is inclusive, the unit, the direction, the name and the
// method, the items route still answers every reading logged before it, and the eval's read
// answers the method's text. A reading under a computed eval's slug is stored and answered by its
// items, and the computed value is the same before and after it.
func TestAReadingUnderAnUnknownSlugRegistersItsEvalOnce(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	createTestProject(t, handler, "EVL")
	now := time.Now().UTC()
	today := measures.Midnight(now)
	window := url.Values{"from": {today.Format(time.RFC3339)}, "to": {today.AddDate(0, 0, 1).Format(time.RFC3339)}}.Encode()
	// Each reading is measured at today's start, in the window whatever the minute of the day.
	for index, value := range []float64{0.8, 0.9} {
		response := evalRequest(t, handler, http.MethodPost, "/api/v1/projects/EVL/evals/cache-hits/readings",
			map[string]any{"readings": []any{reading("share", value, today)}}, fmt.Sprintf("cache-%d", index))
		if response.Code != http.StatusCreated {
			t.Fatalf("reading %d: status %d, body %s", index, response.Code, response.Body.String())
		}
		if got := decodeBody[evalReadingsResponse](t, response).Registered; got != (index == 0) {
			t.Errorf("reading %d answered registered %t, want %t", index, got, index == 0)
		}
	}
	list := evalGet[evalListResponse](t, handler, "/api/v1/projects/EVL/evals?kind=experiment&"+window)
	item := findEval(t, list.Items, "EVL", "cache-hits")
	versions := countRows(t, database, `select count(*) from eval_versions where eval_id = 'EVL/cache-hits'`)
	definition := item.Definition
	if versions != 1 || definition.Target != nil || definition.State != evals.StateActive || item.Owner.Person != "alice" ||
		item.Owner.WrittenBy.ID != "alice" || definition.WrittenVia != evals.ViaReading {
		t.Fatalf("the slug holds %d versions, %+v owned by %+v; want one, no target, active, alice's, written by a reading",
			versions, definition, item.Owner)
	}

	method := "The share of cache reads served without a fetch, one reading per run."
	registered := evalRequest(t, handler, http.MethodPost, "/api/v1/projects/EVL/evals", map[string]any{
		"slug": "cache-hits", "name": "Cache hits", "unit": "ratio", "direction": "higher_better",
		"target": 0.85, "target_inclusive": true, "doc_text": method,
	}, "cache-register")
	if registered.Code != http.StatusCreated {
		t.Fatalf("register: status %d, body %s", registered.Code, registered.Body.String())
	}
	// The readings alone: the items of a logged eval also answer its day rows (row_kind day).
	items := evalGet[evalItemsResponse](t, handler, "/api/v1/projects/EVL/evals/cache-hits/items?row_kind=sample&"+window)
	detail := evalGet[evalDetailResponse](t, handler, "/api/v1/projects/EVL/evals/cache-hits?"+window)
	newest := detail.Items[0]
	if items.Total != 2 || detail.DocText == nil || *detail.DocText != method || newest.Definition.Target == nil ||
		*newest.Definition.Target != 0.85 || !newest.Definition.TargetInclusive || newest.Definition.Direction != "higher_better" ||
		newest.Definition.Unit != "ratio" || newest.Definition.Name != "Cache hits" {
		t.Fatalf("after registration the items answer %d readings, the method %v, the newest version %+v; want 2, %q, the registered fields",
			items.Total, detail.DocText, newest.Definition, method)
	}
	t.Logf("cache-hits: %d version before registration, %d readings answered after it, method %q, verdict %+v",
		versions, items.Total, *detail.DocText, newest.Verdict)

	// A computed eval with a day row of its own: three deploys today.
	if _, err := database.Pool.Exec(t.Context(), `
		insert into eval_days (project_key, eval_id, series, repo, day, listed, n, sum, counts, built_by)
		values ('EVL', 'EVL/deploy-frequency', 'deploys', '', $1, true, 3, 3, '{"with_prs": 2}', 'test')
	`, today); err != nil {
		t.Fatalf("write deploy-frequency's day row: %v", err)
	}
	value := func() string {
		list := evalGet[evalListResponse](t, handler, "/api/v1/projects/EVL/evals?kind=delivery&"+window)
		encoded, err := json.Marshal(seriesValues(t, findEval(t, list.Items, "EVL", evals.SlugDeployFrequency).Series, "deploys").Window)
		if err != nil {
			t.Fatalf("encode deploy-frequency's statistics: %v", err)
		}
		return string(encoded)
	}
	before := value()
	logged := evalRequest(t, handler, http.MethodPost, "/api/v1/projects/EVL/evals/deploy-frequency/readings",
		map[string]any{"readings": []any{reading("deploys", 500, today)}}, "computed-reading")
	if logged.Code != http.StatusCreated || decodeBody[evalReadingsResponse](t, logged).Registered {
		t.Fatalf("a reading under deploy-frequency: status %d, body %s, want 201 registering nothing", logged.Code, logged.Body.String())
	}
	answered := evalGet[evalItemsResponse](t, handler, "/api/v1/projects/EVL/evals/deploy-frequency/items?row_kind=sample&"+window)
	after := value()
	if answered.Total != 1 || before != after || !strings.Contains(before, `"deploys":3`) {
		t.Errorf("the reading under deploy-frequency is answered by %d items; the value read %s before it and %s after; want 1 item and 3 deploys both times",
			answered.Total, before, after)
	}
	t.Logf("deploy-frequency's deploys before the reading %s, after it %s; its items answer the reading %d time(s)", before, after, answered.Total)
}

// TestAnEvalsVersionsAreAnsweredNewestFirst: a register write, a definition change and a
// target change each write a version, a write that changes nothing writes none, and the eval's read
// answers the versions newest first, the newest with the window's values and its verdict, and the
// method its section holds.
func TestAnEvalsVersionsAreAnsweredNewestFirst(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	createTestProject(t, handler, "EVL")
	register := func(key string, body map[string]any, status int) {
		t.Helper()
		body["slug"] = "review-time"
		response := evalRequest(t, handler, http.MethodPost, "/api/v1/projects/EVL/evals", body, key)
		if response.Code != status {
			t.Fatalf("register %v: status %d, body %s, want %d", body, response.Code, response.Body.String(), status)
		}
		checkEvalEnvelope(t, "the register write", response.Body.Bytes())
	}
	register("v1", map[string]any{
		"name": "Review time", "unit": "minutes", "direction": "lower_better", "target": 30, "target_inclusive": false,
		"series": []any{map[string]any{"series": "minutes", "agg": "quantile", "unit": "minutes"}},
	}, http.StatusCreated)
	register("v2", map[string]any{"name": "Review time (median)"}, http.StatusCreated)
	register("v3", map[string]any{"target": 20}, http.StatusCreated)
	register("v3-again", map[string]any{"target": 20}, http.StatusOK)
	method := "The minutes from a review's request to its first answer."
	register("v4", map[string]any{"doc_text": method}, http.StatusCreated)

	now := time.Now().UTC()
	today := measures.Midnight(now)
	logged := evalRequest(t, handler, http.MethodPost, "/api/v1/projects/EVL/evals/review-time/readings", map[string]any{
		"readings": []any{reading("minutes", 10, today), reading("minutes", 15, today), reading("minutes", 40, today)},
	}, "minutes")
	if logged.Code != http.StatusCreated {
		t.Fatalf("log readings: status %d, body %s", logged.Code, logged.Body.String())
	}
	detail := evalGet[evalDetailResponse](t, handler, "/api/v1/projects/EVL/evals/review-time?from="+today.Format(time.RFC3339))
	stored := countRows(t, database, `select count(*) from eval_versions where eval_id = 'EVL/review-time'`)
	var numbers, targets []string
	for _, item := range detail.Items {
		numbers = append(numbers, fmt.Sprint(item.Definition.Version))
		targets = append(targets, fmt.Sprint(*item.Definition.Target))
	}
	if stored != 4 || detail.Total != 4 || !slices.Equal(numbers, []string{"4", "3", "2", "1"}) ||
		!slices.Equal(targets, []string{"20", "20", "30", "30"}) {
		t.Fatalf("%d versions stored, the read answers %d: versions %v, targets %v; want 4 newest first, targets 20 20 30 30", stored, detail.Total, numbers, targets)
	}
	newest := detail.Items[0]
	minutes := seriesValues(t, newest.Series, "minutes")
	if newest.Verdict == nil || newest.Verdict.Met == nil || !*newest.Verdict.Met || minutes.Window["median"] == nil || *minutes.Window["median"] != 15 {
		t.Errorf("the newest version reads %+v with the verdict %+v, want the median 15 under the target 20, met", minutes.Window, newest.Verdict)
	}
	for _, older := range detail.Items[1:] {
		if older.Series != nil || older.Verdict != nil {
			t.Errorf("version %d answers values, want only the newest to", older.Definition.Version)
		}
	}
	if detail.DocText == nil || *detail.DocText != method {
		t.Errorf("the read answers the method %v, want %q", detail.DocText, method)
	}
	t.Logf("%d versions newest first %v, targets %v; the newest reads median %v, verdict met %v; method %q",
		detail.Total, numbers, targets, *minutes.Window["median"], *newest.Verdict.Met, *detail.DocText)
}

// TestAProjectScopedCredentialWritesNoPrivateProjectsEval, the negative control of the writes'
// project scope: a broker token scoped to one project is refused 403 PROJECT_SCOPE for a readings
// write and a register write of a private project it does not name, and neither stores a row; the
// same readings write in its own project is answered by the handler (a public project it does not
// name is covered by TestAProjectScopedTokenWritesAnotherProjectsObjects).
func TestAProjectScopedCredentialWritesNoPrivateProjectsEval(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRig(t)
	caller := newBrokerCaller(t)
	const token = "a-token-scoped-to-one-project"
	rig.broker.Says(token, liveNamedToken(caller.jkt))
	for _, key := range []string{brokerTestProject, "OTH"} {
		if created := rig.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": key, "name": key}); created.Code != http.StatusCreated {
			t.Fatalf("create project %s: status %d, body %s", key, created.Code, created.Body.String())
		}
	}
	if _, err := rig.database.Pool.Exec(context.Background(), `update projects set visibility = 'private' where key = 'OTH'`); err != nil {
		t.Fatalf("mark OTH private: %v", err)
	}
	body := map[string]any{"readings": []any{reading("hits", 3, time.Now().UTC().Add(-time.Minute))}}
	send := func(method, path string, body any, key string) *httptest.ResponseRecorder {
		request := caller.presenting(t, method, path, token, body)
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		return rig.serve(request)
	}
	for _, write := range []struct {
		path string
		body any
	}{
		{"/api/v1/projects/OTH/evals/scoped-hits/readings", body},
		{"/api/v1/projects/OTH/evals", map[string]any{"slug": "scoped-hits", "name": "Scoped hits"}},
	} {
		refused := send(http.MethodPost, write.path, write.body, "scoped-"+strings.ReplaceAll(strings.Trim(write.path, "/"), "/", "-"))
		if refusal := decodeBody[evalRefusal](t, refused); refused.Code != http.StatusForbidden || refusal.Code != apicode.ProjectScope.V1Name() {
			t.Fatalf("POST %s: status %d, body %s, want 403 %s", write.path, refused.Code, refused.Body.String(), apicode.ProjectScope.V1Name())
		}
	}
	stored := countRows(t, rig.database, `select count(*) from eval_versions where eval_id = 'OTH/scoped-hits'`)
	readings := countRows(t, rig.database, `select count(*) from eval_readings where eval_id = 'OTH/scoped-hits'`)
	own := send(http.MethodPost, "/api/v1/projects/"+brokerTestProject+"/evals/scoped-hits/readings", body, "scoped-own")
	if stored != 0 || readings != 0 || own.Code != http.StatusCreated {
		t.Fatalf("the refused writes stored %d versions and %d readings, and the write to %s answered %d %s; want none, none, 201",
			stored, readings, brokerTestProject, own.Code, own.Body.String())
	}
	t.Logf("both writes to OTH refused %s, storing nothing; the same readings write to %s answered %d", apicode.ProjectScope.V1Name(), brokerTestProject, own.Code)
}

// currentEvals is the page of project's current evals (evals.Store.Current, one snapshot), every
// eval of the project in one page.
func currentEvals(t *testing.T, database *store.Store, deps Deps, project string) evals.Page[evals.Entry] {
	t.Helper()
	page, err := evals.New(database, deps.Docs, deps.Events, deps.Attributor).Current(t.Context(), []string{project}, "", evalPageMax, 0)
	if err != nil {
		t.Fatalf("read the evals of %s: %v", project, err)
	}
	return page
}

// evalValuesOf is each listed series of slug's eval of project with its values over the window,
// the compare range and the repositories query names, as evals.SeriesValuesOf and Built.Withhold
// state them from its day rows: its definition, the deploy repository recorded with the rows,
// each series' first day, how far its family's rows are whole through, and the day rows of the
// window and the compare range, read in one snapshot and folded once it is committed.
func evalValuesOf(t *testing.T, database *store.Store, deps Deps, project, slug string, query url.Values) []evals.SeriesValues {
	t.Helper()
	ctx := t.Context()
	ranges, err := parseEvalRanges(query)
	if err != nil {
		t.Fatalf("read the ranges of %s: %v", query.Encode(), err)
	}
	tx, err := evals.New(database, deps.Docs, deps.Events, deps.Attributor).BeginSnapshot(ctx)
	if err != nil {
		t.Fatalf("begin the read of %s/%s: %v", project, slug, err)
	}
	defer tx.Rollback(ctx)
	entry, found, err := evals.EvalIn(ctx, tx, evals.EvalID(project, slug))
	if err != nil || !found {
		t.Fatalf("read the eval %s/%s: found %t, %v", project, slug, found, err)
	}
	entries := []evals.Entry{entry}
	deployRepo, err := evals.DeployRepoIn(ctx, tx)
	if err != nil {
		t.Fatalf("read the deploy repository the rows stand built under: %v", err)
	}
	repos, err := evals.StoredRepos(ctx, tx, []string{project}, query["repo"])
	if err != nil {
		t.Fatalf("read the repositories of %v: %v", query["repo"], err)
	}
	firsts, err := evals.FirstDaysIn(ctx, tx, entries, deployRepo)
	if err != nil {
		t.Fatalf("read the first days of %s: %v", entry.Definition.EvalID, err)
	}
	built, err := evals.BuiltIn(ctx, tx, entries, time.Now().UTC())
	if err != nil {
		t.Fatalf("read how far the rows of %s are built: %v", entry.Definition.EvalID, err)
	}
	rows, err := evals.DayWindowIn(ctx, tx, []string{project}, entries, deployRepo, repos, ranges.window, ranges.compare)
	if err != nil {
		t.Fatalf("read the day rows of %s: %v", entry.Definition.EvalID, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("end the read of %s: %v", entry.Definition.EvalID, err)
	}
	values := evals.SeriesValuesOf(entry, rows, firsts[entry.Definition.EvalID], ranges.window, ranges.compare)
	return built.Withhold(entry.Definition, values, ranges.window, ranges.compare)
}

// goldenLegionWindow is what this package reads of one of legion/metrics' golden files: the
// history it was recorded over, its window and, by scope, the figures the base head's Legion
// section answered for it.
type goldenLegionWindow struct {
	Spec struct {
		Project string    `json:"project"`
		Trees   int       `json:"trees"`
		Now     time.Time `json:"now"`
	} `json:"spec"`
	Window struct {
		From time.Time `json:"from"`
		To   time.Time `json:"to"`
	} `json:"window"`
	Reports map[string]struct {
		Finished int `json:"finished"`
		WorkTime struct {
			MedianHours float64           `json:"median_hours"`
			P90Hours    float64           `json:"p90_hours"`
			Issues      []json.RawMessage `json:"issues"`
		} `json:"work_time"`
		PhaseTime struct {
			Bars []struct {
				Role                string  `json:"role"`
				Hours               float64 `json:"hours"`
				Issues              int     `json:"issues"`
				MedianHoursPerIssue float64 `json:"median_hours_per_issue"`
			} `json:"bars"`
			IdleShare float64 `json:"idle_share"`
		} `json:"phase_time"`
		Rework struct {
			MedianReviewRounds    float64 `json:"median_review_rounds"`
			SentBackShare         float64 `json:"sent_back_share"`
			HoursAfterFirstReview float64 `json:"hours_after_first_review"`
		} `json:"rework"`
	} `json:"reports"`
}

// readGoldenLegionWindows reads every golden file of legion/metrics (answers over one legiontest
// history; legion_golden_test.go in internal/dispatch/evals says how they were recorded).
func readGoldenLegionWindows(t *testing.T) []goldenLegionWindow {
	t.Helper()
	files, err := filepath.Glob(filepath.Join("..", "legion", "metrics", "testdata", "golden_compute", "*.json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("list the golden files: %d, %v", len(files), err)
	}
	windows := make([]goldenLegionWindow, len(files))
	for index, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		if err := json.Unmarshal(raw, &windows[index]); err != nil {
			t.Fatalf("decode %s: %v", file, err)
		}
	}
	return windows
}

// seedEvalHistories writes into database, behind handler, the two histories the eval reads are
// checked over, and then refreshes their day rows as the server's refresher writes them, as of
// the later end of the two (refreshEvalDays), which seeds every project's evals too:
// deliverytest's (DELIV, whose issues every pull request names, and DELIVX, which holds none) over
// days of history, and the legiontest history legion/metrics' golden files were recorded over
// (GOLDEN). It answers the delivery fixture and the golden windows.
func seedEvalHistories(t *testing.T, database *store.Store, deps Deps, days int) (deliveryseed.Fixture, []goldenLegionWindow) {
	t.Helper()
	return seedEvalHistoriesAs(t, database, deps, days, false)
}

// seedEvalHistoriesByIssue is seedEvalHistories with the delivery history's attribution inputs left
// unread before the refresh (leaveAttributionInputsUnread), so every pull request counts for DELIV,
// the project of the issue its row names: the history of a test whose oracle is that issue.
func seedEvalHistoriesByIssue(t *testing.T, database *store.Store, deps Deps, days int) (deliveryseed.Fixture, []goldenLegionWindow) {
	t.Helper()
	return seedEvalHistoriesAs(t, database, deps, days, true)
}

// seedEvalHistoriesAs is seedEvalHistories, and with byIssue seedEvalHistoriesByIssue.
func seedEvalHistoriesAs(t *testing.T, database *store.Store, deps Deps, days int, byIssue bool) (deliveryseed.Fixture, []goldenLegionWindow) {
	t.Helper()
	fixture := deliverytest.Seed(t, database.Pool, deliveryseed.Spec{Seed: 2916, OneProject: true, Days: days})
	if byIssue {
		leaveAttributionInputsUnread(t, database.Pool)
	}
	windows := readGoldenLegionWindows(t)
	spec := windows[0].Spec
	history := legiontest.Seed(t, database.Pool, legionseed.Spec{Project: spec.Project, Trees: spec.Trees, Now: spec.Now})
	storeLegionFacts(t, database, history.Project, spec.Now)
	end := spec.Now
	if fixture.To.After(end) {
		end = fixture.To
	}
	refreshEvalDays(t, evals.New(database, deps.Docs, deps.Events, deps.Attributor), database, end.Add(-time.Minute))
	return fixture, windows
}

// storeLegionFacts stores what the facts consumer derives from project's Legion history, as of
// now: the facts of every issue and the filings metric 4 classes (legionfacts.ComputeProject, as
// the facts consumer computes them), from which the refresher writes the project's Legion day rows.
func storeLegionFacts(t *testing.T, database *store.Store, project string, now time.Time) {
	t.Helper()
	ctx := t.Context()
	rows, filings, err := legionfacts.ComputeProject(ctx, database.Pool, project, now)
	if err != nil {
		t.Fatalf("compute the facts of %s: %v", project, err)
	}
	if _, err := legionfacts.WriteProject(ctx, database.Pool, legionfacts.ProjectWrite{Project: project, Rows: rows, Whole: true}); err != nil {
		t.Fatalf("write the facts of %s: %v", project, err)
	}
	if err := legionfacts.WriteFilings(ctx, database.Pool, legionfacts.FilingsWrite{Project: project, Filings: filings, Whole: true}); err != nil {
		t.Fatalf("write the filings of %s: %v", project, err)
	}
}

// refreshEvalDays writes the day rows of database as the server's refresher writes them, as of now
// (evals.Store.RefreshThrough, under testServerBuild): every project seeded, and every family's
// rows from its first input day through now's UTC day, each day with its zero rows.
func refreshEvalDays(t *testing.T, registry *evals.Store, database *store.Store, now time.Time) {
	t.Helper()
	deps := evals.RefresherDeps{Horizon: events.NewHorizon(database.Pool), Build: testServerBuild}
	if err := registry.RefreshThrough(t.Context(), deps, now); err != nil {
		t.Fatalf("refresh the day rows as of %s: %v", now.Format(time.RFC3339), err)
	}
}

// leaveAttributionInputsUnread clears every stored pull request's attribution inputs, as a row
// stored before its GitHub facts were read for them holds none, so the issue its row names
// (issue_key) stands as its attribution: no inputs were read, and a row with none counts by the
// one list its issue_key gives (evals/delivery_days.go's attribution). A test whose oracle is
// deliverytest's issue_key, the project of the issue it names each pull request after, reads its
// rows this way: the history's issues own no repository and only its project's default is the
// deploy repository, so with the inputs read most of its pull requests would count by the
// published defaults (under owner keys whose lists name the issue's project), and those of its
// other repositories, and every one naming an issue of its second project, for no project the
// issue names.
func leaveAttributionInputsUnread(t *testing.T, pool *store.Pool) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `
		update delivery_pull_requests
		set attribution_title_keys = null, attribution_cited_issues = null, attribution_branch_keys = null, attribution_commit_keys = null
	`); err != nil {
		t.Fatalf("leave the pull requests' attribution inputs unread: %v", err)
	}
}

// storedDayRows reads every eval_days row of project, listed or not, every repository's, in key
// order: the rows the partition is checked over, the unowned-p0 rows of each repository among them,
// and the unlisted job series DayWindowIn leaves out.
func storedDayRows(t *testing.T, pool *store.Pool, project string) []evals.DayRow {
	t.Helper()
	rows, err := pool.Query(t.Context(), `
		select eval_id, series, repo, day, listed, n, sum, num, den, max, samples, counts, via_repository
		from eval_days where project_key = $1 order by eval_id, series, repo, day
	`, project)
	if err != nil {
		t.Fatalf("read the day rows of %s: %v", project, err)
	}
	defer rows.Close()
	var stored []evals.DayRow
	for rows.Next() {
		row := evals.DayRow{ProjectKey: project}
		var counts []byte
		if err := rows.Scan(&row.EvalID, &row.Series, &row.Repo, &row.Day, &row.Listed, &row.N, &row.Sum, &row.Num, &row.Den,
			&row.Max, &row.Samples, &counts, &row.ViaRepository); err != nil {
			t.Fatalf("read the day rows of %s: %v", project, err)
		}
		if err := json.Unmarshal(counts, &row.Counts); err != nil {
			t.Fatalf("decode the counts of %s %s: %v", row.EvalID, row.Series, err)
		}
		row.Day = row.Day.UTC()
		stored = append(stored, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the day rows of %s: %v", project, err)
	}
	return stored
}

// checkDayRowPartition is the repository partition over rows, one project's: for every eval,
// series and day, the rows of its repositories add up to its all-repositories row (n, sum, num,
// den, every count and via_repository; sums within 1e-9 of each other, relative to the larger),
// and their samples, put together, are its samples. A repository's row with no all-repositories
// row beside it, or an all-repositories row that counts a row with no repository's row, fails too:
// every counted row is in one repository's rows (a zero row, which counts none, has none); and so
// does a row whose via_repository is more than its n, the rows it counts. It answers how many
// series days it checked and how many repository rows they held.
func checkDayRowPartition(t *testing.T, rows []evals.DayRow) (seriesDays, repositoryRows int) {
	t.Helper()
	type key struct {
		evalID, series string
		day            time.Time
	}
	all := map[key]evals.DayRow{}
	byRepo := map[key][]evals.DayRow{}
	for _, row := range rows {
		if row.ViaRepository > row.N {
			t.Errorf("%s %s of %q on %s counts %d rows through a repository among its %d", row.EvalID, row.Series, row.Repo,
				row.Day.Format(time.DateOnly), row.ViaRepository, row.N)
		}
		k := key{row.EvalID, row.Series, row.Day}
		if row.Repo == "" {
			all[k] = row
			continue
		}
		byRepo[k] = append(byRepo[k], row)
	}
	near := func(a, b float64) bool { return math.Abs(a-b) <= 1e-9*math.Max(math.Abs(a), math.Abs(b)) }
	value := func(v *float64) float64 {
		if v == nil {
			return 0
		}
		return *v
	}
	for k := range byRepo {
		if _, held := all[k]; !held {
			t.Errorf("%s %s on %s has repository rows and no all-repositories row", k.evalID, k.series, k.day.Format(time.DateOnly))
		}
	}
	for _, k := range slices.SortedFunc(maps.Keys(all), func(a, b key) int {
		return cmp.Or(cmp.Compare(a.evalID, b.evalID), cmp.Compare(a.series, b.series), a.day.Compare(b.day))
	}) {
		whole, parts := all[k], byRepo[k]
		name := fmt.Sprintf("%s %s on %s", k.evalID, k.series, k.day.Format(time.DateOnly))
		if len(parts) == 0 {
			if whole.N != 0 {
				t.Errorf("%s has an all-repositories row of %d rows and no repository's row", name, whole.N)
			}
			continue
		}
		seriesDays, repositoryRows = seriesDays+1, repositoryRows+len(parts)
		n, via := 0, 0
		var sum, num, den float64
		counts := map[string]float64{}
		var samples []float64
		for _, part := range parts {
			n, via = n+part.N, via+part.ViaRepository
			sum, num, den = sum+value(part.Sum), num+value(part.Num), den+value(part.Den)
			for name, count := range part.Counts {
				counts[name] += count
			}
			samples = append(samples, part.Samples...)
		}
		wholeCounts := map[string]float64{}
		for name, count := range whole.Counts {
			wholeCounts[name] = count
		}
		wholeSamples := slices.Clone(whole.Samples)
		slices.Sort(samples)
		slices.Sort(wholeSamples)
		if n != whole.N || via != whole.ViaRepository || !near(sum, value(whole.Sum)) || !near(num, value(whole.Num)) ||
			!near(den, value(whole.Den)) || !maps.Equal(counts, wholeCounts) || !slices.Equal(samples, wholeSamples) {
			t.Errorf("%s: the %d repositories' rows add up to n %d, via %d, sum %g, num %g, den %g, counts %v, %d samples; the all-repositories row holds n %d, via %d, sum %g, num %g, den %g, counts %v, %d samples",
				name, len(parts), n, via, sum, num, den, counts, len(samples), whole.N, whole.ViaRepository, value(whole.Sum), value(whole.Num),
				value(whole.Den), wholeCounts, len(wholeSamples))
		}
	}
	return seriesDays, repositoryRows
}

// evalDaysEnding is the n whole UTC days ending at end, exclusive.
func evalDaysEnding(n int, end time.Time) evals.Range {
	return evals.Range{From: end.AddDate(0, 0, -n), To: end}
}

// nearly reports whether got is want within tolerance, a nil got standing for want's absence.
func nearly(got *float64, want, tolerance float64) bool {
	return got != nil && math.Abs(*got-want) <= tolerance
}

// TestTheEvalReadsFoldTheStoredDayRows (R12, R16): over a project with written day rows, every pull
// request of whose history counts for it by the issue its row names (seedEvalHistoriesByIssue),
// the list read answers for one window the numbers the delivery routes answer
// (GET /api/v1/delivery/measures for that window, and /pipeline at its last second, whose seven
// days are the window's, since the Pipeline reads at alone; both build the same parts from the
// population and fold them through the same folds), and the Legion evals answer the numbers the
// base head's Legion section answered (legion/metrics' golden files); a series with no day row
// reads null and names no first day, and a window that starts before a series' first day reads
// null and names it while its per-day array answers the days that exist; GET /api/v1/evals
// answers two projects, one, and with none named every project the store holds, each item equal
// to the project read's; and the items route answers one field set for every row kind, each row
// measured when its value was (itemMeasuredAt).
func TestTheEvalReadsFoldTheStoredDayRows(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{})
	fixture, windows := seedEvalHistoriesByIssue(t, database, deps, 14)

	// The delivery evals against the delivery routes, over seven whole days of the history.
	from, to := fixture.From.AddDate(0, 0, 4), fixture.From.AddDate(0, 0, 11)
	window := url.Values{"from": {from.Format(time.RFC3339)}, "to": {to.Format(time.RFC3339)}}.Encode()
	list := evalGet[evalListResponse](t, handler, "/api/v1/projects/"+fixture.Project+"/evals?limit=200&"+window)
	if list.Window.From != from || list.Window.To != to || list.Window.Days != 7 {
		t.Fatalf("the list states the window %+v, want %s..%s, 7 days", list.Window, from, to)
	}
	route := getDeliveryMeasures(t, handler, window).Measures
	// The seven days ending on to's last second, which are the window's: the Pipeline reads at alone.
	at := url.Values{"at": {to.Add(-time.Second).Format(time.RFC3339)}}.Encode()
	pipeline := evalGet[deliveryPipelineResponse](t, handler, "/api/v1/delivery/pipeline?"+at)
	if want := measures.ShownDays(to.Add(-time.Second)); !slices.Equal(pipeline.Days, want) || want[0] != from.Format(time.DateOnly) {
		t.Fatalf("the Pipeline at %s shows the days %v, want the window's seven, %v from %s", at, pipeline.Days, want, from.Format(time.DateOnly))
	}
	stat := func(slug, series, name string) *float64 {
		return seriesValues(t, findEval(t, list.Items, fixture.Project, slug).Series, series).Window[name]
	}
	compared := 0
	same := func(what string, got *float64, want float64) {
		t.Helper()
		compared++
		if !nearly(got, want, 1e-9) {
			t.Errorf("%s: the eval read answers %s, the delivery route %v", what, showFigure(got), want)
		}
	}
	sameOptional := func(what string, got, want *float64) {
		t.Helper()
		compared++
		if (got == nil) != (want == nil) || (got != nil && !nearly(got, *want, 1e-9)) {
			t.Errorf("%s: the eval read answers %s, the delivery route %s", what, showFigure(got), showFigure(want))
		}
	}
	frequency := route.DeployFrequency
	same("deploy-frequency per_day", stat(evals.SlugDeployFrequency, "deploys", "per_day"), frequency.PerDay)
	same("deploy-frequency deploys", stat(evals.SlugDeployFrequency, "deploys", "deploys"), float64(frequency.SuccessfulDeploys))
	same("deploy-frequency with_prs", stat(evals.SlugDeployFrequency, "deploys", "with_prs"), float64(frequency.DeploysWithPRs))
	same("deploy-frequency with_prs_per_day", stat(evals.SlugDeployFrequency, "deploys", "with_prs_per_day"), frequency.WithPRsPerDay)
	success := route.DeployRunSuccess
	sameOptional("deploy-run-success rate", stat(evals.SlugDeployRunSuccess, "runs", "rate"), success.Rate)
	same("deploy-run-success concluded", stat(evals.SlugDeployRunSuccess, "runs", "concluded"), float64(success.Concluded))
	same("deploy-run-success cancelled", stat(evals.SlugDeployRunSuccess, "runs", "cancelled"), float64(success.Cancelled))
	for slug, spread := range map[string]struct {
		median, p90, max *float64
	}{
		evals.SlugMergeToProduction:       {route.LeadTime.MergeToProduction.MedianMinutes, route.LeadTime.MergeToProduction.P90Minutes, route.LeadTime.MergeToProduction.MaxMinutes},
		evals.SlugFirstCommitToProduction: {route.LeadTime.FirstCommitToProduction.MedianMinutes, route.LeadTime.FirstCommitToProduction.P90Minutes, route.LeadTime.FirstCommitToProduction.MaxMinutes},
		evals.SlugOpenToProduction:        {route.LeadTime.OpenedToProduction.MedianMinutes, route.LeadTime.OpenedToProduction.P90Minutes, route.LeadTime.OpenedToProduction.MaxMinutes},
		evals.SlugPROpenToMerge:           {route.LeadTime.OpenedToMerge.MedianMinutes, route.LeadTime.OpenedToMerge.P90Minutes, route.LeadTime.OpenedToMerge.MaxMinutes},
	} {
		sameOptional(slug+" median", stat(slug, "minutes", "median"), spread.median)
		sameOptional(slug+" p90", stat(slug, "minutes", "p90"), spread.p90)
		sameOptional(slug+" max", stat(slug, "minutes", "max"), spread.max)
	}
	same("rework-share rate", stat(evals.SlugReworkShare, "prs", "rate"), route.ReworkShare)
	same("pr-ci n", stat(evals.SlugPRCI, "minutes", "n"), float64(pipeline.PRChecks.Run.Total.N))
	sameOptional("pr-ci median", stat(evals.SlugPRCI, "minutes", "median"), pipeline.PRChecks.Run.Total.MedianMinutes)
	sameOptional("pr-ci success_rate", stat(evals.SlugPRCI, "minutes", "success_rate"), pipeline.PRChecks.Run.Total.SuccessRate)
	if frequency.SuccessfulDeploys == 0 || route.LeadTime.MergeToProduction.MedianMinutes == nil {
		t.Fatalf("the window holds %d deploys and no merge-to-production median, so the comparison compares nothing", frequency.SuccessfulDeploys)
	}
	t.Logf("%s %s..%s: %d delivery and CI figures equal the delivery routes' (deploys %d, merge-to-production median %v)",
		fixture.Project, from.Format(time.DateOnly), to.Format(time.DateOnly), compared, frequency.SuccessfulDeploys,
		*route.LeadTime.MergeToProduction.MedianMinutes)

	// A series with no day row reads null and names no first day; a window that starts before a
	// series' first day reads null, names it, and answers the days that exist.
	failures := seriesValues(t, findEval(t, list.Items, fixture.Project, evals.SlugChangeFailRate).Series, "per_deploy")
	if failures.Window["rate"] != nil || failures.DataSince != nil || len(failures.Days) != 0 {
		t.Errorf("change-fail-rate, which holds no day row, reads %+v since %v over %d days, want null, no first day, no day", failures.Window, failures.DataSince, len(failures.Days))
	}
	early := url.Values{"from": {fixture.From.AddDate(0, 0, -3).Format(time.RFC3339)}, "to": {fixture.From.AddDate(0, 0, 4).Format(time.RFC3339)}}.Encode()
	before := evalGet[evalListResponse](t, handler, "/api/v1/projects/"+fixture.Project+"/evals?kind=delivery&"+early)
	deploys := seriesValues(t, findEval(t, before.Items, fixture.Project, evals.SlugDeployFrequency).Series, "deploys")
	first := fixture.From.Format(time.DateOnly)
	if deploys.DataSince == nil || *deploys.DataSince != first || deploys.Window["deploys"] != nil || len(deploys.Days) == 0 {
		t.Errorf("deploy-frequency over a window starting before its first day reads %+v since %v with %d days, want null since %s and the days that exist",
			deploys.Window, deploys.DataSince, len(deploys.Days), first)
	} else {
		t.Logf("deploy-frequency from %s: no data, since %s; %d days answered, the first %s %v", early, *deploys.DataSince, len(deploys.Days),
			deploys.Days[0].Day, showFigure(deploys.Days[0].Statistics["deploys"]))
	}

	// The Legion evals against the base head's Legion section, over a golden window the day rows
	// cover from its first day on.
	project := windows[0].Spec.Project
	checked := 0
	for _, golden := range windows {
		goldenWindow := url.Values{"from": {golden.Window.From.Format(time.RFC3339)}, "to": {golden.Window.To.Format(time.RFC3339)}}.Encode()
		legion := evalGet[evalListResponse](t, handler, "/api/v1/projects/"+project+"/evals?kind=legion&"+goldenWindow)
		work := seriesValues(t, findEval(t, legion.Items, project, evals.SlugLegionWorkTime).Series, metrics.SeriesHours)
		if work.DataSince == nil || *work.DataSince > golden.Window.From.Format(time.DateOnly) || golden.Reports["all"].Finished == 0 {
			continue
		}
		checked++
		for scope, report := range golden.Reports {
			cut := metrics.Scope(scope)
			legionStat := func(slug, series, name string) *float64 {
				return seriesValues(t, findEval(t, legion.Items, project, slug).Series, metrics.CutSeries(series, cut)).Window[name]
			}
			where := fmt.Sprintf("%s %s..%s %s", project, golden.Window.From.Format(time.DateOnly), golden.Window.To.Format(time.DateOnly), scope)
			// within compares a figure the eval reads over that many issues with the base head's: a
			// null is the eval's no value, and stands for the base head's 0 only where the figure is
			// over no issue; every other figure must be stated, and within tolerance.
			within := func(what string, got *float64, want, tolerance float64, issues int) {
				t.Helper()
				compared++
				if got == nil {
					if issues != 0 || want != 0 {
						t.Errorf("%s: %s reads null over %d issues, the base head answered %g", where, what, issues, want)
					}
					return
				}
				if math.Abs(*got-want) > tolerance {
					t.Errorf("%s: %s reads %s, the base head answered %g", where, what, showFigure(got), want)
				}
			}
			worked, finished := len(report.WorkTime.Issues), report.Finished
			within("work time's issues", legionStat(evals.SlugLegionWorkTime, metrics.SeriesHours, "n"), float64(worked), 0, worked)
			within("work time's median", legionStat(evals.SlugLegionWorkTime, metrics.SeriesHours, "median"), report.WorkTime.MedianHours, 0.1, worked)
			within("work time's p90", legionStat(evals.SlugLegionWorkTime, metrics.SeriesHours, "p90"), report.WorkTime.P90Hours, 0.1, worked)
			for _, bar := range report.PhaseTime.Bars {
				within(bar.Role+"'s hours", legionStat(evals.SlugLegionPhaseTime, bar.Role, "hours"), bar.Hours, 0.1, bar.Issues)
				within(bar.Role+"'s issues", legionStat(evals.SlugLegionPhaseTime, bar.Role, "issues"), float64(bar.Issues), 0, bar.Issues)
				within(bar.Role+"'s median per issue", legionStat(evals.SlugLegionPhaseTime, bar.Role, "median_per_issue"), bar.MedianHoursPerIssue, 0.1, bar.Issues)
			}
			within("the idle share", legionStat(evals.SlugLegionPhaseTime, "implementer", "idle_share"), report.PhaseTime.IdleShare, 1e-9, finished)
			within("review rounds' median", legionStat(evals.SlugLegionRework, metrics.SeriesReviewRounds, "median"), report.Rework.MedianReviewRounds, 1e-9, finished)
			within("the sent-back share", legionStat(evals.SlugLegionRework, metrics.SeriesSentBack, "share"), report.Rework.SentBackShare, 1e-9, finished)
			within("hours after the first review", legionStat(evals.SlugLegionRework, metrics.SeriesHoursAfterFirstReview, "hours"), report.Rework.HoursAfterFirstReview, 0.1, finished)
			within("issues finished", legionStat(evals.SlugLegionSplitting, metrics.SeriesFinished, "issues"), float64(finished), 0, finished)
		}
		t.Logf("%s %s..%s: the Legion evals equal the base head's section in every scope (%d finished), data since %s",
			project, golden.Window.From.Format(time.DateOnly), golden.Window.To.Format(time.DateOnly), golden.Reports["all"].Finished, *work.DataSince)
	}
	if checked == 0 {
		t.Fatalf("no golden window starts on or after the Legion day rows' first day and counts a finished issue, so the comparison compared nothing")
	}
	t.Logf("%d figures compared in all, over %d golden windows", compared, checked)

	// GET /api/v1/evals: two projects, one, and every project with none named; each item the
	// project read's own.
	projects := countRows(t, database, `select count(*) from projects`)
	answered := map[string]map[string]bool{}
	for _, filter := range []string{"project=" + fixture.Project + "&project=" + project, "project=" + fixture.Project, ""} {
		across := evalGet[evalListResponse](t, handler, "/api/v1/evals?limit=200&"+filter+"&"+window)
		answered[filter] = map[string]bool{}
		for _, item := range across.Items {
			answered[filter][item.Definition.ProjectKey] = true
		}
		if across.Total != len(across.Items) && len(across.Items) != 200 {
			t.Errorf("?%s answers %d items of a total %d", filter, len(across.Items), across.Total)
		}
	}
	single := evalGet[evalListResponse](t, handler, "/api/v1/evals?project="+fixture.Project+"&limit=200&"+window)
	ownRead, err := json.Marshal(list.Items)
	if err != nil {
		t.Fatalf("encode the project read: %v", err)
	}
	acrossRead, err := json.Marshal(single.Items)
	if err != nil {
		t.Fatalf("encode the cross-project read: %v", err)
	}
	if len(answered["project="+fixture.Project+"&project="+project]) != 2 || len(answered["project="+fixture.Project]) != 1 ||
		int64(len(answered[""])) != projects || string(ownRead) != string(acrossRead) {
		t.Errorf("the cross-project read answers %d, %d and %d projects (the store holds %d), and its items of %s equal the project read's: %t",
			len(answered["project="+fixture.Project+"&project="+project]), len(answered["project="+fixture.Project]), len(answered[""]),
			projects, fixture.Project, string(ownRead) == string(acrossRead))
	}
	t.Logf("GET /api/v1/evals answers %v, %v and %v; the store holds %d projects; %d items of %s equal the project read's, byte for byte",
		slices.Sorted(maps.Keys(answered["project="+fixture.Project+"&project="+project])), slices.Sorted(maps.Keys(answered["project="+fixture.Project])),
		slices.Sorted(maps.Keys(answered[""])), projects, len(single.Items), fixture.Project)

	// The items route: one field set for every row kind.
	logged := evalRequest(t, handler, http.MethodPost, "/api/v1/projects/"+fixture.Project+"/evals/deploy-notes/readings",
		map[string]any{"readings": []any{map[string]any{"series": "notes", "row_kind": "sample", "value": 1, "measured_at": from.Add(time.Hour).Format(time.RFC3339),
			"links": []any{map[string]any{"rel": "via", "href": "https://ci.example/runs/1", "label": "run 1"}}}}}, "items-reading")
	if logged.Code != http.StatusCreated {
		t.Fatalf("log a reading: status %d, body %s", logged.Code, logged.Body.String())
	}
	compare := url.Values{
		"from": {from.Format(time.RFC3339)}, "to": {to.Format(time.RFC3339)},
		"compare_from": {fixture.From.Format(time.RFC3339)}, "compare_to": {from.Format(time.RFC3339)},
	}
	kinds := map[string]bool{}
	rangesSeen := map[string]bool{}
	measuredRules := map[string]string{}
	for _, read := range []struct {
		project, slug, query string
	}{
		{fixture.Project, evals.SlugMergeToProduction, "row_kind=pull_request"},
		{fixture.Project, evals.SlugDeployFrequency, "row_kind=deploy"},
		{fixture.Project, evals.SlugPRCI, "row_kind=run"},
		{fixture.Project, evals.SlugPRCI, "row_kind=job"},
		{fixture.Project, evals.SlugDeployFrequency, "row_kind=day"},
		{fixture.Project, "deploy-notes", "row_kind=sample"},
		{project, evals.SlugLegionWorkTime, "row_kind=issue&from=" + url.QueryEscape(windows[0].Window.From.Format(time.RFC3339)) + "&to=" + url.QueryEscape(windows[0].Window.To.Format(time.RFC3339))},
		{project, evals.SlugLegionSplitting, "row_kind=issue&series=filed:" + metrics.ClassInTreeAtDesign + "&from=" + url.QueryEscape(windows[0].Window.From.Format(time.RFC3339)) + "&to=" + url.QueryEscape(windows[0].Window.To.Format(time.RFC3339))},
	} {
		query := read.query
		if !strings.Contains(query, "from=") {
			query += "&" + compare.Encode()
		}
		response := evalRequest(t, handler, http.MethodGet, "/api/v1/projects/"+read.project+"/evals/"+read.slug+"/items?limit=200&"+query, nil, "")
		if response.Code != http.StatusOK {
			t.Fatalf("GET the items of %s?%s: status %d, body %s", read.slug, query, response.Code, response.Body.String())
		}
		checkEvalEnvelope(t, read.slug+" items", response.Body.Bytes())
		var page struct {
			Items []map[string]json.RawMessage `json:"items"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil {
			t.Fatalf("decode the items of %s: %v", read.slug, err)
		}
		if len(page.Items) == 0 {
			t.Errorf("%s answers no row for %s", read.slug, read.query)
			continue
		}
		for _, row := range page.Items {
			var kind, rng string
			if err := json.Unmarshal(row["row_kind"], &kind); err != nil {
				t.Fatalf("decode a row kind of %s: %v", read.slug, err)
			}
			if err := json.Unmarshal(row["range"], &rng); err != nil {
				t.Fatalf("decode a range of %s: %v", read.slug, err)
			}
			rangesSeen[rng] = true
			kinds[kind] = true
			if names := slices.Sorted(maps.Keys(row)); !slices.Equal(names, evalItemFields) {
				t.Errorf("a %s row of %s carries %v, want %v", kind, read.slug, names, evalItemFields)
			}
			var got time.Time
			if err := json.Unmarshal(row["measured_at"], &got); err != nil {
				t.Fatalf("decode a measured_at of %s: %v", read.slug, err)
			}
			days := evals.Range{From: from, To: to}
			if rng == evals.RangeCompare {
				days = evals.Range{From: fixture.From, To: from}
			}
			rule, want := itemMeasuredAt(t, database, read.project, read.slug, kind, days, row)
			if !got.Equal(want) {
				t.Errorf("a %s row %s of %s was measured at %s, want %s: %s", kind, row["row_key"], read.slug,
					got.Format(time.RFC3339Nano), want.Format(time.RFC3339Nano), rule)
			}
			measuredRules[read.slug+" "+kind] = rule
		}
		t.Logf("%s items ?%s: %d rows, the first %.300s", read.slug, read.query, len(page.Items), mustJSON(t, page.Items[0]))
	}
	wantKinds := []string{"day", "deploy", "issue", "job", "pull_request", "run", "sample"}
	if got := slices.Sorted(maps.Keys(kinds)); !slices.Equal(got, wantKinds) || !rangesSeen[evals.RangeWindow] || !rangesSeen[evals.RangeCompare] {
		t.Errorf("the items answered the row kinds %v and the ranges %v, want %v and both ranges",
			got, slices.Sorted(maps.Keys(rangesSeen)), wantKinds)
	}
	t.Logf("%d row kinds %v, each with the fields %v, of the ranges %v", len(kinds), slices.Sorted(maps.Keys(kinds)), evalItemFields,
		slices.Sorted(maps.Keys(rangesSeen)))
	for _, read := range slices.Sorted(maps.Keys(measuredRules)) {
		t.Logf("%s rows are measured at %s", read, measuredRules[read])
	}
}

// TestAnEvalWhoseSourceTurnsComputedFoldsNoReadingLoggedWhileItWasLogged: each day row records the
// writer that made it, and a computed eval's fold reads only the computation's rows (R3). An
// eval's source turns from logged to computed one way: the seed makes computed deploy-frequency,
// which a reading registered as logged in a project made by SQL. A register write that names a
// computed source is refused EVAL_FIELD_INVALID naming source and leaves its eval logged, since
// only the catalogue makes an eval computed. The seeded eval then reads "no data" and lists no day
// row, since the computation has written none, until the computation writes its own row of the
// day, which the eval then folds alone, beside the readings write's row of the same eval, series
// and day.
func TestAnEvalWhoseSourceTurnsComputedFoldsNoReadingLoggedWhileItWasLogged(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{})
	ctx := t.Context()
	today := measures.Midnight(time.Now().UTC())
	window := url.Values{"from": {today.Format(time.RFC3339)}, "to": {today.AddDate(0, 0, 1).Format(time.RFC3339)}}.Encode()
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('SQL', 'Made by SQL', 'alice')`); err != nil {
		t.Fatalf("make a project by SQL: %v", err)
	}
	logged := func(slug, key string) {
		t.Helper()
		response := evalRequest(t, handler, http.MethodPost, "/api/v1/projects/SQL/evals/"+slug+"/readings",
			map[string]any{"readings": []any{reading(measures.SeriesDeploys, 500, today)}}, key)
		if response.Code != http.StatusCreated || !decodeBody[evalReadingsResponse](t, response).Registered {
			t.Fatalf("a reading under %s: status %d, body %s; want 201 registering it", slug, response.Code, response.Body.String())
		}
	}
	// deploys is slug's series deploys over today, and how many day rows its items list.
	deploys := func(slug string) (evals.SeriesValues, int) {
		t.Helper()
		detail := evalGet[evalDetailResponse](t, handler, "/api/v1/projects/SQL/evals/"+slug+"?"+window)
		if len(detail.Items) == 0 {
			t.Fatalf("the read of %s answers no item", slug)
		}
		days := evalGet[evalItemsResponse](t, handler, "/api/v1/projects/SQL/evals/"+slug+"/items?row_kind=day&"+window)
		return seriesValues(t, detail.Items[0].Series, measures.SeriesDeploys), days.Total
	}

	logged(evals.SlugDeployFrequency, "seeded-reading")
	logged("flip", "flip-reading")
	if series, days := deploys("flip"); series.Window["value"] == nil || *series.Window["value"] != 500 || days != 1 {
		t.Fatalf("while flip is logged it reads %v and lists %d day rows; want the reading's 500 and its day's row", series.Window, days)
	}
	if _, err := evals.New(database, deps.Docs, deps.Events, deps.Attributor).Ensure(ctx, "SQL"); err != nil {
		t.Fatalf("seed the evals of SQL: %v", err)
	}
	registered := evalRequest(t, handler, http.MethodPost, "/api/v1/projects/SQL/evals",
		map[string]any{"slug": "flip", "source": evals.SourceFoldDeployFrequency}, "flip-computed")
	if refusal := decodeBody[evalRefusal](t, registered); registered.Code != http.StatusBadRequest || refusal.Code != evals.CodeFieldInvalid || refusal.Field != "source" {
		t.Fatalf("a register write making flip computed: status %d, body %s; want 400 %s naming source", registered.Code, registered.Body.String(), evals.CodeFieldInvalid)
	}
	if series, days := deploys("flip"); series.Window["value"] == nil || *series.Window["value"] != 500 || days != 1 {
		t.Errorf("after the refused write flip reads %v and lists %d day rows; want it logged, with the reading's 500 and its day's row", series.Window, days)
	}
	series, days := deploys(evals.SlugDeployFrequency)
	since := "null"
	if series.DataSince != nil {
		since = *series.DataSince
	}
	t.Logf("%s, computed now: deploys %s, data since %s, %d day rows listed", evals.SlugDeployFrequency, showFigure(series.Window["deploys"]), since, days)
	if series.Window["deploys"] != nil || series.DataSince != nil || days != 0 {
		t.Errorf("%s, computed now and with no row of the computation's, reads deploys %s from %s and lists %d day rows; want no data and no row",
			evals.SlugDeployFrequency, showFigure(series.Window["deploys"]), since, days)
	}

	// The computation's own row of the day, as the refresher writes it: three deploys, two with
	// pull requests.
	if _, err := database.Pool.Exec(ctx, `
		insert into eval_days (project_key, eval_id, series, repo, day, listed, n, sum, counts, built_by)
		values ('SQL', 'SQL/deploy-frequency', 'deploys', '', $1, true, 3, 3, '{"with_prs": 2}', 'test')
	`, today); err != nil {
		t.Fatalf("write the computation's row of deploy-frequency: %v", err)
	}
	series, days = deploys(evals.SlugDeployFrequency)
	stored := countRows(t, database, `select count(*) from eval_days where eval_id = 'SQL/deploy-frequency' and repo = '' and day = $1`, today)
	t.Logf("with the computation's row deploy-frequency reads deploys %s and lists %d day rows; the day holds %d rows of it", showFigure(series.Window["deploys"]), days, stored)
	if series.Window["deploys"] == nil || *series.Window["deploys"] != 3 || days != 1 || stored != 2 {
		t.Errorf("with the computation's row of three deploys deploy-frequency reads deploys %s, lists %d day rows, and the day holds %d rows of it; want 3, the one row, and the two writers' rows",
			showFigure(series.Window["deploys"]), days, stored)
	}
}

// TestARegisterWriteOfNoTargetHoldsThroughTheSeed: the tester's path. In a project made by SQL,
// a reading registers a catalogue slug, so the eval is logged with no target and the seed will
// take it over. A register write of `target: null` on that eval is a person saying the number
// has no target, although it moves no value: the write is answered 201 with the version that
// records it, and the seed leaves the target off rather than writing the catalogue's 20 a day
// over it (R5, evals' set_by_person). The control is a second project made by SQL and taken the
// same path but for the register write: the seed writes the catalogue's target on its eval.
func TestARegisterWriteOfNoTargetHoldsThroughTheSeed(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{})
	ctx := t.Context()
	today := measures.Midnight(time.Now().UTC())
	catalogued := measures.DefaultTargets.DeploysPerDay
	for _, project := range []struct {
		key     string
		noneSet bool
	}{{"SQL", true}, {"SQC", false}} {
		if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ($1, 'Made by SQL', 'alice')`, project.key); err != nil {
			t.Fatalf("make %s by SQL: %v", project.key, err)
		}
		logged := evalRequest(t, handler, http.MethodPost, "/api/v1/projects/"+project.key+"/evals/"+evals.SlugDeployFrequency+"/readings",
			map[string]any{"readings": []any{reading(measures.SeriesDeploys, 3, today)}}, project.key+"-c6d-reading")
		if logged.Code != http.StatusCreated || !decodeBody[evalReadingsResponse](t, logged).Registered {
			t.Fatalf("a reading under %s of %s: status %d, body %s; want 201 registering it", evals.SlugDeployFrequency, project.key, logged.Code, logged.Body.String())
		}
		target := func(what string) *float64 {
			t.Helper()
			detail := evalGet[evalDetailResponse](t, handler, "/api/v1/projects/"+project.key+"/evals/"+evals.SlugDeployFrequency)
			if len(detail.Items) == 0 {
				t.Fatalf("the read of %s of %s %s answers no item", evals.SlugDeployFrequency, project.key, what)
			}
			return detail.Items[0].Definition.Target
		}
		if before := target("after the reading"); before != nil {
			t.Fatalf("%s of %s holds target %s after the reading registered it; the register write below would move a value", evals.SlugDeployFrequency, project.key, showFigure(before))
		}
		if project.noneSet {
			written := evalRequest(t, handler, http.MethodPost, "/api/v1/projects/"+project.key+"/evals",
				map[string]any{"slug": evals.SlugDeployFrequency, "target": nil}, project.key+"-c6d-target-none")
			registered := decodeBody[evalRegisterResponse](t, written)
			if written.Code != http.StatusCreated || len(registered.Items) != 1 || !registered.Items[0].Wrote || registered.Items[0].Definition.Version != 2 {
				t.Fatalf("a register write of target null: status %d, body %s; want 201 with version 2, the version that records the choice", written.Code, written.Body.String())
			}
		}
		if _, err := evals.New(database, deps.Docs, deps.Events, deps.Attributor).Ensure(ctx, project.key); err != nil {
			t.Fatalf("seed the evals of %s: %v", project.key, err)
		}
		after := target("after the seed")
		t.Logf("%s of %s after the seed: target %s; the catalogue's is %v", evals.SlugDeployFrequency, project.key, showFigure(after), catalogued)
		switch {
		case project.noneSet && after != nil:
			t.Errorf("%s of %s, whose target a register write set to none, holds target %s after the seed; want none, not the catalogue's %v",
				evals.SlugDeployFrequency, project.key, showFigure(after), catalogued)
		case !project.noneSet && (after == nil || *after != catalogued):
			t.Errorf("%s of %s, whose target no person set, holds target %s after the seed; want the catalogue's %v",
				evals.SlugDeployFrequency, project.key, showFigure(after), catalogued)
		}
	}
}

// showFigure is a statistic for a failure message.
func showFigure(value *float64) string {
	if value == nil {
		return "null"
	}
	return fmt.Sprint(*value)
}

// firstByteDifference is the first index at which a and b differ.
func firstByteDifference(a, b []byte) int {
	for index := range min(len(a), len(b)) {
		if a[index] != b[index] {
			return index
		}
	}
	return min(len(a), len(b))
}

// mustJSON is value encoded as JSON, failing the test where it does not encode: the eval tests
// compare two answers, or log one, by their encoded text.
func mustJSON(t *testing.T, value any) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	return string(encoded)
}
