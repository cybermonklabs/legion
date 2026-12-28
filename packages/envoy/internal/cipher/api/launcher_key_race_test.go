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

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func (ts *testServer) podLogin(t *testing.T, key *ecdsa.PrivateKey, podUID string) string {
	t.Helper()
	status, body := ts.tokenLogin(t, ts.accountToken(t, daemonAccount, podUID, time.Hour), ts.daemonRequest(t, key))
	if status != http.StatusOK {
		t.Fatalf("token login of pod %q = %d %s, want 200", podUID, status, body)
	}
	return decode[wireTokenLogin](t, body).CredentialID
}

func TestALauncherProofEndsNothingUnderAKeyTheRowNoLongerHolds(t *testing.T) {
	t.Parallel()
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

	credentialID := ts.podLogin(t, otherKey, "")
	status, body := ts.launcher(t, otherKey, credentialID, http.MethodPost, "/v1/enrollments", map[string]any{
		"kind": "pod", "runtime_id": workerUID, "thumbprint": thumbprintOf(t, sessionKey),
		"pod_token": ts.podToken(t, workerAccount, workerUID),
	})
	if status != http.StatusCreated {
		t.Fatalf("the other launcher enrolling a worker pod = %d %s, want 201", status, body)
	}
	enrollmentID := decode[wireEnrolled](t, body).EnrollmentID

	if again := ts.podLogin(t, callerKey, ""); again != credentialID {
		t.Fatalf("the two pod-less logins of %s hold credentials %s and %s; this test turns on the one row they share", daemonAccount, credentialID, again)
	}

	login, err := json.Marshal(map[string]any{
		"token":   ts.accountToken(t, daemonAccount, "", time.Hour),
		"request": ts.daemonRequest(t, otherKey),
	})
	if err != nil {
		t.Fatalf("marshal the other launcher's login: %v", err)
	}
	ctx := testwait.Context(t)
	otherLogin = func() error {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, ts.URL+"/v1/launcher-credentials/token", bytes.NewReader(login))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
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

	path := "/v1/enrollments/" + enrollmentID
	signed, err := proof.SignLauncher(callerKey, credentialID, http.MethodDelete, ts.URL+path, time.Now())
	if err != nil {
		t.Fatalf("sign the caller's launcher proof: %v", err)
	}
	req := request(t, http.MethodDelete, ts.URL+path, nil, map[string]string{"Proof": signed}).WithContext(ctx)
	armed.Store(true)
	got := send(t, http.DefaultClient, req)
	if err := testwait.Receive(t, "the other launcher's login during proof lookup", otherLoggedIn); err != nil {
		t.Fatalf("the other launcher's login mid-request: %v", err)
	}
	if got.status != http.StatusUnauthorized || decode[wireError](t, got.body).Code != "LAUNCHER_INVALID" {
		t.Fatalf("DELETE /v1/enrollments/{id} by a key the row no longer holds = %d %s, want 401 LAUNCHER_INVALID", got.status, got.body)
	}
	if rows := ts.column(t, `select key_thumbprint from launcher_credentials where id=$1`, credentialID); !slices.Equal(rows, []string{thumbprintOf(t, otherKey)}) {
		t.Fatalf("the shared row's key = %v, want the other launcher's %s: the login mid-request did not move it", rows, thumbprintOf(t, otherKey))
	}
	if status, body := ts.session(t, sessionKey, enrollmentID, http.MethodPost, "/v1/enrollments/"+enrollmentID+"/renew",
		map[string]any{"pod_token": ts.podToken(t, workerAccount, workerUID)}); status != http.StatusOK {
		t.Fatalf("the worker's renew after the refused DELETE = %d %s, want 200: its enrollment must still be live", status, body)
	}
}
