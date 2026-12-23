package textcheck

import (
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testgo"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestLegionDoesNotLinkTheHarness(t *testing.T) {
	t.Parallel()
	list := exec.CommandContext(testwait.Context(t), "go", "list", "-deps", "./cmd/legion")
	list.Dir = moduleDir(t)
	out, err := testgo.Output(list)
	if err != nil {
		t.Fatal(err)
	}
	deps := strings.Fields(string(out))
	if !slices.Contains(deps, modulePath+"/cmd/legion") || !slices.Contains(deps, "runtime") {
		t.Fatal("go list did not enumerate the Legion command and runtime")
	}
	forbidden := []string{
		modulePath + "/cmd/legion-harness",
		modulePath + "/internal/agentsession",
		modulePath + "/internal/core/agentsession",
		"github.com/sjawhar/envoy/agentloop",
		"github.com/grafana/ai-sdk",
		"github.com/anthropics/anthropic-sdk-go",
		"github.com/openai/openai-go",
		"github.com/santhosh-tekuri/jsonschema",
	}
	for _, dep := range deps {
		for _, prefix := range forbidden {
			if dep == prefix || strings.HasPrefix(dep, prefix+"/") {
				t.Errorf("legion links harness dependency %s", dep)
			}
		}
	}
	t.Logf("enumerated %d Legion dependencies", len(deps))
}
