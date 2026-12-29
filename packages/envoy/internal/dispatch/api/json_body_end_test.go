package api

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

type jsonBodyTail struct{ name, text string }

func jsonBodyTails() []jsonBodyTail {
	return []jsonBodyTail{
		{"bracket", "]"},
		{"brace", "}"},
		{"brace and words", "} garbage"},
		{"bracket and object", `] {"body":"A second value."}`},
	}
}

func TestAJSONBodyEndsAfterItsFirstValue(t *testing.T) {
	t.Parallel()
	const limit = 64
	read := func(body string) error {
		var value struct{ Title string }
		_, err := readJSONBody(rawJSONRequest(http.MethodPost, "/api/v1/widgets", body), &value, limit, errJSONTooLarge)
		return err
	}
	for _, tail := range []string{"", " ", "\r\n\t "} {
		if err := read(`{"title":"One."}` + tail); err != nil {
			t.Errorf("a value and the blank tail %q: %v, want it read", tail, err)
		}
	}
	for _, tail := range append(jsonBodyTails(), jsonBodyTail{"blanks and bracket", " \n]"}, jsonBodyTail{"second object", "{}"}, jsonBodyTail{"word", "x"}) {
		if err := read(`{"title":"One."}` + tail.text); refusalCodeOf(err) != "INVALID_JSON" {
			t.Errorf("a value and a %s: %v, want INVALID_JSON", tail.name, err)
		}
	}
	if err := read(`{"title":"One."}` + strings.Repeat(" ", limit)); !errors.Is(err, errJSONTooLarge) {
		t.Errorf("a value and blanks past the limit: %v, want %v", err, errJSONTooLarge)
	}
}

func TestEachV2RouteWithAJSONBodyTakesOneJSONValue(t *testing.T) {
	t.Parallel()
	takesAJSONBody := func(route apiRoute) bool {
		return route.Version == apiV2 && route.decoded() && !route.Body.Sensitive &&
			slices.Contains([]bodyKind{bodyJSON, bodyStateUnion, bodyKindUnion}, route.Body.Kind)
	}
	visits := visitsOf(t, true, takesAJSONBody)
	walked := 0
	for _, route := range readOnlyTable() {
		if !takesAJSONBody(route) {
			continue
		}
		walked++
		body := routeProbeBody(route)
		_, selector, arm, _ := unionProbe(route, nil)
		read := func(body string) error {
			request := rawJSONRequest(route.Method, "/walked", body)
			if selector == "kind" {
				request.SetPathValue("kind", arm)
			}
			_, err := mustV2Decoder(route).readBody(request)
			return err
		}
		name := route.Method + " " + route.Pattern
		if err := read(body + "\n"); err != nil {
			t.Errorf("%s with the body %s: %v, want it read", name, body, err)
		}
		for _, tail := range jsonBodyTails() {
			if err := read(body + tail.text); refusalCodeOf(err) != "INVALID_JSON" {
				t.Errorf("%s with a %s after its body: %v, want INVALID_JSON", name, tail.name, err)
			}
		}
		visits.add(route)
	}
	if walked == 0 {
		t.Fatal("the route table holds no v2 route with a JSON body")
	}
	t.Logf("%d routes", walked)
}

func TestAWriteTakesOneJSONValueAtEachVersion(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createTestIssue(t, handler, "CORE", "One JSON value")
	comments := func() int {
		t.Helper()
		var count int
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from comments`).Scan(&count); err != nil {
			t.Fatalf("count the comments: %v", err)
		}
		return count
	}
	for _, version := range []apiVersion{apiV1, apiV2} {
		send := func(tail string) *httptest.ResponseRecorder {
			request := rawJSONRequest(http.MethodPost, versionPrefix(version)+"/issues/"+issue+"/comments", `{"body":"One comment."}`+tail)
			request.Header.Set("X-Dispatch-User", "alice")
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			return response
		}
		before := comments()
		for _, tail := range jsonBodyTails() {
			if response := send(tail.text); response.Code != http.StatusBadRequest || gateRefusalOf(response).Code != "INVALID_JSON" {
				t.Errorf("%s, a %s after the comment = %d %s; want 400 INVALID_JSON", versionPrefix(version), tail.name, response.Code, response.Body.String())
			}
		}
		if after := comments(); after != before {
			t.Errorf("%s stored %d comments of the refused bodies, want none", versionPrefix(version), after-before)
		}
		if response := send("\n"); response.Code != http.StatusCreated {
			t.Errorf("%s, the comment alone = %d %s; want 201", versionPrefix(version), response.Code, response.Body.String())
		}
	}
}
