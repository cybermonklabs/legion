package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Apply the established mutations only to scratch copies. The next Job step
// must exercise the real checkout, not the copies passed to go test -overlay.
func TestCIBridgeNegativeControlPair(t *testing.T) {
	const absent = "TestDispatchTakesAResultOnlyAfterTheListenerSettlesAnAbsentJob"
	const target = "TestTheTesterAndReviewerRecordTheResultOfTheirCheckoutThroughDispatch"
	bridgeNegativeControl(t, "witness", "ci-bridge-negative-controls.patch",
		[]string{"results_ci_absence.go", "results_ci_bridge_test.go"},
		[]string{absent, target},
		map[string][]string{
			absent:               {"the verified absent job refused the tester: 409", "the control refuses all CI-named results"},
			target + "/tester":   {"negative control: the earlier pass should stand", "after the tester recorded failure; got no"},
			target + "/reviewer": {"negative control: the earlier pass should stand", "after the reviewer recorded failure; got no"},
		}, "--exclude=*/ci_bridge_suite_boot_test.go")
}

func TestCIBridgeGapControls(t *testing.T) {
	const absent = "TestDispatchTakesAResultOnlyAfterTheListenerSettlesAnAbsentJob"
	const eviction = "TestASettledCIRunSupersedesTheFallbackPastListenerEviction"
	const whole = "TestLegionCIRunAloneDoesNotPassACheck"
	bridgeNegativeControl(t, "gap", "ci-bridge-pr-rollback.patch",
		[]string{"results_ci.go", "results_ci_absence.go", "results_pass_stands.go", "check_states_ci.go",
			"route_api_v1_issues_{key}_results+get.go", "route_api_v1_issues_{key}_results+post.go",
			"route_api_v2_issues_{key}_checks+get.go", "route_api_v2_issues_{key}_results+post.go"},
		[]string{absent, eviction, whole},
		map[string][]string{
			absent: {"same-head failed check in the merge snapshot must beat the tester's pass: yes",
				"same-head running check in the merge snapshot must not count the tester's pass: yes"},
			eviction + "/implementer_": {"implementer at the live absent job: results=\"yes\" gate=\"yes\", want \"no\""},
			whole: {"acme/widgets/rollup:", "want no standing pass without an agent result", "want CI pass=false"},
		}, "--reverse")
}

func bridgeNegativeControl(t *testing.T, artifact, filename string, sources, tests []string, messages map[string][]string, flags ...string) {
	t.Helper()
	scratch := t.TempDir()
	const dir = "packages/envoy/internal/dispatch/api"
	if err := os.MkdirAll(filepath.Join(scratch, dir), 0o700); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	for _, name := range sources {
		original, err := filepath.Abs(name)
		if err != nil {
			t.Fatal(err)
		}
		copy := filepath.Join(scratch, dir, name)
		data, err := os.ReadFile(original)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(copy, data, 0o600); err != nil {
			t.Fatal(err)
		}
		files[original] = copy
	}
	patch, err := filepath.Abs(filepath.Join("testdata", filename))
	if err != nil {
		t.Fatal(err)
	}
	apply := exec.CommandContext(t.Context(), "git", append(append([]string{"apply"}, flags...), patch)...)
	apply.Dir = scratch
	if out, err := apply.CombinedOutput(); err != nil {
		t.Fatalf("apply the negative controls to scratch sources: %v\n%s", err, out)
	}
	config, err := json.Marshal(struct{ Replace map[string]string }{files})
	if err != nil {
		t.Fatal(err)
	}
	overlay := filepath.Join(scratch, "overlay.json")
	if err := os.WriteFile(overlay, config, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "go", "test", "-json", "-count=1", "-overlay", overlay, "-run", "^("+strings.Join(tests, "|")+")$", ".")
	log, err := cmd.Output()
	if artifactDir := os.Getenv("LEGION_GO_JOB_ARTIFACTS"); artifactDir != "" {
		if writeErr := os.WriteFile(filepath.Join(artifactDir, "ci-bridge-"+artifact+"-negative-controls.jsonl"), log, 0o600); writeErr != nil {
			t.Fatal(writeErr)
		}
	}
	var failed *exec.ExitError
	if !errors.As(err, &failed) || failed.ExitCode() != 1 {
		t.Fatalf("the mutated tests must exit 1, got %v\n%s", err, log)
	}
	text := map[string]string{}
	failures := map[string]bool{}
	decoder := json.NewDecoder(bytes.NewReader(log))
	for {
		var e struct{ Action, Test, Output string }
		if err := decoder.Decode(&e); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			t.Fatalf("decode negative-control test log: %v\n%s\n%s", err, log, failed.Stderr)
		}
		if e.Action == "fail" {
			failures[e.Test] = true
		}
		if _, wanted := messages[e.Test]; wanted {
			text[e.Test] += e.Output
		}
	}
	for name, want := range messages {
		if !failures[name] {
			t.Fatalf("the intended negative control did not fail: %s\n%s\n%s", name, log, failed.Stderr)
		}
		for _, part := range want {
			if !strings.Contains(text[name], part) {
				t.Fatalf("%s failed without %q\n%s", name, part, text[name])
			}
		}
		t.Logf("observed the expected negative control for %s: %s", name, strings.Join(want, "; "))
	}
	for _, name := range tests {
		if !failures[name] {
			t.Fatalf("the selected test did not report a failing top-level verdict: %s\n%s", name, log)
		}
	}
}
