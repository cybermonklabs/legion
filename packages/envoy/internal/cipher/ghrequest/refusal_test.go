package ghrequest

import (
	"encoding/json"
	"maps"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"
)

func TestRefusalBodyHasExactlyItsFields(t *testing.T) {
	for _, reason := range []string{"invalid-request", "error", "forbid", "none"} {
		t.Run(reason, func(t *testing.T) {
			ref := Refusal{Reason: reason, Revision: 412}
			want := []string{"code", "policies", "reason", "repositories", "request_type", "revision"}
			w := httptest.NewRecorder()
			ref.WriteHTTP(w, "GITHUB_REQUEST_NOT_ALLOWED")
			if w.Code != 403 || w.Header().Get("Content-Type") != "application/json" {
				t.Fatalf("HTTP response = %d %v", w.Code, w.Header())
			}
			body := bodyFields(t, w)
			if keys := slices.Sorted(maps.Keys(body)); !slices.Equal(keys, want) {
				t.Fatalf("JSON keys = %q, want %q", keys, want)
			}
			for _, key := range []string{"policies", "repositories", "request_type"} {
				if !reflect.DeepEqual(body[key], []any{}) {
					t.Errorf("%s must be an empty JSON array: %v", key, body[key])
				}
			}
			// The code's own value is driven by the argument in TestRevisionIsString, which
			// passes a non-default code; here the reason is the live assertion.
			if body["reason"] != reason {
				t.Fatalf("reason was changed: %v", body)
			}
		})
	}
}

func TestRevisionIsString(t *testing.T) {
	ref := Refusal{Reason: "none", Revision: 9223372036854775807}
	w := httptest.NewRecorder()
	ref.WriteHTTP(w, "APP_REPOSITORY_NOT_PERMITTED")
	body := bodyFields(t, w)
	if body["revision"] != "9223372036854775807" || body["code"] != "APP_REPOSITORY_NOT_PERMITTED" || ref.Code != "" {
		t.Fatalf("wire = %v, decision code = %q", body, ref.Code)
	}
	b, err := json.Marshal(&ref)
	if err != nil || !json.Valid(b) {
		t.Fatalf("direct marshal: %s, %v", b, err)
	}
}

func bodyFields(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	return body
}
