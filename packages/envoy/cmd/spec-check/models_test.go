package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/specgraph"
)

func TestTreeRefusesAModelPropertyAbsentFromTheManifest(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dir := modelsSpecDir(t, root)
	original := modelsSpecFixture(t)
	file := filepath.Join(dir, "spec.yaml")
	checkTree := func(content string, wantCode int, wantLog string) {
		t.Helper()
		writeFile(t, file, []byte(content))
		var stdout, stderr bytes.Buffer
		got := run([]string{"tree", "--dir", dir}, &stdout, &stderr)
		if got != wantCode || !strings.Contains(stdout.String()+stderr.String(), wantLog) {
			t.Errorf("tree = %d, stdout %q, stderr %q; want %d and %q", got, &stdout, &stderr, wantCode, wantLog)
		}
	}
	checkTree(original, 0, "the tree is valid") // Go-only callers need no manifest.
	models := withModelSelector(original, "fixture mutex")
	checkTree(models, 1, `model-manifest: cannot look up models selector "fixture mutex"`)
	writeModelManifest(t, root, "mutex")
	checkTree(models, 0, "the tree is valid")
	checkTree(strings.Replace(models, "fixture mutex", "fixture absent", 1), 1, `no-model-property: models selector "fixture absent" names no property`)
}

func TestPrintRefusesAModelPropertyAbsentFromTheManifest(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dir := modelsSpecDir(t, root)
	writeModelManifest(t, root, "mutex")
	statement, check := "a-claim-survives-a-restart", "a-restart-keeps-the-claim"
	docs := splitDocuments(modelsSpecFixture(t))
	models := withModelSelector(docs[1], "fixture absent")
	approved := writeApproved(t, map[string]string{statement: docs[0], check: models})
	var stdout, stderr bytes.Buffer
	code := run([]string{"print", "--dir", dir, "--approved", approved, "--id", statement}, &stdout, &stderr)
	if code != 2 || stdout.Len() != 0 ||
		!strings.Contains(stderr.String(), "print would leave ") ||
		!strings.Contains(stderr.String(), `no-model-property: models selector "fixture absent" names no property`) {
		t.Fatalf("print = %d, stdout %q, stderr %q; want exit 2 naming fixture absent", code, &stdout, &stderr)
	}
	if texts := readTexts(t, dir); len(texts) != 0 {
		t.Fatalf("print wrote %q, want nothing", texts)
	}
}

func TestTreeCutsLongModelSelectorAndCheckID(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dir := modelsSpecDir(t, root)
	writeModelManifest(t, root, "mutex")
	id := "a-check-" + strings.Repeat("long", 30) + "-ends"
	selector := "fixture " + strings.Repeat("long", 30) + "Property"
	content := withModelSelector(modelsSpecFixture(t), selector)
	content = strings.Replace(content, "id: a-restart-keeps-the-claim", "id: "+id, 1)
	writeFile(t, filepath.Join(dir, "spec.yaml"), []byte(content))

	var stdout, stderr bytes.Buffer
	code := run([]string{"tree", "--dir", dir}, &stdout, &stderr)
	want := specgraph.Cut(id) + `: no-model-property: models selector "` + specgraph.Cut(selector) + `" names no property`
	if code != 1 || !strings.Contains(stderr.String(), want) ||
		strings.Contains(stderr.String(), id) || strings.Contains(stderr.String(), selector) {
		t.Fatalf("tree = %d, stderr %q; want exit 1 and a problem containing %q without either whole value", code, &stderr, want)
	}
}

func TestModelPropertyProblemsPassesOverNonProgramChecks(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dir := modelsSpecDir(t, root)
	writeModelManifest(t, root, "mutex")
	check := specgraph.Check{
		ID: "an-agent-check", Procedure: specgraph.ProcedureAgent,
		Test: &specgraph.Test{Runner: "models", Selector: "fixture absent"},
		Pos:  specgraph.Position{File: "spec.yaml", Line: 1},
	}
	// Parse can keep a test part while reporting that the schema refuses it.
	if got := modelPropertyProblems(dir, specgraph.Tree{Checks: []specgraph.Check{check}}); len(got) != 0 {
		t.Fatalf("modelPropertyProblems = %v; want no lookup problem for an agent check", got)
	}
}

func TestTreeUsesTheManifestBesideANestedSpec(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	gitIn(t, repo, "init", "-q")
	writeModelManifest(t, repo, "other")
	root := filepath.Join(repo, "exported")
	dir := modelsSpecDir(t, root)
	writeModelManifest(t, root, "mutex")
	writeFile(t, filepath.Join(dir, "spec.yaml"), []byte(withModelSelector(modelsSpecFixture(t), "fixture mutex")))

	var stdout, stderr bytes.Buffer
	code := run([]string{"tree", "--dir", dir}, &stdout, &stderr)
	if code != 0 || !strings.Contains(stdout.String(), "the tree is valid") {
		t.Fatalf("tree = %d, stdout %q, stderr %q; want exit 0 using the nested manifest", code, &stdout, &stderr)
	}
}

func modelsSpecDir(t *testing.T, root string) string {
	t.Helper()
	dir := filepath.Join(root, ".dispatch", "spec")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func writeModelManifest(t *testing.T, root, property string) {
	t.Helper()
	path := filepath.Join(root, specgraph.ModelManifestPath)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, path, []byte(`{"models":[{"id":"fixture","properties":[{"name":"`+property+`"}]}]}`))
}

func modelsSpecFixture(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(fixture(t, "trees", "program-check-test-part"), "spec.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func withModelSelector(content, selector string) string {
	return strings.NewReplacer("runner: go", "runner: models",
		"example.com/acme/daemon TestARestartKeepsTheClaim", selector,
		"job: go-checks", "job: formal-models").Replace(content)
}
