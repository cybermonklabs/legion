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

func TestPrintRefusesAModelPropertyAbsentFromTheManifest(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dir := filepath.Join(root, ".dispatch", "spec")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(root, "tests", "models", "manifest.json")
	if err := os.MkdirAll(filepath.Dir(manifest), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, manifest, []byte(`{"models":[{"id":"fixture","properties":[{"name":"mutex"}]}]}`))
	original, err := os.ReadFile(filepath.Join(fixture(t, "trees", "program-check-test-part"), "spec.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	statement, check := "a-claim-survives-a-restart", "a-restart-keeps-the-claim"
	docs := splitDocuments(string(original))
	models := strings.NewReplacer("runner: go", "runner: models",
		"example.com/acme/daemon TestARestartKeepsTheClaim", "fixture absent",
		"job: go-checks", "job: formal-models").Replace(docs[1])
	approved := writeApproved(t, map[string]string{statement: docs[0], check: models})
	var stdout, stderr bytes.Buffer
	code := run([]string{"print", "--dir", dir, "--approved", approved, "--id", statement}, &stdout, &stderr)
	if code != 2 || stdout.Len() != 0 ||
		!strings.Contains(stderr.String(), "print would leave ") ||
		!strings.Contains(stderr.String(), `models selector "fixture absent" names no property`) {
		t.Fatalf("print = %d, stdout %q, stderr %q; want exit 2 naming fixture absent", code, &stdout, &stderr)
	}
	if texts := readTexts(t, dir); len(texts) != 0 {
		t.Fatalf("print wrote %q, want nothing", texts)
	}
}
