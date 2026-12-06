package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/bootprobe"
)

func TestImageProbeClassifiesEachSuppliedOverlayOnItsOwn(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	files := []string{filepath.Join(dir, "role.yml"), filepath.Join(dir, "arm.yml"), filepath.Join(dir, "safe.yml"), filepath.Join(dir, "scalar.yml")}
	for i, body := range []string{"memory.backend: local\n", "session:\n  sql:\n    dsnFile: null\n", "note: hindsight.apiUrl\n", "just a scalar\n"} {
		if err := os.WriteFile(files[i], []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	missing := filepath.Join(dir, "missing")
	entries := []roleOverlays{
		{role: "implementer", files: files[:2]},
		{role: "tester", files: []string{files[0], files[2]}},
		{role: "reviewer", files: files[:2]},
		{role: "merger", files: []string{files[3], missing}},
	}
	got := classifyOverlayFiles(entries)
	want := map[string]bool{files[0]: true, files[1]: true, files[2]: false}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("classification = %v, want %v: an unreadable or unparsable file stays out of the report, never false", got, want)
	}
	decoded, err := bootprobe.OverlaySharedStore(bootprobe.OverlaySharedStoreLine(got))
	if err != nil || !reflect.DeepEqual(decoded, want) {
		t.Fatalf("probe report = %v, %v", decoded, err)
	}
}

func TestProbeImageEmitsOverlayClassificationBeforeItsOKLine(t *testing.T) {
	// Not parallel: inImage sets the process environment and working directory.
	img := inImage(t, thisBinarysContract, imageOmp(t))
	dir := t.TempDir()
	shared, safe, scalar := filepath.Join(dir, "shared.yml"), filepath.Join(dir, "safe.yml"), filepath.Join(dir, "scalar.yml")
	// The scalar overlay passes the existing overlay checks (the stub Oh My Pi accepts it) but
	// is no YAML mapping: it must leave the probe passing and stay out of the report.
	for path, body := range map[string]string{shared: "hindsight.apiUrl: null\n", safe: "retry.modelFallback: false\n", scalar: "just a scalar\n"} {
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	code, stdout, stderr := probeImage(img.flags("--pod-safety",
		"--role-config-files", "implementer="+shared,
		"--role-config-files", "tester="+safe,
		"--role-config-files", "merger="+scalar)...)
	if code != 0 || !strings.Contains(stdout, "\n"+bootprobe.OKPrefix+" (") {
		t.Fatalf("probe-image = %d: %s\n%s", code, stdout, stderr)
	}
	files, err := bootprobe.OverlaySharedStore(stdout)
	if want := map[string]bool{shared: true, safe: false}; err != nil || !reflect.DeepEqual(files, want) {
		t.Fatalf("probe output classification = %v, %v, want %v", files, err, want)
	}
	reportAt := strings.Index(stdout, bootprobe.OverlaySharedStoreLine(files))
	if reportAt < 0 || strings.Index(stdout, bootprobe.OKPrefix) < reportAt {
		t.Fatal("the overlay report must precede the final OK line")
	}
}
