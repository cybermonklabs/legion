package oauth_test

import (
	"crypto/x509"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testport"
)

// The daemon registers a role's key before the role trades its pod token. The probe must present
// that key, not a fresh one: the broker refuses a trade for the role with any other key.
func TestNatsprobeTradesWithItsRegisteredPodKey(t *testing.T) {
	t.Parallel()
	f := newExchangeFixture(t, func(*oauth.Config) {})
	key, other := newKey(t), newKey(t)
	f.registersBound(t, account, issuePod, roleA, thumbprint(t, key))

	status, answer := f.exchange(t, f.podTrade(t, roleA), other)
	if status != http.StatusBadRequest || answer["error"] != "invalid_grant" {
		t.Fatalf("control: the broker answered %d %v to another key, want 400 invalid_grant", status, answer)
	}
	f.introspectsAs(t, f.exchanged(t, f.podTrade(t, roleA), key), roleA, person, project)

	dir := t.TempDir()
	encoded, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	keyFile := filepath.Join(dir, cipherclient.RoleKeyFile)
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: encoded}), 0600); err != nil {
		t.Fatal(err)
	}
	tokenFile := filepath.Join(dir, "token")
	if err := os.WriteFile(tokenFile, []byte(f.podToken(t, issuePod, nil)), 0600); err != nil {
		t.Fatal(err)
	}

	type response struct {
		status int
		body   string
	}
	answered := make(chan response, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != cipherclient.TokenPath {
			http.NotFound(w, r)
			return
		}
		recorder := httptest.NewRecorder()
		f.provider.Token(recorder, r, oauth.TokenHooks{})
		result := recorder.Result()
		defer result.Body.Close()
		body, _ := io.ReadAll(result.Body)
		for k, v := range result.Header {
			w.Header()[k] = v
		}
		answered <- response{status: result.StatusCode, body: string(body)}
		w.WriteHeader(result.StatusCode)
		_, _ = w.Write(body)
	}))
	t.Cleanup(server.Close)
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "natsprobe", Target: "../../../cmd/natsprobe"})
	// No NATS server listens, so after a successful trade the probe fails only at the connect.
	cmd := exec.CommandContext(t.Context(), binary, "--servers", "nats://"+testport.Refused(t), "--publish", "test.subject")
	cmd.Env = []string{
		cipherclient.IdentityVar + "=" + cipherclient.IdentityKubernetes,
		cipherclient.MachineTokenFileVar + "=" + tokenFile,
		cipherclient.KeyDirVar + "=" + dir,
		cipherclient.SessionVar + "=" + roleA,
		cipherclient.BrokerURLVar + "=" + server.URL,
	}
	output, err := cmd.CombinedOutput()
	select {
	case got := <-answered:
		if got.status != http.StatusOK {
			t.Fatalf("natsprobe's pod trade: broker answered HTTP %d %s; want 200 (probe: %s)", got.status, strings.TrimSpace(got.body), output)
		}
	default:
		t.Fatalf("natsprobe made no trade to the broker: %s", output)
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 || !strings.Contains(string(output), "natsprobe: connect:") {
		t.Fatalf("natsprobe after the trade: %v %s; want exit 1 at the connect to a hub that is not listening", err, output)
	}
}
