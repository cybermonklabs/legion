//go:build testhooks

package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

func TestARaiseOfAMissingProjectsFenceNeverReachesItsHandler(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	const missing = "NOPE"
	route := tour.requireMounted(t, http.MethodPut, "/projects/{key}/legion/fence")
	person := tourRequest{Path: map[string]string{"key": missing}, Body: map[string]any{"epoch": 1}, As: tourPerson("alice")}
	for _, raise := range []struct {
		caller  string
		request tourRequest
		code    apicode.Code
	}{
		{"the daemon of " + missing, tour.legionFenceRaise(t, missing, 1), apicode.ProjectScope},
		{"a person", person, apicode.FenceWriter},
	} {
		response := tour.send(t, route, raise.request, "")
		if code, _ := refusalOf(t, response); response.Code != http.StatusForbidden || code != raise.code.Name() {
			t.Errorf("%s raising the fence of %s, a project Dispatch does not hold: answered %d %s, want 403 %s",
				raise.caller, missing, response.Code, response.Body.String(), raise.code.Name())
		}
	}
}
