package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/sidebyside"
)

func writeFile(t *testing.T, dir, name, text string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// The base's binary is its server too, so a file that is no test's would change the server the run
// compares with. It is refused as the flags are read, before the run builds.
func TestAStepsFileThatIsNoTestFileIsRefusedBeforeTheRunBuilds(t *testing.T) {
	t.Parallel()
	good := writeFile(t, t.TempDir(), "asks_steps_test.go", "package api\n")
	for _, tc := range []struct {
		files []string
		want  string
	}{
		{[]string{writeFile(t, t.TempDir(), "asks.go", "package api\n")}, "asks.go is not named *_test.go"},
		{[]string{writeFile(t, t.TempDir(), "asks_test.go", "no Go\n")}, "asks_test.go"},
		{[]string{filepath.Join(t.TempDir(), "gone_test.go")}, "gone_test.go"},
		{[]string{good, writeFile(t, t.TempDir(), "asks_steps_test.go", "package api\n")}, "asks_steps_test.go is given twice"},
	} {
		args := []string{"--base", t.TempDir(), "--head", t.TempDir(), "--out", t.TempDir(), "--database-url", "postgres://localhost/postgres"}
		for _, file := range tc.files {
			args = append(args, "--steps", file)
		}
		var stdout, stderr bytes.Buffer
		if exit := run(t.Context(), args, &stdout, &stderr); exit != 2 || !strings.Contains(stderr.String(), tc.want) || strings.Contains(stderr.String(), "rev-parse") ||
			strings.Contains(stderr.String(), "read HEAD") {
			t.Errorf("%q: exit %d, stderr %q; want exit 2 saying %q, before any checkout is read", tc.files, exit, stderr.String(), tc.want)
		}
	}
}

func TestTheBaseIsBuiltWithTheStepsFiles(t *testing.T) {
	t.Parallel()
	root, out := t.TempDir(), t.TempDir()
	const recorder = "internal/dispatch/api/tests/routes"
	in := filepath.Join(envoyDir(root), recorder)
	writeFile(t, in, recorderFile, "package api\n")
	writeFile(t, in, "held_test.go", "package api // the base's\n")
	added, held := "package api // added\n", "package api // the head's\n"
	paths := []string{writeFile(t, t.TempDir(), "asks_steps_test.go", added), writeFile(t, t.TempDir(), "held_test.go", held)}
	files, overlay, err := layStepsFiles(paths, root, recorder, out)
	if err != nil {
		t.Fatal(err)
	}
	digest := func(text string) string { sum := sha256.Sum256([]byte(text)); return hex.EncodeToString(sum[:]) }
	if len(files) != 2 || files[0].Name != "asks_steps_test.go" || files[0].SHA256 != digest(added) || files[0].Replaces ||
		files[1].Name != "held_test.go" || files[1].SHA256 != digest(held) || !files[1].Replaces {
		t.Errorf("the steps files are %+v, want each with its digest, the second in place of the base's own", files)
	}
	text, err := os.ReadFile(overlay)
	if err != nil {
		t.Fatal(err)
	}
	var laid struct{ Replace map[string]string }
	if err := json.Unmarshal(text, &laid); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"asks_steps_test.go": added, "held_test.go": held} {
		built, err := os.ReadFile(laid.Replace[filepath.Join(in, name)])
		if err != nil || string(built) != want {
			t.Errorf("the base is built with %q as %s (%v), want %q", built, name, err, want)
		}
	}
	if got, want := buildArgs(recorder, "base.api.test", overlay), []string{"test", hooksTag, "-c", "-o", "base.api.test", "-overlay", overlay, "./" + recorder}; !slices.Equal(got, want) {
		t.Errorf("the base is built by go %q, want %q", got, want)
	}
	if files, overlay, err := layStepsFiles(nil, root, recorder, out); len(files) != 0 || overlay != "" || err != nil {
		t.Errorf("with no steps file: %v, %q, %v; want nothing laid", files, overlay, err)
	}
	if got, want := buildArgs(recorder, "head.api.test", ""), []string{"test", hooksTag, "-c", "-o", "head.api.test", "./" + recorder}; !slices.Equal(got, want) {
		t.Errorf("a side with no overlay is built by go %q, want %q", got, want)
	}
	other := writeFile(t, t.TempDir(), "asks_test.go", "package api_test\n")
	if _, _, err := layStepsFiles([]string{other}, root, recorder, out); err == nil || !strings.Contains(err.Error(), "asks_test.go is of package api_test, not api") {
		t.Errorf("a steps file of another package: %v, want it refused by its package", err)
	}
}

// A file whose steps the base's binary does not list, as one that a build constraint leaves out, would
// send nothing and leave no trace. A step with no name could not be told from its route's own drive.
func TestAStepsFileMustAddNamedStepsToTheBasesTour(t *testing.T) {
	t.Parallel()
	listed := []sidebyside.Step{
		{Mount: "GET /api/v2/asks", Name: "by its author", File: "asks_steps_test.go"},
		{Mount: "GET /api/v2/asks", Name: "", File: "unnamed_test.go"},
		{Mount: "GET /api/v2/notes", Name: "one", File: "notes_test.go"},
	}
	files := []stepsFile{{Name: "asks_steps_test.go"}}
	if err := takeSteps(files, listed); err != nil || !slices.Equal(files[0].Steps, listed[:1]) {
		t.Errorf("the file's steps are %+v (%v), want %+v", files[0].Steps, err, listed[:1])
	}
	for name, want := range map[string]string{"left_out_test.go": "adds no step", "unnamed_test.go": "GET /api/v2/asks with no name"} {
		if err := takeSteps([]stepsFile{{Name: name}}, listed); err == nil || !strings.Contains(err.Error(), name) || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want an error that says %q", name, err, want)
		}
	}
}

func TestAStepOfAStepsFileThatNoWorldWasSentFailsTheRun(t *testing.T) {
	t.Parallel()
	const again, copied = "asked again in new words", "reopened with a copy"
	mounts := []sidebyside.Mount{{Method: "POST", Pattern: "/asks", Driven: true}}
	of := scope{steps: []stepsFile{{Name: "asks_steps_test.go", SHA256: "0f0f", Replaces: true, Steps: []sidebyside.Step{
		{Mount: "POST /asks", Name: again, File: "asks_steps_test.go"}, {Mount: "POST /asks", Name: copied, File: "asks_steps_test.go"},
	}}}}
	sent := func(step string, setup int) sidebyside.Request {
		return sidebyside.Request{World: "writes", Mount: "POST /asks", Step: step, Setup: setup, Method: "POST", Target: "/asks", Answer: &sidebyside.Answer{Status: 201}}
	}
	log := newRunLog(nil)
	log.Requests = []sidebyside.Request{sent("", 0), sent(again, 1), sent(again, 0), sent(copied, 1)}
	found := newReport(mounts, nil, log, of)
	if exit, why := found.verdict(); exit != 2 {
		t.Errorf("a step of which only its Setup was sent: exit %d (%s), want 2", exit, why)
	}
	if want := []notCovered{{What: "POST /asks step " + copied, Why: "asks_steps_test.go adds it, and no world was sent its request"}}; !slices.Equal(found.Unproven, want) {
		t.Errorf("unproven: %+v, want %+v", found.Unproven, want)
	}
	log.Requests = append(log.Requests, sent(copied, 0))
	found = newReport(mounts, nil, log, of)
	if exit, why := found.verdict(); exit != 0 {
		t.Errorf("each step sent: exit %d (%s), want 0", exit, why)
	}
	for _, want := range []string{"`asks_steps_test.go`", "`0f0f`", "in place of the base's own", "POST /asks step " + again, "POST /asks step " + copied} {
		if summary := found.markdown(); !strings.Contains(summary, want) {
			t.Errorf("the report does not say %q:\n%s", want, summary)
		}
	}
	of.filter = []string{"GET /notes"}
	if found := newReport(nil, nil, newRunLog(nil), of); len(found.Unproven) != 0 {
		t.Errorf("a --route filter that leaves the steps' route out: unproven %+v, want none", found.Unproven)
	}
}
