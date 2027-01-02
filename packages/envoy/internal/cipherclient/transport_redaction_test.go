package cipherclient

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/envoy/roundtrip"
	"github.com/sjawhar/envoy/tlstimeout"
	"github.com/sjawhar/envoy/tlstimeout/tlstimeouttest"
)

const signedFixtureToken = "fixture-0"

type signedTransport struct {
	name      string
	transport func(t *testing.T, target string, base http.RoundTripper) http.RoundTripper
}

func signedTransports() []signedTransport {
	return []signedTransport{
		{"DPoP", func(t *testing.T, _ string, base http.RoundTripper) http.RoundTripper {
			return NewDPoPTransport(testKey(t), base)
		}},
		{"session", func(t *testing.T, target string, base http.RoundTripper) http.RoundTripper {
			broker := newStubBroker(t, credentialAnswer)
			credential := credentialFixture(t, SessionCredentialConfig{Origin: target, Getenv: func(name string) string {
				if name == "AGENT_SECRETS_URL" {
					return broker.URL()
				}
				return ""
			}})
			return credential.Transport(base)
		}},
		{"Dispatch file pair", func(t *testing.T, target string, base http.RoundTripper) http.RoundTripper {
			dir := t.TempDir()
			files := TokenFiles{TokenFile: filepath.Join(dir, "token"), KeyFile: filepath.Join(dir, "key.pem"), URL: target}
			credentialFileWrite(t, files.TokenFile, []byte(signedFixtureToken))
			credentialFileWrite(t, files.KeyFile, credentialPEM(t, testKey(t)))
			rt, err := NewTokenFilesTransport(files, base)
			if err != nil {
				t.Fatal("the transport refused valid settings")
			}
			return rt
		}},
	}
}

func signedRequest(t *testing.T, row signedTransport, target string) *http.Request {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)
	if err != nil {
		t.Fatal("could not create the fixture request")
	}
	if row.name == "DPoP" {
		request.Header.Set("Authorization", "DPoP "+signedFixtureToken)
	}
	return request
}

func TestSignedTransportsWithholdBaseErrorText(t *testing.T) {
	t.Parallel()
	const target = "https://example.test"
	for _, row := range signedTransports() {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			for _, want := range []error{errors.New("fixture network failure"), context.Canceled, context.DeadlineExceeded} {
				var proof string
				base := roundtrip.Func(func(r *http.Request) (*http.Response, error) {
					auth := r.Header.Get("Authorization")
					proof = r.Header.Get("DPoP")
					if auth != "DPoP "+signedFixtureToken || proof == "" {
						t.Error("the base transport did not receive the authorization and proof")
					}
					return nil, fmt.Errorf("base transport saw %s and %s: %w", auth, proof, want)
				})
				resp, err := row.transport(t, target, base).RoundTrip(signedRequest(t, row, target))
				if resp != nil || err == nil || proof == "" {
					t.Fatal("the signed request did not reach and fail at the base transport")
				}
				rejectBrokerMarker(t, err, signedFixtureToken)
				rejectBrokerMarker(t, err, proof)
				if !errors.Is(err, want) {
					t.Error("errors.Is no longer identifies the base error")
				}
			}
		})
	}
}

func TestSignedTransportsKeepTheTimeoutOfAWithheldError(t *testing.T) {
	t.Parallel()
	for _, row := range signedTransports() {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			target := "https://" + tlstimeouttest.Silent(t)
			handshake := &http.Transport{TLSHandshakeTimeout: 100 * time.Millisecond}
			t.Cleanup(handshake.CloseIdleConnections)
			for _, tc := range []struct {
				name               string
				fail               func(*http.Request) (*http.Response, error)
				timeout, handshake bool
			}{
				{"a TLS handshake timeout", handshake.RoundTrip, true, true},
				{"another failure", func(*http.Request) (*http.Response, error) {
					return nil, errors.New("fixture network failure")
				}, false, false},
			} {
				var proof string
				base := roundtrip.Func(func(r *http.Request) (*http.Response, error) {
					proof = r.Header.Get("DPoP")
					resp, err := tc.fail(r)
					if resp != nil {
						_ = resp.Body.Close()
						return nil, errors.New("the silent peer answered")
					}
					return nil, fmt.Errorf("base transport saw %s and %s: %w", r.Header.Get("Authorization"), proof, err)
				})
				resp, err := row.transport(t, target, base).RoundTrip(signedRequest(t, row, target))
				if resp != nil || err == nil || proof == "" {
					t.Fatalf("%s: the signed request did not reach and fail at the base transport", tc.name)
				}
				rejectBrokerMarker(t, err, signedFixtureToken)
				rejectBrokerMarker(t, err, proof)
				var network net.Error
				if got := errors.As(err, &network) && network.Timeout(); got != tc.timeout {
					t.Errorf("%s: the error reports a net.Error timeout %v, want %v", tc.name, got, tc.timeout)
				}
				if got := tlstimeout.IsTimeout(err); got != tc.handshake {
					t.Errorf("%s: tlstimeout.IsTimeout = %v, want %v", tc.name, got, tc.handshake)
				}
			}
		})
	}
}
