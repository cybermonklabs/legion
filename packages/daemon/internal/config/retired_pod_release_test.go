package config

import (
	"reflect"
	"strings"
	"testing"
)

func TestARetiredPodReleaseBlockLoadsWithAWarning(t *testing.T) {
	cfg, err := LoadForValidation(writeConfigFile(t, kubernetesFile+"    idle_release: {idle_minutes: 120, backstop_minutes: 120}\n"), noEnv)
	if err != nil {
		t.Fatalf("LoadForValidation: %v", err)
	}
	const head = "setting runtime.kubernetes.idle_release changes nothing: "
	if len(cfg.Warnings) != 1 || !strings.HasPrefix(cfg.Warnings[0], head) {
		t.Fatalf("Warnings = %q, want one that begins %q", cfg.Warnings, head)
	}
}

// theorem-labs/agent-infra renders a project's idleRelease into runtime.kubernetes as a block
// (legion/daemon_yaml_pod.go), and its LINUX and OSSV projects set it: 30 and 60, 120 and 120.
// The gateway class kind proof's legion.yaml sets idle_minutes alone (gateway_class_kind_test.go).
func TestAnIdleReleaseBlockLoadsUnreadWithAWarning(t *testing.T) {
	const warning = "setting runtime.kubernetes.idle_release changes nothing: no pod is released for idle time, so an admitted issue keeps its pod until a person or the controller changes the issue's status; remove idle_release from runtime.kubernetes"
	without, err := LoadForValidation(writeConfigFile(t, kubernetesFile), noEnv)
	if err != nil {
		t.Fatalf("LoadForValidation without the block: %v", err)
	}
	if len(without.Warnings) != 0 {
		t.Fatalf("Warnings without the block = %q, want none", without.Warnings)
	}
	for name, block := range map[string]string{
		"agent-infra LINUX": "    idle_release:\n      idle_minutes: 30\n      backstop_minutes: 60\n",
		"agent-infra OSSV":  "    idle_release:\n      idle_minutes: 120\n      backstop_minutes: 120\n",
		"kind proof":        "    idle_release:\n      idle_minutes: 0\n",
	} {
		t.Run(name, func(t *testing.T) {
			cfg, err := LoadForValidation(writeConfigFile(t, kubernetesFile+block), noEnv)
			if err != nil {
				t.Fatalf("LoadForValidation: %v", err)
			}
			if !reflect.DeepEqual(cfg.Warnings, []string{warning}) {
				t.Fatalf("Warnings = %q, want exactly %q", cfg.Warnings, warning)
			}
			if !reflect.DeepEqual(cfg.Runtime, without.Runtime) {
				t.Fatalf("the block changed the runtime the daemon reads:\n got %+v\nwant %+v", *cfg.Runtime.Kubernetes, *without.Runtime.Kubernetes)
			}
		})
	}
}

// Scratch probe (not for merge): the legion.yaml files theorem-labs/agent-infra renders for
// LINUX and OSSV (legion/testdata/{linux,ossv}-legion.yaml at agent-infra main 2027-01-01).
func TestProbeAgentInfraRenderedLegionYAMLLoads(t *testing.T) {
	env := func(name string) string {
		if name == "LEGION_POSTGRES_DSN" {
			return "postgres://legion@127.0.0.1:5432/legion"
		}
		return ""
	}
	for _, file := range []string{"linux-legion.yaml", "ossv-legion.yaml"} {
		t.Run(file, func(t *testing.T) {
			cfg, err := LoadForValidation("testdata/zz-agent-infra/"+file, env)
			if err != nil {
				t.Fatalf("LoadForValidation(%s): %v", file, err)
			}
			t.Logf("%s loads; warnings %q", file, cfg.Warnings)
		})
	}
}
