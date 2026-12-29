//go:build testhooks

package apitest

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"
)

func CarriesVersionOf(t *testing.T, where string, object map[string]json.RawMessage) string {
	t.Helper()
	raw, present := object["carries_version"]
	if !present {
		written, _ := json.Marshal(object)
		t.Fatalf("%s holds no carries_version key: %s", where, written)
	}
	return string(raw)
}

func ReviewOfVersion(t *testing.T, handler http.Handler, route string, version int) map[string]json.RawMessage {
	t.Helper()
	listed := DispatchRequest(t, handler, http.MethodGet, route, nil, "alice")
	if listed.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", route, listed.Code, listed.Body.String())
	}
	var reviews []map[string]json.RawMessage
	if strings.HasPrefix(route, "/api/v2/") {
		reviews = DecodeBody[struct {
			Items []map[string]json.RawMessage `json:"items"`
		}](t, listed).Items
	} else {
		reviews = DecodeBody[[]map[string]json.RawMessage](t, listed)
	}
	var found []map[string]json.RawMessage
	for _, review := range reviews {
		if string(review["version"]) == strconv.Itoa(version) {
			found = append(found, review)
		}
	}
	if len(found) != 1 {
		t.Fatalf("GET %s lists %d reviews of version %d, want one: %s", route, len(found), version, listed.Body.String())
	}
	return found[0]
}
