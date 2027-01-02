package cipherclient_test

import (
	"bytes"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strconv"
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
		run.code = -1
	}
	return run
}

func (run commandRun) checkSecrets(t *testing.T, known map[string]string, seen []presented) {
	t.Helper()
	secrets := maps.Clone(known)
	for i, request := range seen {
		secrets[fmt.Sprintf("Authorization from request %d", i+1)] = request.authorization
		_, token, _ := strings.Cut(request.authorization, " ")
		secrets[fmt.Sprintf("access token from request %d", i+1)] = token
		secrets[fmt.Sprintf("DPoP proof from request %d", i+1)] = request.proof
	}
	requireNoSecret(t, "command stdout", run.stdout, secrets)
	requireNoSecret(t, "command stderr", run.stderr, secrets)
}

func (run commandRun) checkHTTPResult(t *testing.T, status, exit int) {
	t.Helper()
	code, _, _ := strings.Cut(run.stdout, " ")
	if run.code != exit || code != strconv.Itoa(status) || run.stderr != "" {
		t.Errorf("the command should exit %d, report HTTP %d on stdout, and leave stderr empty (exit %d)", exit, status, run.code)
	}
}

func TestTheSessionRequestCommandPrintsNoResponseBody(t *testing.T) {
	t.Parallel()
	binary := buildSessionRequest(t)
	const token = "fixture-origin-echo-credentials"
	key := ciphertest.NewSigningKey(t)
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal("could not encode the signing key")
	}
	keyPEM := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	for _, row := range []struct {
		status, exit int
	}{
		{http.StatusOK, 0},
		{http.StatusUnauthorized, 1},
	} {
		t.Run(http.StatusText(row.status), func(t *testing.T) {
			t.Parallel()
			echoed := make(chan bool, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				authorization := r.Header.Get("Authorization")
				echoed <- authorization == "DPoP "+token
				w.WriteHeader(row.status)
				_, _ = io.WriteString(w, authorization)
			}))
			t.Cleanup(server.Close)
			env := environment{
				"DISPATCH_BROKER_TOKEN_FILE":    writeSecretFile(t, "dispatch-token", token+"\n"),
				"DISPATCH_BROKER_DPOP_KEY_FILE": writeSecretFile(t, "dispatch-key.pem", keyPEM),
				"DISPATCH_URL":                  server.URL, "HOME": t.TempDir(),
			}
			run := runCommand(t, binary, env, server.URL+originPath)
			secrets := keySecrets(t, "echo test key", key)
			secrets["echoed access token"] = token
			run.checkSecrets(t, secrets, nil)
			select {
			case sent := <-echoed:
				if !sent {
					t.Fatal("the origin did not receive the authorization fixture")
				}
			default:
				t.Fatal("the command never reached the echo origin")
			}
			run.checkHTTPResult(t, row.status, row.exit)
		})
	}
}

//nolint:paralleltest // the rig's requests send on http.DefaultTransport, whose idle connections another test's httptest.Server.Close closes
func TestTheInstalledCommandTradesThePanesSessionAndPrintsNoSecret(t *testing.T) {
	binary := buildSessionRequest(t)
	counter := &tradeCounter{}
	rig := ciphertest.NewRig(t, counter.option())
	o := newOrigin(t)
	pane := registerPane(t, rig)
	env := pane.environment(t, rig)
	secrets := keySecrets(t, "pane key", pane.key)
	secrets["pane key PEM"] = pane.keyPEM
	secrets["pane registrar"] = pane.registrar
	secrets["rig UI token"] = rig.UIToken
	secrets["rig listener token"] = rig.ListenerToken

	t.Run("with its session", func(t *testing.T) {
		run := runCommand(t, binary, env, "-session", pane.session, o.server.URL+originPath)
		seen := o.taken()
		run.checkSecrets(t, secrets, seen)
		run.checkHTTPResult(t, http.StatusOK, 0)
		o.verifyPresentation(t, rig, seen, wantToken{session: pane.session, person: ciphertest.ExchangePerson, jkt: keyThumbprint(t, pane.key)})
	})

	t.Run("without a session", func(t *testing.T) {
		before := counter.trades.Load()
		run := runCommand(t, binary, env, o.server.URL+originPath)
		seen := o.taken()
		run.checkSecrets(t, secrets, seen)
		if run.code != 5 || run.stdout != "" || run.stderr == "" {
			t.Fatalf("the command exited %d, want 5 and a diagnostic on stderr", run.code)
		}
		if got := counter.trades.Load() - before; got != 1 {
			t.Errorf("the broker received %d refused trade requests, want one", got)
		}
		if len(seen) != 0 {
			t.Errorf("the origin saw %d requests with no token traded, want none", len(seen))
		}
	})
}

func TestTheInstalledCommandDistinguishesConfigurationAndTransportFailure(t *testing.T) {
	t.Parallel()
	binary := buildSessionRequest(t)
	const target = "https://example.test"
	run := runCommand(t, binary, environment{"DISPATCH_BROKER_TOKEN_FILE": "unused"}, target)
	if run.code != 3 || run.stdout != "" || run.stderr == "" {
		t.Errorf("incomplete credential configuration exited %d, want 3 and a diagnostic on stderr", run.code)
	}

	env := environment{
		"DISPATCH_BROKER_TOKEN_FILE":    t.TempDir() + "/absent-token",
		"DISPATCH_BROKER_DPOP_KEY_FILE": t.TempDir() + "/absent-key",
		"DISPATCH_URL":                  target,
	}
	run = runCommand(t, binary, env, target)
	if run.code != 4 || run.stdout != "" || run.stderr == "" {
		t.Errorf("failed request with a configured credential exited %d, want 4 and a diagnostic on stderr", run.code)
	}
}

//nolint:paralleltest // the broker rig uses the shared HTTP client transport.
func TestSessionRequestReportsARevokedDeviceLoginAsARefusal(t *testing.T) {
	binary := buildSessionRequest(t)
	rig := ciphertest.NewRig(t)
	login := newDeviceLogin(t, rig)
	o := newOrigin(t)
	status, _ := rig.UI(t, http.MethodPost, "/v1/launcher-credentials/"+login.credentialID+"/revoke-by-approver", map[string]any{"approver": rig.Operator})
	if status != http.StatusOK {
		t.Fatalf("revoking the fixture login returned HTTP %d, want 200", status)
	}
	env := environment{
		"AGENT_SECRETS_URL": rig.URL, "AGENT_SECRETS_MACHINE_IDENTITY": "device-login",
		"AGENT_SECRETS_DEVICE_LOGIN_FILE": login.path, "HOME": t.TempDir(),
	}
	run := runCommand(t, binary, env, o.server.URL+originPath)
	seen := o.taken()
	if len(seen) != 0 || run.code != 5 || run.stdout != "" || run.stderr == "" {
		t.Errorf("command exited %d and made %d origin requests, want exit 5, a diagnostic on stderr alone and no request", run.code, len(seen))
	}
	run.checkSecrets(t, map[string]string{"access token": login.accessToken, "refresh token": login.refreshToken}, seen)
}

//nolint:paralleltest // the rig's requests send on http.DefaultTransport, whose idle connections another test's httptest.Server.Close closes
func TestTheInstalledCommandSendsTheDispatchTokenFilesAndPrintsNoSecret(t *testing.T) {
	binary := buildSessionRequest(t)
	counter := &tradeCounter{}
	rig := ciphertest.NewRig(t, counter.option())
	o := newOrigin(t)
	const session = "e2e-dispatch-files"
	key := ciphertest.NewSigningKey(t)
	pod := uuid.NewString()
	registerPodSession(t, rig, pod, session, keyThumbprint(t, key))
	subject := rig.MintSubjectToken(t, ciphertest.ExchangeRolesAccount, pod)
	answer := ciphertest.TokenForm(t, rig.URL, key, ciphertest.PodExchangeForm(subject, session))
	if answer.Status != http.StatusOK || answer.AccessToken == "" {
		t.Fatalf("the rig's trade for the token file answered HTTP %d, want 200 and an access token", answer.Status)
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

	beforeCommand := counter.trades.Load()
	if beforeCommand < 1 {
		t.Fatal("UNKNOWN: the rig's token-request counter did not see the setup trade, so it cannot show the command's")
	}
	run := runCommand(t, binary, env, o.server.URL+originPath)
	seen := o.taken()
	rigPosts, originPosts := counter.trades.Load()-beforeCommand, 0
	for _, request := range seen {
		if request.method == http.MethodPost && request.path == "/v1/oauth/token" {
			originPosts++
		}
	}
	if rigPosts != 0 || originPosts != 0 {
		t.Errorf("the command made %d token-endpoint POSTs to the broker and %d to the origin, want none: the token files are read with no trade", rigPosts, originPosts)
	}
	secrets := keySecrets(t, "token file's key", key)
	secrets["token file's key PEM"] = keyPEM
	secrets["token file's token"] = answer.AccessToken
	secrets["rig subject token"] = subject
	secrets["rig UI token"] = rig.UIToken
	secrets["rig listener token"] = rig.ListenerToken
	run.checkSecrets(t, secrets, seen)
	run.checkHTTPResult(t, http.StatusOK, 0)
	if token := o.verifyPresentation(t, rig, seen, wantToken{session: session, person: ciphertest.ExchangePerson, jkt: keyThumbprint(t, key)}); token != answer.AccessToken {
		t.Errorf("the origin was presented the token with SHA-256 %s, want the token file's, SHA-256 %s", tokenHash(token), tokenHash(answer.AccessToken))
	}
}
