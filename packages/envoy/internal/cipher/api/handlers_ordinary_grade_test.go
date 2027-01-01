package api_test

import (
	"net/http"
	"testing"
)

func TestOrdinaryGradeRoutesRequireProofAndRefuseAnUnconfiguredBackend(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	enrollmentID, key := ts.newSessionEnrollment(t, "session-"+t.Name(), "sjawhar")
	const installs = "/v1/linux/ordinary/installs"
	for _, route := range []struct{ method, path string }{
		{http.MethodPost, installs},
		{http.MethodGet, installs},
		{http.MethodGet, installs + "/admission/observations/observation/runs"},
		{http.MethodPost, installs + "/admission/retire"},
		{http.MethodPost, installs + "/retire-request"},
		{http.MethodPost, installs + "/admission/observations/observation/import"},
		{http.MethodGet, installs + "/admission/observations/observation/github/repos/widgets/tool/actions/runs/10"},
	} {
		t.Run(route.method+" "+route.path, func(t *testing.T) {
			status, body := ts.req(t, route.method, route.path, nil, nil)
			if status != http.StatusUnauthorized || decode[wireError](t, body).Code != "PROOF_INVALID" {
				t.Fatalf("without proof: got %d %s, want 401 PROOF_INVALID", status, body)
			}
			status, body = ts.session(t, key, enrollmentID, route.method, route.path, nil)
			if status != http.StatusServiceUnavailable || decode[wireError](t, body).Code != "install_unverified" {
				t.Fatalf("without configured evidence: got %d %s, want 503 install_unverified", status, body)
			}
		})
	}
}
