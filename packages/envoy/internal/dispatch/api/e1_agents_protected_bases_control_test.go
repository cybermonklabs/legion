package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestE1AgentsProtectedBasesWireControl(t *testing.T) {
	handler, db, _ := newTestServer(t, testServerOptions{})
	if _, err := db.Pool.Exec(t.Context(), `insert into projects (key,name,default_assignee,default_repo) values ('RIG','Rig','alice','acme/widgets')`); err != nil {
		t.Fatal(err)
	}
	token := personalTokenHolding(t, db, model.ScopePerson)
	for _, row := range []struct {
		name string
		body map[string]any
		status, count int
	}{
		{"old fixture body", map[string]any{"base_refs": []string{"main"}}, http.StatusBadRequest, 0},
		{"D2 envelope", map[string]any{"request_id": uuid.NewString(), "run_epoch": 0, "mode_epoch": 0,
			"expected_revision": 0, "authority_epoch": nil, "base_refs": []string{"main"}}, http.StatusOK, 1},
	} {
		req := newDispatchRequest(t, http.MethodPut, "/api/v2/repositories/acme/widgets/protected-bases", row.body, "")
		req.Header.Set("Authorization", "Bearer "+token)
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		if res.Code != row.status {
			t.Fatalf("%s: HTTP %d %s; want %d", row.name, res.Code, res.Body, row.status)
		}
		var count int
		err := db.Pool.QueryRow(t.Context(), `select count(*) from repository_protected_bases where repo='acme/widgets'`).Scan(&count)
		if err != nil || count != row.count {
			t.Fatalf("%s: count=%d, error=%v; want %d", row.name, count, err, row.count)
		}
		t.Logf("%s: HTTP %d, protected rules=%d, response=%s", row.name, res.Code, count, res.Body)
	}
}
