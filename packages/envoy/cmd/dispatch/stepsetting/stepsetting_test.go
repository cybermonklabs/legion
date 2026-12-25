// Package stepsetting holds the cases that each launcher of envoy-dispatch passes
// DISPATCH_NATIVE_REMOVAL_STEP, which the server refuses to start without: the render of
// packages/envoy/deploy/compose/dispatch.compose.yml, and a start of the server from
// packages/envoy/scripts/dev-stack.sh, from start_scratch_dispatch of scripts/e2e/lib/rig-services.sh
// (the acceptance rig's start) and from the load tests' packages/envoy/loadtest/stack.sh, each of
// which answers /healthz with native_removal.setting false. Each control mutates its input inside
// its test and asserts the failure the missing line gives.
//
// The tests run under Bazel, which hands them the prebuilt binaries, Compose, PostgreSQL and the
// postgres service; a plain go test skips them. Every start starts processes and no container.
// Each launcher's cases, its control among them, run in a label of their own:
// stepsetting_render_test, stepsetting_devstack_test, stepsetting_rig_test and
// stepsetting_loadtest_test. scripts/e2e/step-setting-launchers.sh, which no test runs, reads the
// list of launchers.
package stepsetting

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

const step = "DISPATCH_NATIVE_REMOVAL_STEP"

// checkout is the repository's root as the test's runfiles lay it out: the test runs from its
// package's directory.
func checkout(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", "..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func underBazel(t *testing.T) {
	t.Helper()
	if os.Getenv("TEST_SRCDIR") == "" {
		t.Skip("runs under Bazel, which hands it its binaries and tools: bazel test //packages/envoy/cmd/dispatch/stepsetting:all")
	}
}

// runfile is the absolute path of the runfile whose runfiles path the variable name holds.
func runfile(t *testing.T, name string) string {
	t.Helper()
	underBazel(t)
	path := os.Getenv(name)
	if path == "" {
		t.Fatalf("%s names no runfile; the target's env sets it", name)
	}
	return filepath.Join(os.Getenv("TEST_SRCDIR"), path)
}

// tool is the absolute path that with-tools.sh or a service gives the variable name.
func tool(t *testing.T, name string) string {
	t.Helper()
	underBazel(t)
	value := os.Getenv(name)
	if value == "" {
		t.Fatalf("%s is unset; the target's tools or services set it", name)
	}
	return value
}

// childEnv is the test's environment without the settings of a Dispatch, a listener or a NATS
// client, which would reach the servers the launchers start, with extra after it.
func childEnv(extra ...string) []string {
	var env []string
	for _, setting := range os.Environ() {
		name, _, _ := strings.Cut(setting, "=")
		if strings.HasPrefix(name, "DISPATCH_") || strings.HasPrefix(name, "ENVOY_") || strings.HasPrefix(name, "NATS_") {
			continue
		}
		env = append(env, setting)
	}
	return append(env, extra...)
}

var commentLine = regexp.MustCompile(`^[[:space:]]*(#|//|\*)`)

// withoutStepLines is text without each line that names the step outside a comment, the lines
// scripts/e2e/step-setting-launchers.sh reads as setting it, and their count.
func withoutStepLines(text string) (string, int) {
	var kept strings.Builder
	removed := 0
	for line := range strings.Lines(text) {
		if strings.Contains(line, step) && !commentLine.MatchString(line) {
			removed++
			continue
		}
		kept.WriteString(line)
	}
	return kept.String(), removed
}

// copyWithoutStepLines writes the checkout's file rel to the same path under tree, without its
// one line that sets the step.
func copyWithoutStepLines(t *testing.T, root, rel, tree string) string {
	t.Helper()
	text, err := os.ReadFile(filepath.Join(root, rel))
	if err != nil {
		t.Fatal(err)
	}
	mutated, removed := withoutStepLines(string(text))
	if removed != 1 {
		t.Fatalf("%s holds %d lines that set %s, and the control removes exactly one", rel, removed, step)
	}
	path := filepath.Join(tree, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(mutated), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

var healthClient = &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{}}

// requireStepOff reads base's /healthz and requires native_removal.setting false, the value off.
func requireStepOff(t *testing.T, base string) {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, base+"/healthz", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := healthClient.Do(request)
	if err != nil {
		t.Fatalf("GET %s/healthz: %v", base, err)
	}
	defer response.Body.Close()
	var answer struct {
		NativeRemoval *struct {
			Setting *bool  `json:"setting"`
			Record  string `json:"record"`
			Step    *bool  `json:"step"`
		} `json:"native_removal"`
	}
	if err := json.NewDecoder(response.Body).Decode(&answer); err != nil {
		t.Fatalf("GET %s/healthz answered %s with a body that is no JSON object: %v", base, response.Status, err)
	}
	removal := answer.NativeRemoval
	if removal == nil || removal.Setting == nil {
		t.Fatalf("GET %s/healthz answered %s with no native_removal.setting", base, response.Status)
	}
	if *removal.Setting {
		t.Fatalf("GET %s/healthz reports native_removal.setting true, want false, the setting off", base)
	}
	t.Logf("%s/healthz: native_removal setting false, record %q, step %s", base, removal.Record, describe(removal.Step))
}

func describe(value *bool) string {
	if value == nil {
		return "absent"
	}
	return fmt.Sprint(*value)
}

// lastLines is the end of text, at most n lines, for a failure's message.
func lastLines(text string, n int) string {
	var lines []string
	scanner := bufio.NewScanner(strings.NewReader(text))
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		lines = append(lines, scanner.Text())
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}
