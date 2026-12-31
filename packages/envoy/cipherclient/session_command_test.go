package cipherclient_test

import (
	"bytes"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func buildSessionRequest(t *testing.T) string {
	t.Helper()
	return cmdtest.BuildCommand(t, cmdtest.Command{Name: "sessionrequest", Target: "./testdata/sessionrequest"})
}

type commandRun struct {
	code           int
	stdout, stderr string
}

func runCommand(t *testing.T, binary string, env environment, args ...string) commandRun {
	t.Helper()
	cmd := exec.CommandContext(testwait.Context(t), binary, args...)
	cmd.Env, cmd.Dir = env.list(), t.TempDir()
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	run := commandRun{stdout: stdout.String(), stderr: stderr.String()}
	var exited *exec.ExitError
	switch {
	case errors.As(err, &exited):
		run.code = exited.ExitCode()
	case err != nil:
		t.Fatalf("run the command: %v", err)
	}
	return run
}

func TestTheInstalledCommandWithholdsAnEchoedCredential(t *testing.T) {
	t.Parallel()
	binary := buildSessionRequest(t)
	const token = "fixture-origin-echo-credentials"
	key := ciphertest.NewSigningKey(t)
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal("could not encode the signing key")
	}
	keyPEM := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	for _, status := range []int{http.StatusOK, http.StatusUnauthorized} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			t.Parallel()
			echoed := make(chan bool, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				authorization := r.Header.Get("Authorization")
				echoed <- authorization == "DPoP "+token
				w.WriteHeader(status)
				_, _ = io.WriteString(w, authorization)
			}))
			t.Cleanup(server.Close)
			env := environment{
				"DISPATCH_BROKER_TOKEN_FILE":    writeSecretFile(t, "dispatch-token", token+"\n"),
				"DISPATCH_BROKER_DPOP_KEY_FILE": writeSecretFile(t, "dispatch-key.pem", keyPEM),
				"DISPATCH_URL":                  server.URL, "HOME": t.TempDir(),
			}
			run := runCommand(t, binary, env, server.URL+originPath)
			select {
			case sent := <-echoed:
				if !sent {
					t.Fatal("the origin did not receive the authorization fixture")
				}
			default:
				t.Fatal("the command never reached the echo origin")
			}
			requireNoSecret(t, "the command output", run.stdout+run.stderr, map[string]string{"echoed access token": token})
			if !strings.Contains(run.stdout, http.StatusText(status)+"\n") {
				t.Error("the command output omitted the HTTP status")
			}
		})
	}
}

//nolint:paralleltest // the rig's requests send on http.DefaultTransport, whose idle connections another test's httptest.Server.Close closes
func TestTheInstalledCommandTradesThePanesSessionAndPrintsNoSecret(t *testing.T) {
	binary := buildSessionRequest(t)
	rig := ciphertest.NewRig(t)
	o := newOrigin(t)
	pane := registerPane(t, rig)
	env := pane.environment(t, rig)
	secrets := keySecrets(t, "pane key", pane.key)
	secrets["pane key PEM"] = pane.keyPEM

	t.Run("with its session", func(t *testing.T) {
		run := runCommand(t, binary, env, "-session", pane.session, o.server.URL+originPath)
		if run.code != 0 || !strings.HasPrefix(run.stdout, "200 OK\n") {
			t.Fatalf("the command exited %d printing %q and %q, want 0 and 200 OK", run.code, run.stdout, run.stderr)
		}
		token := o.presentedOnce(t, rig, wantToken{session: pane.session, person: ciphertest.ExchangePerson, jkt: keyThumbprint(t, pane.key)})
		shown := maps.Clone(secrets)
		shown["presented token"] = token
		requireNoSecret(t, "the command's output", run.stdout+run.stderr, shown)
	})

	t.Run("without a session", func(t *testing.T) {
		run := runCommand(t, binary, env, o.server.URL+originPath)
		if run.code != 1 || run.stdout != "" || !strings.Contains(run.stderr, "invalid_grant") {
			t.Fatalf("the command exited %d printing %q and %q, want 1, nothing on stdout and the broker's invalid_grant on stderr", run.code, run.stdout, run.stderr)
		}
		requireNoSecret(t, "the command's output", run.stderr, secrets)
		if seen := o.taken(); len(seen) != 0 {
			t.Errorf("the origin saw %d requests with no token traded, want none", len(seen))
		}
	})
}

//nolint:paralleltest // the rig's requests send on http.DefaultTransport, whose idle connections another test's httptest.Server.Close closes
func TestTheInstalledCommandSendsTheDispatchTokenFilesAndPrintsNoSecret(t *testing.T) {
	binary := buildSessionRequest(t)
	rig := ciphertest.NewRig(t)
	o := newOrigin(t)
	const session = "e2e-dispatch-files"
	key := ciphertest.NewSigningKey(t)
	pod := uuid.NewString()
	registerPodSession(t, rig, pod, session, keyThumbprint(t, key))
	answer := ciphertest.TokenForm(t, rig.URL, key, ciphertest.PodExchangeForm(rig.MintSubjectToken(t, ciphertest.ExchangeRolesAccount, pod), session))
	if answer.Status != http.StatusOK || answer.AccessToken == "" {
		t.Fatalf("the rig's trade for the token file = %d %s, want 200 and an access token", answer.Status, answer.Body)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	keyPEM := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	env := environment{
		"DISPATCH_BROKER_TOKEN_FILE":    writeSecretFile(t, "dispatch-token", answer.AccessToken+"\n"),
		"DISPATCH_BROKER_DPOP_KEY_FILE": writeSecretFile(t, "dispatch-key.pem", keyPEM),
		"DISPATCH_URL":                  o.server.URL, "HOME": t.TempDir(),
	}

	run := runCommand(t, binary, env, o.server.URL+originPath)
	if run.code != 0 || !strings.HasPrefix(run.stdout, "200 OK\n") {
		t.Fatalf("the command exited %d printing %q and %q, want 0 and 200 OK", run.code, run.stdout, run.stderr)
	}
	token := o.presentedOnce(t, rig, wantToken{session: session, person: ciphertest.ExchangePerson, jkt: keyThumbprint(t, key)})
	if token != answer.AccessToken {
		t.Error("the origin was presented another token than the token file holds")
	}
	secrets := keySecrets(t, "token file's key", key)
	secrets["token file's key PEM"] = keyPEM
	secrets["token file's token"] = answer.AccessToken
	requireNoSecret(t, "the command's output", run.stdout+run.stderr, secrets)
}
