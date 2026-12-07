//go:build e2e

package daemon

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
)

// A world rule takes a request by the text its turn began on, read from the request as Oh My Pi
// sends it (readStandinRequest): the task, or the Envoy card that pi-envoy's wake names above it
// in a session it was given with no turn, and never a task of an earlier turn or a tool's result.
func TestScratchWorldMatchesOnlyTheCurrentTask(t *testing.T) {
	t.Parallel()
	match := worldTask("Phase: testing")
	text := func(role, body string) map[string]any {
		return map[string]any{"role": role, "content": []any{map[string]any{"type": "text", "text": body}}}
	}
	called := map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "toolu_1", "name": "bash", "input": map[string]any{}}}}
	result := map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "toolu_1", "content": "Phase: testing"}}}
	card := map[string]any{"role": "user", "content": "envoy:\n  from: agent\n  message: \"Issue: WORLD-1. Phase: testing.\""}
	wake := text("user", "1 Envoy message above arrived with no turn to read it: read it and act on it.")
	for _, tc := range []struct {
		name     string
		messages []map[string]any
		want     bool
	}{
		{"current task", []map[string]any{text("user", "Issue: WORLD-1. Phase: reviewing."), text("assistant", "Reviewed."), text("user", "Issue: WORLD-1. Phase: testing.")}, true},
		{"previous task", []map[string]any{text("user", "Issue: WORLD-1. Phase: testing."), text("assistant", "Tested."), text("user", "Issue: WORLD-1. Phase: reviewing.")}, false},
		{"tool result", []map[string]any{text("user", "Issue: WORLD-1. Phase: reviewing."), called, result}, false},
		{"a card the wake names", []map[string]any{text("user", "Issue: WORLD-1. Phase: reviewing."), text("assistant", "Reviewed."), card, wake}, true},
		{"a card an earlier turn read", []map[string]any{card, text("assistant", "Read it."), wake}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, err := json.Marshal(map[string]any{"messages": tc.messages})
			if err != nil {
				t.Fatal(err)
			}
			if got := match(&worldRequest{seen: readStandinRequest(body, time.Now(), worldNoSubagent)}); got != tc.want {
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
