package api_test

import (
	"crypto/ecdsa"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
)

// bob's account, the login service BROKER_SERVICE_LOGINS gives it, and bob, whom
// BROKER_POD_OPERATORS maps it to.
const (
	projectsPodAccount = "system:serviceaccount:people:bob"
	projectsPodService = "person-bob"
	projectsPodPerson  = "bob@example.com"
)

func newPersonPodProjectsServer(t *testing.T) *testServer {
	t.Helper()
	dispatch := projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{
		"PRIV": {Visibility: "private", Owner: testApprover, Listed: []string{projectsPodPerson}},
	}, map[string]string{projectsPodPerson: projectaccess.MemberFull})
	return newTestServerWith(t, func(d *api.Deps) {
		d.Enroll.Projects = projectaccess.New(dispatch.URL, dispatch.Account, nil)
		d.Enroll.ServiceLogins[projectsPodAccount] = projectsPodService
		d.Enroll.PodOperators = map[string]string{projectsPodAccount: projectsPodPerson}
	})
}

// bobsPod is one pod of bob's account: its pod UID, the login its own token made and that
// login's key, and the key the pod enrols.
type bobsPod struct {
	uid           string
	login         string
	loginKey, key *ecdsa.PrivateKey
}

func logInBobsPod(t *testing.T, ts *testServer, uid string) bobsPod {
	t.Helper()
	loginKey := newSigningKey(t)
	status, body := ts.tokenLogin(t, ts.accountToken(t, projectsPodAccount, uid, 20*time.Minute),
		signMachineLoginRequest(t, loginKey, ts.URL, "", "people-bob", projectsPodService))
	if status != http.StatusOK {
		t.Fatalf("token login of bob's pod %s = %d %s; want 200", uid, status, body)
	}
	return bobsPod{uid: uid, login: decode[wireTokenLogin](t, body).CredentialID, loginKey: loginKey, key: newSigningKey(t)}
}

func (p bobsPod) enrol(t *testing.T, ts *testServer, projects []string) (int, []byte) {
	t.Helper()
	body := map[string]any{
		"kind": "pod", "runtime_id": p.uid, "thumbprint": thumbprintOf(t, p.key),
		"pod_token": ts.podToken(t, projectsPodAccount, p.uid),
	}
	if projects != nil {
		body["projects"] = projects
	}
	return ts.launcher(t, p.loginKey, p.login, http.MethodPost, "/v1/enrollments", body)
}

func TestAPersonsPodEnrollsNamingItsProjects(t *testing.T) {
	t.Parallel()
	ts := newPersonPodProjectsServer(t)

	pod := logInBobsPod(t, ts, "pod-uid-bob-priv")
	status, body := pod.enrol(t, ts, []string{"PRIV"})
	if status != http.StatusCreated {
		t.Fatalf("POST /v1/enrollments for bob's pod naming PRIV = %d %s; want 201", status, body)
	}
	enrollmentID := decode[wireEnrolled](t, body).EnrollmentID
	status, body = pod.enrol(t, ts, []string{"PRIV"})
	if status != http.StatusOK || decode[wireEnrolled](t, body).EnrollmentID != enrollmentID {
		t.Fatalf("POST /v1/enrollments again for bob's pod naming PRIV = %d %s; want 200 with enrollment %s", status, body, enrollmentID)
	}
	status, body = ts.session(t, pod.key, enrollmentID, http.MethodGet, "/v1/enrollments/self", nil)
	self := decode[struct {
		Kind     string   `json:"kind"`
		Operator *string  `json:"operator"`
		Projects []string `json:"projects"`
	}](t, body)
	if status != http.StatusOK || self.Kind != "pod" || self.Operator == nil || *self.Operator != projectsPodPerson || !slices.Equal(self.Projects, []string{"PRIV"}) {
		t.Fatalf("GET /v1/enrollments/self of bob's pod = %d %s; want a pod of %s naming [PRIV]", status, body, projectsPodPerson)
	}
}
