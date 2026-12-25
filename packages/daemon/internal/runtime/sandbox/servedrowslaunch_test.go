//go:build e2e

package sandbox

import (
	"encoding/json"
	"os"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestServedRowsLaunch(t *testing.T) {
	t.Parallel()
	out := os.Getenv("SERVED_ROWS_LAUNCH_OUT")
	if out == "" {
		t.Skip("runs only for scripts/e2e/claude-served-rows.sh")
	}
	block := SandboxConfig{Type: SandboxMicroVM, MicroVM: keptMicroVM()}
	spec := childSpec(t)
	spec.Backend = runtime.BackendClaude
	before := sandboxRuntime(t, block)
	built := before.sandboxManifest(launchOf(t, before, spec))
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{UID: "served-rows-kept-pod"}}
	r := sandboxRuntime(t, block, dispatchBroker("dispatch-transition"))
	l := launchOf(t, r, spec)
	kept, readable := r.keptBy(&built, string(pod.UID), l)
	if !readable {
		t.Fatalf("the kept pod's stored template holds no container for %s", spec.Role)
	}
	l.kept = &kept
	if err := r.dispatchCredential(&l, pod); err != nil {
		t.Fatal(err)
	}
	start := launcherCommand(l, r)
	paths := claudelaunch.Paths{Legion: os.Getenv("SERVED_ROWS_LEGION"), Claude: "{claude}", PluginDir: os.Getenv("SERVED_ROWS_PLUGIN")}
	agent := func(resume bool) []string {
		current, _ := claudelaunch.Layouts(paths, claudelaunch.Args{Role: spec.Role, MCPConfig: "{mcp}", Session: "{session}", Resume: resume, PromptFile: "{prompt}"})
		return current.Argv
	}
	mcp, err := claudelaunch.MCPConfig("{bun}", paths.PluginDir, "{config}")
	if err != nil {
		t.Fatal(err)
	}
	written, err := json.MarshalIndent(map[string]any{
		"role":          spec.Role,
		"env":           start.Env,
		"configDir":     claudeConfigDir(l.slot()),
		"generationDir": generationDir(spec.Generation),
		"fresh":         agent(false),
		"resumed":       agent(true),
		"mcp":           json.RawMessage(mcp),
	}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(out, written, 0o600); err != nil {
		t.Fatal(err)
	}
}
