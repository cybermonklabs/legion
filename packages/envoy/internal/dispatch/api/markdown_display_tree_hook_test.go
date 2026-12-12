package api

import (
	"encoding/json"
	"net/http"
	"reflect"
	"testing"
)

// The live view's browser check calls the hook at either version's path, so both aliases answer
// the server's reading in each mode, a tree for empty input rather than none, refuse a mode they
// do not read, and require a credential.
func TestTheDisplayTreeHookReadsBothModesAndEmptyInputAtBothAliases(t *testing.T) {
	t.Parallel()
	handler, _ := newTestHandlerWithTestHooks(t)
	for _, path := range []string{"/api/v1/markdown/_test/display-tree", "/api/v2/_test/markdown/display-tree"} {
		t.Run(path, func(t *testing.T) {
			for _, tc := range []struct {
				name, markdown, mode, want string
			}{
				{"spaces", "first line\nsecond line\n", "space", `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"first line second line"}]}]}`},
				{"lines", "first line\nsecond line\n", "line", `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"first line"},{"type":"hardbreak"},{"type":"text","text":"second line"}]}]}`},
				{"empty spaces", "", "space", `{"type":"doc","content":[{"type":"paragraph"}]}`},
				{"empty lines", "", "line", `{"type":"doc","content":[{"type":"paragraph"}]}`},
			} {
				t.Run(tc.name, func(t *testing.T) {
					response := dispatchRequest(t, handler, http.MethodPost, path, map[string]any{"markdown": tc.markdown, "soft_breaks": tc.mode}, "alice")
					if response.Code != http.StatusOK {
						t.Fatalf("the hook = %d %s, want 200", response.Code, response.Body.String())
					}
					answer := decodeBody[struct {
						Tree json.RawMessage `json:"tree"`
					}](t, response)
					var got, want any
					if err := json.Unmarshal(answer.Tree, &got); err != nil {
						t.Fatalf("decode the hook's tree: %v", err)
					}
					if err := json.Unmarshal([]byte(tc.want), &want); err != nil {
						t.Fatal(err)
					}
					if !reflect.DeepEqual(got, want) {
						t.Errorf("tree = %s, want %s", answer.Tree, tc.want)
					}
				})
			}
			refused := dispatchRequest(t, handler, http.MethodPost, path, map[string]any{"markdown": "one\ntwo", "soft_breaks": "other"}, "alice")
			if answer := decodeBody[apiErrorBody](t, refused); refused.Code != http.StatusBadRequest || answer.Code != "INVALID_BODY" {
				t.Errorf("invalid mode = %d %+v, want 400 INVALID_BODY", refused.Code, answer)
			}
			unauthenticated := dispatchRequest(t, handler, http.MethodPost, path, map[string]any{"markdown": "one\ntwo", "soft_breaks": "space"}, "")
			if unauthenticated.Code != http.StatusUnauthorized {
				t.Errorf("no credential = %d %s, want 401", unauthenticated.Code, unauthenticated.Body.String())
			}
		})
	}
}

// The hook reads no stored record but is still a test hook: a server without test hooks mounts
// neither alias.
func TestTheDisplayTreeHookIsAbsentWithoutTestHooksAtBothAliases(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	for _, path := range []string{"/api/v1/markdown/_test/display-tree", "/api/v2/_test/markdown/display-tree"} {
		response := dispatchRequest(t, handler, http.MethodPost, path, map[string]any{"markdown": "one\ntwo", "soft_breaks": "line"}, "alice")
		if response.Code != http.StatusNotFound {
			t.Errorf("disabled hook %s = %d %s, want 404", path, response.Code, response.Body.String())
		}
	}
}
