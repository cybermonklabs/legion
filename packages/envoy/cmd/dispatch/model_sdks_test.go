package main

//ci:builds packages/envoy ./agentloop/protocols CGO_ENABLED=0 GOOS=linux TestTheServerLinksNoModelSDKOfAProtocolItNeverCalls's control runs listPackages' go list -deps of agentloop/protocols

import (
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

// modelSDKs are the model SDKs of the protocols the server never calls, each a package and every
// package under it: OpenAI's openai-go and Anthropic's SDK, and Grafana's providers built on them,
// providers/azure holding Azure's foundry credential and its Anthropic model. Grafana's
// providers/openai-compatible, which the server's openai-chat answer runs on, imports neither SDK
// and lies under none of them.
var modelSDKs = []string{
	"github.com/openai/openai-go",
	"github.com/anthropics/anthropic-sdk-go",
	"github.com/grafana/ai-sdk/providers/anthropic",
	"github.com/grafana/ai-sdk/providers/azure",
	"github.com/grafana/ai-sdk/providers/openai",
}

// TestTheServerLinksNoModelSDKOfAProtocolItNeverCalls lists the packages the server links for
// linux as its image builds it, agentloop among them, and holds that none is or lies under one of
// modelSDKs: the server runs openai-chat (chatModel) and systemone (decision.go) alone, and
// agentloop links the SDKs of its other protocols only in a binary that imports
// agentloop/protocols. Control: the same listing of agentloop/protocols names a package under
// each of modelSDKs, so a listing that read nothing, or a name that matches nothing, fails here.
func TestTheServerLinksNoModelSDKOfAProtocolItNeverCalls(t *testing.T) {
	t.Parallel()
	server := listPackages(t, "github.com/sjawhar/envoy/cmd/dispatch")
	if !slices.Contains(server, "github.com/sjawhar/envoy/agentloop") {
		t.Fatalf("the server's listing names no github.com/sjawhar/envoy/agentloop, so it reads no build of the server that runs a model: %q", server)
	}
	if linked := underAny(server, modelSDKs); len(linked) > 0 {
		t.Errorf("the server links %q, packages of a model SDK of a protocol it never calls: a binary that runs anthropic-messages, azure-anthropic or openai-responses imports agentloop/protocols, and the server runs none of them", linked)
	}
	control := listPackages(t, "github.com/sjawhar/envoy/agentloop/protocols")
	for _, sdk := range modelSDKs {
		if len(underAny(control, []string{sdk})) == 0 {
			t.Errorf("control: agentloop/protocols links no package under %s, so the server's listing proves nothing of it", sdk)
		}
	}
}

// listPackages is the import path of every package pkg links when built as the server's image
// builds it, with CGO_ENABLED=0 for linux (packages/envoy/docker/Dockerfile), read with go list
// -deps rather than from a built binary, so no package is compiled. When ENVOY_TEST_GO_OVERLAY is
// set, go list uses it, so the listing reads the sources cmdtest.BuildCommand builds. A listing
// that does not name pkg itself read no build of it, and fails t.
func listPackages(t *testing.T, pkg string) []string {
	t.Helper()
	args := []string{"list", "-deps", "-f", "{{.ImportPath}}"}
	if overlay := os.Getenv("ENVOY_TEST_GO_OVERLAY"); overlay != "" {
		args = append(args, "-overlay", overlay)
	}
	list := exec.Command("go", append(args, pkg)...)
	list.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux")
	out, err := list.Output()
	if err != nil {
		stderr := ""
		if exit, ok := err.(*exec.ExitError); ok {
			stderr = string(exit.Stderr)
		}
		t.Fatalf("go list -deps %s with CGO_ENABLED=0 GOOS=linux: %v\n%s", pkg, err, stderr)
	}
	packages := strings.Fields(string(out))
	if !slices.Contains(packages, pkg) {
		t.Fatalf("go list -deps %s names no %s: %q", pkg, pkg, packages)
	}
	return packages
}

// underAny is each of packages that is or lies under one of roots.
func underAny(packages, roots []string) []string {
	var found []string
	for _, p := range packages {
		if slices.ContainsFunc(roots, func(root string) bool { return p == root || strings.HasPrefix(p, root+"/") }) {
			found = append(found, p)
		}
	}
	return found
}
