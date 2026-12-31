package cipherclient

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/redact"
)

func TestADPoPTransportSaysItSignedNoProof(t *testing.T) {
	t.Parallel()
	key, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sent := 0
	transport := NewDPoPTransport(key, sessionTradeRoundTripper(func(*http.Request) (*http.Response, error) {
		sent++
		return nil, errors.New("the base transport was called")
	}))
	request, err := http.NewRequest(http.MethodGet, "https://origin.example/resource", nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = transport.RoundTrip(request)
	if err == nil || sent != 0 || strings.Contains(err.Error(), redact.ClassRequestFailed) {
		t.Fatalf("a proof by a P-384 key: %v after %d sends, want a signing error and no send", err, sent)
	}
}
