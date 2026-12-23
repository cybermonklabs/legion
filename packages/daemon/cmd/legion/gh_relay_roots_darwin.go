//go:build !legion_worker

package main

import (
	"crypto/x509"
	"os"
	"strings"
)

// ghRelayPlatformStart runs before command work can start a TLS handshake or a relay goroutine.
// Go 1.27 otherwise lets caller root variables replace the platform verifier. Setenv updates
// Go's live GODEBUG settings; the last comma entry wins. Keep the root variables themselves,
// since ghChildEnviron may allow the airlock's explicitly named bundle.
func ghRelayPlatformStart() {
	const key = "x509sslcertoverrideplatform"
	debug := os.Getenv("GODEBUG")
	effective := ""
	for entry := range strings.SplitSeq(debug, ",") {
		if name, value, ok := strings.Cut(entry, "="); ok && name == key {
			effective = value
		}
	}
	if effective == "0" {
		return
	}
	_ = os.Setenv("GODEBUG", debug+","+key+"=0")
}

// With the override disabled at command start, a nil RootCAs uses macOS's platform verifier.
func ghRelaySystemRoots() *x509.CertPool { return nil }
