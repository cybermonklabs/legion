package daemon

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// Boot takes `git_ca_file` only as what git reads it as, a bundle of certificates: one or more PEM
// CERTIFICATE blocks that parse, kept as written, up to the transport's bound, the
// shimwire.MaxFrameBytes a launcher reads in one frame. A bundle of many certificates past 64 KiB
// is taken whole, and so is one of exactly that bound. A file of anything else, one a byte past the
// bound, and one that is not there each refuse the boot, naming the key and the file.
func TestTheGitOriginsBundleIsABundleOfCertificates(t *testing.T) {
	t.Parallel()
	certificate := func() []byte {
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
	one, two := certificate(), certificate()
	// many is a bundle of distinct certificates, one more each time, until it passes 64 KiB.
	var many []byte
	for len(many) <= 64<<10 {
		many = append(many, certificate()...)
	}
	// padded is one certificate with newlines after it to size bytes, text outside its block.
	padded := func(size int) []byte {
		return slices.Concat(one, bytes.Repeat([]byte("\n"), size-len(one)))
	}
	dir := t.TempDir()
	write := func(name string, content []byte) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	for _, tc := range []struct {
		name    string
		path    string
		refused string
	}{
		{name: "one certificate", path: write("one.pem", one)},
		{name: "a chain with a comment line", path: write("chain.pem", append(append([]byte("# the deployment's authority\n"), one...), two...))},
		{name: "a private key", path: write("key.pem", pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte{1, 2, 3}})), refused: "it must hold certificates alone"},
		{name: "no PEM at all", path: write("empty.pem", []byte("not a certificate\n")), refused: "holds no PEM certificate"},
		{name: "a certificate that does not parse", path: write("bad.pem", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte{1, 2, 3}})), refused: "does not parse"},
		{name: "many certificates past 64 KiB", path: write("many.pem", many)},
		{name: "at the bound", path: write("bound.pem", padded(shimwire.MaxFrameBytes))},
		{name: "a byte past the bound", path: write("big.pem", padded(shimwire.MaxFrameBytes+1)),
			refused: fmt.Sprintf("holds more than %d bytes, the most a launcher reads in one frame", shimwire.MaxFrameBytes)},
		{name: "a file that is not there", path: filepath.Join(dir, "gone.pem"), refused: "could not be read"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := readGitOriginCA(tc.path)
			if tc.refused != "" {
				if err == nil || !strings.HasPrefix(err.Error(), "git_ca_file "+tc.path+" ") || !strings.Contains(err.Error(), tc.refused) {
					t.Fatalf("readGitOriginCA(%s) = %v, want a refusal naming git_ca_file and the file, saying %q", tc.name, err, tc.refused)
				}
				return
			}
			want, readErr := os.ReadFile(tc.path)
			if err != nil || readErr != nil || got != string(want) {
				t.Fatalf("readGitOriginCA(%s) = %d bytes, %v; want the file's %d bytes verbatim", tc.name, len(got), err, len(want))
			}
		})
	}
}
