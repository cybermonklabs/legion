package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTreeRefusesAModelPropertyAbsentFromTheManifest(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dir := filepath.Join(root, ".dispatch", "spec")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(filepath.Join(fixture(t, "trees", "program-check-test-part"), "spec.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "spec.yaml")
	judge := func(content string, wantCode int, wantLog string) {
		t.Helper()
		writeFile(t, file, []byte(content))
		var stdout, stderr bytes.Buffer
		got := run([]string{"tree", "--dir", dir}, &stdout, &stderr)
		if got != wantCode || !strings.Contains(stdout.String()+stderr.String(), wantLog) {
			t.Errorf("tree = %d, stdout %q, stderr %q; want %d and %q", got, &stdout, &stderr, wantCode, wantLog)
		}
	}
	judge(string(original), 0, "the tree is valid") // Go-only callers need no manifest.
	models := strings.NewReplacer("runner: go", "runner: models", "example.com/acme/daemon TestARestartKeepsTheClaim", "fixture mutex", "job: go-checks", "job: formal-models").Replace(string(original))
	judge(models, 1, `cannot look up models selector "fixture mutex"`)
	manifest := filepath.Join(root, "tests", "models", "manifest.json")
	if err := os.MkdirAll(filepath.Dir(manifest), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, manifest, []byte(`{"models":[{"id":"fixture","properties":[{"name":"mutex"}]}]}`))
	judge(models, 0, "the tree is valid")
	judge(strings.Replace(models, "fixture mutex", "fixture absent", 1), 1, `models selector "fixture absent" names no property`)
}
