package ghairlock

import (
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
)

// captured is the file `legion gh-airlock capture` writes for the keeper, which reads it back
// (readCaptured): the keeper owns both ends.
type captured struct {
	Placeholder string `json:"placeholder"`
	ProxyURL    string `json:"proxy_url"`
	GrantID     string `json:"grant_id"`
	// ExpiresAt is the grant's end in RFC 3339, "" for a grant that lasts until its session ends.
	ExpiresAt string `json:"expires_at"`
	CAPEM     string `json:"ca_pem"`
}

// The variables agent-secrets names a released grant's id and end in, for its child.
const (
	grantIDVar      = "CIPHER_GRANT_ID"
	grantExpiresVar = "CIPHER_GRANT_EXPIRES_AT"
)

// expiresFile is the file agent-secrets writes beside the trust bundle it makes for a grant,
// holding the grant's end as grantExpiresVar does; it writes the bundle only for a command whose
// own trust does not reach the proxy.
const expiresFile = "expires"

// systemRootFiles and systemRootDirs are crypto/x509's Linux locations of the system store, the
// roots the relay already trusts (cmd/legion's ghRelaySystemRoots). They are read here rather than
// through x509.SystemCertPool because the capture runs as agent-secrets' child, whose
// SSL_CERT_FILE names the very bundle being sorted.
var (
	systemRootFiles = []string{
		"/etc/ssl/certs/ca-certificates.crt",
		"/etc/pki/tls/certs/ca-bundle.crt",
		"/etc/ssl/ca-bundle.pem",
		"/etc/pki/tls/cacert.pem",
		"/etc/pki/ca-trust/extracted/pem/tls-ca-bundle.pem",
		"/etc/ssl/cert.pem",
	}
	systemRootDirs = []string{"/etc/ssl/certs", "/etc/pki/tls/certs"}
)

// Capture is `legion gh-airlock capture`, which the keeper runs as agent-secrets' child: it writes
// to out, mode 0600, the placeholder agent-secrets put in $profile, the airlock proxy URL of
// HTTPS_PROXY (whose user is agent-secrets and whose password is that placeholder), the grant's id
// and end from CIPHER_GRANT_ID and CIPHER_GRANT_EXPIRES_AT, and the certificates of the trust
// bundle agent-secrets wrote that the system store does not hold, which is the proxy's own CA. A
// bundle's grant end must be the one CIPHER_GRANT_EXPIRES_AT names. Anything it cannot vouch for is
// an error that names the variable or the file, never a value it holds, and nothing is written.
func Capture(environ []string, profile, out string) error {
	return capture(environ, profile, out, systemRootFiles, systemRootDirs)
}

func capture(environ []string, profile, out string, rootFiles, rootDirs []string) error {
	placeholder, _ := lookup(environ, profile)
	if profile == "" || placeholder == "" {
		return fmt.Errorf("$%s holds no placeholder: agent-secrets released no airlock name %s", profile, profile)
	}
	proxy, _ := lookup(environ, "HTTPS_PROXY")
	if !cipheraddr.NamesAirlockProxy(proxy) {
		return fmt.Errorf("HTTPS_PROXY is no airlock proxy URL with the user %s", cipheraddr.AirlockProxyUser)
	}
	parsed, _ := url.Parse(proxy) // NamesAirlockProxy took it only once it parsed
	if password, _ := parsed.User.Password(); password != placeholder {
		return fmt.Errorf("HTTPS_PROXY's password is not the placeholder $%s holds, so the proxy would not take the relay's calls of this grant", profile)
	}
	grant, _ := lookup(environ, grantIDVar)
	if grant == "" {
		return fmt.Errorf("%s is unset: agent-secrets named no grant, which the keeper renews by its id", grantIDVar)
	}
	end, ok := lookup(environ, grantExpiresVar)
	if !ok {
		return fmt.Errorf("%s is unset: this agent-secrets names no grant's end, which the keeper renews by", grantExpiresVar)
	}
	if end != "" {
		if _, err := time.Parse(time.RFC3339, end); err != nil {
			return fmt.Errorf("%s %q is no RFC 3339 time", grantExpiresVar, end)
		}
	}
	ca, err := proxyCA(environ, end, rootFiles, rootDirs)
	if err != nil {
		return err
	}
	data, err := json.Marshal(captured{Placeholder: placeholder, ProxyURL: proxy, GrantID: grant, ExpiresAt: end, CAPEM: string(ca)})
	if err != nil {
		return err
	}
	return os.WriteFile(out, data, 0o600)
}

// proxyCA is the certificates of the bundle agent-secrets wrote, which SSL_CERT_FILE names with
// expiresFile beside it, that the system store does not hold; none where SSL_CERT_FILE is the
// command's own, since agent-secrets then judged that trust to reach the proxy already.
func proxyCA(environ []string, end string, rootFiles, rootDirs []string) ([]byte, error) {
	bundle, _ := lookup(environ, "SSL_CERT_FILE")
	if bundle == "" {
		return nil, nil
	}
	written, err := os.ReadFile(filepath.Join(filepath.Dir(bundle), expiresFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the grant's end beside SSL_CERT_FILE: %w", err)
	}
	if !sameEnd(strings.TrimSpace(string(written)), end) {
		return nil, fmt.Errorf("the bundle's expires file says the grant ends %q, and %s says %q", strings.TrimSpace(string(written)), grantExpiresVar, end)
	}
	data, err := os.ReadFile(bundle)
	if err != nil {
		return nil, fmt.Errorf("read the bundle SSL_CERT_FILE names: %w", err)
	}
	held := map[string]bool{}
	for _, der := range systemCertificates(rootFiles, rootDirs) {
		held[string(der)] = true
	}
	var ca []byte
	for _, der := range certificates(data) {
		if !held[string(der)] {
			held[string(der)] = true
			ca = append(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})...)
		}
	}
	return ca, nil
}

// sameEnd reports whether two grant ends, each RFC 3339 or "" for none, are one.
func sameEnd(a, b string) bool {
	if a == "" || b == "" {
		return a == b
	}
	at, errA := time.Parse(time.RFC3339, a)
	bt, errB := time.Parse(time.RFC3339, b)
	return errA == nil && errB == nil && at.Equal(bt)
}

// systemCertificates is the system store as crypto/x509 reads it on Linux: the first of files that
// can be read, then every file of dirs but that one, an alias link to a file of its own directory
// skipped.
func systemCertificates(files, dirs []string) [][]byte {
	var found [][]byte
	var bundle string
	for _, path := range files {
		if data, err := os.ReadFile(path); err == nil {
			found, bundle = certificates(data), path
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
				found = append(found, certificates(data)...)
			}
		}
	}
	return found
}

// certificates is the DER of each CERTIFICATE block of data, in order.
func certificates(data []byte) [][]byte {
	var ders [][]byte
	for {
		block, rest := pem.Decode(data)
		if block == nil {
			return ders
		}
		if block.Type == "CERTIFICATE" {
			ders = append(ders, block.Bytes)
		}
		data = rest
	}
}

// lookup is environ's value of name, the last entry that names it winning as it does for a
// process exec starts, and whether any entry names it.
func lookup(environ []string, name string) (string, bool) {
	for i := len(environ) - 1; i >= 0; i-- {
		if value, ok := strings.CutPrefix(environ[i], name+"="); ok {
			return value, true
		}
	}
	return "", false
}
