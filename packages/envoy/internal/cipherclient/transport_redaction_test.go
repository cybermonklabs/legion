package cipherclient

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"testing"
)

func TestSignedTransportsWithholdBaseErrorText(t *testing.T) {
	t.Parallel()
	const target = "https://example.test"
	const fixtureToken = "fixture-0"
	for _, row := range []struct {
		name      string
		transport func(*testing.T, http.RoundTripper) http.RoundTripper
	}{
		{"DPoP", func(t *testing.T, base http.RoundTripper) http.RoundTripper {
			return NewDPoPTransport(testKey(t), base)
		}},
		{"session", func(t *testing.T, base http.RoundTripper) http.RoundTripper {
			broker := newStubBroker(t, credentialAnswer)
			credential := credentialFixture(t, SessionCredentialConfig{Origin: target, Getenv: func(name string) string {
				if name == "AGENT_SECRETS_URL" {
					return broker.URL()
				}
				return ""
			}})
			return credential.Transport(base)
		}},
		{"Dispatch file pair", func(t *testing.T, base http.RoundTripper) http.RoundTripper {
			dir := t.TempDir()
			files := TokenFiles{TokenFile: filepath.Join(dir, "token"), KeyFile: filepath.Join(dir, "key.pem"), URL: target}
			credentialFileWrite(t, files.TokenFile, []byte(fixtureToken))
			credentialFileWrite(t, files.KeyFile, credentialPEM(t, testKey(t)))
			return NewTokenFilesTransport(files, base)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			for _, want := range []error{errors.New("fixture network failure"), context.Canceled, context.DeadlineExceeded} {
				var proof string
				base := roundTripFunc(func(r *http.Request) (*http.Response, error) {
					auth := r.Header.Get("Authorization")
					proof = r.Header.Get("DPoP")
					if auth != "DPoP "+fixtureToken || proof == "" {
						t.Error("the base transport did not receive the authorization and proof")
					}
					return nil, fmt.Errorf("base transport saw %s and %s: %w", auth, proof, want)
				})
				request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)
				if err != nil {
					t.Fatal("could not create the fixture request")
				}
				if row.name == "DPoP" {
					request.Header.Set("Authorization", "DPoP "+fixtureToken)
				}
				resp, err := row.transport(t, base).RoundTrip(request)
				if resp != nil || err == nil || proof == "" {
					t.Fatal("the signed request did not reach and fail at the base transport")
				}
				rejectBrokerMarker(t, err, fixtureToken)
				rejectBrokerMarker(t, err, proof)
				if !errors.Is(err, want) {
					t.Error("errors.Is no longer identifies the base error")
				}
			}
		})
	}
}
