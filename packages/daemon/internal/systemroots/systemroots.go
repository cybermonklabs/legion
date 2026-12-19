// Package systemroots reads the system trust store as crypto/x509 reads it on Linux, from its
// fixed locations rather than through x509.SystemCertPool, because SystemCertPool honours
// SSL_CERT_FILE and SSL_CERT_DIR: the gh relay's environment is legion's caller's, and the airlock
// capture runs as agent-secrets' child, whose SSL_CERT_FILE names the very bundle it sorts.
package systemroots

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Files and Dirs are crypto/x509's Linux locations of the system store.
var (
	Files = []string{
		"/etc/ssl/certs/ca-certificates.crt",
		"/etc/pki/tls/certs/ca-bundle.crt",
		"/etc/ssl/ca-bundle.pem",
		"/etc/pki/tls/cacert.pem",
		"/etc/pki/ca-trust/extracted/pem/tls-ca-bundle.pem",
		"/etc/ssl/cert.pem",
	}
	Dirs = []string{"/etc/ssl/certs", "/etc/pki/tls/certs"}
)

// PEM is the content of each file of the store, in the order crypto/x509 reads them on Linux: the
// first of files that can be read, then every file of dirs but that one, skipping an alias link
// to a file of its own directory.
func PEM(files, dirs []string) [][]byte {
	var found [][]byte
	var bundle string
	for _, path := range files {
		if data, err := os.ReadFile(path); err == nil {
			found, bundle = append(found, data), path
			break
		}
	}
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			path := filepath.Join(dir, entry.Name())
			if path == bundle {
				continue
			}
			if entry.Type()&fs.ModeSymlink != 0 {
				if target, err := os.Readlink(path); err == nil && !strings.ContainsRune(target, filepath.Separator) {
					continue
				}
			}
			if data, err := os.ReadFile(path); err == nil {
				found = append(found, data)
			}
		}
	}
	return found
}
