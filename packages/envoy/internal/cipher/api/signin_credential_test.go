package api_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/google"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
)

const (
	signInCredentialFleet = "example-fleet"
	signInCredentialHost  = "example-project/example-zone-a/example-vm-7"
)

func (ts *testServer) signInCredential(t *testing.T, person, thumbprint, machine string) string {
	t.Helper()
	id := uuid.NewString()
	if _, err := ts.Store.Pool.Exec(context.Background(), `insert into launcher_credentials
		(id, operator, service, subject, host, key_thumbprint, public_jwk, expires_at)
		values ($1,$2,$3,$4,$5,$6,'{}'::jsonb, now() + interval '1 hour')`,
		id, person, signInCredentialFleet, google.PersonSubject(person, machine, thumbprint),
		signInCredentialHost, thumbprint); err != nil {
		t.Fatalf("insert the sign-in's launcher credential: %v", err)
	}
	return id
}

func TestASignInsCredentialIsNoMachineLogin(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	ts.signIn(t, signInAda, adaBoxOne, signInFleetOne)
	credentialID := ts.signInCredential(t, signInAda, adaBoxOne, signInFleetOne)

	for _, person := range []string{signInAda, signInGrace} {
		for _, login := range ts.machineLogins(t, person) {
			if login.CredentialID == credentialID {
				t.Fatalf("the machine logins of %s hold the sign-in's credential %s: a sign-in is listed as a sign-in and nowhere else", person, credentialID)
			}
		}
	}

	for _, person := range []string{signInAda, signInGrace} {
		status, body := ts.ui(t, http.MethodPost, "/v1/launcher-credentials/"+credentialID+"/revoke-by-approver",
			map[string]any{"approver": person})
		if refusal := decode[wireError](t, body); status != http.StatusNotFound || refusal.Code != "NOT_FOUND" {
			t.Fatalf("revoking the sign-in's credential as %s = %d %s, want 404 NOT_FOUND: the machine-logins revoke must not find it, since ending it alone ends nothing", person, status, body)
		}
	}
	if revoked := ts.credentialRevoked(t, credentialID); revoked {
		t.Fatal("the sign-in's credential is revoked after the refusals, want it untouched")
	}
}

func TestRevokingASignInEndsTheCredentialItHolds(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	ts.signIn(t, signInAda, adaBoxOne, signInFleetOne)
	credentialID := ts.signInCredential(t, signInAda, adaBoxOne, signInFleetOne)
	rows := ts.personSignIns(t, signInAda)
	if len(rows) != 1 {
		t.Fatalf("the sign-ins of %s = %+v, want the one just written", signInAda, rows)
	}

	status, body := ts.ui(t, http.MethodPost, "/v1/person-signins/"+rows[0].SignInID+"/revoke",
		map[string]any{"person": signInAda})
	if status != http.StatusOK {
		t.Fatalf("revoking the sign-in = %d %s, want 200", status, body)
	}
	if !ts.credentialRevoked(t, credentialID) {
		t.Fatalf("the credential %s the sign-in held is still live after the sign-in was revoked: the sign-ins route is what ends a sign-in whole", credentialID)
	}
	if rows := ts.personSignIns(t, signInAda); len(rows) != 0 {
		t.Fatalf("the sign-ins of %s after the revoke = %+v, want none", signInAda, rows)
	}
	if left, want := storetest.EndedRights(t, ts.Store.Pool), []string{"credential " + credentialID + " credential_revoked"}; !slices.Equal(left, want) {
		t.Errorf("the ended rights are %q, want %q", left, want)
	}
}

// If this test fails because it is brittle, delete it.
func TestASignInSessionPastItsCredentialsExpiryIsNotLive(t *testing.T) {
	t.Parallel()
	ts := newTestServerWith(t, func(d *api.Deps) {
		d.Enroll.Policy = fleetPolicy(t, map[string]string{signInFleetOne: signInCredentialFleet})
	})
	id, key := ts.newSessionEnrollment(t, "signin-"+t.Name(), signInAda)
	credentialID := ts.signInCredential(t, signInAda, adaBoxOne, signInFleetOne)
	if _, err := ts.Store.Pool.Exec(context.Background(), `update enrollments set launcher_credential_id = $2 where id = $1`, id, credentialID); err != nil {
		t.Fatal(err)
	}
	path := "/v1/enrollments/" + id + "/renew"
	if status, body := ts.session(t, key, id, http.MethodPost, path, nil); status != http.StatusOK {
		t.Fatalf("renew a sign-in session while its credential is live = %d %s, want 200", status, body)
	}
	if _, err := ts.Store.Pool.Exec(context.Background(), `update launcher_credentials set expires_at = now() - interval '1 second' where id = $1`, credentialID); err != nil {
		t.Fatal(err)
	}
	status, body := ts.session(t, key, id, http.MethodPost, path, nil)
	refusal := decode[wireError](t, body)
	if status != http.StatusUnauthorized || refusal.Code != "ENROLLMENT_NOT_LIVE" || !strings.Contains(refusal.Error, "sign-in that enrolled this session has ended") {
		t.Fatalf("renew a sign-in session past its credential's expiry = %d %s, want 401 ENROLLMENT_NOT_LIVE saying the sign-in ended", status, body)
	}
}

func (ts *testServer) credentialRevoked(t *testing.T, id string) bool {
	t.Helper()
	var revoked bool
	if err := ts.Store.Pool.QueryRow(context.Background(),
		`select revoked_at is not null from launcher_credentials where id = $1`, id).Scan(&revoked); err != nil {
		t.Fatalf("read whether %s is revoked: %v", id, err)
	}
	return revoked
}
