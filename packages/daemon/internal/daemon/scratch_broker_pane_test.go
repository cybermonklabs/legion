package daemon

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/cipherclient"

	"github.com/sjawhar/legion/daemon/internal/cipher"
)

// The package's broker serves a tmux pane's own identity as the secrets broker does: the tmux
// runtime's client registers the pane's session and key under the box's machine identity, as a
// daemon on dispatch_token_broker reaches the broker (withDaemonIdentity), and the pane then trades
// under the pane-session subject token type, naming the machine the registration answered, its
// session and a DPoP proof of its key. Only that key's trade is admitted, for a token of the
// session alone, never of legion-status, and the release ends the registration.
func TestTheScratchBrokerServesATmuxPanesRegistrationAndItsTrade(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	broker := sharedScratchBroker()
	environ := broker.withDaemonIdentity(nil)
	identity, err := cipherclient.MachineIdentity(func(name string) string {
		value, _ := envValue(environ, name)
		return value
	})
	if err != nil || identity == nil {
		t.Fatalf("the machine identity of the package's broker = %v, %v; want one", identity, err)
	}
	client := &cipher.Client{URL: broker.url, HTTP: cipherclient.HTTPClient(), Machine: identity, Log: quietLogger()}

	keyPEM, thumb, err := cipher.NewPaneKey()
	if err != nil {
		t.Fatal(err)
	}
	block, _ := pem.Decode(keyPEM)
	if block == nil {
		t.Fatal("the pane's key is no PEM")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		t.Fatalf("read the pane's key: %v", err)
	}
	paneKey, ok := parsed.(*ecdsa.PrivateKey)
	if !ok {
		t.Fatalf("the pane's key is a %T, want an ECDSA key", parsed)
	}
	otherKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	session, generation := uuid.Must(uuid.NewV7()).String(), int64(3)
	row, err := client.RegisterPaneSession(ctx, session, thumb, generation)
	if err != nil {
		t.Fatalf("register the pane's session %s: %v", session, err)
	}

	// trade is the pane's trade at the broker, proved with key: the status, and the token or the
	// error the broker answered.
	trade := func(key *ecdsa.PrivateKey) (int, string, string) {
		t.Helper()
		form := url.Values{
			"grant_type":         {cipherclient.GrantTypeTokenExchange},
			"subject_token":      {row.Machine},
			"subject_token_type": {"urn:envoy:params:oauth:token-type:pane-session"},
			"session":            {session},
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, broker.url+cipherclient.TokenPath, strings.NewReader(form.Encode()))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		response, err := (&http.Client{Transport: cipherclient.NewDPoPTransport(key, http.DefaultTransport)}).Do(request)
		if err != nil {
			t.Fatalf("trade as the pane: %v", err)
		}
		defer response.Body.Close()
		var answer struct {
			AccessToken string `json:"access_token"`
			Error       string `json:"error"`
		}
		if err := json.NewDecoder(response.Body).Decode(&answer); err != nil {
			t.Fatalf("read the pane's trade answer (%d): %v", response.StatusCode, err)
		}
		return response.StatusCode, answer.AccessToken, answer.Error
	}

	status, token, refusal := trade(paneKey)
	if status != http.StatusOK || token == "" {
		t.Fatalf("the trade proved with the registered key answered %d %q, want 200 and a token", status, refusal)
	}
	minted := broker.answer(token)
	if !minted.Active || minted.Session != session || minted.Thumbprint != thumb || strings.Contains(minted.Scope, "legion-status") {
		t.Fatalf("the pane's token reads back as %+v, want a live token of %s bound to %s without legion-status", minted, session, thumb)
	}

	if status, _, refusal := trade(otherKey); status != http.StatusBadRequest || refusal != "invalid_grant" {
		t.Fatalf("the trade proved with another key answered %d %q, want 400 invalid_grant", status, refusal)
	}

	if err := client.ReleasePaneSession(ctx, session, generation); err != nil {
		t.Fatalf("release the pane's session %s: %v", session, err)
	}
	if status, _, refusal := trade(paneKey); status != http.StatusBadRequest || refusal != "invalid_grant" {
		t.Fatalf("the trade after the release answered %d %q, want 400 invalid_grant", status, refusal)
	}
}
