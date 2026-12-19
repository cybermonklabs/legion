// Every mounted route refuses a repeated one-value query key before its handler runs.
// The committed contracts, not the layer's input, decide which keys the walk expects to repeat.
package api

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const repeatProbeKey = "undeclared_probe"

// notTheRepeatRefusal checks the status, code and named query key independently of production
// error construction, without pinning the diagnostic's full wording.
func notTheRepeatRefusal(response *httptest.ResponseRecorder, key string) string {
	refusal := gateRefusalOf(response)
	if response.Code != http.StatusBadRequest || refusal.Code != "INVALID_QUERY" || !strings.Contains(refusal.Error, strconv.Quote(key)) {
		return fmt.Sprintf("answered %d %s, want 400 INVALID_QUERY naming %q",
			response.Code, strings.TrimSpace(response.Body.String()), key)
	}
	return ""
}

// contractQueryKeys reads both committed OpenAPI documents. true means an array query parameter.
// Keeping this separate from the Go declarations makes a declaration-only mutation fail the walk.
func contractQueryKeys(t *testing.T) map[string]map[string]bool {
	t.Helper()
	rows := map[string]map[string]bool{}
	for _, version := range openAPIVersions {
		var document struct {
			Paths map[string]map[string]struct {
				Parameters []struct {
					Name   string `json:"name"`
					In     string `json:"in"`
					Schema struct {
						Type string `json:"type"`
					} `json:"schema"`
				} `json:"parameters"`
			} `json:"paths"`
		}
		if err := json.Unmarshal(committedOpenAPIOf(t, version), &document); err != nil {
			t.Fatalf("read the committed /api/v%d document: %v", version, err)
		}
		for pattern, item := range document.Paths {
			for method, operation := range item {
				keys := map[string]bool{}
				for _, parameter := range operation.Parameters {
					if parameter.In == "query" {
						keys[parameter.Name] = parameter.Schema.Type == "array"
					}
				}
				rows[strings.ToUpper(method)+" "+pattern] = keys
			}
		}
	}
	return rows
}

// repeatProbeValues supplies readable values to the typed decoder without using its metadata to
// decide whether a key is a list. The committed contract alone decides that in the walk.
func repeatProbeValues(fields map[string]queryField, key string) []string {
	field, declared := fields[key]
	if !declared {
		return []string{"first", "second"}
	}
	value := "first"
	switch {
	case len(field.enum) > 0:
		value = field.enum[0]
	case field.scalar == reflect.TypeFor[time.Time]():
		value = "2026-01-01T00:00:00Z"
	case field.scalar.Kind() == reflect.Bool:
		value = "true"
	case field.scalar.Kind() == reflect.Int || field.scalar.Kind() == reflect.Int64:
		value = "1"
		if field.min != nil {
			value = strconv.FormatInt(*field.min, 10)
		}
	}
	return []string{value, value}
}

// TestEverySingleValueQueryKeyRefusesARepeat uses each row's real chain with only its handler
// replaced. Every one-value key and an undeclared probe are sent twice, every list twice, and
// each key once. Lists and single values must reach the recorder unchanged. The existing as_of
// gate retains INVALID_AS_OF; the typed decoder retains QUERY_KEY_UNKNOWN for an unknown key
// named once. A single as_of is covered by the as-of route walk instead.
func TestEverySingleValueQueryKeyRefusesARepeat(t *testing.T) {
	t.Parallel()
	// The chain reads the project of the document a path names (withinSeenDocument), through the
	// store, so the walk drives the database-backed test server with its test hooks' rows. The
	// probe paths name project TEST and issue TEST-1 (routeProbePath), which createArtifactIssue
	// writes, so a row under an issue key reaches its handler rather than the scope layer's 404.
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{testHooks: true})
	createArtifactIssue(t, handler)
	contract := contractQueryKeys(t)
	// Legacy search accepts the lists of its extended, same-handler operation without
	// publishing them at the old path. Read this compatibility expectation from the committed
	// extended contract, not the production AcceptedParams declaration.
	acceptedListsFrom := map[string]string{"GET /api/v1/search": "GET /api/v1/search/results"}
	walked, oneValueKeys, listKeys := 0, 0, 0
	for _, route := range served.routes() {
		name := route.Method + " " + route.Pattern
		keys, described := contract[name]
		if !described {
			t.Errorf("%s is mounted and the committed contract describes no operation for it", name)
			continue
		}
		if sibling, compatibility := acceptedListsFrom[name]; compatibility {
			accepted, described := contract[sibling]
			if !described {
				t.Fatalf("%s accepts lists described by %s, which the committed contract does not hold", name, sibling)
			}
			keys = maps.Clone(keys)
			for key, list := range accepted {
				if list {
					keys[key] = true
				}
			}
		}
		if _, declared := keys[repeatProbeKey]; declared {
			t.Fatalf("%s declares %q: give the undeclared probe another name", name, repeatProbeKey)
		}

		ran := 0
		var handed url.Values
		route.Handler = func(w http.ResponseWriter, r *http.Request) {
			ran++
			handed = r.URL.Query()
			w.WriteHeader(http.StatusNoContent)
		}
		chain := served.routeHandler(route)
		path := readOnlyProbePath(route.Pattern)
		body := routeProbeBody(route)
		_, member, arm, union := unionProbe(route, nil)
		kindUnion := union && member == "kind"
		// A row whose path names a document reads that document's project through the store
		// (withinSeenDocument), which refuses a caller it cannot resolve before the handler, so the
		// walk signs in on those rows as it does on the rows that declare a scope or an authority.
		_, namesDocument := served.resolverOf(documentPathOf(route))
		signedIn := len(route.OAuthScopes) > 0 || len(route.Authorities) > 0 || namesDocument
		var fields map[string]queryField
		if route.decoded() {
			fields = queryFieldsOf(route)
		}
		send := func(query url.Values) *httptest.ResponseRecorder {
			ran, handed = 0, nil
			request := httptest.NewRequest(route.Method, path+"?"+query.Encode(),
				strings.NewReader(body))
			// The walk serves each row's chain with no mux, so no layer reads a path value the walk
			// does not set: the issue-key layers read {key}, which names the seeded TEST-1 or TEST.
			if value, ok := probePathValue(route.Pattern, path, "key"); ok {
				request.SetPathValue("key", value)
			}
			if kindUnion {
				request.SetPathValue(member, arm)
			}
			request.Header.Set("Content-Type", "application/json")
			if signedIn {
				request.Header.Set("X-Dispatch-User", "alice")
			}
			response := httptest.NewRecorder()
			chain.ServeHTTP(response, request)
			return response
		}
		for _, key := range append(slices.Sorted(maps.Keys(keys)), repeatProbeKey) {
			twice := url.Values{key: repeatProbeValues(fields, key)}
			response := send(twice)
			switch list, declared := keys[key]; {
			case list:
				listKeys++
				if ran != 1 || response.Code != http.StatusNoContent || !maps.EqualFunc(handed, twice, slices.Equal) {
					t.Errorf("%s: %q, a list in the contract, named twice: handler ran %d times with %v (%d %s), want once with %v",
						name, key, ran, handed, response.Code, response.Body.String(), twice)
				}
			case key == asOfParameter:
				oneValueKeys++
				if refusal := gateRefusalOf(response); ran != 0 || response.Code != http.StatusBadRequest ||
					refusal.Code != "INVALID_AS_OF" || !strings.Contains(refusal.Error, key) {
					t.Errorf("%s: %q named twice: handler ran %d times (%d %s), want 400 INVALID_AS_OF naming it",
						name, key, ran, response.Code, response.Body.String())
				}
			default:
				if declared {
					oneValueKeys++
				}
				if ran != 0 {
					t.Errorf("%s: %q named twice: handler ran %d times with %v in place of 400 INVALID_QUERY",
						name, key, ran, handed)
				} else if why := notTheRepeatRefusal(response, key); why != "" {
					t.Errorf("%s: %q named twice: %s", name, key, why)
				}
			}
			if key == asOfParameter {
				continue
			}
			once := url.Values{key: twice[key][:1]}
			response = send(once)
			if key == repeatProbeKey && route.decoded() {
				if refusal := gateRefusalOf(response); ran != 0 || response.Code != http.StatusBadRequest ||
					refusal.Code != "QUERY_KEY_UNKNOWN" || !strings.Contains(refusal.Error, key) {
					t.Errorf("%s: undeclared %q named once: handler ran %d times (%d %s), want 400 QUERY_KEY_UNKNOWN naming it",
						name, key, ran, response.Code, response.Body.String())
				}
			} else if ran != 1 || response.Code != http.StatusNoContent || !maps.EqualFunc(handed, once, slices.Equal) {
				t.Errorf("%s: %q named once: handler ran %d times with %v (%d %s), want once with %v",
					name, key, ran, handed, response.Code, response.Body.String(), once)
			}
		}
		walked++
	}
	if mounted := len(served.routeIndex) + len(served.routeIndexV2); walked == 0 || walked != mounted {
		t.Fatalf("walked %d rows, want every one of the %d the server mounts", walked, mounted)
	}
	if oneValueKeys == 0 || listKeys == 0 {
		t.Fatalf("the contract gave %d one-value keys and %d list keys over %d rows", oneValueKeys, listKeys, walked)
	}
	t.Logf("walked %d rows of both versions (test hooks in): %d one-value keys, %d list keys and %q on each row",
		walked, oneValueKeys, listKeys, repeatProbeKey)
}

// probePathValue answers the segment of path that stands where pattern names the wildcard name.
func probePathValue(pattern, path, name string) (string, bool) {
	patternSegments, pathSegments := strings.Split(pattern, "/"), strings.Split(path, "/")
	if len(patternSegments) != len(pathSegments) {
		return "", false
	}
	for i, segment := range patternSegments {
		if segment == "{"+name+"}" {
			return pathSegments[i], true
		}
	}
	return "", false
}
