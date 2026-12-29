package cipherclient

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/cipheraddr"
)

func TestNewRefusesOnlyASpellingOfLocalhostThatGoSendsToAProxy(t *testing.T) {
	t.Parallel()
	for address, refused := range map[string]bool{
		"http://LOCALHOST:8443":        true,
		" HTTP://Localhost:8443/ ":     true,
		"http://localhost.:8443":       true,
		"http://localhost:8443":        false,
		"http://127.0.0.1:8443":        false,
		"http://[::1]:8443":            false,
		"https://LOCALHOST:8443":       false,
		"http://broker.example.test":   false,
		"http://localhost.example.com": false,
	} {
		_, err := New(Config{BrokerURL: cipheraddr.New(address), Key: testKey(t), Subject: NewMetadataIdentity("example-audience")})
		if (err != nil) != refused || (refused && !strings.Contains(err.Error(), "HTTP_PROXY")) {
			t.Errorf("New for a broker at %q = %v, want a refusal: %t", address, err, refused)
		}
	}
}
