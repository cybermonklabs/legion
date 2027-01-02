package transport

import (
	"os/exec"
	"slices"
	"strings"
	"testing"
)

func TestAgentHostBuildDependencySplit(t *testing.T) {
	const (
		nats     = "github.com/nats-io/nats.go"
		native   = "github.com/sjawhar/envoy/agenthost/native"
		todayhub = "github.com/sjawhar/envoy/agenthost/todayhub"
	)
	for _, tc := range []struct {
		name, tags string
		nats       bool
	}{
		{"listener", "", false},
		{"nats", "agenthost_nats", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			command := exec.CommandContext(t.Context(), "go", "list", "-deps", "-tags", tc.tags, "./cmd/agent-host")
			command.Dir = "../.."
			out, err := command.CombinedOutput()
			if err != nil {
				t.Fatalf("%v: %v\n%s", command.Args, err, out)
			}
			deps := strings.Fields(string(out))
			if !tc.nats {
				for _, dep := range deps {
					if dep == nats || strings.HasPrefix(dep, nats+"/") {
						t.Fatalf("listener-only agent-host depends on %s", dep)
					}
				}
			} else if !slices.Contains(deps, nats) {
				t.Fatalf("agenthost_nats agent-host has no %s dependency", nats)
			}
			if slices.Contains(deps, todayhub) != tc.nats {
				t.Fatalf("todayhub link in %s build, want present = %t", tc.name, tc.nats)
			}
			if slices.Contains(deps, native) != tc.nats {
				t.Fatalf("native link in %s build, want present = %t", tc.name, tc.nats)
			}
			t.Logf("%d dependencies, %s present = %t", len(deps), nats, tc.nats)
		})
	}
}
