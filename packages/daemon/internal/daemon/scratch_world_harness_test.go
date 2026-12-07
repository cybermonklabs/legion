//go:build e2e

package daemon

import (
	"path/filepath"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
)

func TestScratchWorldMatchesOnlyTheCurrentTask(t *testing.T) {
	t.Parallel()
	match := worldTask("Phase: testing")
	for _, tc := range []struct {
		name string
		seen seenRequest
		want bool
	}{
		{"current task", seenRequest{prompt: true, last: "Issue: WORLD-1. Phase: testing."}, true},
		{"previous task", seenRequest{prompt: true, last: "Issue: WORLD-1. Phase: reviewing.", conversation: "Phase: testing"}, false},
		{"tool result", seenRequest{prompt: false, last: "Phase: testing"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := match(&worldRequest{seen: tc.seen}); got != tc.want {
				t.Errorf("task match = %t, want %t", got, tc.want)
			}
		})
	}
}

// World mode has no worker that completes a check, so the first read of a head pushed to the
// world's own pull request finds its required checks completed: no reviewer waits on a run that
// never settles.
func TestQueuedWorldCompletesTheChecksOfAPushedHead(t *testing.T) {
	t.Parallel()
	run := fixturegit.Isolated(t, t.TempDir())
	dir := t.TempDir()
	const number, branch = 1, "fixture-change"
	spec := queuedWorldSpec{owner: "acme", name: "world", prs: []queuedWorldPRSpec{
		{number: number, title: "A fixture change", branch: branch, issue: "WORLD-1", file: "docs/change.md"},
	}}
	f := buildQueuedWorld(t, run, dir, "", spec)
	g := newQueuedWorldGitHub(t, f, spec, nil)
	before := g.worldHead(number)
	g.f.number, g.f.branch, g.lastHead = number, branch, before
	seed := queuedSeed{t: t, run: run, dir: filepath.Join(dir, "seed")}
	head := seed.commit(branch, before, map[string]string{"docs/change.md": "The next fixture head.\n"},
		"Change the fixture", "2026-11-29T10:00:00Z")
	run.Run(seed.dir, "git", "push", "--quiet", f.origin, head+":refs/heads/"+branch)
	g.mu.Lock()
	defer g.mu.Unlock()
	if got := g.worldObserve(); got != head {
		t.Fatalf("observed head = %s, want %s", got, head)
	}
	for _, name := range queuedRequired {
		check := g.latest(head, name)
		if check == nil || check.status != "completed" || check.conclusion != "success" {
			t.Errorf("the pushed head's %s = %+v, want completed success", name, check)
		}
	}
}
