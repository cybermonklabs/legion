package main

import (
	"crypto/x509"
	"os"
	"path/filepath"
)

// Linux's roots are loaded from explicit system paths, so no process setting needs changing.
func ghRelayPlatformStart() error { return nil }

// These are crypto/x509's Linux system locations, read explicitly rather than through
// SystemCertPool, whose SSL_CERT_FILE and SSL_CERT_DIR belong to legion's caller, not gh.
var ghRelaySystemFilesLinux = []string{
	"/etc/ssl/certs/ca-certificates.crt",
	"/etc/pki/tls/certs/ca-bundle.crt",
	"/etc/ssl/ca-bundle.pem",
	"/etc/pki/tls/cacert.pem",
	"/etc/pki/ca-trust/extracted/pem/tls-ca-bundle.pem",
	"/etc/ssl/cert.pem",
}

func ghRelaySystemRoots() (*x509.CertPool, error) {
	roots := x509.NewCertPool()
	for _, path := range ghRelaySystemFilesLinux {
		if data, err := os.ReadFile(path); err == nil {
			roots.AppendCertsFromPEM(data)
			break
		}
	}
	for _, dir := range []string{"/etc/ssl/certs", "/etc/pki/tls/certs"} {
		files, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, file := range files {
			if data, err := os.ReadFile(filepath.Join(dir, file.Name())); err == nil {
				roots.AppendCertsFromPEM(data)
			}
		}
	}
	return roots, nil
}
