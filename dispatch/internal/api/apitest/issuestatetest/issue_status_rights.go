//go:build testhooks

package issuestatetest

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
)

type ChildStatusRoute struct {
	Name, Method, Version, Suffix string
	Cascade, Marked, State        bool
}

var ChildStatusRoutes = []ChildStatusRoute{
	{Name: "v1 patch", Method: http.MethodPatch, Version: "v1"},
	{Name: "v2 patch", Method: http.MethodPatch, Version: "v2"},
	{Name: "v1 cascade", Method: http.MethodPost, Version: "v1", Suffix: "/status-change", Cascade: true},
	{Name: "v2 cascade", Method: http.MethodPatch, Version: "v2", Cascade: true},
	{Name: "v2 marked write", Method: http.MethodPost, Version: "v2", Suffix: "/status-writes", Marked: true},
	{Name: "v2 state", Method: http.MethodPut, Version: "v2", Suffix: "/state", State: true},
	{Name: "v2 state cascade", Method: http.MethodPut, Version: "v2", Suffix: "/state", State: true, Cascade: true},
}

func (route ChildStatusRoute) Write(t *testing.T, rig *testserver.LegionStatusRig, as apitest.LegionCredential, key, status string, dryRun bool) *httptest.ResponseRecorder {
	t.Helper()
	body := map[string]any{"status": status}
	if route.State {
		body = map[string]any{"state": status}
	}
	if route.Cascade {
		body["include_children"] = true
		if dryRun {
			body["dry_run"] = true
		}
	}
	if route.Marked {
		body["expected_sequence"] = apitest.IssueLastSeq(t, rig.Database, key)
		body["write_id"] = uuid.NewString()
	}
	return as.Send(t, route.Method, "/api/"+route.Version+"/issues/"+key+route.Suffix, body)
}

type childStatusSnapshot struct {
	row    string
	events int
}

func ChildStatusSnapshotOf(t *testing.T, rig *testserver.LegionStatusRig, keys ...string) []childStatusSnapshot {
	t.Helper()
	var snapshots []childStatusSnapshot
	for _, key := range keys {
		var snap childStatusSnapshot
		if err := rig.Database.Pool.QueryRow(t.Context(), `select to_jsonb(i)::text,
			(select count(*) from events e where e.issue_key = i.key) from issues i where i.key = $1`, key).Scan(&snap.row, &snap.events); err != nil {
			t.Fatalf("read issue and event count for %s: %v", key, err)
		}
		snapshots = append(snapshots, snap)
	}
	return snapshots
}

func RequireChildStatusUnchanged(t *testing.T, rig *testserver.LegionStatusRig, before []childStatusSnapshot, keys ...string) {
	t.Helper()
	if after := ChildStatusSnapshotOf(t, rig, keys...); !reflect.DeepEqual(before, after) {
		t.Fatalf("the status request changed issues or events on %v: before %+v, after %+v", keys, before, after)
	}
}

func RequireChildStatusRefusal(t *testing.T, response *httptest.ResponseRecorder, code, reason string) {
	t.Helper()
	refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, response)
	if response.Code != http.StatusForbidden || refusal.Code != code || !strings.Contains(strings.ToLower(refusal.Error), reason) {
		t.Errorf("status=%d body=%s; want 403 %s naming %q", response.Code, response.Body.String(), code, reason)
	}
	if challenge := response.Header().Get("WWW-Authenticate"); challenge != "" {
		t.Errorf("%s is not a scope refusal; got WWW-Authenticate: %s", code, challenge)
	}
}
