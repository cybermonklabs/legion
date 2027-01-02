package main

import (
	"context"
	"crypto/ecdsa"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/cipheraddr"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ciphertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/record"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipherclient"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
)

const (
	requestObjectKind = "the request object (fileSigner.SignRequestObject)"
	perRequestKind    = "the per-request proof (fileSigner.Sign)"
	dpopKind          = "the DPoP proof (cipherclient.NewDPoPTransport over MachineKey's key)"
	connectionKind    = "the NATS connection proof (cipherclient.ConnectionProof)"
)

const roleEnrollment = "enrollment-of-the-role"

func TestARoleKeysProofsAreNotInterchangeable(t *testing.T) {
	t.Parallel()
	rig := ciphertest.NewRig(t)
	ctx := context.Background()

	keyDir := t.TempDir()
	var stdout, stderr strings.Builder
	if code := cmdKeygen([]string{"--out", keyDir}, &stdout, &stderr); code != 0 {
		t.Fatalf("keygen = exit %d, stderr %q", code, stderr.String())
	}
	thumbprint := strings.TrimSpace(stdout.String())
	keyPath := filepath.Join(keyDir, keyFile)
	fileKey, err := loadKey(keyPath, keyFile)
	if err != nil {
		t.Fatal(err)
	}
	session := &fileSigner{key: fileKey, enrollmentID: roleEnrollment}
	pod := map[string]string{cipherclient.IdentityVar: cipherclient.IdentityKubernetes, cipherclient.KeyDirVar: keyDir}
	machineKey, err := cipherclient.MachineKey(func(name string) string { return pod[name] })
	if err != nil {
		t.Fatalf("MachineKey over the role's directory: %v", err)
	}

	subjectFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(subjectFile, []byte(rig.MintSubjectToken(t, ciphertest.ExchangeAccount, uuid.NewString())), 0o600); err != nil {
		t.Fatal(err)
	}
	client, err := cipherclient.New(cipherclient.Config{BrokerURL: cipheraddr.New(rig.URL), Key: machineKey, Subject: cipherclient.NewProjectedToken(subjectFile)})
	if err != nil {
		t.Fatal(err)
	}
	token, err := client.Token(ctx)
	if err != nil {
		t.Fatalf("the role's trade: %v", err)
	}
	const nonce = "nonce-the-server-sent-this-connection"
	const resourceOrigin = "http://dispatch.internal.example"
	resourceURL := resourceOrigin + "/api/v1/projects"

	perRequest := &proof.Verifier{
		Skew: time.Minute,
		Lookup: func(_ context.Context, id string) (proof.Enrollment, bool, error) {
			return proof.Enrollment{Thumbprint: thumbprint}, id == roleEnrollment, nil
		},
		LookupLauncher: func(context.Context, string) (string, bool, error) { return "", false, nil },
		Replay:         func(context.Context, string, time.Time) (bool, error) { return true, nil },
	}
	resource, err := ciphertoken.New(ciphertoken.Options{
		BrokerURL: rig.URL, Account: listenerAccount(rig.ListenerToken), Origins: []string{resourceOrigin},
		Replay: newSpentProofs(), Address: func(*http.Request) string { return "192.0.2.10" },
	})
	if err != nil {
		t.Fatal(err)
	}

	checks := []proofCheck{
		{
			name: "the broker's request-object check (record.VerifyRequestObject)", owns: []string{requestObjectKind},
			method: http.MethodPost, target: rig.URL + "/v1/requests",
			admits: func(_ *testing.T, signed string) error {
				_, err := record.VerifyRequestObject(signed, rig.URL, time.Minute, time.Now())
				return err
			},
		},
		{
			name: "the broker's per-request proof check (proof.Verifier)", owns: []string{perRequestKind},
			method: http.MethodPost, target: rig.URL + "/v1/requests",
			admits: func(_ *testing.T, signed string) error {
				_, err := perRequest.Verify(ctx, signed, http.MethodPost, rig.URL+"/v1/requests", time.Now())
				return err
			},
		},
		{
			name: "the token endpoint's DPoP check (oauth.Provider)", owns: []string{dpopKind},
			method: http.MethodPost, target: rig.URL + cipherclient.TokenPath,
			admits: func(t *testing.T, signed string) error { return tradeWithProof(t, rig, signed) },
		},
		{
			name: "a resource server's check (ciphertoken.Verify)", owns: []string{dpopKind},
			method: http.MethodGet, target: resourceURL, presents: token.AccessToken,
			admits: func(_ *testing.T, signed string) error {
				r := httptest.NewRequest(http.MethodGet, resourceURL, nil)
				r.Header.Set("Authorization", "DPoP "+token.AccessToken)
				r.Header.Set("DPoP", signed)
				_, err := resource.Verify(ctx, r)
				return err
			},
		},
		{
			name: "the NATS auth service's connection check (ciphertoken.VerifyConnectionProof)", owns: []string{connectionKind},
			method: http.MethodGet, target: resourceURL, presents: token.AccessToken,
			admits: func(_ *testing.T, signed string) error {
				return ciphertoken.VerifyConnectionProof(signed, token.AccessToken, nonce, thumbprint, time.Now())
			},
		},
	}
	kinds := []struct {
		name string
		sign func(t *testing.T, check proofCheck) (string, error)
	}{
		{requestObjectKind, func(*testing.T, proofCheck) (string, error) {
			return session.SignRequestObject(cipheraddr.New(rig.URL), []string{"TEST_SECRET"}, "a role asks for its secret", nil, nil)
		}},
		{perRequestKind, func(_ *testing.T, check proofCheck) (string, error) {
			return session.Sign(check.method, check.target)
		}},
		{dpopKind, func(t *testing.T, check proofCheck) (string, error) {
			return dpopProof(t, machineKey, check.method, check.target, check.presents), nil
		}},
		{connectionKind, func(*testing.T, proofCheck) (string, error) {
			return cipherclient.ConnectionProof(machineKey, token.AccessToken, nonce)
		}},
	}

	for _, check := range checks {
		for _, kind := range kinds {
			signed, err := kind.sign(t, check)
			if err != nil {
				t.Fatalf("sign %s for %s: %v", kind.name, check.name, err)
			}
			err = check.admits(t, signed)
			switch own := slices.Contains(check.owns, kind.name); {
			case own && err != nil:
				t.Errorf("%s refused %s, its own kind: %v", check.name, kind.name, err)
			case !own && err == nil:
				var owners []string
				for _, other := range checks {
					if slices.Contains(other.owns, kind.name) {
						owners = append(owners, other.name)
					}
				}
				t.Errorf("%s admitted %s, which only %s may admit", check.name, kind.name, strings.Join(owners, " and "))
			}
		}
	}
}

type proofCheck struct {
	name                     string
	owns                     []string
	method, target, presents string
	admits                   func(t *testing.T, signed string) error
}

func tradeWithProof(t *testing.T, rig *ciphertest.Rig, signed string) error {
	t.Helper()
	form := url.Values{
		"grant_type":         {cipherclient.GrantTypeTokenExchange},
		"client_id":          {oauthwire.ExchangeClientID},
		"subject_token":      {rig.MintSubjectToken(t, ciphertest.ExchangeAccount, uuid.NewString())},
		"subject_token_type": {oauthwire.SubjectTokenTypeKubernetes},
	}
	request, err := http.NewRequest(http.MethodPost, rig.URL+cipherclient.TokenPath, strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("DPoP", signed)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("POST %s: %v", cipherclient.TokenPath, err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("the token endpoint answered %d %s", response.StatusCode, body)
	}
	return nil
}

func dpopProof(t *testing.T, key *ecdsa.PrivateKey, method, target, accessToken string) string {
	t.Helper()
	request, err := http.NewRequest(method, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	if accessToken != "" {
		request.Header.Set("Authorization", "DPoP "+accessToken)
	}
	var sent proofCapture
	response, err := cipherclient.NewDPoPTransport(key, &sent).RoundTrip(request)
	if err != nil {
		t.Fatalf("sign a DPoP proof for %s %s: %v", method, target, err)
	}
	response.Body.Close()
	return sent.request.Header.Get("DPoP")
}

type proofCapture struct{ request *http.Request }

func (c *proofCapture) RoundTrip(r *http.Request) (*http.Response, error) {
	c.request = r
	return &http.Response{StatusCode: http.StatusNoContent, Header: http.Header{}, Body: http.NoBody, Request: r}, nil
}

type listenerAccount string

func (a listenerAccount) Read() (string, error) { return string(a), nil }

type spentProofs struct {
	mu    sync.Mutex
	spent map[string]time.Time
}

func newSpentProofs() *spentProofs { return &spentProofs{spent: map[string]time.Time{}} }

func (s *spentProofs) CheckAndSetDPoPProofUsed(_ context.Context, jti, _, _, _, htu string, exp time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := jti + "\x00" + htu
	if until, ok := s.spent[key]; ok && until.After(time.Now()) {
		return true, nil
	}
	s.spent[key] = exp
	return false, nil
}
