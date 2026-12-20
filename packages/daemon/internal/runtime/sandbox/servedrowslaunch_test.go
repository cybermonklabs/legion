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

// TestServedRowsLaunch writes, for scripts/e2e/claude-served-rows.sh, what this runtime builds for
// a Claude Code implementer's launch in a pod that keeps its volume: the start command's
// environment (launcherCommand), the pod's Claude configuration directory and generation
// directory, which that environment names, and the agent command and MCP document claudelaunch
// builds, fresh and resumed, over the paths the stack names (SERVED_ROWS_LEGION,
// SERVED_ROWS_PLUGIN) with a placeholder in braces for each path a session gives. A pod that keeps
// its volume, since the stack runs no launcher whose committed save a default pod's bridge would
// wait for (claudelaunch.SaveGateVariable).
//
// The launch is one under dispatch_token_broker that keeps a live pod with no exchange identity,
// settled as relaunch settles it (keptBy, then dispatchCredential): it carries the transition token
// as DISPATCH_TOKEN in its start command's Files, and its role reads it through
// DISPATCH_TOKEN_FILE, which each session points at the stack's own token. A launch that builds its
// pod under the setting carries no Dispatch token, since its role trades the pod's identity at the
// secrets broker, which the stack does not run. The kept pod was built before the runtime enrolled
// with that broker, so the start names no broker either. The shell builds it with -tags e2e; run
// by hand, it skips.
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
