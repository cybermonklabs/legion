package daemon

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"maps"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// originCertificate is a self-signed CA certificate of the test's own, PEM-encoded.
func originCertificate(t *testing.T) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "git origin authority"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

// A bundle is refused for a PEM block that does not decode wherever it stands: before its first
// certificate, between two, or after its last, as git's TLS library refuses to read such a bundle.
// pem.Decode passes over a block that does not decode to the next one that does, so each block of
// the bundle, and not the rest after its last certificate alone, is what must decode. Each
// malformed block is one of three: a body that is no base64, a block with no END line, and an END
// line of another type. The same bundle without the malformed block, comments before, between and
// after its certificates, is taken whole, as written.
func TestAMalformedPEMBlockAnywhereInTheGitOriginsBundleIsRefused(t *testing.T) {
	t.Parallel()
	one, two := originCertificate(t), originCertificate(t)
	// body is the first base64 line of one's body, a line a real certificate holds.
	body := strings.Split(string(one), "\n")[1]
	malformed := map[string]string{
		"a body that is no base64":    "-----BEGIN CERTIFICATE-----\n!!! not base64 !!!\n-----END CERTIFICATE-----\n",
		"a block with no END line":    "-----BEGIN CERTIFICATE-----\n" + body + "\n",
		"an END line of another type": "-----BEGIN CERTIFICATE-----\n" + body + "\n-----END PRIVATE KEY-----\n",
	}
	dir := t.TempDir()
	write := func(name string, content []byte) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	// bundle is one and two with comment lines before, between and after them, and block, where it
	// is not "", at the place named.
	bundle := func(place, block string) []byte {
		parts := [][]byte{[]byte("# the deployment's authority\n"), one, []byte("# its second certificate\n"), two, []byte("# end of bundle\n")}
		switch place {
		case "before its first certificate":
			parts = slices.Insert(parts, 1, []byte(block))
		case "between two certificates":
			parts = slices.Insert(parts, 3, []byte(block))
		case "after its last certificate":
			parts = slices.Insert(parts, 4, []byte(block))
		}
		return slices.Concat(parts...)
	}

	chain := write("chain.pem", bundle("", ""))
	t.Run("a chain with comments around its certificates", func(t *testing.T) {
		t.Parallel()
		got, err := readGitOriginCA(chain)
		want, readErr := os.ReadFile(chain)
		if err != nil || readErr != nil || got != string(want) {
			t.Fatalf("readGitOriginCA = %d bytes, %v; want the file's %d bytes verbatim", len(got), err, len(want))
		}
	})
	for i, place := range []string{"before its first certificate", "between two certificates", "after its last certificate"} {
		for j, shape := range slices.Sorted(maps.Keys(malformed)) {
			path := write("malformed-"+strconv.Itoa(i)+"-"+strconv.Itoa(j)+".pem", bundle(place, malformed[shape]))
			t.Run(shape+" "+place, func(t *testing.T) {
				t.Parallel()
				got, err := readGitOriginCA(path)
				if err == nil || !strings.HasPrefix(err.Error(), "git_ca_file "+path+" ") || !strings.Contains(err.Error(), "which does not decode") {
					t.Fatalf("readGitOriginCA = %d bytes, %v; want a refusal naming git_ca_file and the file, saying a PEM block does not decode", len(got), err)
				}
			})
		}
	}
}
