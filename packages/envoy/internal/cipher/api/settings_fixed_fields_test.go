package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// If this test fails because it is brittle, delete it.
func TestTheFixedSettingsFieldsAreTheBodysOwnKeys(t *testing.T) {
	t.Parallel()
	for _, key := range []string{"store", "secrets_prefix", "judge_keys", "secret_type_tag", "approver_fields", "kinds", "person_domain", "person_containers"} {
		t.Run(key, func(t *testing.T) {
			defer func() {
				got, _ := recover().(string)
				if want := "api: Deps.SettingsFields holds " + key + ", a fixed field of GET /v1/settings"; got != want {
					t.Fatalf("Register with a backend field named %q gave panic %q, want %q", key, got, want)
				}
			}()
			Register(http.NewServeMux(), Deps{SettingsFields: map[string]string{key: "backend-value"}})
		})
	}

	mux := http.NewServeMux()
	Register(mux, Deps{SecretsStore: "test-store", SettingsFields: map[string]string{"custom_backend_field": "backend-value"}})
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/settings", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("GET /v1/settings = %d %s, want 200", w.Code, w.Body)
	}
	dec := json.NewDecoder(w.Body)
	if start, err := dec.Token(); err != nil || start != json.Delim('{') {
		t.Fatalf("GET /v1/settings did not return a JSON object: %v, %v", start, err)
	}
	fields := map[string]json.RawMessage{}
	for dec.More() {
		token, err := dec.Token()
		if err != nil {
			t.Fatal(err)
		}
		key, ok := token.(string)
		if !ok {
			t.Fatalf("GET /v1/settings returned non-string object key %v", token)
		}
		if _, present := fields[key]; present {
			t.Fatalf("GET /v1/settings duplicated key %q", key)
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			t.Fatalf("decode %q: %v", key, err)
		}
		fields[key] = value
	}
	if end, err := dec.Token(); err != nil || end != json.Delim('}') {
		t.Fatalf("GET /v1/settings did not close its JSON object: %v, %v", end, err)
	}
	if string(fields["store"]) != `"test-store"` || string(fields["custom_backend_field"]) != `"backend-value"` {
		t.Fatalf("settings = %s; want the configured store and custom backend field", w.Body)
	}
}
