package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/specgraph"
	"github.com/sjawhar/envoy/internal/dispatch/specgraph/specgraphtest"
)

func TestTreeRefusesAModelPropertyAbsentFromTheManifest(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dir := modelsSpecDir(t, root)
	original := modelsSpecFixture(t)
	checkTree := func(content string, wantCode int, wantLog string) {
		t.Helper()
		code, stdout, stderr := treeOf(t, dir, content)
		if code != wantCode || !strings.Contains(stdout+stderr, wantLog) {
			t.Errorf("tree = %d, stdout %q, stderr %q; want %d and %q", code, stdout, stderr, wantCode, wantLog)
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

func TestModelProblemsPrintInFileAndLineOrder(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dir := modelsSpecDir(t, root)
	writeModelManifest(t, root, "mutex")
	const statement, check = "a-claim-survives-a-restart", "a-restart-keeps-the-claim"
	docs := splitDocuments(modelsSpecFixture(t))
	model := withModelSelector(docs[1], "fixture absent")
	const term = "---\ntype: term\nid: %s\nname: A term\ndefinition:\n  - …\n"
	writeFile(t, filepath.Join(dir, "a.yaml"), []byte(docs[0]+model+fmt.Sprintf(term, "first-term")))
	writeFile(t, filepath.Join(dir, "z.yaml"), []byte(fmt.Sprintf(term, "last-term")))
	approved := writeApproved(t, map[string]string{statement: docs[0], check: model})

	for _, row := range []struct {
		args []string
		code int
	}{
		{[]string{"tree", "--dir", dir}, 1},
		{[]string{"print", "--dir", dir, "--approved", approved, "--id", statement}, 2},
	} {
		t.Run(row.args[0], func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(row.args, &stdout, &stderr)
			lines := stderr.String()
			modelAt := strings.Index(lines, "a.yaml:7: "+check+": no-model-property:")
			laterLine := strings.Index(lines, "a.yaml:23: first-term: bad-term:")
			laterFile := strings.Index(lines, "z.yaml:1: last-term: bad-term:")
			if code != row.code || modelAt < 0 || modelAt >= laterLine || laterLine >= laterFile {
				t.Errorf("%s = %d, want %d with a.yaml:7 before a.yaml:23 before z.yaml:1; stderr:\n%s",
					row.args[0], code, row.code, lines)
			}
		})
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

	code, _, stderr := treeOf(t, dir, content)
	want := specgraph.Cut(id) + `: no-model-property: models selector "` + specgraph.Cut(selector) + `" names no property`
	if code != 1 || !strings.Contains(stderr, want) ||
		strings.Contains(stderr, id) || strings.Contains(stderr, selector) {
		t.Fatalf("tree = %d, stderr %q; want exit 1 and a problem containing %q without either whole value", code, stderr, want)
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

	code, stdout, stderr := treeOf(t, dir, withModelSelector(modelsSpecFixture(t), "fixture mutex"))
	if code != 0 || !strings.Contains(stdout, "the tree is valid") {
		t.Fatalf("tree = %d, stdout %q, stderr %q; want exit 0 using the nested manifest", code, stdout, stderr)
	}
}

// In a repository's standard layout, tree refuses a property of tests/models/manifest.json that
// no program check names, with a line that names the manifest, the line that lists the property,
// and the model and the property, and exits 0 once a check names each property. The same files in
// a directory of another layout, whose models selectors the manifest of its Git work tree answers,
// are not held to the manifest's properties.
func TestTreeRefusesAManifestPropertyThatNoProgramCheckNames(t *testing.T) {
	t.Parallel()
	const manifest = `{
  "models": [
    {
      "id": "fixture",
      "properties": [
        { "name": "mutex" },
        { "name": "lockAgrees" }
      ]
    }
  ]
}
`
	mutexOnly, both := modelChecksSpec(t, false), modelChecksSpec(t, true)

	root := t.TempDir()
	dir := modelsSpecDir(t, root)
	writeManifestText(t, root, manifest)
	// lockAgrees is on line 7 of the manifest.
	place := "spec-check: " + filepath.Join(root, specgraph.ModelManifestPath) + ":7: "
	code, stdout, stderr := treeOf(t, dir, mutexOnly)
	if code != 1 || !slices.ContainsFunc(strings.Split(stderr, "\n"), func(line string) bool {
		return strings.HasPrefix(line, place) && strings.Contains(line, "unchecked-model-property") && strings.Contains(line, `"fixture lockAgrees"`)
	}) {
		t.Errorf("tree with no check of lockAgrees = %d, stdout %q, stderr %q; want 1 and a line starting %q that names unchecked-model-property and fixture lockAgrees",
			code, stdout, stderr, place)
	}
	if code, stdout, stderr := treeOf(t, dir, both); code != 0 || !strings.Contains(stdout, "the tree is valid") {
		t.Errorf("tree with a check of each property = %d, stdout %q, stderr %q; want 0 and a valid tree", code, stdout, stderr)
	}

	repo := t.TempDir()
	gitIn(t, repo, "init", "-q")
	writeManifestText(t, repo, manifest)
	other := filepath.Join(repo, "spec")
	if err := os.Mkdir(other, 0o755); err != nil {
		t.Fatal(err)
	}
	if code, stdout, stderr := treeOf(t, other, mutexOnly); code != 0 || !strings.Contains(stdout, "the tree is valid") {
		t.Errorf("tree of %s, outside the standard layout = %d, stdout %q, stderr %q; want 0 and a valid tree", other, code, stdout, stderr)
	}
}

// In a repository's standard layout, a manifest that exists and is not JSON refuses the tree with
// one model-manifest line, with no check that looks it up and with two, and never reads as no
// property to check; a repository with no manifest gets no line.
func TestTreeRefusesAManifestItCannotReadWithOneLine(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, manifest, spec string
		code, lines          int
	}{
		{"no manifest, and no models check", "", modelsSpecFixture(t), 0, 0},
		{"a manifest that is not JSON, and no models check", `{"models": [`, modelsSpecFixture(t), 1, 1},
		{"a manifest that is not JSON, and two models checks", `{"models": [`, modelChecksSpec(t, true), 1, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			dir := modelsSpecDir(t, root)
			if row.manifest != "" {
				writeManifestText(t, root, row.manifest)
			}
			code, stdout, stderr := treeOf(t, dir, row.spec)
			if lines := strings.Count(stderr, ": model-manifest: "); code != row.code || lines != row.lines || strings.Contains(stderr, "unchecked-model-property") {
				t.Errorf("tree = %d with %d model-manifest lines, stdout %q, stderr %q; want %d with %d and no unchecked-model-property",
					code, lines, stdout, stderr, row.code, row.lines)
			}
		})
	}
}

// In a repository's standard layout, a spec directory that exists and holds no spec file is the
// empty tree with --allow-empty, as a directory that does not exist is, beside a manifest that
// lists a property and beside one that cannot be read: the empty tree holds no node, so no
// property of the manifest is judged and the manifest is not read for that rule. Without
// --allow-empty, tree refuses the directory with exit 2 and names the flag.
func TestTreeReadsAnEmptySpecDirectoryBesideAManifestAsTheEmptyTree(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, manifest string }{
		{"a manifest that lists a property", modelManifest("mutex")},
		{"a manifest that is not JSON", `{"models": [`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			dir := modelsSpecDir(t, root)
			writeManifestText(t, root, row.manifest)
			var stdout, stderr bytes.Buffer
			empty := "spec-check: " + dir + ": 0 statements, 0 checks, 0 components, 0 interfaces, 0 terms; the tree is empty\n"
			if code := run([]string{"tree", "--allow-empty", "--dir", dir}, &stdout, &stderr); code != 0 || stdout.String() != empty ||
				strings.Contains(stderr.String(), "model-") {
				t.Errorf("tree --allow-empty = %d, stdout %q, stderr %q; want 0, %q and no line of the manifest", code, &stdout, &stderr, empty)
			}
			stdout.Reset()
			stderr.Reset()
			refusal := "spec-check: " + dir + ": holds no spec file, and tree reads it as the empty tree only with --allow-empty\n"
			if code := run([]string{"tree", "--dir", dir}, &stdout, &stderr); code != 2 || stdout.Len() != 0 || stderr.String() != refusal {
				t.Errorf("tree = %d, stdout %q, stderr %q; want 2 and %q", code, &stdout, &stderr, refusal)
			}
		})
	}
}

// modelChecksSpec is the fixture's statement and its check with the models selector fixture
// mutex, and, with lock, a second check, a-restart-keeps-the-lock, of fixture lockAgrees.
func modelChecksSpec(t *testing.T, lock bool) string {
	t.Helper()
	docs := splitDocuments(modelsSpecFixture(t))
	spec := docs[0] + withModelSelector(docs[1], "fixture mutex")
	if lock {
		spec += strings.Replace(withModelSelector(docs[1], "fixture lockAgrees"), "id: a-restart-keeps-the-claim", "id: a-restart-keeps-the-lock", 1)
	}
	return spec
}

// treeOf writes content as dir's spec.yaml and runs tree over dir: its exit code, stdout and
// stderr.
func treeOf(t *testing.T, dir, content string) (int, string, string) {
	t.Helper()
	writeFile(t, filepath.Join(dir, "spec.yaml"), []byte(content))
	var stdout, stderr bytes.Buffer
	code := run([]string{"tree", "--dir", dir}, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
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
	writeManifestText(t, root, modelManifest(property))
}

// modelManifest is the text of a manifest that lists one property of the model fixture.
func modelManifest(property string) string {
	return `{"models":[{"id":"fixture","properties":[{"name":"` + property + `"}]}]}`
}

// writeManifestText writes text as the manifest of the repository at root.
func writeManifestText(t *testing.T, root, text string) {
	t.Helper()
	specgraphtest.PutTree(t, root, map[string]string{specgraph.ModelManifestPath: "file " + text})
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
