package main

import (
	"crypto/x509"

	"github.com/sjawhar/legion/daemon/internal/systemroots"
)

// Linux's roots are loaded from explicit system paths, so no process setting needs changing.
func ghRelayPlatformStart() {}

func ghRelaySystemRoots() *x509.CertPool {
	roots := x509.NewCertPool()
	for _, data := range systemroots.PEM(systemroots.Files, systemroots.Dirs) {
		roots.AppendCertsFromPEM(data)
	}
	return roots
}
