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

// A format-3 window that holds no required-check course (`requiredChecks`) forecasts as it did
// before a window could hold one. `legion-sim fit` on one.json and two.json and `legion-sim
// forecast` of three.json over seeds 1 to 3, both with `--commit golden`, print and write to
// --doc the document of testdata/forecast/three.md, which the same two commands wrote at the
// commit testdata/forecast/CAPTURED.md names. Neither text is filtered before the comparison.
func TestAForecastOfAWindowWithoutTheFieldIsUnchanged(t *testing.T) {
	t.Parallel()
	binary := buildLegionSim(t)
	dir := t.TempDir()
	models := filepath.Join(dir, "models.json")
	runLegionSim(t, binary, "fit", "--window", windowOne, "--window", windowTwo,
		"--out", models, "--commit", "golden")

	doc := filepath.Join(dir, "forecast.md")
	printed := runLegionSim(t, binary, "forecast", "--window", windowThree, "--models", models,
		"--seeds", "1-3", "--commit", "golden", "--doc", doc)
	const captured = "testdata/forecast/three.md"
	want := readFile(t, captured)
	for _, got := range []struct{ how, text string }{
		{"printed", printed},
		{"wrote to --doc", readFile(t, doc)},
	} {
		if got.text != want {
			line, gotLine, wantLine := firstDifferentLine(got.text, want)
			t.Errorf("`legion-sim forecast` %s another document than %s: its line %d is %q, want %q",
				got.how, captured, line, gotLine, wantLine)
		}
	}
}

// firstDifferentLine answers the number, from 1, of the first line at which got and want
// differ, with that line of each, its newline included and "" past the end of its text; it
// answers 0 when got and want are the same bytes.
func firstDifferentLine(got, want string) (int, string, string) {
	gotLines, wantLines := strings.SplitAfter(got, "\n"), strings.SplitAfter(want, "\n")
	for i := range max(len(gotLines), len(wantLines)) {
		var gotLine, wantLine string
		if i < len(gotLines) {
			gotLine = gotLines[i]
		}
		if i < len(wantLines) {
			wantLine = wantLines[i]
		}
		if gotLine != wantLine {
			return i + 1, gotLine, wantLine
		}
	}
	return 0, "", ""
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
