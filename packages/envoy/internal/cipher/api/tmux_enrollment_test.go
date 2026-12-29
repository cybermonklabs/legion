package api_test

import (
	"crypto/ecdsa"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
)

func TestFirstTmuxEnrollmentRequiresThePinnedMachineKey(t *testing.T) {
	t.Parallel()
	const (
		account = "example-daemon@example-project.iam.gserviceaccount.com"
		service = "legion-daemon"
		claim   = "legion-example-stage-41-implementer"
		path    = "/v1/enrollments"
	)
	pinned, unpinned, pane := newSigningKey(t), newSigningKey(t), newSigningKey(t)
	ts := newTestServerWith(t, func(d *api.Deps) {
		registry := identities(t, google.GoogleEntry{Account: account, Service: service})
		d.Enroll.Subjects, d.Enroll.Policy = registry, registry.Policy()
		d.Enroll.TmuxLauncherThumbprint = thumbprintOf(t, pinned)
	})
	box := google.Identity{
		Account: account, EmailVerified: true,
		Compute: google.ComputeEngine{Project: "example-project", Zone: "example-zone-a", Instance: "example-box", InstanceID: "41"},
	}
	login := func(key *ecdsa.PrivateKey) string {
		t.Helper()
		thumbprint := thumbprintOf(t, key)
		jwk, err := json.Marshal(jose.JSONWebKey{Key: &key.PublicKey})
		if err != nil {
			t.Fatal(err)
		}
		expires := time.Now().Add(time.Hour)
		id, err := ts.deps.Enroll.IssueTokenLogin(t.Context(), enroll.TokenLogin{
			Subject: google.MachineSubject(box, thumbprint), Service: service, Host: "example-project/example-zone-a/example-box",
			TokenExpires: expires, Thumbprint: thumbprint, JWK: jwk, Expires: expires,
		})
		if err != nil {
			t.Fatalf("issue machine launcher credential: %v", err)
		}
		return id.String()
	}
	unpinnedID, pinnedID := login(unpinned), login(pinned)
	body := map[string]any{
		"kind": "tmux", "runtime_id": claim, "claim": claim, "generation": 1, "thumbprint": thumbprintOf(t, pane),
	}
	status, response := ts.launcher(t, unpinned, unpinnedID, http.MethodPost, path, body)
	if status != http.StatusForbidden || decode[wireError](t, response).Code != "NOT_ENROLLING_CREDENTIAL" {
		t.Fatalf("first enrollment with the unpinned key from the same machine = %d %s, want 403 NOT_ENROLLING_CREDENTIAL", status, response)
	}
	if rows := ts.column(t, `select id::text from enrollments where claim = $1`, claim); len(rows) != 0 {
		t.Fatalf("the refused launcher created enrollments %v for %s", rows, claim)
	}
	status, response = ts.launcher(t, pinned, pinnedID, http.MethodPost, path, body)
	if status != http.StatusCreated {
		t.Fatalf("first enrollment with the pinned key = %d %s, want 201", status, response)
	}
	id := decode[wireEnrolled](t, response).EnrollmentID
	if id == "" {
		t.Fatalf("the pinned key's response has no enrollment ID: %s", response)
	}
	if status, response := ts.session(t, pane, id, http.MethodPost, path+"/"+id+"/renew", nil); status != http.StatusOK {
		t.Fatalf("renew enrollment %s with the pane key = %d %s, want 200", id, status, response)
	}
}
