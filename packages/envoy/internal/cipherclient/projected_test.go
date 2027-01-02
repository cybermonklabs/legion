package cipherclient

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

func TestProjectedServiceAccountTokenIsTradedAndRenewed(t *testing.T) {
	t.Parallel()
	const (
		firstProjected  = "projected.token.the.kubelet.wrote"
		secondProjected = "projected.token.the.kubelet.rewrote"
		lifetime        = 3600
	)
	path := filepath.Join(t.TempDir(), "token")
	writeProjected(t, path, firstProjected)

	broker := newStubBroker(t, func(n int, _ url.Values) (int, map[string]any) {
		return 200, map[string]any{
			"access_token":          []string{"dispatch-token-1", "dispatch-token-2"}[min(n, 1)],
			"issued_token_type":     "urn:ietf:params:oauth:token-type:access_token",
			"token_type":            "DPoP",
			"expires_in":            lifetime,
			"credential_id":         "cred-pod-1",
			"credential_expires_at": "2099-01-01T00:00:00Z",
		}
	})

	landed := time.Date(2026, 11, 22, 4, 0, 0, 0, time.UTC)
	waits := make(chan time.Duration, 4)
	client, err := New(Config{
		BrokerURL: broker.Address(),
		Key:       testKey(t),
		Subject:   NewProjectedToken(path),
		Session:   "example-worker-session",
		HTTP:      &http.Client{Transport: ownTransport(t)},
		Now:       func() time.Time { return landed },
		Random:    func() float64 { return 1 },
		After: func(d time.Duration) <-chan time.Time {
			waits <- d
			released := make(chan time.Time, 1)
			released <- time.Now()
			return released
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	var held []*Token
	runErr := client.Run(ctx, func(context.Context, *Token) error {
		held = append(held, mustToken(t, client, ctx))
		switch len(held) {
		case 1:
			writeProjected(t, path, secondProjected)
		case 2:
			stop()
		}
		return nil
	})
	if runErr != nil {
		t.Fatalf("Run: %v, want it to end with the context and nothing else", runErr)
	}

	if len(held) != 2 {
		t.Fatalf("the client held %d tokens, want the first and one renewal of it", len(held))
	}
	for i, want := range []string{"dispatch-token-1", "dispatch-token-2"} {
		if held[i].AccessToken != want {
			t.Errorf("the token in hand after trade %d is %q, want %q: a renewal replaces the token with nothing restarted", i+1, held[i].AccessToken, want)
		}
		if held[i].CredentialID != "cred-pod-1" {
			t.Errorf("trade %d's credential is %q, want the launcher credential the exchange minted", i+1, held[i].CredentialID)
		}
	}

	requests := broker.Requests()
	if len(requests) != 2 {
		t.Fatalf("the broker saw %d trades, want two: the first and its renewal", len(requests))
	}
	for i, want := range []string{firstProjected, secondProjected} {
		if got := requests[i].Form.Get("subject_token"); got != want {
			t.Errorf("trade %d carried the subject token %q, want %q: every trade reads the file again", i+1, got, want)
		}
	}
	if requests[0].Form.Get("session") != "example-worker-session" {
		t.Errorf("the trade named the session %q, want the one the client was configured with", requests[0].Form.Get("session"))
	}
	if requests[0].Proof == requests[1].Proof {
		t.Error("the renewal sent the first trade's proof again; each trade signs a proof of its own")
	}
	for _, request := range requests {
		if request.Form.Get("refresh_token") != "" {
			t.Error("a trade carried a refresh token: this grant issues none, so a renewal is a fresh subject token traded again")
		}
	}
	select {
	case wait := <-waits:
		if want := lifetime * time.Second / 2; wait != want {
			t.Errorf("the client waited %s before renewing, want %s: half the token's life", wait, want)
		}
	default:
		t.Fatal("the client renewed with no wait: Run never called After")
	}
}

func mustToken(t *testing.T, client *Client, ctx context.Context) *Token {
	t.Helper()
	token, err := client.Token(ctx)
	if err != nil {
		t.Fatalf("Token: %v", err)
	}
	return token
}

func writeProjected(t *testing.T, path, token string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(token+"\n"), 0o600); err != nil {
		t.Fatalf("write the projected token: %v", err)
	}
}

func TestProjectedTokenThatCannotBeReadReachesTheBrokerNever(t *testing.T) {
	t.Parallel()
	broker := newStubBroker(t, func(int, url.Values) (int, map[string]any) {
		return 200, map[string]any{"access_token": "never", "token_type": "DPoP", "expires_in": 60}
	})
	client, err := New(Config{
		BrokerURL: broker.Address(),
		Key:       testKey(t),
		Subject:   NewProjectedToken(filepath.Join(t.TempDir(), "absent")),
		HTTP:      &http.Client{Transport: ownTransport(t)},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := client.Token(context.Background()); err == nil {
		t.Fatal("Token answered a token for a pod whose projected token could not be read")
	}
	if len(broker.Requests()) != 0 {
		t.Error("the client posted a trade with no subject token at all")
	}
}

// kubernetesTypeSent is the assertion a pod's trade has always met: the trade names the Kubernetes
// service-account type as its subject_token_type.
func kubernetesTypeSent(sent string) error {
	if sent != oauthwire.SubjectTokenTypeKubernetes {
		return fmt.Errorf("the trade's subject_token_type is %q, not the Kubernetes type %q", sent, oauthwire.SubjectTokenTypeKubernetes)
	}
	return nil
}

func TestEachTokenFileMachineIdentitySendsItsOwnTokenType(t *testing.T) {
	t.Parallel()
	sent := map[string]string{}
	for _, row := range []struct{ kind, tokenType, describe string }{
		{IdentityKubernetes, oauthwire.SubjectTokenTypeKubernetes, "the projected service-account token " + MachineTokenFileVar + " names"},
		{IdentityOIDC, oauthwire.SubjectTokenTypeJWT, "the OIDC token " + MachineTokenFileVar + " names"},
	} {
		path := filepath.Join(t.TempDir(), "token")
		writeProjected(t, path, "first."+row.kind+".token")
		source, err := MachineIdentity(getenvOf(map[string]string{IdentityVar: row.kind, MachineTokenFileVar: path}))
		if err != nil {
			t.Fatalf("MachineIdentity for %s: %v", row.kind, err)
		}
		if got := source.Describe(); got != row.describe {
			t.Errorf("%s: Describe = %q, want %q", row.kind, got, row.describe)
		}
		broker := newStubBroker(t, func(int, url.Values) (int, map[string]any) {
			return 200, map[string]any{"access_token": "broker-token-not-a-secret", "token_type": "DPoP", "expires_in": 600}
		})
		now := time.Date(2026, 12, 31, 4, 0, 0, 0, time.UTC)
		client, err := New(Config{
			BrokerURL: broker.Address(), Key: testKey(t), Subject: source,
			HTTP: &http.Client{Transport: ownTransport(t)}, Now: func() time.Time { return now },
		})
		if err != nil {
			t.Fatalf("New for %s: %v", row.kind, err)
		}
		mustToken(t, client, context.Background())
		writeProjected(t, path, "second."+row.kind+".token")
		now = now.Add(time.Hour) // past the first token's 600 seconds, so the client trades again
		mustToken(t, client, context.Background())
		requests := broker.Requests()
		if len(requests) != 2 {
			t.Fatalf("%s: the broker saw %d trades, want two", row.kind, len(requests))
		}
		for i, want := range []string{"first." + row.kind + ".token", "second." + row.kind + ".token"} {
			if got := requests[i].Form.Get("subject_token"); got != want {
				t.Errorf("%s: trade %d sent the subject token %q, want %q, the file's token at that trade", row.kind, i, got, want)
			}
			if got := requests[i].Form.Get("subject_token_type"); got != row.tokenType {
				t.Errorf("%s: trade %d sent the subject_token_type %q, want %q", row.kind, i, got, row.tokenType)
			}
		}
		sent[row.kind] = requests[0].Form.Get("subject_token_type")
	}
	if err := kubernetesTypeSent(sent[IdentityKubernetes]); err != nil {
		t.Errorf("the kubernetes kind: %v", err)
	}
	// The control: the same assertion fails for the oidc kind, so it can tell the two types apart.
	if err := kubernetesTypeSent(sent[IdentityOIDC]); err == nil {
		t.Errorf("the oidc kind sent %q, which the Kubernetes-type assertion took", sent[IdentityOIDC])
	}
}

func TestAnOIDCMachineIdentityFileThatIsMissingOrEmptyIsRefusedByItsSetting(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	empty := filepath.Join(dir, "empty-"+printedSecret)
	if err := os.WriteFile(empty, []byte("  \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct{ name, path, want string }{
		{"a missing file", filepath.Join(dir, printedSecret), "read the OIDC token " + MachineTokenFileVar + " names: "},
		{"an empty file", empty, "the OIDC token " + MachineTokenFileVar + " names is empty"},
	} {
		source, err := MachineIdentity(getenvOf(map[string]string{IdentityVar: IdentityOIDC, MachineTokenFileVar: row.path}))
		if err != nil {
			t.Fatalf("%s: MachineIdentity: %v", row.name, err)
		}
		token, tokenType, err := source.Token(context.Background())
		if err == nil || token != "" || tokenType != "" {
			t.Fatalf("%s: Token = %q, %q, %v; want a refusal and no token", row.name, token, tokenType, err)
		}
		if !strings.HasPrefix(err.Error(), row.want) {
			t.Errorf("%s: Token's error = %q, want it to start %q", row.name, err, row.want)
		}
		if strings.Contains(err.Error(), "service-account") {
			t.Errorf("%s: Token's error = %q, which calls an OIDC token a service-account token", row.name, err)
		}
		holdsNoSecret(t, row.name+": Token's error", err.Error())
	}
}
