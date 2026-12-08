package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The windows of testdata a fit reads and a forecast is of: three recorded days of one
// project, each with its own span, so that a fit on two of them forecasts the third.
const (
	windowOne   = "testdata/windows/one.json"
	windowTwo   = "testdata/windows/two.json"
	windowThree = "testdata/windows/three.json"
)

// `legion-sim fit --window <file>... --out <models>` fits the models on the windows given and
// writes them with a manifest that names each window with its sha256, the simulator's commit
// and each model's parameters; `legion-sim forecast --window <held-out> --models <fit>
// --seeds <from>-<to> --doc <path>` forecasts the held-out window from them, prints the
// document and writes it to the path given. A forecast of a window the manifest names is
// refused.
func TestLegionSimFitsModelsAndForecastsAHeldOutWindow(t *testing.T) {
	t.Parallel()
	binary := buildLegionSim(t)
	dir := t.TempDir()
	models := filepath.Join(dir, "models.json")

	fitted := runLegionSim(t, binary, "fit", "--window", windowOne, "--window", windowTwo,
		"--out", models, "--commit", "abc1234")
	for _, line := range []string{"window: one.json", "window: two.json", "commit: abc1234", "sha256: "} {
		if !strings.Contains(fitted, line) {
			t.Errorf("`legion-sim fit` printed no %q:\n%s", line, fitted)
		}
	}
	if !strings.Contains(fitted, "the work segments,") {
		t.Errorf("`legion-sim fit` printed no parameter of the work segments:\n%s", fitted)
	}

	doc := filepath.Join(dir, "forecast.md")
	out := runLegionSim(t, binary, "forecast", "--window", windowThree, "--models", models,
		"--seeds", "1-10", "--doc", doc, "--commit", "abc1234")
	for _, line := range []string{
		"# The forecast of three.json", "## The measures", "## The five largest errors",
		"## The signals", "## The conflicts by phase", "## The classifier", "## The fit",
	} {
		if !strings.Contains(out, line) {
			t.Errorf("`legion-sim forecast` printed no %q:\n%s", line, out)
		}
	}
	written := readFile(t, doc)
	if written != out {
		t.Error("the document --doc wrote differs from the one the command printed")
	}

	refused, code := runLegionSimFailing(t, binary, "forecast", "--window", windowOne, "--models", models, "--seeds", "1")
	if code == 0 {
		t.Fatalf("`legion-sim forecast` of a window the fit read exited 0:\n%s", refused)
	}
	if !strings.Contains(refused, "one.json") {
		t.Errorf("the refusal names no window:\n%s", refused)
	}
}

// runLegionSimFailing runs the built command with args and answers what it wrote on stdout
// and on stderr together, with its exit status.
func runLegionSimFailing(t *testing.T, binary string, args ...string) (string, int) {
	t.Helper()
	cmd := exec.Command(binary, args...)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	code := 0
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		code = exit.ExitCode()
	} else if err != nil {
		t.Fatalf("legion-sim %s: %v", strings.Join(args, " "), err)
	}
	return out.String(), code
}

// readFile is the text of the file at path, or the test's failure.
func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}
