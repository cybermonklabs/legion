//go:build testhooks

package apitest

import (
	"net/http"
	"testing"
)

func SeedLegionProjects(t *testing.T, handler http.Handler, keys ...string) {
	t.Helper()
	for _, key := range keys {
		created := DispatchRequest(t, handler, http.MethodPost, "/api/v2/projects", map[string]string{"key": key, "name": key}, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("create project %s: status=%d body=%s", key, created.Code, created.Body.String())
		}
	}
}
