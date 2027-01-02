package cipherclient_test

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/cipherclient"
)

func TestSessionCredentialWithholdsWorkflowTokenPath(t *testing.T) {
	t.Parallel()
	const subject, accessToken = "fixture-workflow-subject", "fixture-workflow-access"
	const marker = "fixture-workflow-path-marker"
	broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/oauth/token" || r.Method != http.MethodPost || r.ParseForm() != nil || r.PostForm.Get("subject_token") != subject {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": accessToken, "token_type": "DPoP", "expires_in": 3600})
	}))
	t.Cleanup(broker.Close)
	origin := newOrigin(t)
	env := environment{
		"AGENT_SECRETS_URL": broker.URL, "AGENT_SECRETS_MACHINE_IDENTITY": "github-actions",
		"AGENT_SECRETS_MACHINE_TOKEN_FILE": writeSecretFile(t, marker, subject+"\n"),
		"HOME":                             t.TempDir(), "AGENT_SECRETS_SIGNIN_DIR": t.TempDir(),
	}
	var captured bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&captured, nil))
	request := func() error {
		credential, err := cipherclient.NewSessionCredential(cipherclient.SessionCredentialConfig{
			Getenv: env.getenv, Origin: origin.server.URL, Session: "fixture-workflow", Log: logger,
		})
		if err != nil {
			t.Fatal("could not configure the workflow credential")
		}
		_, err = cacheRigRequest(t, credential.Transport(ownTransport(t)), origin.server.URL)
		return err
	}
	if err := request(); err != nil {
		t.Fatal("the workflow credential could not reach the origin")
	}
	seen := origin.taken()
	if len(seen) != 1 || seen[0].authorization != "DPoP "+accessToken {
		t.Fatal("the origin did not receive the token from the workflow trade")
	}
	proof, _ := verifiedProof(t, seen[0].proof)
	if proof.ATH != tokenHash(accessToken) {
		t.Error("the proof did not bind the traded token")
	}
	if !strings.Contains(captured.String(), "identity=") {
		t.Fatal("the captured exchange log did not include the identity")
	}
	secrets := map[string]string{"marker from the workflow token filename": marker}
	requireNoSecret(t, "the exchange log", captured.String(), secrets)
	broker.Close()
	if err := request(); err == nil {
		t.Error("the disconnected broker did not fail the trade")
	} else {
		requireNoSecret(t, "the broker connection error", err.Error(), secrets)
	}
	if len(origin.taken()) != 0 {
		t.Error("the origin received a request while the broker was disconnected")
	}
}
