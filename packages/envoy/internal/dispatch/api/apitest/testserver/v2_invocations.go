//go:build testhooks

package testserver

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func RequireInvocationRead(t *testing.T, response *httptest.ResponseRecorder, id string, digest *string, keys, states []string, statuses []*int) apitest.InvocationReadForTest {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("invocation read: %d %s, want 200", response.Code, response.Body)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(response.Body.Bytes(), &raw); err != nil {
		t.Fatalf("decode raw invocation: %v", err)
	}
	for name := range raw {
		if name != "id" && name != "digest" && name != "steps" {
			t.Errorf("invocation exposes unexpected member %q: %s", name, response.Body)
		}
	}
	if len(raw) != 3 {
		t.Errorf("invocation has %d members, want exactly id, digest and steps: %s", len(raw), response.Body)
	}
	var steps []map[string]json.RawMessage
	if err := json.Unmarshal(raw["steps"], &steps); err != nil || steps == nil {
		t.Fatalf("steps is not an array: %s (%v)", raw["steps"], err)
	}
	for _, step := range steps {
		for name := range step {
			if name != "key" && name != "state" && name != "status" {
				t.Errorf("step exposes unexpected member %q: %s", name, response.Body)
			}
		}
		if len(step) != 3 {
			t.Errorf("step has %d members, want exactly key, state and status", len(step))
		}
	}
	got := apitest.DecodeBody[apitest.InvocationReadForTest](t, response)
	if got.ID != id || !core.StringPointersEqualForTest(got.Digest, digest) || len(got.Steps) != len(keys) {
		t.Fatalf("invocation = %s, want id=%q digest=%v keys=%v", response.Body, id, digest, keys)
	}
	for i, step := range got.Steps {
		if step.Key != keys[i] || step.State != states[i] || (step.Status == nil) != (statuses[i] == nil) ||
			(step.Status != nil && *step.Status != *statuses[i]) {
			t.Errorf("step %d = %+v, want key=%q state=%q status=%v", i, step, keys[i], states[i], statuses[i])
		}
	}
	return got
}
