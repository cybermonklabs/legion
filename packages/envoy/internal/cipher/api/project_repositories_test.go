package api_test

import (
	"net/http"
	"testing"
)

func TestTheBrokerDoesNotServeTheEdgeRepositoryRoute(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	for _, row := range []struct {
		path string
		want int
	}{
		{"/healthz", http.StatusOK},
		{"/v1/project-repositories?project=PRIV", http.StatusNotFound},
	} {
		status, _ := ts.req(t, http.MethodGet, row.path, nil, nil)
		if status != row.want {
			t.Errorf("GET %s = %d; want %d", row.path, status, row.want)
		}
	}
}
