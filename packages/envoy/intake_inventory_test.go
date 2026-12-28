//go:build intake_image

package envoy_test

import (
	"crypto/sha256"
	"flag"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testimage"
)

const receiverEntrypoint = "/usr/local/bin/envoy-intake-receiver"

var (
	intakeImageArchive = flag.String("intake-image-archive", "", "receiver image archive built by the release job")
	intakeImageArch    = flag.String("intake-image-arch", runtime.GOARCH, "architecture the receiver image and its executable must have")
)

func TestIntakeImageInventoryExcludesTheListener(t *testing.T) {
	const listener = "/usr/local/bin/envoy-listener"
	control := testimage.Open(t, testimage.Runfile(t, "INTAKE_CONTROL_ARCHIVE"))
	planted := digestOf(t, control.Path(t, listener))
	if built := digestOf(t, testimage.Runfile(t, "INTAKE_LISTENER")); planted != built {
		t.Fatalf("control image's %s differs from the built listener", listener)
	}
	programs := envoyProgramPaths(t, control)
	if !slices.Contains(programs, receiverEntrypoint) || !slices.Contains(programs, listener) {
		t.Fatalf("inventory did not find both the receiver and the actual planted listener: %v", programs)
	}
	if receiverOnly(programs) {
		t.Fatalf("inventory accepted the image with the actual listener: %v", programs)
	}
	t.Log("actual-listener image control: rejected as expected")
}

func TestIntakeImageInventory(t *testing.T) {
	image := intakeImage(t)
	if programs := envoyProgramPaths(t, image); !receiverOnly(programs) {
		t.Fatalf("unexpected Envoy binaries: %v; want only %s", programs, receiverEntrypoint)
	}
	binary := image.Path(t, receiverEntrypoint)
	entry, err := os.Lstat(binary)
	if err != nil {
		t.Fatal(err)
	}
	if !entry.Mode().IsRegular() || entry.Mode().Perm()&0o111 == 0 {
		t.Fatalf("image entrypoint must be an executable file: %s, mode %s", receiverEntrypoint, entry.Mode())
	}
	testimage.AssertStatic(t, binary, *intakeImageArch)
}

func intakeImage(t *testing.T) *testimage.Image {
	t.Helper()
	archive := *intakeImageArchive
	if archive == "" {
		archive = testimage.Runfile(t, "INTAKE_IMAGE_ARCHIVE")
	}
	image := testimage.Open(t, archive)
	cfg := image.Config
	if !slices.Equal(cfg.Entrypoint, []string{receiverEntrypoint}) || cfg.User != "10001:10001" || cfg.Architecture != *intakeImageArch {
		t.Fatalf("unexpected image entrypoint, user or architecture: %v %q %q", cfg.Entrypoint, cfg.User, cfg.Architecture)
	}
	return image
}

func receiverOnly(programs []string) bool {
	return slices.Equal(programs, []string{receiverEntrypoint})
}

func envoyProgramPaths(t *testing.T, image *testimage.Image) []string {
	t.Helper()
	root := image.Path(t, "/")
	var programs []string
	if err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		base := entry.Name()
		if !entry.IsDir() && ((strings.HasPrefix(base, "envoy-") && len(base) > len("envoy-")) || base == "agent-secrets" || base == "cipher" || base == "dispatch") {
			programs = append(programs, strings.TrimPrefix(path, root))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return programs
}

func digestOf(t *testing.T, path string) [sha256.Size]byte {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	h := sha256.New()
	if _, err := io.Copy(h, file); err != nil {
		t.Fatal(err)
	}
	var digest [sha256.Size]byte
	h.Sum(digest[:0])
	return digest
}

func legionPlanted582() {
	x := 582
	x = x // planted 582
	_ = x
}
