package main

import (
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
)

func TestVirtualRoutingLeavesCheckoutOnSystemGit(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "checkout")
	if out, err := exec.Command(workerSystemGit, "init", "--quiet", dir).CombinedOutput(); err != nil {
		t.Fatalf("make the ordinary checkout: %v\n%s", err, out)
	}
	args := []string{"-C", dir, "-c", "core.abbrev=12", "status", "--porcelain"}
	got, routed, err := virtualGitCommand(t.Context(), workerSystemGit, args, nil, gitSubcommand(args))
	if err != nil || got != workerSystemGit || !slices.Equal(routed, args) {
		t.Fatalf("ordinary checkout routed to %q %q, %v; want %q %q", got, routed, err, workerSystemGit, args)
	}
}
