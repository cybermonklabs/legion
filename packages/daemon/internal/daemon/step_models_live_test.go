//go:build e2e

package daemon

import (
	"os/exec"
	"path/filepath"
	"testing"
)

var (
	claudeTools = [3][]string{{"Bash"}, {"Task", "Agent"}, {"mcp__legion__legion"}}
	ompTools    = [3][]string{{"bash"}, {"task"}, {"legion"}}
)

const (
	stepModelsClaudeModel   = "claude-model"
	stepModelsCaptureServed = "claude-served-model"
)

var stepModelsClaudeQuiet = []string{"DISABLE_AUTOUPDATER=1", "DISABLE_TELEMETRY=1", "DISABLE_ERROR_REPORTING=1"}

func buildClaudeEnvoy(t *testing.T, root, work, bun string) string {
	t.Helper()
	if plugins := proofPluginsDir(); plugins != "" {
		return filepath.Join(plugins, "claude-envoy")
	}
	out := filepath.Join(work, "claude-envoy")
	build := exec.Command(bun, filepath.Join(root, "packages", "claude-envoy", "scripts", "build.ts"), "--out", out)
	build.Dir = root
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build the claude-envoy plugin into %s: %v\n%s", out, err, output)
	}
	return out
}

const (
	claudeKeyVariable    = "ANTHROPIC_API_KEY"
	stepModelsStandinKey = "a-literal-value-no-endpoint-checks"
)

func claudeStandinEnvironment(url string) []string {
	return append([]string{
		"ANTHROPIC_BASE_URL=" + url,
		claudeKeyVariable + "=" + stepModelsStandinKey,
		"ANTHROPIC_MODEL=" + stepModelsClaudeModel,
	}, stepModelsClaudeQuiet...)
}
