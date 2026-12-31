package api_test

import (
	"crypto/ecdsa"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

// sharedLoginSession is a session that names PRIV and TEAM: its key, the call that enrolls it, and
// the body its renewal sends.
type sharedLoginSession struct {
	key   *ecdsa.PrivateKey
	enrol func(t *testing.T) (int, []byte)
	renew any
}

// sharedLoginBox is testApprover's session on a machine, under the login loginID. sessionID is the
// session's name, nil for one that gives none.
func sharedLoginBox(t *testing.T, ts *testServer, loginID string, loginKey *ecdsa.PrivateKey, sessionID *string) sharedLoginSession {
	t.Helper()
	key := newSigningKey(t)
	body := map[string]any{
		"kind": "session", "runtime_id": "session-" + loginID, "session_id": sessionID, "operator": testApprover,
		"thumbprint": thumbprintOf(t, key), "projects": []string{"PRIV", "TEAM"},
	}
	return sharedLoginSession{key: key, enrol: func(t *testing.T) (int, []byte) {
		t.Helper()
		return ts.launcher(t, loginKey, loginID, http.MethodPost, "/v1/enrollments", body)
	}}
}

// sharedLoginPod is a session in bob's pod uid.
func sharedLoginPod(t *testing.T, ts *testServer, uid string) sharedLoginSession {
	t.Helper()
	pod := logInBobsPod(t, ts, uid)
	return sharedLoginSession{
		key: pod.key,
		enrol: func(t *testing.T) (int, []byte) {
			t.Helper()
			return pod.enrol(t, ts, []string{"PRIV", "TEAM"})
		},
		renew: map[string]any{"pod_token": ts.podToken(t, projectsPodAccount, uid)},
	}
}

// TestOnlyALoginThatShowsItsProjectGetsAPrivateProjectsSecret drives the routes a session uses. Each
// session enrolls naming private PRIV and public TEAM, both of which its person sees, is released
// TEAM's secret, and asks for PRIV's. TEAM then turns private, with its person still on its list, and the
// session renews, uses its earlier grant, asks again and enrolls again. A private project's secret
// goes only to a sign-in confirmed by hand, or to a pod whose own account an entry maps to that
// project. Enrollment, its reuse and its renewal answer every login alike. A grant that follows its
// session from a sign-in to a machine login is held to the machine login.
func TestOnlyALoginThatShowsItsProjectGetsAPrivateProjectsSecret(t *testing.T) {
	t.Parallel()
	tagged := func(name, project string) memory.Secret {
		s := policytest.Secret(name, policy.OwnerShared, policy.TierAgent, strings.ToLower(name)+"-v1")
		s.Tags[policy.TagProject] = project
		return s
	}
	access := &projectaccesstest.Swappable{}
	serve := func(team string) {
		access.Serve(projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{
			"PRIV": {Visibility: "private", Owner: testApprover, Listed: []string{projectsPodPerson}},
			"TEAM": {Visibility: team, Owner: testApprover, Listed: []string{projectsPodPerson}},
		}, map[string]string{testApprover: projectaccess.MemberFull, projectsPodPerson: projectaccess.MemberFull}))
	}
	serve("public")
	ts := newTestServerWith(t, func(d *api.Deps) {
		d.Enroll.Projects, d.Machine.Projects = access, access
		d.Enroll.Policy = fleetPolicy(t, map[string]string{signInMachineAccount: signInCredentialFleet})
		d.Enroll.ServiceLogins[projectsPodAccount] = enroll.ServiceLogin{Service: projectsPodService}
		d.Enroll.PodOperators = map[string]string{projectsPodAccount: projectsPodPerson}
		d.Machine.Persons = d.Enroll
		local := memory.New(tagged("PRIV_KEY", "PRIV"), tagged("TEAM_KEY", "TEAM"))
		loader := policytest.Loader(local)
		loader.Configuration.ProjectChecks = true
		loader.Profiles = policytest.Profiles(t, policytest.NextGeneration(t, d.Machine.Policy, policytest.ProfilesFile()))
		loader = policytest.Bind(loader, d.Machine.Store)
		current, err := policy.NewCurrent(t.Context(), loader, time.Hour)
		if err != nil {
			t.Fatalf("policy.NewCurrent: %v", err)
		}
		d.Machine.Policy, d.Machine.Secrets = current, local
	})

	// release answers the refusal's code, and "" for a release of name's value.
	release := func(t *testing.T, s sharedLoginSession, enrollmentID, grantID, name string) string {
		t.Helper()
		status, body := ts.session(t, s.key, enrollmentID, http.MethodPost, "/v1/grants/"+grantID+"/values", nil)
		if status != http.StatusOK {
			return decode[wireError](t, body).Code
		}
		released := decode[struct {
			Values map[string]string `json:"values"`
		}](t, body)
		if want := strings.ToLower(name) + "-v1"; released.Values[name] != want {
			t.Errorf("the release of %s = %s; want %s", name, body, want)
		}
		return ""
	}
	ask := func(t *testing.T, s sharedLoginSession, enrollmentID, name string, want bool) string {
		t.Helper()
		status, body := ts.session(t, s.key, enrollmentID, http.MethodPost, "/v1/requests",
			map[string]any{"request": signAgentSecretRequest(t, s.key, ts.URL, "read it", name), "session_id": nil})
		if status != http.StatusOK {
			t.Fatalf("POST /v1/requests for %s = %d %s; want 200", name, status, body)
		}
		asked := decode[wireCreateRequestResponse](t, body)
		if !want {
			if asked.State != "denied" || asked.GrantID != nil || asked.Detail == nil || !strings.Contains(*asked.Detail, name+": "+policy.ReasonProjectNotNamed) {
				t.Errorf("a request for %s = %s; want it denied %s", name, body, policy.ReasonProjectNotNamed)
			}
			return ""
		}
		if asked.GrantID == nil {
			t.Fatalf("a request for %s = %s; want a grant at once", name, body)
		}
		if code := release(t, s, enrollmentID, *asked.GrantID, name); code != "" {
			t.Errorf("the release of %s is refused %s; want its value", name, code)
		}
		return *asked.GrantID
	}

	signIn := func(t *testing.T, host string) (string, *ecdsa.PrivateKey) {
		t.Helper()
		loginID, loginKey := ts.mintLauncherCredential(t, testApprover, host)
		if _, err := ts.Store.Pool.Exec(t.Context(), `update launcher_credentials set service=$2, subject=$3, record_id=null where id=$1`,
			loginID, signInCredentialFleet, google.PersonSubject(testApprover, signInMachineAccount, thumbprintOf(t, loginKey))); err != nil {
			t.Fatalf("make %s's credential a sign-in's: %v", testApprover, err)
		}
		return loginID, loginKey
	}

	for _, c := range []struct {
		name  string
		login func(t *testing.T) sharedLoginSession
		opens []string
	}{
		{"a machine login", func(t *testing.T) sharedLoginSession {
			t.Helper()
			loginID, loginKey := ts.mintLauncherCredential(t, testApprover, "example-host-shared")
			return sharedLoginBox(t, ts, loginID, loginKey, nil)
		}, nil},
		{"a person's pod that no entry maps", func(t *testing.T) sharedLoginSession {
			t.Helper()
			return sharedLoginPod(t, ts, "pod-uid-bob-shared")
		}, nil},
		{"a person's pod whose entry maps PRIV", func(t *testing.T) sharedLoginSession {
			t.Helper()
			set, err := kubernetesPolicy([]kubernetes.AccountEntry{{Account: projectsPodAccount, Project: "PRIV", Person: projectsPodPerson}})
			if err != nil {
				t.Fatalf("the exchange's listed identities: %v", err)
			}
			ts.machine.Exchange = set
			return sharedLoginPod(t, ts, "pod-uid-bob-priv-worker")
		}, []string{"PRIV"}},
		{"a sign-in confirmed by hand", func(t *testing.T) sharedLoginSession {
			t.Helper()
			loginID, loginKey := signIn(t, "example-host-signin")
			return sharedLoginBox(t, ts, loginID, loginKey, nil)
		}, []string{"PRIV", "TEAM"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			serve("public")
			s := c.login(t)
			status, body := s.enrol(t)
			if status != http.StatusCreated {
				t.Fatalf("POST /v1/enrollments naming PRIV and TEAM = %d %s; want 201", status, body)
			}
			enrollmentID := decode[wireEnrolled](t, body).EnrollmentID
			grantID := ask(t, s, enrollmentID, "TEAM_KEY", true)
			ask(t, s, enrollmentID, "PRIV_KEY", slices.Contains(c.opens, "PRIV"))

			serve("private")
			if status, body := ts.session(t, s.key, enrollmentID, http.MethodPost, "/v1/enrollments/"+enrollmentID+"/renew", s.renew); status != http.StatusOK {
				t.Fatalf("renew after TEAM turned private = %d %s; want 200", status, body)
			}
			team, want := slices.Contains(c.opens, "TEAM"), "GRANT_NOT_LIVE"
			if team {
				want = ""
			}
			if code := release(t, s, enrollmentID, grantID, "TEAM_KEY"); code != want {
				t.Errorf("the grant from before TEAM turned private is answered %q; want %q", code, want)
			}
			ask(t, s, enrollmentID, "TEAM_KEY", team)
			if status, body := s.enrol(t); status != http.StatusOK || decode[wireEnrolled](t, body).EnrollmentID != enrollmentID {
				t.Fatalf("POST /v1/enrollments again = %d %s; want 200 with enrollment %s", status, body, enrollmentID)
			}
		})
	}

	t.Run("a session that moves from a sign-in to a machine login", func(t *testing.T) {
		serve("public")
		session := "agent-moving"
		enrol := func(loginID string, loginKey *ecdsa.PrivateKey) (sharedLoginSession, string) {
			t.Helper()
			s := sharedLoginBox(t, ts, loginID, loginKey, &session)
			status, body := s.enrol(t)
			if status != http.StatusCreated {
				t.Fatalf("POST /v1/enrollments of %s = %d %s; want 201", session, status, body)
			}
			return s, decode[wireEnrolled](t, body).EnrollmentID
		}
		signedIn, signedInID := enrol(signIn(t, "example-host-moving-signin"))
		private, public := ask(t, signedIn, signedInID, "PRIV_KEY", true), ask(t, signedIn, signedInID, "TEAM_KEY", true)

		shared, sharedID := enrol(ts.mintLauncherCredential(t, testApprover, "example-host-moving"))
		if code := release(t, shared, sharedID, public, "TEAM_KEY"); code != "" {
			t.Fatalf("the grant of TEAM_KEY that moved with %s is refused %s; want its value", session, code)
		}
		if code := release(t, shared, sharedID, private, "PRIV_KEY"); code != "GRANT_NOT_LIVE" {
			t.Errorf("the grant of PRIV_KEY that moved with %s is answered %q; want GRANT_NOT_LIVE", session, code)
		}
	})
}
