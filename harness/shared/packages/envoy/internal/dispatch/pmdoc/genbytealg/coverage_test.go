package genbytealg

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCoverageOverlayRefusesAnUnknownCounterLayout(t *testing.T) {
	t.Parallel()
	root := fakeRoot(t, goroot(t), []string{"internal/coverage/cfile", "internal/coverage/rtcov"}, "internal/coverage", "defs.go", func(src string) string {
		const offset = "const FirstCtrOffset = 3"
		if !strings.Contains(src, offset) {
			t.Fatalf("coverage definitions have no %q", offset)
		}
		return strings.Replace(src, offset, "const FirstCtrOffset = 4", 1)
	})
	if _, err := coverageOverlay(root); err == nil {
		t.Fatal("coverageOverlay accepted an unknown counter header")
	}
	root = fakeRoot(t, goroot(t), []string{"internal/coverage/cfile"}, "internal/coverage/rtcov", "rtcov.go", func(src string) string {
		return strings.Replace(src, "return uint32(slot + 1)", "return uint32(slot + 2)", 1)
	})
	if err := os.Symlink(filepath.Join(goroot(t), "src", "internal", "coverage", "defs.go"), filepath.Join(root, "src", "internal", "coverage", "defs.go")); err != nil {
		t.Fatal(err)
	}
	if _, err := coverageOverlay(root); err == nil {
		t.Fatal("coverageOverlay accepted an unknown package-ID encoding")
	}
}

func TestAllocationAndCoverageOverlaysAcceptTheSDK(t *testing.T) {
	t.Parallel()
	root := goroot(t)
	for _, generate := range []func(string) (map[string][]byte, error){bytesOverlay, coverageOverlay} {
		files, err := generate(root)
		if err != nil {
			t.Fatal(err)
		}
		for path, data := range files {
			if _, err := parser.ParseFile(token.NewFileSet(), path, data, parser.AllErrors); err != nil {
				t.Fatalf("generated %s: %v", path, err)
			}
		}
	}
}
