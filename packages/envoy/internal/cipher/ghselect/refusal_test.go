package ghselect

import (
	"encoding/json"
	"maps"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"
)

func TestRefusalBodyHasExactlyItsFields(t *testing.T) {
	for _, reason := range []string{"invalid-request", "error", "forbid", "several", "none", "no-installation"} {
		t.Run(reason, func(t *testing.T) {
			ref := Refusal{Reason: reason, Revision: 412}
			want := []string{"code", "policies", "reason", "repositories", "request_type", "revision"}
			if reason == "several" {
				ref.Apps = []string{"github.a", "github.b"}
				want = append([]string{"apps"}, want...)
			}
			w := httptest.NewRecorder()
			ref.WriteHTTP(w, "GITHUB_APP_NOT_SELECTED")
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
			if body["code"] != "GITHUB_APP_NOT_SELECTED" || body["reason"] != reason {
				t.Fatalf("code or reason was changed: %v", body)
			}
		})
	}
}

func TestRemedyTextExact(t *testing.T) {
	out := Decide(selectionSnapshot(t, permit("allow", "github.a", `true`)), caller, nil, Request{Resolved: true, Method: "GET", Path: "/user"})
	if out.Refusal == nil {
		t.Fatalf("want refusal, got %+v", out)
	}
	w := httptest.NewRecorder()
	out.Refusal.WriteHTTP(w, "GITHUB_APP_NOT_SELECTED")
	body := bodyFields(t, w)
	if want := "This request names no repository, so Cipher chooses no App for it. Name a GitHub profile for it: `agent-secrets <PROFILE>=GH_TOKEN -- gh …`"; body["remedy"] != want {
		t.Fatalf("remedy = %q, want %q", body["remedy"], want)
	}
	if got := slices.Sorted(maps.Keys(body)); !slices.Equal(got, []string{"code", "policies", "reason", "remedy", "repositories", "request_type", "revision"}) {
		t.Fatalf("JSON keys = %v", got)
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

func TestFixedRefusalBody(t *testing.T) {
	r := FixedRefusal{Code: "RESTRICTED_MEMBER", Reason: "restricted-member"}
	w := httptest.NewRecorder()
	r.WriteHTTP(w)
	body := bodyFields(t, w)
	if w.Code != 403 || w.Header().Get("Content-Type") != "application/json" || len(body) != 2 || body["code"] != "RESTRICTED_MEMBER" || body["error"] == "" || body["error"] != r.Error() {
		t.Fatalf("HTTP = %d %v %v", w.Code, w.Header(), body)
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
