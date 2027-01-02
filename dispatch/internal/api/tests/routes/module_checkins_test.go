//go:build testhooks

package routes_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/locksteps"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
)

var _ = apitest.AppendRows(&callerWholeMounts, "callerWholeMounts", apitest.Itself, []string{
	// It admits the session that the request names, on its own token, and no other caller.
	"POST /api/v2/issues/{key}/check-in/reminders",
})

var _ = apitest.AddRows(v2CreateCalls, "v2CreateCalls", map[string]createCall{
	"POST /api/v2/issues/{key}/check-in/reminders": {
		postCall: postCall{succeeds: true},
		sendPrepared: func(t *testing.T, rig *locksteps.StoreWriterRig, fixture everyKindFixture, method, pattern string) *httptest.ResponseRecorder {
			t.Helper()
			remark := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+fixture.issue+"/comments",
				map[string]any{"body": "Report here on what moved."}, "alice")
			apitest.RequireTaken(t, "write the thread a check-in reminds", remark, http.StatusCreated)
			thread := apitest.DecodeBody[model.Comment](t, remark).ID
			apitest.RequireTaken(t, "turn on the check-in", apitest.DispatchRequest(t, rig.Handler, http.MethodPatch,
				"/api/v2/issues/"+fixture.issue, map[string]any{"check_in": map[string]any{"thread_id": thread, "session_id": "s1"}}, "alice"), http.StatusOK)
			var checkIn string
			if err := rig.Database.Pool.QueryRow(t.Context(), `update check_ins set anchor_at = anchor_at - interval '1 day'
				where thread_id = $1::uuid and state = 'active' returning id::text`, thread).Scan(&checkIn); err != nil {
				t.Fatalf("bring the check-in of thread %s due: %v", thread, err)
			}
			return apitest.BearerRequest(t, rig.Handler, method, fixture.Path(pattern),
				map[string]any{"check_in_id": checkIn, "actor": map[string]any{"kind": "session", "id": "s1"}})
		},
	},
})

var _ = apitest.AddRows(tourRefusals, "tourRefusals", map[string][]testserver.TourRefusal{
	"POST /api/v2/issues/{key}/check-in/reminders": {
		{Name: "an ID that names no check-in of the issue", Change: refusalBody("check_in_id", "00000000-0000-4000-8000-000000000000"), Code: apicode.CheckInNotFound},
	},
})
