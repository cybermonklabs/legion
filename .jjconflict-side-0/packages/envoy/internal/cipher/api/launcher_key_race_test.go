package api_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/api"
)

// podLogin is daemonAccount logging its service in with a projected token bound to pod podUID
// and with key (POST /v1/launcher-credentials/token). It answers the credential's id: the pod's
// own credential, which only that pod's later logins move, or, for podUID "" (a token bound to no
// pod, as `kubectl create token` mints), the account's one credential bound to no pod, which every
// such login of the account moves onto its own key (IssueTokenLoginTx's conflict targets).
func (ts *testServer) podLogin(t *testing.T, key *ecdsa.PrivateKey, podUID string) string {
	t.Helper()
	status, body := ts.tokenLogin(t, ts.accountToken(t, daemonAccount, podUID, time.Hour), ts.daemonRequest(t, key))
	if status != http.StatusOK {
		t.Fatalf("token login of pod %q = %d %s, want 200", podUID, status, body)
	}
	return decode[wireTokenLogin](t, body).CredentialID
}

// TestALauncherProofEndsNothingUnderAKeyTheRowNoLongerHolds closes the race between the two reads
// of a launcher credential every proof-authenticated request makes: the proof's own lookup of the
// row's pinned key (proof.Verifier.LookupLauncher, enroll.Service.AuthenticateLauncher), and the
// read that hands the handler the credential the request acts under. Two launchers that log one
// ServiceAccount in from tokens bound to no pod share the account's one credential bound to no
// pod, and each login moves that row's key_thumbprint, so the other launcher logging in between
// the two reads moves the row the caller's proof was verified against onto a key the caller does
// not hold. A read by launcher id alone would hand the handler that row anyway, and Revoke would
// end the enrollment as its enrolling credential's.
//
// The other launcher's login runs inside the verifier's lookup, which is where the race lives: the
// row holds the caller's key when the proof is verified and the other's by the time the credential
// is read. The request is refused 401 LAUNCHER_INVALID, since the key it proved holds no row, and
// the enrollment stays live and renews.
func TestALauncherProofEndsNothingUnderAKeyTheRowNoLongerHolds(t *testing.T) {
	t.Parallel()
	// armed is false for every proof of the setup below and true for the one request this test
	// turns on, so the other launcher logs in once and at that one moment.
	var armed atomic.Bool
	otherLoggedIn := make(chan error, 1)
	var otherLogin func() error
	ts := newTestServerWith(t, func(d *api.Deps) {
		pinned := d.Proof.LookupLauncher
		d.Proof.LookupLauncher = func(ctx context.Context, id string) (string, bool, error) {
			thumbprint, live, err := pinned(ctx, id)
			if armed.CompareAndSwap(true, false) {
				otherLoggedIn <- otherLogin()
			}
			return thumbprint, live, err
		}
	})

	sessionKey, otherKey, callerKey := newSigningKey(t), newSigningKey(t), newSigningKey(t)
	workerUID := "pod-uid-worker-" + uuid.NewString()

	// The other launcher logs in and enrols a worker pod, the enrollment the caller's request
	// must not end.
	credentialID := ts.podLogin(t, otherKey, "")
	status, body := ts.launcher(t, otherKey, credentialID, http.MethodPost, "/v1/enrollments", map[string]any{
		"kind": "pod", "runtime_id": workerUID, "thumbprint": thumbprintOf(t, sessionKey),
		"pod_token": ts.podToken(t, workerAccount, workerUID),
	})
	if status != http.StatusCreated {
		t.Fatalf("the other launcher enrolling a worker pod = %d %s, want 201", status, body)
	}
	enrollmentID := decode[wireEnrolled](t, body).EnrollmentID

	// The caller logs the same account in from a token bound to no pod. Its login moves the
	// account's one such row onto its key, which is why its own proof verifies at all.
	if again := ts.podLogin(t, callerKey, ""); again != credentialID {
		t.Fatalf("the two pod-less logins of %s hold credentials %s and %s; this test turns on the one row they share", daemonAccount, credentialID, again)
	}

	// The other launcher logs in again while the caller's proof is being verified: the row goes
	// back to the other's key between the two reads. It is built here, outside the handler's
	// goroutine, so the hook only sends the request.
	login, err := json.Marshal(map[string]any{
		"token":   ts.accountToken(t, daemonAccount, "", time.Hour),
		"request": ts.daemonRequest(t, otherKey),
	})
	if err != nil {
		t.Fatalf("marshal the other launcher's login: %v", err)
	}
	otherLogin = func() error {
		resp, err := http.Post(ts.URL+"/v1/launcher-credentials/token", "application/json", bytes.NewReader(login))
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if _, err := io.Copy(io.Discard, resp.Body); err != nil {
			return err
		}
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("the other launcher's login mid-request = %d, want 200", resp.StatusCode)
		}
		return nil
	}

	armed.Store(true)
	status, body = ts.launcher(t, callerKey, credentialID, http.MethodDelete, "/v1/enrollments/"+enrollmentID, nil)
	if err := <-otherLoggedIn; err != nil {
		t.Fatalf("the other launcher's login mid-request: %v", err)
	}
	if status != http.StatusUnauthorized || decode[wireError](t, body).Code != "LAUNCHER_INVALID" {
		t.Fatalf("DELETE /v1/enrollments/{id} by a key the row no longer holds = %d %s, want 401 LAUNCHER_INVALID", status, body)
	}
	// The race did happen: the row the caller's id names holds the other launcher's key again,
	// which is the row the old read by id alone would have handed the handler.
	if rows := ts.column(t, `select key_thumbprint from launcher_credentials where id=$1`, credentialID); !slices.Equal(rows, []string{thumbprintOf(t, otherKey)}) {
		t.Fatalf("the shared row's key = %v, want the other launcher's %s: the login mid-request did not move it", rows, thumbprintOf(t, otherKey))
	}
	if status, body := ts.session(t, sessionKey, enrollmentID, http.MethodPost, "/v1/enrollments/"+enrollmentID+"/renew",
		map[string]any{"pod_token": ts.podToken(t, workerAccount, workerUID)}); status != http.StatusOK {
		t.Fatalf("the worker's renew after the refused DELETE = %d %s, want 200: its enrollment must still be live", status, body)
	}
}
