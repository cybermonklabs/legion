package systemroots_test

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/systemroots"
)

// TestPEMReadsTheStoreAsCryptoX509Does: the first file that can be read, then each file of each
// directory but that one, skipping a link to a file of its own directory, which crypto/x509 skips
// so an aliased certificate is read once; a link that leaves its directory is read.
func TestPEMReadsTheStoreAsCryptoX509Does(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "certs")
	other := filepath.Join(root, "other")
	for _, d := range []string{dir, other} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write := func(path, content string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	bundle := filepath.Join(dir, "bundle.crt")
	write(bundle, "bundle")
	write(filepath.Join(dir, "a.pem"), "a")
	write(filepath.Join(other, "b.pem"), "b")
	if err := os.Symlink("a.pem", filepath.Join(dir, "alias.0")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(other, "b.pem"), filepath.Join(dir, "outside.0")); err != nil {
		t.Fatal(err)
	}

	var read []string
	for _, data := range systemroots.PEM([]string{filepath.Join(root, "missing.crt"), bundle, filepath.Join(dir, "a.pem")}, []string{dir, filepath.Join(root, "absent")}) {
		read = append(read, string(data))
	}
	if want := []string{"bundle", "a", "b"}; !slices.Equal(read, want) {
		t.Errorf("PEM read %q; want %q: the first readable file, then the directory without that file or the alias", read, want)
	}
}
