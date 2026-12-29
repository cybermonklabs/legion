package clicmd

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
)

func TestAnOperatorRequestStatesTheCommandsOwnContract(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, strings.Join(r.Header.Values("Legion-Plugin-Contract"), ","))
	}))
	t.Cleanup(server.Close)
	op := Operator{Base: server.URL, Bearer: "operator-bearer"}
	want := strconv.Itoa(api.DaemonAPIVersion())
	for _, tc := range []struct {
		name, method, path string
		body               any
	}{
		{name: "with a body", method: http.MethodPost, path: "/legion/v1/operator/claims/legion-legion-legion-208-architect/deliver",
			body: api.DeliverRequest{Task: "Review the plan."}},
		{name: "without a body", method: http.MethodGet, path: "/legion/v1/operator/claims"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, stated, err := op.Do(t.Context(), tc.method, tc.path, tc.body)
			if err != nil || status != http.StatusOK {
				t.Fatalf("%s %s = %d, %v; want 200", tc.method, tc.path, status, err)
			}
			if string(stated) != want {
				t.Errorf("%s %s stated Legion-Plugin-Contract %q, want this build's own contract %q", tc.method, tc.path, stated, want)
			}
		})
	}
}
