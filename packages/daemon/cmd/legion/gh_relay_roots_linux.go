//go:build !legion_worker

package main

import (
	"crypto/x509"
	"os"
	"path/filepath"
	"strings"
)

func ghRelayPlatformStart() {}

var ghRelaySystemFilesLinux = []string{
	"/etc/ssl/certs/ca-certificates.crt",
	"/etc/pki/tls/certs/ca-bundle.crt",
	"/etc/ssl/ca-bundle.pem",
	"/etc/pki/tls/cacert.pem",
	"/etc/pki/ca-trust/extracted/pem/tls-ca-bundle.pem",
	"/etc/ssl/cert.pem",
}

func ghRelaySystemRoots() *x509.CertPool {
	roots := x509.NewCertPool()
	var bundle string
	for _, path := range ghRelaySystemFilesLinux {
		if data, err := os.ReadFile(path); err == nil {
			roots.AppendCertsFromPEM(data)
			bundle = path
			break
		}
	}
	for _, dir := range []string{"/etc/ssl/certs", "/etc/pki/tls/certs"} {
		files, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, file := range files {
			path := filepath.Join(dir, file.Name())
			if path == bundle {
				continue
			}
			if file.Type()&os.ModeSymlink != 0 {
				if target, err := os.Readlink(path); err == nil && !strings.ContainsRune(target, filepath.Separator) {
					continue
				}
			}
			if data, err := os.ReadFile(path); err == nil {
				roots.AppendCertsFromPEM(data)
			}
		}
	}
	return roots
}
