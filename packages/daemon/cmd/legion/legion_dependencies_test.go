package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testcheckout"
	"github.com/sjawhar/envoy/testgo"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestLegionDoesNotLinkTheHarness(t *testing.T) {
	t.Parallel()
	const modulePath = "github.com/sjawhar/legion/daemon"
	dir := testcheckout.In(t, filepath.Join("..", ".."))
	path := filepath.Join(dir, "..", "..", ".github", "go-release-targets.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var targets struct{ Legion []string }
	if err := json.Unmarshal(raw, &targets); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	if len(targets.Legion) == 0 {
		t.Fatalf("%s lists no Legion release target", path)
	}
	forbidden := []string{
		modulePath + "/cmd/legion-harness",
		modulePath + "/internal/agentsession",
		modulePath + "/internal/core/agentsession",
		"github.com/sjawhar/envoy/agentloop",
		"github.com/grafana/ai-sdk",
		"github.com/anthropics/anthropic-sdk-go",
		"github.com/invopop/jsonschema",
		"github.com/openai/openai-go",
		"github.com/santhosh-tekuri/jsonschema",
	}
	// Bazel gives each release platform its own small-test budget. Plain
	// go test checks the entire matrix.
	if declared := os.Getenv("LEGION_TEST_DEPENDENCY_TARGETS"); declared != "" &&
		!slices.Equal(strings.Split(declared, ","), targets.Legion) {
		t.Fatalf("Bazel dependency targets %s differ from %s: %v", declared, path, targets.Legion)
	}
	filter := os.Getenv("LEGION_TEST_DEPENDENCY_TARGET")
	span := 50 * time.Second
	if filter == "" {
		span = 90 * time.Second
	}
	ctx, cancel := context.WithTimeout(t.Context(), testwait.Bounded(t, span, 5*time.Second))
	defer cancel()
	checked := 0
	for _, target := range targets.Legion {
		goos, goarch, ok := strings.Cut(target, "/")
		if !ok || goos == "" || goarch == "" {
			t.Fatalf("%s lists %q, which is not GOOS/GOARCH", path, target)
		}
		if filter != "" && target != filter {
			continue
		}
		checked++
		list := exec.CommandContext(ctx, "go", "list", "-deps", "./cmd/legion")
		list.Dir = dir
		list.Env = append(list.Environ(), "CGO_ENABLED=0", "GOOS="+goos, "GOARCH="+goarch, "GOWORK=")
		list.WaitDelay = time.Second
		out, err := testgo.Output(list)
		if err != nil {
			t.Fatalf("%s: %v", target, err)
		}
		deps := strings.Fields(string(out))
		if !slices.Contains(deps, modulePath+"/cmd/legion") || !slices.Contains(deps, "runtime") {
			t.Fatalf("%s: go list did not enumerate the Legion command and runtime", target)
		}
		for _, dep := range deps {
			for _, prefix := range forbidden {
				if dep == prefix || strings.HasPrefix(dep, prefix+"/") {
					t.Errorf("%s: legion links harness dependency %s", target, dep)
				}
			}
		}
		t.Logf("%s: enumerated %d Legion dependencies", target, len(deps))
	}
	if filter != "" && checked != 1 {
		t.Fatalf("%s lists %q %d times, want exactly once", path, filter, checked)
	}
}
